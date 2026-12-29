package main

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/dal"
	agenthandler "github.com/richard667/forgeflow/handler/agent"
	assistanthandler "github.com/richard667/forgeflow/handler/assistant"
	authhandler "github.com/richard667/forgeflow/handler/auth"
	healthhandler "github.com/richard667/forgeflow/handler/health"
	runhandler "github.com/richard667/forgeflow/handler/run"
	skillhandler "github.com/richard667/forgeflow/handler/skill"
	userhandler "github.com/richard667/forgeflow/handler/user"
	webuihandler "github.com/richard667/forgeflow/handler/webui"
	workerhandler "github.com/richard667/forgeflow/handler/worker"
	wfhandler "github.com/richard667/forgeflow/handler/workflow"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/pkg/discovery"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/pkg/workerclient"
	"github.com/richard667/forgeflow/service"
	workersvc "github.com/richard667/forgeflow/service/worker"
	"go.uber.org/zap"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "path to yaml config file")
	flag.Parse()

	config.Init(*cfgPath)
	cfg := config.Get()

	logger.Init(cfg.Env)
	defer logger.Sync()

	if cfg.Crypto.MasterKeyDerived {
		logger.Warn(context.Background(), "crypto.master_key is not configured; using dev-only key derived from jwt_secret — set FORGEFLOW_MASTER_KEY before exposing to any network")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dal.Init(ctx, cfg.Database.DSN, cfg.Database.MaxConns)
	defer dal.Close()

	llm.Init()
	service.Init()

	// 启动期幂等初始化首个 admin 账号（DB 暂不可用时不阻塞 /healthz，由 /readyz 与首次登录懒重试）。
	seedCtx, seedCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := service.Get().User.EnsureSeedAdmin(seedCtx); err != nil {
		logger.Warn(ctx, "seed admin user on startup deferred until database is ready", zap.Error(err))
	}
	seedCancel()

	// 服务启动恢复：在同一事务内清理重启瞬间滞留的孤儿任务、步骤与实例；若此时 DB 暂不可用，不阻塞 /healthz 启动，
	// 但 runService 会在恢复成功前拒绝 Worker 领取新任务并在 DB 恢复后自动重试恢复（R04 / R40 / Spec 001 E1）。
	recoverCtx, recoverCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := service.Get().Run.RecoverOnStartup(recoverCtx); err != nil {
		logger.Warn(ctx, "recover orphan runs on startup deferred until database is ready", zap.Error(err))
	}
	recoverCancel()

	if cfg.Env == "prod" {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	router.Use(
		middleware.RequestID(),
		middleware.Recovery(),
		middleware.AccessLog(),
		middleware.RateLimit(cfg.Server.RateLimitRPS, cfg.Server.RateLimitBurst),
		middleware.MaxBodySize(4<<20, 32<<20),
		middleware.Timeout(cfg.Server.RequestTimeout()),
	)

	healthhandler.RegisterRoutes(router)
	authhandler.RegisterRoutes(router)
	userhandler.RegisterRoutes(router)
	skillhandler.RegisterRoutes(router)
	workerhandler.RegisterRoutes(router)
	agenthandler.RegisterRoutes(router)
	assistanthandler.RegisterRoutes(router)
	wfhandler.RegisterRoutes(router)
	runhandler.RegisterRoutes(router)
	webuihandler.RegisterRoutes(router)

	// 可选启用内置本地 Worker：自动发现本机安装的 CLI（claude/codex/opencode/gemini）并保持心跳在线；
	// 纳入 workerWg 并在优雅关闭时先行等待其终止子进程与还原 Skill Overlay（F07）。
	workerCtx, workerCancel := context.WithCancel(ctx)
	defer workerCancel()
	var workerWg sync.WaitGroup
	if cfg.Worker.IsBuiltinLocalEnabled() {
		workerWg.Add(1)
		go func() {
			defer workerWg.Done()
			startBuiltinLocalHeartbeat(workerCtx, cfg)
		}()
	}

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout(),
		WriteTimeout:      cfg.Server.WriteTimeout(),
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info(ctx, "forgeflow server starting", zap.String("addr", cfg.Server.Addr), zap.String("env", cfg.Env))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		workerCancel()
		if err != nil {
			logger.Error(ctx, "http server exited unexpectedly", zap.Error(err))
		}
	case <-ctx.Done():
		logger.Info(context.Background(), "shutdown signal received, draining requests")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout())
		defer cancel()

		// F07: 先取消内置本地 Worker 并等待子进程清理与 Overlay 还原（带超时上限），再关闭 HTTP 服务与 Run 引擎。
		workerCancel()
		workerDone := make(chan struct{})
		go func() {
			workerWg.Wait()
			close(workerDone)
		}()
		select {
		case <-workerDone:
		case <-shutdownCtx.Done():
			logger.Warn(shutdownCtx, "builtin local worker shutdown timed out")
		}

		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error(shutdownCtx, "graceful shutdown failed", zap.Error(err))
		}
		service.Get().Run.Shutdown(shutdownCtx)
	}
	wg.Wait()
}

