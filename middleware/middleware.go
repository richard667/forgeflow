package middleware

import (
	"context"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/utils"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

// RequestID 为每个请求生成或透传 X-Request-ID，并注入 request context。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := c.GetHeader(common.HeaderRequestID)
		if reqID == "" {
			reqID = utils.NewRequestID()
		}
		ctx := logger.WithRequestID(c.Request.Context(), reqID)
		c.Request = c.Request.WithContext(ctx)
		c.Header(common.HeaderRequestID, reqID)
		c.Next()
	}
}

// Recovery 捕获 handler 中的 panic，打印堆栈日志并返回 500 统一响应体。
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				ctx := c.Request.Context()
				reqID := logger.RequestIDFromContext(ctx)
				logger.Error(ctx, "panic recovered",
					zap.Any("panic", rec),
					zap.String("path", c.Request.URL.Path),
					zap.ByteString("stack", debug.Stack()),
				)
				c.AbortWithStatusJSON(http.StatusInternalServerError,
					common.Fail(reqID, errcode.CodeInternal, "internal server error"))
			}
		}()
		c.Next()
	}
}

// AccessLog 记录结构化请求访问日志。
func AccessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		logger.Info(c.Request.Context(), "http request",
			zap.String("method", c.Request.Method),
			zap.String("path", c.Request.URL.Path),
			zap.Int("status", c.Writer.Status()),
			zap.Duration("latency", time.Since(start)),
		)
	}
}

// Timeout 为下游 DB/服务调用注入带截止时间的 context（对 SSE、小助手对话及 120s Git 控制/重试接口按需放宽超时）。
func Timeout(d time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		effective := d
		p := c.Request.URL.Path
		isAssistantChat := c.Request.Method == http.MethodPost &&
			strings.HasPrefix(p, "/api/v1/assistant/sessions/") &&
			strings.HasSuffix(p, "/messages")
		isGitControlOp := strings.HasPrefix(p, "/api/v1/runs/") &&
			(strings.HasSuffix(p, "/diff") ||
				strings.Contains(p, "/git/") ||
				strings.HasSuffix(p, "/approve"))
		if strings.Contains(c.GetHeader("Accept"), "text/event-stream") || isAssistantChat {
			if effective < 5*time.Minute {
				effective = 5 * time.Minute
			}
		} else if isGitControlOp {
			if effective < 150*time.Second {
				effective = 150 * time.Second
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), effective)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// RateLimit 提供单副本进程内令牌桶限流中间件；豁免 /healthz 与 /readyz 探针避免流量洪峰误杀存活检查（R40）。
func RateLimit(rps float64, burst int) gin.HandlerFunc {
	limiter := rate.NewLimiter(rate.Limit(rps), burst)
	return func(c *gin.Context) {
		if c.Request.URL.Path == "/healthz" || c.Request.URL.Path == "/readyz" {
			c.Next()
			return
		}
		if !limiter.Allow() {
			reqID := logger.RequestIDFromContext(c.Request.Context())
			logger.Warn(c.Request.Context(), "rate limit exceeded", zap.String("path", c.Request.URL.Path))
			c.AbortWithStatusJSON(http.StatusTooManyRequests,
				common.Fail(reqID, errcode.CodeTooManyRequests, "too many requests"))
			return
		}
		c.Next()
	}
}

// LoginRateLimit 为登录接口提供按客户端 IP 隔离的专项令牌桶限流（Spec 001 B7/E6）。
func LoginRateLimit(rps float64, burst int) gin.HandlerFunc {
	if rps <= 0 {
		rps = 5
	}
	if burst <= 0 {
		burst = 10
	}
	type ipBucket struct {
		limiter  *rate.Limiter
		lastSeen time.Time
	}
	var (
		mu      sync.Mutex
		buckets = make(map[string]*ipBucket)
	)
	return func(c *gin.Context) {
		ip := c.ClientIP()
		if ip == "" {
			ip = "unknown"
		}
		now := time.Now()
		mu.Lock()
		if len(buckets) > 1024 {
			for k, b := range buckets {
				if now.Sub(b.lastSeen) > 10*time.Minute {
					delete(buckets, k)
				}
			}
		}
		b, ok := buckets[ip]
		if !ok {
			b = &ipBucket{limiter: rate.NewLimiter(rate.Limit(rps), burst)}
			buckets[ip] = b
		}
		b.lastSeen = now
		allowed := b.limiter.Allow()
		mu.Unlock()

		if !allowed {
			reqID := logger.RequestIDFromContext(c.Request.Context())
			logger.Warn(c.Request.Context(), "login rate limit exceeded", zap.String("client_ip", ip))
			c.AbortWithStatusJSON(http.StatusTooManyRequests,
				common.Fail(reqID, errcode.CodeTooManyRequests, "too many login attempts, please retry later"))
			return
		}
		c.Next()
	}
}

// MaxBodySize 全局限制 HTTP 请求体大小，防止超大 JSON 载荷打爆单副本内存（Worker 产物完成接口放宽至 workerCompleteBytes）。
func MaxBodySize(defaultBytes, workerCompleteBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body == nil {
			c.Next()
			return
		}
		limit := defaultBytes
		p := c.Request.URL.Path
		if c.Request.Method == http.MethodPost &&
			strings.HasPrefix(p, "/api/v1/workers/") &&
			strings.HasSuffix(p, "/complete") {
			limit = workerCompleteBytes
		}
		if limit <= 0 {
			c.Next()
			return
		}
		if c.Request.ContentLength > limit {
			reqID := logger.RequestIDFromContext(c.Request.Context())
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge,
				common.Fail(reqID, errcode.CodePayloadTooLarge, "request body exceeds maximum allowed size"))
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}
