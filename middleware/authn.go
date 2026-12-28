package middleware

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"go.uber.org/zap"
)

type authCtxKey string

const userIDKey authCtxKey = "auth_user_id"

// Claims 定义 JWT 标准载荷。
type Claims struct {
	UserID string `json:"uid"`
	jwt.RegisteredClaims
}

// VerifyCredentials 校验登录用户名与密码是否匹配服务端配置（常量时间比对防时序攻击）。
func VerifyCredentials(username, password string) bool {
	u := strings.TrimSpace(username)
	if u == "" || password == "" {
		return false
	}
	expected, ok := config.Get().Auth.Users[u]
	if !ok || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(password), []byte(expected)) == 1
}

// GenerateToken 签发 HS256 JWT，供登录接口与测试使用。
func GenerateToken(userID string) (string, error) {
	if strings.TrimSpace(userID) == "" {
		return "", errors.New("authn: userID must not be empty")
	}
	authCfg := config.Get().Auth
	now := time.Now()
	claims := Claims{
		UserID: userID,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    authCfg.JWTIssuer,
			Subject:   userID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Duration(authCfg.JWTTTLHours) * time.Hour)),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(authCfg.JWTSecret))
	if err != nil {
		return "", fmt.Errorf("authn: sign jwt: %w", err)
	}
	return signed, nil
}

// ParseToken 解析并校验 Bearer JWT（R40：严格限定 HS256 算法并强制要求 exp 声明）。
func ParseToken(tokenStr string) (*Claims, error) {
	authCfg := config.Get().Auth
	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(
		tokenStr,
		claims,
		func(t *jwt.Token) (any, error) {
			if t.Method != jwt.SigningMethodHS256 {
				return nil, fmt.Errorf("authn: unexpected signing method %v", t.Header["alg"])
			}
			return []byte(authCfg.JWTSecret), nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(authCfg.JWTIssuer),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return nil, fmt.Errorf("authn: parse jwt: %w", err)
	}
	if !parsed.Valid || claims.UserID == "" {
		return nil, errors.New("authn: invalid jwt claims")
	}
	return claims, nil
}

// UserIDFromContext 从上下文读取已认证的用户标识。
func UserIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(userIDKey).(string); ok {
		return v
	}
	return ""
}

// Authn 返回 Bearer JWT 认证中间件。认证相关实现全部收敛在本文件。
func Authn() gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := logger.RequestIDFromContext(c.Request.Context())
		raw := strings.TrimSpace(c.GetHeader("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(raw, prefix) {
			logger.Warn(c.Request.Context(), "missing bearer token", zap.String("path", c.Request.URL.Path))
			c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized"))
			return
		}

		tokenStr := strings.TrimSpace(strings.TrimPrefix(raw, prefix))
		claims, err := ParseToken(tokenStr)
		if err != nil {
			logger.Warn(c.Request.Context(), "invalid bearer token", zap.String("path", c.Request.URL.Path))
			c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized"))
			return
		}

		ctx := context.WithValue(c.Request.Context(), userIDKey, claims.UserID)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}
