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
	BindingMode    string   `json:"binding_mode"`
	WorkerID       *int64   `json:"worker_id"`
	CLIType        string   `json:"cli_type"`
	NodeLabels     []string `json:"node_labels"`
	SkillKeys      []string `json:"skill_keys"`
	AgentsMD       string   `json:"agents_md"`
	SystemPrompt   string   `json:"system_prompt"`
	PermissionMode string   `json:"permission_mode"`
	ExtraArgs      []string `json:"extra_args"`
}

type updateAgentReq struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	BindingMode    string   `json:"binding_mode"`
	WorkerID       *int64   `json:"worker_id"`
	CLIType        string   `json:"cli_type"`
	NodeLabels     []string `json:"node_labels"`
	SkillKeys      []string `json:"skill_keys"`
	AgentsMD       string   `json:"agents_md"`
	SystemPrompt   string   `json:"system_prompt"`
	PermissionMode string   `json:"permission_mode"`
	ExtraArgs      []string `json:"extra_args"`
}

type agentResp struct {
	ID             int64     `json:"id"`
	Key            string    `json:"key"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	BindingMode    string    `json:"binding_mode"`
	WorkerID       *int64    `json:"worker_id"`
	WorkerName     string    `json:"worker_name,omitempty"`
	CLIType        string    `json:"cli_type"`
	NodeLabels     []string  `json:"node_labels"`
	SkillKeys      []string  `json:"skill_keys"`
	AgentsMD       string    `json:"agents_md"`
	SystemPrompt   string    `json:"system_prompt"`
	PermissionMode string    `json:"permission_mode"`
	ExtraArgs      []string  `json:"extra_args"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type listAgentsResp struct {
	Items []agentResp `json:"items"`
	Total int         `json:"total"`
}

type deleteAgentResp struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

// maxAgentBodyBytes 限制 CLI Agent 创建/更新请求体上限（2 MiB，F17）。
const maxAgentBodyBytes = 2 << 20

// Create 创建独立 CLI Agent（Spec 004 B5）。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	raw, err := readBoundedBody(c.Request.Body)
	if err != nil {
		writeError(c, err)
		return
	}
	if hasPlaintextAPIKey(raw) {
		writeError(c, errcode.InvalidParam("plaintext api_key is not allowed for CLI agents; CLI agents inherit host credentials"))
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
		BindingMode:    req.BindingMode,
		WorkerID:       req.WorkerID,
		CLIType:        req.CLIType,
		NodeLabels:     req.NodeLabels,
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

	var workerID *int64
	if rawWID := c.Query("worker_id"); rawWID != "" {
		parsed, err := strconv.ParseInt(rawWID, 10, 64)
		if err != nil || parsed <= 0 {
			writeError(c, errcode.InvalidParam("invalid worker_id filter"))
			return
		}
		workerID = &parsed
	}
	res, err := service.Get().Agent.List(ctx, agentsvc.ListFilter{
		Keyword:     c.Query("keyword"),
		CLIType:     c.Query("cli_type"),
		BindingMode: c.Query("binding_mode"),
		WorkerID:    workerID,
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
	if hasPlaintextAPIKey(raw) {
		writeError(c, errcode.InvalidParam("plaintext api_key is not allowed for CLI agents"))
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
		BindingMode:    req.BindingMode,
		WorkerID:       req.WorkerID,
		CLIType:        req.CLIType,
		NodeLabels:     req.NodeLabels,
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
		return nil, errcode.InvalidParam("request body exceeds 2MB limit")
	}
	return raw, nil
}

// hasPlaintextAPIKey 递归且忽略大小写检查 JSON 载荷中是否夹带明文 api_key/apikey 字段（F17）。
func hasPlaintextAPIKey(raw []byte) bool {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	return containsAPIKeyField(v)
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
	nodeLabels := a.NodeLabels
	if nodeLabels == nil {
		nodeLabels = make([]string, 0)
	}
	skillKeys := a.SkillKeys
	if skillKeys == nil {
		skillKeys = make([]string, 0)
	}
	extraArgs := a.ExtraArgs
	if extraArgs == nil {
		extraArgs = make([]string, 0)
	}
	return agentResp{
		ID:             a.ID,
		Key:            a.Key,
		Name:           a.Name,
		Description:    a.Description,
		BindingMode:    a.BindingMode,
		WorkerID:       a.WorkerID,
		WorkerName:     a.WorkerName,
		CLIType:        a.CLIType,
		NodeLabels:     nodeLabels,
		SkillKeys:      skillKeys,
		AgentsMD:       a.AgentsMD,
		SystemPrompt:   a.SystemPrompt,
		PermissionMode: a.PermissionMode,
		ExtraArgs:      extraArgs,
		CreatedBy:      a.CreatedBy,
		CreatedAt:      a.CreatedAt,
		UpdatedAt:      a.UpdatedAt,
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
