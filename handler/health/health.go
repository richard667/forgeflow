package health

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/service"
	"go.uber.org/zap"
)

// ProbeResponse 定义 liveness/readiness 探针响应数据。
type ProbeResponse struct {
	Status string `json:"status"`
}

// RegisterRoutes 注册无需鉴权的健康检查探针路由。
func RegisterRoutes(r gin.IRouter) {
	r.GET("/healthz", Liveness)
	r.GET("/readyz", Readiness)
}

// Liveness 返回进程存活状态。
func Liveness(c *gin.Context) {
	reqID := logger.RequestIDFromContext(c.Request.Context())
	c.JSON(http.StatusOK, common.OK(reqID, ProbeResponse{Status: "alive"}))
}

// Readiness 检查数据库等核心依赖是否就绪。
func Readiness(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	if err := service.Get().Health.CheckReady(ctx); err != nil {
		bizErr := errcode.FromError(err)
		logger.Error(ctx, "readiness check failed", zap.Error(err))
		c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, ProbeResponse{Status: "ready"}))
}
