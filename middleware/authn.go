package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/logger"
	"go.uber.org/zap"
)

type authCtxKey string

const authUserKey authCtxKey = "auth_user"

// AuthUser 表示从数据库实时校验后注入请求上下文的已认证用户信息（权限判定一律以此处的实时 Role 为准）。
type AuthUser struct {
	ID          int64
	Username    string
	DisplayName string
	Role        string
}

// Claims 定义 JWT 标准载荷（RFC 004 / Spec 001 B7/E2：强制 HS256、iss、exp、sub 与 ver）。
type Claims struct {
	Username     string `json:"username"`
	TokenVersion int64  `json:"ver"`
	jwt.RegisteredClaims
}

// GenerateToken 为已认证用户签发 HS256 Bearer JWT。
func GenerateToken(u AuthUser, tokenVersion int64) (string, error) {
	if u.ID <= 0 || strings.TrimSpace(u.Username) == "" || tokenVersion <= 0 {
		return "", errors.New("authn: invalid user or token_version")
	}
	authCfg := config.Get().Auth
	now := time.Now()
	claims := Claims{
		Username:     u.Username,
		TokenVersion: tokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    authCfg.JWTIssuer,
			Subject:   strconv.FormatInt(u.ID, 10),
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

// ParseToken 解析并校验 Bearer JWT（严格限定 HS256、iss、exp、正整数 sub 与正整数 ver）。
func ParseToken(tokenStr string) (*Claims, int64, error) {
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
		return nil, 0, fmt.Errorf("authn: parse jwt: %w", err)
	}
	if !parsed.Valid || claims.TokenVersion <= 0 {
		return nil, 0, errors.New("authn: invalid jwt claims")
	}
	uid, err := strconv.ParseInt(strings.TrimSpace(claims.Subject), 10, 64)
	if err != nil || uid <= 0 {
		return nil, 0, errors.New("authn: invalid jwt subject")
	}
	return claims, uid, nil
}

// AuthUserFromContext 从上下文读取完整已认证用户信息。
func AuthUserFromContext(ctx context.Context) (AuthUser, bool) {
	if ctx == nil {
		return AuthUser{}, false
	}
	u, ok := ctx.Value(authUserKey).(AuthUser)
	return u, ok && u.ID > 0
}

// UserIDFromContext 从上下文读取已认证的用户名（供现有触发人/创建人记录复用）。
func UserIDFromContext(ctx context.Context) string {
	if u, ok := AuthUserFromContext(ctx); ok {
		return u.Username
	}
	return ""
}

// AuthUserIDFromContext 从上下文读取已认证用户的数值主键指针（用于外键归属记录）。
func AuthUserIDFromContext(ctx context.Context) *int64 {
	if u, ok := AuthUserFromContext(ctx); ok {
		id := u.ID
		return &id
	}
	return nil
}

// Authn 返回 Bearer JWT 认证中间件：验签后实时查库核验用户存在、未禁用且 token_version 一致，并注入数据库实时 Role。
func Authn() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		reqID := logger.RequestIDFromContext(ctx)
		// Spec 006 I4 / E1: 严禁通过 URL query 传递 JWT，发现即拒绝 401。
		if c.Query("token") != "" || c.Query("access_token") != "" || c.Query("jwt") != "" {
			logger.Warn(ctx, "jwt in url query is forbidden", zap.String("path", c.Request.URL.Path))
			c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized: JWT must not be passed in URL query"))
			return
		}
		raw := strings.TrimSpace(c.GetHeader("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(raw, prefix) {
			logger.Warn(ctx, "missing bearer token", zap.String("path", c.Request.URL.Path))
			c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized"))
			return
		}

		tokenStr := strings.TrimSpace(strings.TrimPrefix(raw, prefix))
		claims, uid, err := ParseToken(tokenStr)
		if err != nil {
			logger.Warn(ctx, "invalid bearer token", zap.String("path", c.Request.URL.Path))
			c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized"))
			return
		}

		q := dal.Get()
		if q == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, common.Fail(reqID, errcode.CodeServiceUnavailable, "database not ready"))
			return
		}
		userRow, dbErr := q.GetUserByID(ctx, uid)
		if dbErr != nil {
			if errors.Is(dbErr, pgx.ErrNoRows) {
				c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized"))
				return
			}
			logger.Error(ctx, "authn lookup user failed", zap.Error(dbErr))
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, common.Fail(reqID, errcode.CodeServiceUnavailable, "database unavailable"))
			return
		}
		if userRow.Disabled || userRow.TokenVersion != claims.TokenVersion {
			logger.Warn(ctx, "revoked or disabled bearer token",
				zap.Int64("user_id", uid),
				zap.Bool("disabled", userRow.Disabled),
			)
			c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized"))
			return
		}

		nextCtx := context.WithValue(ctx, authUserKey, AuthUser{
			ID:          userRow.ID,
			Username:    userRow.Username,
			DisplayName: userRow.DisplayName,
			Role:        userRow.Role,
		})
		c.Request = c.Request.WithContext(nextCtx)
		c.Next()
	}
}

// RequireAdmin 限制仅数据库实时角色为 admin 的用户可访问（普通 member 返回 403/100403）。
func RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		reqID := logger.RequestIDFromContext(ctx)
		u, ok := AuthUserFromContext(ctx)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, common.Fail(reqID, errcode.CodeUnauthorized, "unauthorized"))
			return
		}
		if u.Role != consts.UserRoleAdmin {
			logger.Warn(ctx, "admin permission required",
				zap.String("username", u.Username),
				zap.String("role", u.Role),
				zap.String("path", c.Request.URL.Path),
			)
			c.AbortWithStatusJSON(http.StatusForbidden, common.Fail(reqID, errcode.CodeForbidden, "admin permission required"))
			return
		}
		c.Next()
	}
}
