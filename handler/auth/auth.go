package auth

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/service"
	"go.uber.org/zap"
)

// LoginRequest 定义用户名密码登录请求体（Spec 001 B7）。
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// AuthUserDTO 定义对外暴露的当前登录用户摘要。
type AuthUserDTO struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
}

// LoginResponse 定义登录成功后返回的 JWT 凭证与用户信息（Spec 001 B7）。
type LoginResponse struct {
	Token     string      `json:"token"`
	User      AuthUserDTO `json:"user"`
	ExpiresIn int         `json:"expires_in"`
}

// ChangePasswordRequest 定义已登录用户自助改密请求体（Spec 001 B8）。
type ChangePasswordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// ChangePasswordResponse 定义改密成功后签发的新令牌。
type ChangePasswordResponse struct {
	Token     string `json:"token"`
	ExpiresIn int    `json:"expires_in"`
}

// RegisterRoutes 注册登录、当前用户信息与自助改密路由。
func RegisterRoutes(r gin.IRouter) {
	authCfg := config.Get().Auth
	g := r.Group("/api/v1/auth")
	g.POST("/login", middleware.LoginRateLimit(authCfg.LoginRateLimitRPS, authCfg.LoginRateLimitBurst), Login)
	g.GET("/me", middleware.Authn(), Me)
	g.PUT("/password", middleware.Authn(), ChangePassword)
}

// Login 校验账号密码并签发 Bearer JWT。
func Login(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		writeError(c, errcode.InvalidParam("username and password are required"))
		return
	}

	u, err := service.Get().User.Authenticate(ctx, username, req.Password)
	if err != nil {
		writeError(c, err)
		return
	}

	token, err := middleware.GenerateToken(middleware.AuthUser{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
	}, u.TokenVersion)
	if err != nil {
		writeError(c, err)
		return
	}

	ttlHours := config.Get().Auth.JWTTTLHours
	c.JSON(http.StatusOK, common.OK(reqID, LoginResponse{
		Token: token,
		User: AuthUserDTO{
			ID:          u.ID,
			Username:    u.Username,
			DisplayName: u.DisplayName,
			Role:        u.Role,
		},
		ExpiresIn: ttlHours * 3600,
	}))
}

// Me 返回当前 Bearer JWT 对应的实时登录用户信息。
func Me(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	u, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, AuthUserDTO{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
	}))
}

// ChangePassword 校验旧密码并更新本人密码，同时递增 token_version 令旧 JWT 失效并签发新令牌。
func ChangePassword(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	u, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
		return
	}

	var req ChangePasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	updated, err := service.Get().User.ChangeOwnPassword(ctx, u.ID, req.OldPassword, req.NewPassword)
	if err != nil {
		writeError(c, err)
		return
	}

	token, err := middleware.GenerateToken(middleware.AuthUser{
		ID:          updated.ID,
		Username:    updated.Username,
		DisplayName: updated.DisplayName,
		Role:        updated.Role,
	}, updated.TokenVersion)
	if err != nil {
		writeError(c, err)
		return
	}

	ttlHours := config.Get().Auth.JWTTTLHours
	c.JSON(http.StatusOK, common.OK(reqID, ChangePasswordResponse{
		Token:     token,
		ExpiresIn: ttlHours * 3600,
	}))
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)
	logger.Error(ctx, "auth handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
