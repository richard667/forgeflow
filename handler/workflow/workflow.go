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

// ListWorkflowsResponse 定义统一服务端页码分页响应体（RFC 004 / Spec 001 B5）。
type ListWorkflowsResponse struct {
	Items    []WorkflowDTO `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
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

// List 分页查询 Workflow 模板列表（统一 page / page_size / total，不再支持旧 cursor 参数）。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	if c.Query("cursor") != "" {
		writeError(c, errcode.InvalidParam("cursor pagination is no longer supported; use page and page_size"))
		return
	}

	filter := wfsvc.ListFilter{
		Keyword:  c.Query("keyword"),
		Page:     1,
		PageSize: 20,
	}

	if rawStatus := c.Query("status"); rawStatus != "" {
		st, err := consts.ParseWorkflowStatus(rawStatus)
		if err != nil {
			writeError(c, errcode.InvalidParam(err.Error()))
			return
		}
		filter.Status = &st
	}
	if rawPage := c.Query("page"); rawPage != "" {
		p, err := strconv.Atoi(rawPage)
		if err != nil || p <= 0 {
			writeError(c, errcode.InvalidParam("page must be a positive integer"))
			return
		}
		filter.Page = p
	}
	if rawPageSize := c.Query("page_size"); rawPageSize != "" {
		ps, err := strconv.Atoi(rawPageSize)
		if err != nil || ps < 1 || ps > 100 {
			writeError(c, errcode.InvalidParam("page_size must be between 1 and 100"))
			return
		}
		filter.PageSize = ps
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
		Items:    dtos,
		Total:    res.Total,
		Page:     res.Page,
		PageSize: res.PageSize,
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
