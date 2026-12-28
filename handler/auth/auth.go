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
	"go.uber.org/zap"
)

// LoginRequest 定义用户名密码登录请求体（Spec 001 B7）。
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// LoginResponse 定义登录成功后返回的 JWT 凭证信息。
type LoginResponse struct {
	Token     string `json:"token"`
	Username  string `json:"username"`
	ExpiresIn int    `json:"expires_in"`
}

// MeResponse 定义当前登录用户信息响应体（Spec 001 B8）。
type MeResponse struct {
	Username string `json:"username"`
}

// RegisterRoutes 注册登录与当前用户信息路由。
func RegisterRoutes(r gin.IRouter) {
	g := r.Group("/api/v1/auth")
	g.POST("/login", Login)
	g.GET("/me", middleware.Authn(), Me)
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
	if !middleware.VerifyCredentials(username, req.Password) {
		writeError(c, errcode.Unauthorized("invalid username or password"))
		return
	}

	token, err := middleware.GenerateToken(username)
	if err != nil {
		writeError(c, err)
		return
	}

	ttlHours := config.Get().Auth.JWTTTLHours
	c.JSON(http.StatusOK, common.OK(reqID, LoginResponse{
		Token:     token,
		Username:  username,
		ExpiresIn: ttlHours * 3600,
	}))
}

// Me 返回当前 Bearer JWT 对应的登录用户名。
func Me(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	c.JSON(http.StatusOK, common.OK(reqID, MeResponse{
		Username: middleware.UserIDFromContext(ctx),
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
