package health

import (
	"context"
	"fmt"
	"time"

	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
)

// HealthService 定义服务探活与就绪检查接口。
type HealthService interface {
	CheckReady(ctx context.Context) error
}

type healthService struct {
	extraChecks []func(context.Context) error
}

// NewHealthService 构造健康检查领域服务（可传入额外的启动恢复就绪校验，F11）。
func NewHealthService(extraChecks ...func(context.Context) error) HealthService {
	return &healthService{extraChecks: extraChecks}
}

// CheckReady 检查数据库连接池与启动期孤儿恢复是否均已就绪（readiness 探针使用，F11）。
func (s *healthService) CheckReady(ctx context.Context) error {
	pool := dal.Pool()
	if pool == nil {
		return errcode.ServiceUnavailable("database pool not initialized", nil)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		return errcode.ServiceUnavailable("database not ready", fmt.Errorf("health ping db: %w", err))
	}
	for _, fn := range s.extraChecks {
		if fn == nil {
			continue
		}
		if err := fn(pingCtx); err != nil {
			return errcode.ServiceUnavailable("startup recovery not ready", err)
		}
	}
	return nil
}
