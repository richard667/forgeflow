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

type healthService struct{}

// NewHealthService 构造健康检查领域服务。
func NewHealthService() HealthService {
	return &healthService{}
}

// CheckReady 检查数据库连接池是否就绪（readiness 探针使用）。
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
	return nil
}
