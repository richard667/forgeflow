package workflow

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/service"
	wfsvc "github.com/richard667/forgeflow/service/workflow"
	"go.uber.org/zap"
)

// CreateWorkflowRequest 定义创建 Workflow 模板请求体。
type CreateWorkflowRequest struct {
	Key           string          `json:"key"`
	Name          string          `json:"name" binding:"required,min=1,max=128"`
	Description   string          `json:"description" binding:"max=1024"`
	Definition    json.RawMessage `json:"definition" binding:"required"`
	WorkerID      *int64          `json:"worker_id"`
	WorkspacePath string          `json:"workspace_path"`
	WorkspaceMode string          `json:"workspace_mode"`
}

// UpdateWorkflowRequest 定义更新 Workflow 模板请求体。
type UpdateWorkflowRequest struct {
	Name            string          `json:"name" binding:"required,min=1,max=128"`
	Description     string          `json:"description" binding:"max=1024"`
	Status          string          `json:"status" binding:"required,oneof=draft active archived"`
	Definition      json.RawMessage `json:"definition" binding:"required"`
	WorkerID        *int64          `json:"worker_id"`
	WorkspacePath   string          `json:"workspace_path"`
	WorkspaceMode   string          `json:"workspace_mode"`
	ExpectedVersion *int32          `json:"expected_version,omitempty"`
}

// WorkflowDTO 定义对外暴露的 Workflow 模板数据结构。
type WorkflowDTO struct {
	ID            int64           `json:"id"`
	Key           string          `json:"key"`
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	Status        string          `json:"status"`
	Definition    json.RawMessage `json:"definition"`
	Version       int32           `json:"version"`
	WorkerID      *int64          `json:"worker_id,omitempty"`
	WorkspacePath string          `json:"workspace_path,omitempty"`
	WorkspaceMode string          `json:"workspace_mode,omitempty"`
	CreatedBy     string          `json:"created_by"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// ListWorkflowsResponse 定义游标分页响应体。
type ListWorkflowsResponse struct {
	Items      []WorkflowDTO `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// RegisterRoutes 注册 Workflow 模板相关 HTTP 路由（受 Bearer JWT 保护）。
func RegisterRoutes(r gin.IRouter) {
	g := r.Group("/api/v1/workflows", middleware.Authn())
	g.POST("", Create)
	g.GET("", List)
	g.GET("/:id", GetByID)
	g.PUT("/:id", Update)
}

// Create 创建新的 Workflow 模板。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req CreateWorkflowRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	wf, err := service.Get().Workflow.Create(ctx, wfsvc.CreateInput{
		Key:           req.Key,
		Name:          req.Name,
		Description:   req.Description,
		Definition:    req.Definition,
		WorkerID:      req.WorkerID,
		WorkspacePath: req.WorkspacePath,
		WorkspaceMode: req.WorkspaceMode,
		CreatedBy:     middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusCreated, common.OK(reqID, toDTO(wf)))
}

// GetByID 按 ID 获取 Workflow 模板详情。
func GetByID(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid workflow id"))
		return
	}

	wf, err := service.Get().Workflow.GetByID(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, toDTO(wf)))
}

// List 分页查询 Workflow 模板列表。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	filter := wfsvc.ListFilter{
		Keyword: c.Query("keyword"),
		Cursor:  c.Query("cursor"),
	}

	if rawStatus := c.Query("status"); rawStatus != "" {
		st, err := consts.ParseWorkflowStatus(rawStatus)
		if err != nil {
			writeError(c, errcode.InvalidParam(err.Error()))
			return
		}
		filter.Status = &st
	}
	if rawLimit := c.Query("limit"); rawLimit != "" {
		limit, err := strconv.Atoi(rawLimit)
		if err != nil || limit <= 0 {
			writeError(c, errcode.InvalidParam("invalid limit"))
			return
		}
		filter.Limit = limit
	}

	res, err := service.Get().Workflow.List(ctx, filter)
	if err != nil {
		writeError(c, err)
		return
	}

	dtos := make([]WorkflowDTO, 0, len(res.Items))
	for _, item := range res.Items {
		dtos = append(dtos, toDTO(item))
	}

	c.JSON(http.StatusOK, common.OK(reqID, ListWorkflowsResponse{
		Items:      dtos,
		NextCursor: res.NextCursor,
	}))
}

// Update 更新指定 Workflow 模板并自增版本号。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid workflow id"))
		return
	}

	var req UpdateWorkflowRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	st, err := consts.ParseWorkflowStatus(req.Status)
	if err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}

	wf, err := service.Get().Workflow.Update(ctx, wfsvc.UpdateInput{
		ID:              id,
		Name:            req.Name,
		Description:     req.Description,
		Status:          st,
		Definition:      req.Definition,
		WorkerID:        req.WorkerID,
		WorkspacePath:   req.WorkspacePath,
		WorkspaceMode:   req.WorkspaceMode,
		ExpectedVersion: req.ExpectedVersion,
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, toDTO(wf)))
}

func toDTO(w wfsvc.Workflow) WorkflowDTO {
	return WorkflowDTO{
		ID:            w.ID,
		Key:           w.Key,
		Name:          w.Name,
		Description:   w.Description,
		Status:        w.Status.String(),
		Definition:    w.Definition,
		Version:       w.Version,
		WorkerID:      w.WorkerID,
		WorkspacePath: w.WorkspacePath,
		WorkspaceMode: w.WorkspaceMode,
		CreatedBy:     w.CreatedBy,
		CreatedAt:     w.CreatedAt,
		UpdatedAt:     w.UpdatedAt,
	}
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)

	logger.Error(ctx, "workflow handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
