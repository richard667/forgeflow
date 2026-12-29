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
	projecthandler "github.com/richard667/forgeflow/handler/project"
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

	// 启动期幂等初始化首个 admin 账号与单实例小助手默认配置（DB 暂不可用时不阻塞 /healthz，由 /readyz 与首次访问懒重试）。
	seedCtx, seedCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := service.Get().User.EnsureSeedAdmin(seedCtx); err != nil {
		logger.Warn(ctx, "seed admin user on startup deferred until database is ready", zap.Error(err))
	}
	if err := service.Get().Assistant.EnsureDefaultConfig(seedCtx); err != nil {
		logger.Warn(ctx, "seed default assistant config on startup deferred until database is ready", zap.Error(err))
	}
	seedCancel()

	// 服务启动恢复：在同一事务内清理重启瞬间滞留的孤儿步骤任务、控制任务与实例。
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
	projecthandler.RegisterRoutes(router)
	skillhandler.RegisterRoutes(router)
	workerhandler.RegisterRoutes(router)
	agenthandler.RegisterRoutes(router)
	assistanthandler.RegisterRoutes(router)
	wfhandler.RegisterRoutes(router)
	runhandler.RegisterRoutes(router)
	webuihandler.RegisterRoutes(router)

	// 后台后台协程统一由 bgCtx + bgWg 托管，优雅关闭时收敛退出（RFC 001 租约回收 + 内置本地 Worker）。
	bgCtx, bgCancel := context.WithCancel(ctx)
	defer bgCancel()
	var bgWg sync.WaitGroup

	// 启动任务租约过期回收协程（每 15s 扫描 worker_tasks 与 worker_control_tasks）。
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		runLeaseReaper(bgCtx, cfg.Worker.LeaseReapInterval())
	}()

	if cfg.Worker.IsBuiltinLocalEnabled() {
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			startBuiltinLocalHeartbeat(bgCtx, cfg)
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
		bgCancel()
		if err != nil {
			logger.Error(ctx, "http server exited unexpectedly", zap.Error(err))
		}
	case <-ctx.Done():
		logger.Info(context.Background(), "shutdown signal received, draining requests")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout())
		defer cancel()

		bgCancel()
		bgDone := make(chan struct{})
		go func() {
			bgWg.Wait()
			close(bgDone)
		}()
		select {
		case <-bgDone:
		case <-shutdownCtx.Done():
			logger.Warn(shutdownCtx, "background worker/reaper shutdown timed out")
		}

		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error(shutdownCtx, "graceful shutdown failed", zap.Error(err))
		}
		service.Get().Run.Shutdown(shutdownCtx)
	}
	wg.Wait()
}

func runLeaseReaper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reapCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if n, err := service.Get().Run.ReapExpiredStepTaskLeases(reapCtx); err != nil {
				logger.Warn(reapCtx, "reap expired step task leases failed", zap.Error(err))
			} else if n > 0 {
				logger.Warn(reapCtx, "reaped expired step task leases", zap.Int("count", n))
			}
			if n, err := service.Get().Worker.ReapExpiredControlTaskLeases(reapCtx); err != nil {
				logger.Warn(reapCtx, "reap expired control task leases failed", zap.Error(err))
			} else if n > 0 {
				logger.Warn(reapCtx, "reaped expired control task leases", zap.Int("count", n))
			}
			cancel()
		}
	}
}

func startBuiltinLocalHeartbeat(ctx context.Context, cfg *config.Config) {
	hostInfo := discovery.HostInfo()
	labels := []string{"local"}
	if osName, ok := hostInfo["os"].(string); ok && osName != "" {
		labels = append(labels, osName)
	}
	if arch, ok := hostInfo["arch"].(string); ok && arch != "" {
		labels = append(labels, arch)
	}

	maxConc := cfg.Worker.EffectiveMaxConcurrency()
	runtimes := discovery.Discover(ctx)
	regCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	res, err := service.Get().Worker.EnsureBuiltinLocal(
		regCtx, "local-builtin", cfg.Worker.WorkRoot, cfg.Worker.AllowedRoots, maxConc, labels, hostInfo, runtimes,
	)
	cancel()
	if err != nil {
		logger.Warn(ctx, "register builtin local worker failed", zap.Error(err))
		return
	}
	logger.Info(ctx, "builtin local worker online",
		zap.Int64("worker_id", res.WorkerID),
		zap.Int("runtimes", len(runtimes)),
		zap.Strings("allowed_roots", res.Worker.AllowedRoots),
		zap.Int("max_concurrency", res.Worker.MaxConcurrency),
	)

	localAddr := cfg.Server.Addr
	if len(localAddr) > 0 && localAddr[0] == ':' {
		localAddr = "http://127.0.0.1" + localAddr
	} else {
		localAddr = "http://" + localAddr
	}
	runner := &workerclient.Runner{
		ServerURL:      localAddr,
		WorkerID:       res.WorkerID,
		WorkerToken:    res.WorkerToken,
		WorkRoot:       res.Worker.WorkRoot,
		AllowedRoots:   res.Worker.AllowedRoots,
		MaxConcurrency: res.Worker.MaxConcurrency,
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
			latest := discovery.Discover(hbCtx)
			lbls := labels
			_, hbErr := service.Get().Worker.Heartbeat(hbCtx, workersvc.HeartbeatInput{
				WorkerID:       res.WorkerID,
				Labels:         &lbls,
				HostInfo:       hostInfo,
				WorkRoot:       res.Worker.WorkRoot,
				MaxConcurrency: &maxConc,
				Runtimes:       latest,
			})
			hbCancel()
			if hbErr != nil {
				logger.Warn(ctx, "builtin local worker heartbeat failed", zap.Error(hbErr))
			}
		}
	}
}
