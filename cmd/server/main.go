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
	authhandler "github.com/richard667/forgeflow/handler/auth"
	healthhandler "github.com/richard667/forgeflow/handler/health"
	runhandler "github.com/richard667/forgeflow/handler/run"
	webuihandler "github.com/richard667/forgeflow/handler/webui"
	wfhandler "github.com/richard667/forgeflow/handler/workflow"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/service"
	"go.uber.org/zap"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "path to yaml config file")
	flag.Parse()

	config.Init(*cfgPath)
	cfg := config.Get()

	logger.Init(cfg.Env)
	defer logger.Sync()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dal.Init(ctx, cfg.Database.DSN, cfg.Database.MaxConns)
	defer dal.Close()

	llm.Init()
	service.Init()

	// 服务启动恢复：标记重启瞬间滞留的孤儿 running/pending 实例与步骤为 failed，保留等待态可恢复（Spec 002 B5）。
	recoverCtx, recoverCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := service.Get().Run.RecoverOnStartup(recoverCtx); err != nil {
		logger.Warn(recoverCtx, "recover orphan runs on startup failed", zap.Error(err))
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
		middleware.Timeout(cfg.Server.RequestTimeout()),
	)

	healthhandler.RegisterRoutes(router)
	authhandler.RegisterRoutes(router)
	agenthandler.RegisterRoutes(router)
	wfhandler.RegisterRoutes(router)
	runhandler.RegisterRoutes(router)
	webuihandler.RegisterRoutes(router)

	srv := &http.Server{
		Addr:         cfg.Server.Addr,
		Handler:      router,
		ReadTimeout:  cfg.Server.ReadTimeout(),
		WriteTimeout: cfg.Server.WriteTimeout(),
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
		if err != nil {
			logger.Error(ctx, "http server exited unexpectedly", zap.Error(err))
		}
	case <-ctx.Done():
		logger.Info(context.Background(), "shutdown signal received, draining requests")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout())
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error(shutdownCtx, "graceful shutdown failed", zap.Error(err))
		}
		service.Get().Run.Shutdown(shutdownCtx)
	}
	wg.Wait()
}
