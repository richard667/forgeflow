package workflow

import (
	"encoding/json"
	"io"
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

// CreateWorkflowRequest 定义创建纯流程 Workflow 模板请求体（Spec 001 B3）。
type CreateWorkflowRequest struct {
	Key              string          `json:"key"`
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	Definition       json.RawMessage `json:"definition"`
	DefaultProjectID *int64          `json:"default_project_id,omitempty"`
}

// UpdateWorkflowRequest 定义更新纯流程 Workflow 模板请求体（Spec 001 B6）。
type UpdateWorkflowRequest struct {
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	Status           string          `json:"status"`
	Definition       json.RawMessage `json:"definition"`
	DefaultProjectID *int64          `json:"default_project_id,omitempty"`
	ExpectedVersion  *int32          `json:"expected_version,omitempty"`
}

// WorkflowDTO 定义对外暴露的纯流程 Workflow 模板数据结构。
type WorkflowDTO struct {
	ID               int64           `json:"id"`
	Key              string          `json:"key"`
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	Status           string          `json:"status"`
	Definition       json.RawMessage `json:"definition"`
	Version          int32           `json:"version"`
	DefaultProjectID *int64          `json:"default_project_id,omitempty"`
	CreatedBy        string          `json:"created_by"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// ListWorkflowsResponse 定义统一服务端页码分页响应体（RFC 004 / Spec 001 B5）。
type ListWorkflowsResponse struct {
	Items    []WorkflowDTO `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
}

var deprecatedTemplateFields = []string{"worker_id", "workspace_path", "workspace_mode"}

// RegisterRoutes 注册 Workflow 模板相关 HTTP 路由（受 Bearer JWT 保护）。
func RegisterRoutes(r gin.IRouter) {
	g := r.Group("/api/v1/workflows", middleware.Authn())
	g.POST("", Create)
	g.GET("", List)
	g.GET("/:id", GetByID)
	g.PUT("/:id", Update)
}

func readAndRejectDeprecatedFields(c *gin.Context, dst any) error {
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return errcode.InvalidParam("failed to read request body")
	}
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawObj); err != nil || rawObj == nil {
		return errcode.InvalidParam("request body must be a valid JSON object")
	}
	for _, field := range deprecatedTemplateFields {
		if _, exists := rawObj[field]; exists {
			return errcode.InvalidParam("deprecated template field '" + field + "' is not supported; use default_project_id or bind a Project when triggering a Run")
		}
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errcode.InvalidParam("invalid request body: " + err.Error())
	}
	return nil
}

// Create 创建新的纯流程 Workflow 模板（Spec 001 B3 / E3）。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req CreateWorkflowRequest
	if err := readAndRejectDeprecatedFields(c, &req); err != nil {
		writeError(c, err)
		return
	}
	if len([]rune(req.Description)) > 1024 {
		writeError(c, errcode.InvalidParam("description exceeds maximum length (1024)"))
		return
	}

	wf, err := service.Get().Workflow.Create(ctx, wfsvc.CreateInput{
		Key:              req.Key,
		Name:             req.Name,
		Description:      req.Description,
		Definition:       req.Definition,
		DefaultProjectID: req.DefaultProjectID,
		CreatedBy:        middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusCreated, common.OK(reqID, toDTO(wf)))
}

// GetByID 按 ID 获取 Workflow 模板详情（Spec 001 B4）。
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

// List 分页查询 Workflow 模板列表（支持 status / keyword / project_id 与统一 page / page_size，Spec 001 B5）。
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
	if rawProjID := c.Query("project_id"); rawProjID != "" {
		pid, err := strconv.ParseInt(rawProjID, 10, 64)
		if err != nil || pid <= 0 {
			writeError(c, errcode.InvalidParam("invalid project_id"))
			return
		}
		filter.ProjectID = &pid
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

// Update 更新指定 Workflow 模板并自增版本号（Spec 001 B6 / E3）。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid workflow id"))
		return
	}

	var req UpdateWorkflowRequest
	if err := readAndRejectDeprecatedFields(c, &req); err != nil {
		writeError(c, err)
		return
	}
	if len([]rune(req.Description)) > 1024 {
		writeError(c, errcode.InvalidParam("description exceeds maximum length (1024)"))
		return
	}

	st, err := consts.ParseWorkflowStatus(req.Status)
	if err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}

	wf, err := service.Get().Workflow.Update(ctx, wfsvc.UpdateInput{
		ID:               id,
		Name:             req.Name,
		Description:      req.Description,
		Status:           st,
		Definition:       req.Definition,
		DefaultProjectID: req.DefaultProjectID,
		ExpectedVersion:  req.ExpectedVersion,
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, toDTO(wf)))
}

func toDTO(w wfsvc.Workflow) WorkflowDTO {
	return WorkflowDTO{
		ID:               w.ID,
		Key:              w.Key,
		Name:             w.Name,
		Description:      w.Description,
		Status:           w.Status.String(),
		Definition:       w.Definition,
		Version:          w.Version,
		DefaultProjectID: w.DefaultProjectID,
		CreatedBy:        w.CreatedBy,
		CreatedAt:        w.CreatedAt,
		UpdatedAt:        w.UpdatedAt,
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
	if bizErr.Data != nil {
		c.JSON(bizErr.HTTPStatus, common.FailWithData(reqID, bizErr.Code, bizErr.Message, bizErr.Data))
		return
	}
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
