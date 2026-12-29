package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/service"
	agentsvc "github.com/richard667/forgeflow/service/agent"
	"go.uber.org/zap"
)

// RegisterRoutes 注册独立 CLI Agent 管理路由（Spec 004 B5-B7）。
func RegisterRoutes(r gin.IRouter) {
	v1 := r.Group("/api/v1/agents", middleware.Authn())
	v1.POST("", Create)
	v1.GET("", List)
	v1.GET("/:id", GetByID)
	v1.PUT("/:id", Update)
	v1.DELETE("/:id", Delete)
}

type createAgentReq struct {
	Key            string   `json:"key"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	PinnedWorkerID *int64   `json:"pinned_worker_id"`
	CLIType        string   `json:"cli_type"`
	SkillKeys      []string `json:"skill_keys"`
	AgentsMD       string   `json:"agents_md"`
	SystemPrompt   string   `json:"system_prompt"`
	PermissionMode string   `json:"permission_mode"`
	ExtraArgs      []string `json:"extra_args"`
}

type updateAgentReq struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	PinnedWorkerID *int64   `json:"pinned_worker_id"`
	CLIType        string   `json:"cli_type"`
	SkillKeys      []string `json:"skill_keys"`
	AgentsMD       string   `json:"agents_md"`
	SystemPrompt   string   `json:"system_prompt"`
	PermissionMode string   `json:"permission_mode"`
	ExtraArgs      []string `json:"extra_args"`
}

type agentResp struct {
	ID               int64     `json:"id"`
	Key              string    `json:"key"`
	Name             string    `json:"name"`
	Description      string    `json:"description"`
	PinnedWorkerID   *int64    `json:"pinned_worker_id"`
	PinnedWorkerName string    `json:"pinned_worker_name,omitempty"`
	CLIType          string    `json:"cli_type"`
	SkillKeys        []string  `json:"skill_keys"`
	AgentsMD         string    `json:"agents_md"`
	SystemPrompt     string    `json:"system_prompt"`
	PermissionMode   string    `json:"permission_mode"`
	ExtraArgs        []string  `json:"extra_args"`
	CreatedBy        string    `json:"created_by"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type listAgentsResp struct {
	Items []agentResp `json:"items"`
	Total int         `json:"total"`
}

type deleteAgentResp struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

// maxAgentBodyBytes 限制 CLI Agent 创建/更新请求体上限（2 MiB，Spec 004 B5 / E3 -> HTTP 413）。
const maxAgentBodyBytes = 2 << 20

// Create 创建跨节点可复用 CLI Agent（Spec 004 B5）。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	raw, err := readBoundedBody(c.Request.Body)
	if err != nil {
		writeError(c, err)
		return
	}
	if err := validateAgentPayloadSafety(raw); err != nil {
		writeError(c, err)
		return
	}
	var req createAgentReq
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	a, err := service.Get().Agent.Create(ctx, agentsvc.CreateInput{
		Key:            req.Key,
		Name:           req.Name,
		Description:    req.Description,
		PinnedWorkerID: req.PinnedWorkerID,
		CLIType:        req.CLIType,
		SkillKeys:      req.SkillKeys,
		AgentsMD:       req.AgentsMD,
		SystemPrompt:   req.SystemPrompt,
		PermissionMode: req.PermissionMode,
		ExtraArgs:      req.ExtraArgs,
		CreatedBy:      middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, toResp(a)))
}

// List 查询全部独立 CLI Agent（Spec 004 B6）。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	if strings.TrimSpace(c.Query("binding_mode")) != "" || strings.TrimSpace(c.Query("worker_id")) != "" {
		writeError(c, errcode.InvalidParam("legacy query filters binding_mode/worker_id are removed; use pinned_worker_id"))
		return
	}

	var pinnedWorkerID *int64
	if rawWID := strings.TrimSpace(c.Query("pinned_worker_id")); rawWID != "" {
		parsed, err := strconv.ParseInt(rawWID, 10, 64)
		if err != nil || parsed <= 0 {
			writeError(c, errcode.InvalidParam("invalid pinned_worker_id filter"))
			return
		}
		pinnedWorkerID = &parsed
	}
	res, err := service.Get().Agent.List(ctx, agentsvc.ListFilter{
		Keyword:        c.Query("keyword"),
		CLIType:        c.Query("cli_type"),
		PinnedWorkerID: pinnedWorkerID,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]agentResp, 0, len(res.Items))
	for _, a := range res.Items {
		items = append(items, toResp(a))
	}
	c.JSON(http.StatusOK, common.OK(reqID, listAgentsResp{Items: items, Total: res.Total}))
}