func startBuiltinLocalHeartbeat(ctx context.Context, cfg *config.Config) {
	customSpecs := make([]discovery.CustomSpec, 0, len(cfg.Worker.CustomCLIs))
	for _, c := range cfg.Worker.CustomCLIs {
		customSpecs = append(customSpecs, discovery.CustomSpec{
			CLIType:       c.CLIType,
			BinaryPath:    c.BinaryPath,
			CustomCommand: c.CustomCommand,
		})
	}
	hostInfo := discovery.HostInfo()
	labels := []string{"local"}
	if osName, ok := hostInfo["os"].(string); ok && osName != "" {
		labels = append(labels, osName)
	}
	if arch, ok := hostInfo["arch"].(string); ok && arch != "" {
		labels = append(labels, arch)
	}

	runtimes := discovery.Discover(ctx, customSpecs)
	regCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	res, err := service.Get().Worker.EnsureBuiltinLocal(regCtx, "local-builtin", cfg.Worker.WorkRoot, labels, hostInfo, runtimes)
	cancel()
	if err != nil {
		logger.Warn(ctx, "register builtin local worker failed", zap.Error(err))
		return
	}
	logger.Info(ctx, "builtin local worker online", zap.Int64("worker_id", res.WorkerID), zap.Int("runtimes", len(runtimes)))

	// 启动内置本地 Worker 的长轮询任务执行循环，使绑定本地节点的工作流开箱即用。
	localAddr := cfg.Server.Addr
	if len(localAddr) > 0 && localAddr[0] == ':' {
		localAddr = "http://127.0.0.1" + localAddr
	} else {
		localAddr = "http://" + localAddr
	}
	runner := &workerclient.Runner{
		ServerURL:   localAddr,
		WorkerID:    res.WorkerID,
		WorkerToken: res.WorkerToken,
		WorkRoot:    cfg.Worker.WorkRoot,
		CustomSpecs: customSpecs,
	}
	var pollWg sync.WaitGroup
	pollWg.Add(1)
	go func() {
		defer pollWg.Done()
		runner.RunPollLoop(ctx)
	}()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			pollWg.Wait()
			return
		case <-ticker.C:
			hbCtx, hbCancel := context.WithTimeout(ctx, 5*time.Second)
			latest := discovery.Discover(hbCtx, customSpecs)
			_, hbErr := service.Get().Worker.Heartbeat(hbCtx, workersvc.HeartbeatInput{
				WorkerID: res.WorkerID,
				Labels:   labels,
				HostInfo: hostInfo,
				WorkRoot: cfg.Worker.WorkRoot,
				Runtimes: latest,
			})
			hbCancel()
			if hbErr != nil {
				logger.Warn(ctx, "builtin local worker heartbeat failed", zap.Error(hbErr))
			}
		}
	}
}
