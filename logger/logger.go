package logger

import (
	"context"
	"sync"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type ctxKey string

const requestIDKey ctxKey = "request_id"

var (
	once sync.Once
	log  *zap.Logger
)

// Init 初始化 zap 结构化日志单例。dev 环境输出 DEBUG，prod 环境输出 INFO。
// 启动期初始化失败允许直接 panic。
func Init(env string) {
	once.Do(func() {
		var zcfg zap.Config
		if env == "prod" {
			zcfg = zap.NewProductionConfig()
			zcfg.Level = zap.NewAtomicLevelAt(zapcore.InfoLevel)
		} else {
			zcfg = zap.NewDevelopmentConfig()
			zcfg.Level = zap.NewAtomicLevelAt(zapcore.DebugLevel)
		}
		zcfg.EncoderConfig.TimeKey = "ts"
		zcfg.EncoderConfig.EncodeTime = zapcore.ISO8601TimeEncoder

		built, err := zcfg.Build(zap.AddCallerSkip(1))
		if err != nil {
			panic(err)
		}
		log = built
	})
}

// WithRequestID 将 request_id 写入 context，供日志组件自动提取。
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDKey, requestID)
}

// RequestIDFromContext 从 context 中提取 request_id。
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(requestIDKey).(string); ok {
		return v
	}
	return ""
}

// Debug 打印 DEBUG 级别结构化日志。
func Debug(ctx context.Context, msg string, fields ...zap.Field) {
	base().Debug(msg, withReqID(ctx, fields)...)
}

// Info 打印 INFO 级别结构化日志。
func Info(ctx context.Context, msg string, fields ...zap.Field) {
	base().Info(msg, withReqID(ctx, fields)...)
}

// Warn 打印 WARN 级别结构化日志。
func Warn(ctx context.Context, msg string, fields ...zap.Field) {
	base().Warn(msg, withReqID(ctx, fields)...)
}

// Error 打印 ERROR 级别结构化日志。
func Error(ctx context.Context, msg string, fields ...zap.Field) {
	base().Error(msg, withReqID(ctx, fields)...)
}

// Sync 刷新日志缓冲，在进程退出前调用。
func Sync() {
	if log != nil {
		_ = log.Sync() // stdout/stderr 在部分平台 Sync 返回 EINVAL，退出期安全忽略
	}
}

func base() *zap.Logger {
	if log == nil {
		return zap.NewNop()
	}
	return log
}

func withReqID(ctx context.Context, fields []zap.Field) []zap.Field {
	reqID := RequestIDFromContext(ctx)
	if reqID == "" {
		return fields
	}
	out := make([]zap.Field, 0, len(fields)+1)
	out = append(out, zap.String("request_id", reqID))
	out = append(out, fields...)
	return out
}