// GetByID 查询单个 CLI Agent（Spec 004 B7）。
func GetByID(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid agent id"))
		return
	}
	a, err := service.Get().Agent.GetByID(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(a)))
}

// Update 更新单个 CLI Agent（Spec 004 B7）。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid agent id"))
		return
	}
	raw, err := readBoundedBody(c.Request.Body)
	if err != nil {
		writeError(c, err)
		return
	}
	if err := validateAgentPayloadSafety(raw); err != nil {
		writeError(c, err)
		return
	}
	var req updateAgentReq
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	a, err := service.Get().Agent.Update(ctx, agentsvc.UpdateInput{
		ID:             id,
		Name:           req.Name,
		Description:    req.Description,
		PinnedWorkerID: req.PinnedWorkerID,
		CLIType:        req.CLIType,
		SkillKeys:      req.SkillKeys,
		AgentsMD:       req.AgentsMD,
		SystemPrompt:   req.SystemPrompt,
		PermissionMode: req.PermissionMode,
		ExtraArgs:      req.ExtraArgs,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(a)))
}

// Delete 删除单个 CLI Agent（Spec 004 B7）。
func Delete(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid agent id"))
		return
	}
	if err := service.Get().Agent.Delete(ctx, id); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, deleteAgentResp{Deleted: true, ID: id}))
}

func readBoundedBody(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxAgentBodyBytes+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, errcode.PayloadTooLarge("request body exceeds maximum allowed size")
		}
		return nil, errcode.InvalidParam("failed to read request body")
	}
	if len(raw) > maxAgentBodyBytes {
		return nil, errcode.PayloadTooLarge("request body exceeds 2 MiB limit")
	}
	return raw, nil
}

// validateAgentPayloadSafety 递归拦截明文 api_key/apikey 并拒绝已移除的旧字段 binding_mode/worker_id（Spec 004 I1/E2）。
func validateAgentPayloadSafety(raw []byte) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return errcode.InvalidParam(err.Error())
	}
	if containsAPIKeyField(v) {
		return errcode.InvalidParam("plaintext api_key is not allowed for CLI agents; CLI agents inherit host credentials")
	}
	if obj, ok := v.(map[string]any); ok {
		if _, has := obj["binding_mode"]; has {
			return errcode.InvalidParam("legacy field 'binding_mode' is no longer supported; agents are cross-worker reusable by default with optional 'pinned_worker_id'")
		}
		if _, has := obj["worker_id"]; has {
			return errcode.InvalidParam("legacy field 'worker_id' is no longer supported; use optional 'pinned_worker_id'")
		}
		if _, has := obj["node_labels"]; has {
			return errcode.InvalidParam("legacy field 'node_labels' is no longer supported")
		}
	}
	return nil
}

func containsAPIKeyField(v any) bool {
	switch cur := v.(type) {
	case map[string]any:
		for k, val := range cur {
			norm := strings.ToLower(strings.TrimSpace(k))
			if norm == "api_key" || norm == "apikey" || norm == "api-key" {
				return true
			}
			if containsAPIKeyField(val) {
				return true
			}
		}
	case []any:
		for _, item := range cur {
			if containsAPIKeyField(item) {
				return true
			}
		}
	}
	return false
}

func toResp(a agentsvc.Agent) agentResp {
	skillKeys := a.SkillKeys
	if skillKeys == nil {
		skillKeys = make([]string, 0)
	}
	extraArgs := a.ExtraArgs
	if extraArgs == nil {
		extraArgs = make([]string, 0)
	}
	return agentResp{
		ID:               a.ID,
		Key:              a.Key,
		Name:             a.Name,
		Description:      a.Description,
		PinnedWorkerID:   a.PinnedWorkerID,
		PinnedWorkerName: a.PinnedWorkerName,
		CLIType:          a.CLIType,
		SkillKeys:        skillKeys,
		AgentsMD:         a.AgentsMD,
		SystemPrompt:     a.SystemPrompt,
		PermissionMode:   a.PermissionMode,
		ExtraArgs:        extraArgs,
		CreatedBy:        a.CreatedBy,
		CreatedAt:        a.CreatedAt,
		UpdatedAt:        a.UpdatedAt,
	}
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)
	logger.Error(ctx, "agent handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
