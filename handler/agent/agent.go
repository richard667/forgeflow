package agent

import (
	"encoding/json"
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

// CreateAgentRequest 定义创建自定义 Agent 的 HTTP 请求体。
type CreateAgentRequest struct {
	Key                 string   `json:"key"`
	Name                string   `json:"name"`
	Description         string   `json:"description"`
	RoleType            string   `json:"role_type"`
	Provider            string   `json:"provider"`
	Model               string   `json:"model"`
	BaseURL             string   `json:"base_url"`
	APIKeyEnv           string   `json:"api_key_env"`
	Temperature         *float64 `json:"temperature"`
	MaxTokens           *int32   `json:"max_tokens"`
	SystemPrompt        string   `json:"system_prompt"`
	DefaultOutputFormat string   `json:"default_output_format"`
}

// UpdateAgentRequest 定义更新自定义 Agent 的 HTTP 请求体。
type UpdateAgentRequest struct {
	Name                string   `json:"name"`
	Description         string   `json:"description"`
	RoleType            string   `json:"role_type"`
	Provider            string   `json:"provider"`
	Model               string   `json:"model"`
	BaseURL             string   `json:"base_url"`
	APIKeyEnv           string   `json:"api_key_env"`
	Temperature         *float64 `json:"temperature"`
	MaxTokens           *int32   `json:"max_tokens"`
	SystemPrompt        string   `json:"system_prompt"`
	DefaultOutputFormat string   `json:"default_output_format"`
}

// AgentDTO 定义对外暴露的自定义 Agent 结构。
type AgentDTO struct {
	ID                  int64     `json:"id"`
	Key                 string    `json:"key"`
	Name                string    `json:"name"`
	Description         string    `json:"description"`
	RoleType            string    `json:"role_type"`
	Provider            string    `json:"provider"`
	Model               string    `json:"model"`
	BaseURL             string    `json:"base_url,omitempty"`
	APIKeyEnv           string    `json:"api_key_env,omitempty"`
	Temperature         *float64  `json:"temperature,omitempty"`
	MaxTokens           *int32    `json:"max_tokens,omitempty"`
	SystemPrompt        string    `json:"system_prompt"`
	DefaultOutputFormat string    `json:"default_output_format"`
	CreatedBy           string    `json:"created_by"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// ListAgentsResponse 定义全量 Agent 列表响应体。
type ListAgentsResponse struct {
	Items []AgentDTO `json:"items"`
	Total int        `json:"total"`
}

// DeleteAgentResponse 定义删除 Agent 响应体。
type DeleteAgentResponse struct {
	Deleted bool `json:"deleted"`
}

// RegisterRoutes 注册独立 Agent 管理路由（受 Bearer JWT 保护）。
func RegisterRoutes(r gin.IRouter) {
	g := r.Group("/api/v1/agents", middleware.Authn())
	g.POST("", Create)
	g.GET("", List)
	g.GET("/:id", GetByID)
	g.PUT("/:id", Update)
	g.DELETE("/:id", Delete)
}

// Create 创建自定义 Agent。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		writeError(c, errcode.InvalidParam("failed to read request body"))
		return
	}
	if hasPlaintextAPIKey(raw) {
		writeError(c, errcode.InvalidParam("plaintext api_key is forbidden, use api_key_env instead"))
		return
	}

	var req CreateAgentRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	created, err := service.Get().Agent.Create(ctx, agentsvc.CreateInput{
		Key:                 req.Key,
		Name:                req.Name,
		Description:         req.Description,
		RoleType:            req.RoleType,
		Provider:            req.Provider,
		Model:               req.Model,
		BaseURL:             req.BaseURL,
		APIKeyEnv:           req.APIKeyEnv,
		Temperature:         req.Temperature,
		MaxTokens:           req.MaxTokens,
		SystemPrompt:        req.SystemPrompt,
		DefaultOutputFormat: req.DefaultOutputFormat,
		CreatedBy:           middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusCreated, common.OK(reqID, toDTO(created)))
}

// List 一次性返回全部匹配的自定义 Agent 列表。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	res, err := service.Get().Agent.List(ctx, agentsvc.ListFilter{
		Keyword:  c.Query("keyword"),
		RoleType: c.Query("role_type"),
	})
	if err != nil {
		writeError(c, err)
		return
	}

	dtos := make([]AgentDTO, 0, len(res.Items))
	for _, item := range res.Items {
		dtos = append(dtos, toDTO(item))
	}

	c.JSON(http.StatusOK, common.OK(reqID, ListAgentsResponse{
		Items: dtos,
		Total: res.Total,
	}))
}

// GetByID 按 ID 查询自定义 Agent 详情。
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

	c.JSON(http.StatusOK, common.OK(reqID, toDTO(a)))
}

// Update 更新指定自定义 Agent。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid agent id"))
		return
	}

	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		writeError(c, errcode.InvalidParam("failed to read request body"))
		return
	}
	if hasPlaintextAPIKey(raw) {
		writeError(c, errcode.InvalidParam("plaintext api_key is forbidden, use api_key_env instead"))
		return
	}

	var req UpdateAgentRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	updated, err := service.Get().Agent.Update(ctx, agentsvc.UpdateInput{
		ID:                  id,
		Name:                req.Name,
		Description:         req.Description,
		RoleType:            req.RoleType,
		Provider:            req.Provider,
		Model:               req.Model,
		BaseURL:             req.BaseURL,
		APIKeyEnv:           req.APIKeyEnv,
		Temperature:         req.Temperature,
		MaxTokens:           req.MaxTokens,
		SystemPrompt:        req.SystemPrompt,
		DefaultOutputFormat: req.DefaultOutputFormat,
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, toDTO(updated)))
}

// Delete 删除指定自定义 Agent。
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

	c.JSON(http.StatusOK, common.OK(reqID, DeleteAgentResponse{Deleted: true}))
}

func hasPlaintextAPIKey(raw []byte) bool {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	for k := range m {
		lower := strings.ToLower(k)
		if lower == "api_key" || lower == "apikey" {
			return true
		}
	}
	return false
}

func toDTO(a agentsvc.Agent) AgentDTO {
	return AgentDTO{
		ID:                  a.ID,
		Key:                 a.Key,
		Name:                a.Name,
		Description:         a.Description,
		RoleType:            a.RoleType,
		Provider:            a.Provider,
		Model:               a.Model,
		BaseURL:             a.BaseURL,
		APIKeyEnv:           a.APIKeyEnv,
		Temperature:         a.Temperature,
		MaxTokens:           a.MaxTokens,
		SystemPrompt:        a.SystemPrompt,
		DefaultOutputFormat: a.DefaultOutputFormat,
		CreatedBy:           a.CreatedBy,
		CreatedAt:           a.CreatedAt,
		UpdatedAt:           a.UpdatedAt,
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
