package user

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/service"
	usersvc "github.com/richard667/forgeflow/service/user"
	"go.uber.org/zap"
)

// CreateUserRequest 定义管理员创建团队成员请求体（Spec 001 B9）。
type CreateUserRequest struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
	Role        string `json:"role"`
}

// UpdateUserRequest 定义管理员更新团队成员请求体（Spec 001 B9）。
type UpdateUserRequest struct {
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Disabled    bool   `json:"disabled"`
	Password    string `json:"password,omitempty"`
}

// UserDTO 定义对外暴露的成员信息（严禁包含密码或哈希）。
type UserDTO struct {
	ID          int64     `json:"id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	Role        string    `json:"role"`
	Disabled    bool      `json:"disabled"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ListUsersResponse 定义全量团队成员列表响应体。
type ListUsersResponse struct {
	Items []UserDTO `json:"items"`
	Total int       `json:"total"`
}

// DeleteUserResponse 定义删除成员响应体。
type DeleteUserResponse struct {
	Deleted bool `json:"deleted"`
}

// RegisterRoutes 注册团队成员管理 HTTP 路由（仅 admin 可访问）。
func RegisterRoutes(r gin.IRouter) {
	g := r.Group("/api/v1/users", middleware.Authn(), middleware.RequireAdmin())
	g.POST("", Create)
	g.GET("", List)
	g.PUT("/:id", Update)
	g.DELETE("/:id", Delete)
}

// Create 创建团队成员。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req CreateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	u, err := service.Get().User.Create(ctx, usersvc.CreateInput{
		Username:    req.Username,
		DisplayName: req.DisplayName,
		Password:    req.Password,
		Role:        req.Role,
	})
	if err != nil {
		writeError(c, err)
		return
	}

	actor, _ := middleware.AuthUserFromContext(ctx)
	logger.Info(ctx, "admin created user",
		zap.String("actor", actor.Username),
		zap.Int64("target_user_id", u.ID),
		zap.String("target_username", u.Username),
		zap.String("role", u.Role),
	)
	c.JSON(http.StatusCreated, common.OK(reqID, toDTO(u)))
}

// List 查询全量团队成员列表。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	users, err := service.Get().User.List(ctx)
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]UserDTO, 0, len(users))
	for _, u := range users {
		items = append(items, toDTO(u))
	}
	c.JSON(http.StatusOK, common.OK(reqID, ListUsersResponse{
		Items: items,
		Total: len(items),
	}))
}

// Update 更新成员展示名、角色、禁用状态或重置密码。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid user id"))
		return
	}

	var req UpdateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	u, err := service.Get().User.Update(ctx, usersvc.UpdateInput{
		ID:          id,
		DisplayName: req.DisplayName,
		Role:        req.Role,
		Disabled:    req.Disabled,
		Password:    req.Password,
	})
	if err != nil {
		writeError(c, err)
		return
	}

	actor, _ := middleware.AuthUserFromContext(ctx)
	logger.Info(ctx, "admin updated user",
		zap.String("actor", actor.Username),
		zap.Int64("target_user_id", u.ID),
		zap.String("role", u.Role),
		zap.Bool("disabled", u.Disabled),
		zap.Bool("password_reset", req.Password != ""),
	)
	c.JSON(http.StatusOK, common.OK(reqID, toDTO(u)))
}

// Delete 删除团队成员。
func Delete(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid user id"))
		return
	}

	actor, _ := middleware.AuthUserFromContext(ctx)
	if err := service.Get().User.Delete(ctx, actor.ID, id); err != nil {
		writeError(c, err)
		return
	}

	logger.Info(ctx, "admin deleted user",
		zap.String("actor", actor.Username),
		zap.Int64("target_user_id", id),
	)
	c.JSON(http.StatusOK, common.OK(reqID, DeleteUserResponse{Deleted: true}))
}

func toDTO(u usersvc.User) UserDTO {
	return UserDTO{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
		Disabled:    u.Disabled,
		CreatedAt:   u.CreatedAt,
		UpdatedAt:   u.UpdatedAt,
	}
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)
	logger.Error(ctx, "user handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
