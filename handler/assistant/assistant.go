package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/service"
	assistantsvc "github.com/richard667/forgeflow/service/assistant"
	"go.uber.org/zap"
)

// RegisterRoutes 注册独立 AI 小助手与多会话对话 HTTP 路由（Spec 006）。
func RegisterRoutes(r gin.IRouter) {
	v1 := r.Group("/api/v1/assistants", middleware.Authn())
	v1.POST("", Create)
	v1.GET("", List)
	v1.GET("/:id", GetByID)
	v1.PUT("/:id", Update)
	v1.DELETE("/:id", Delete)

	v1.POST("/:id/sessions", CreateSession)
	v1.GET("/:id/sessions", ListSessions)
	v1.PUT("/:id/sessions/:session_id", UpdateSession)
	v1.DELETE("/:id/sessions/:session_id", DeleteSession)
	v1.GET("/:id/sessions/:session_id/messages", ListMessages)
	v1.POST("/:id/sessions/:session_id/messages", SendMessage)
	v1.GET("/:id/specs", ListSpecs)
	v1.POST("/:id/specs", WriteSpec)
}

type createAssistantReq struct {
	Key           string   `json:"key"`
	Name          string   `json:"name" binding:"required"`
	Description   string   `json:"description"`
	Provider      string   `json:"provider" binding:"required"`
	Model         string   `json:"model" binding:"required"`
	BaseURL       string   `json:"base_url"`
	APIKey        string   `json:"api_key"`
	APIKeyEnv     string   `json:"api_key_env"`
	Temperature   *float64 `json:"temperature"`
	MaxTokens     *int32   `json:"max_tokens"`
	SystemPrompt  string   `json:"system_prompt"`
	WorkspacePath string   `json:"workspace_path"`
	SpecDir       string   `json:"spec_dir"`
	SkillKeys     []string `json:"skill_keys"`
}

type updateAssistantReq struct {
	Name          string   `json:"name" binding:"required"`
	Description   string   `json:"description"`
	Provider      string   `json:"provider" binding:"required"`
	Model         string   `json:"model" binding:"required"`
	BaseURL       string   `json:"base_url"`
	APIKey        string   `json:"api_key"`
	ClearAPIKey   bool     `json:"clear_api_key"`
	APIKeyEnv     string   `json:"api_key_env"`
	Temperature   *float64 `json:"temperature"`
	MaxTokens     *int32   `json:"max_tokens"`
	SystemPrompt  string   `json:"system_prompt"`
	WorkspacePath string   `json:"workspace_path"`
	SpecDir       string   `json:"spec_dir"`
	SkillKeys     []string `json:"skill_keys"`
}

type assistantResp struct {
	ID            int64     `json:"id"`
	Key           string    `json:"key"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Provider      string    `json:"provider"`
	Model         string    `json:"model"`
	BaseURL       string    `json:"base_url"`
	HasAPIKey     bool      `json:"has_api_key"`
	APIKeyMasked  string    `json:"api_key_masked"`
	APIKeyEnv     string    `json:"api_key_env"`
	Temperature   *float64  `json:"temperature,omitempty"`
	MaxTokens     *int32    `json:"max_tokens,omitempty"`
	SystemPrompt  string    `json:"system_prompt"`
	WorkspacePath string    `json:"workspace_path"`
	SpecDir       string    `json:"spec_dir"`
	SkillKeys     []string  `json:"skill_keys"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type writeSpecReq struct {
	SessionID     *int64 `json:"session_id"`
	WorkerID      *int64 `json:"worker_id"`
	WorkspacePath string `json:"workspace_path"`
	SpecDir       string `json:"spec_dir"`
	Filename      string `json:"filename"`
	Content       string `json:"content"`
}

type specFileResp struct {
	Name         string    `json:"name"`
	RelativePath string    `json:"relative_path"`
	Size         int64     `json:"size"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type listAssistantsResp struct {
	Items []assistantResp `json:"items"`
	Total int             `json:"total"`
}

type deleteResp struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

type listSessionsResp struct {
	Items []sessionResp `json:"items"`
	Total int           `json:"total"`
}

type listMessagesResp struct {
	Items []messageResp `json:"items"`
	Total int           `json:"total"`
}

type sendMessageResp struct {
	UserMessage      messageResp `json:"user_message"`
	AssistantMessage messageResp `json:"assistant_message"`
	Session          sessionResp `json:"session"`
}

type sseContentPayload struct {
	Content string `json:"content"`
}

type sseErrorPayload struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type listSpecsResp struct {
	WorkspacePath string         `json:"workspace_path"`
	SpecDir       string         `json:"spec_dir"`
	Items         []specFileResp `json:"items"`
}

type writeSpecResp struct {
	RelativePath string `json:"relative_path"`
	AbsolutePath string `json:"absolute_path"`
	BytesWritten int    `json:"bytes_written"`
}

type sessionResp struct {
	ID            int64     `json:"id"`
	AssistantID   int64     `json:"assistant_id"`
	Title         string    `json:"title"`
	WorkerID      *int64    `json:"worker_id,omitempty"`
	WorkspacePath string    `json:"workspace_path"`
	SpecDir       string    `json:"spec_dir"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type messageResp struct {
	ID        int64          `json:"id"`
	SessionID int64          `json:"session_id"`
	Role      string         `json:"role"`
	Content   string         `json:"content"`
	Thinking  string         `json:"thinking,omitempty"`
	ToolCalls []llm.ToolCall `json:"tool_calls,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

type createSessionReq struct {
	Title         string `json:"title"`
	WorkerID      *int64 `json:"worker_id"`
	WorkspacePath string `json:"workspace_path"`
	SpecDir       string `json:"spec_dir"`
}

type sendMessageReq struct {
	Content string `json:"content"`
	Stream  bool   `json:"stream"`
}

// Create 创建 AI 小助手（Spec 006 B1）。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req createAssistantReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	a, err := service.Get().Assistant.Create(ctx, assistantsvc.CreateInput{
		Key:           req.Key,
		Name:          req.Name,
		Description:   req.Description,
		Provider:      req.Provider,
		Model:         req.Model,
		BaseURL:       req.BaseURL,
		APIKey:        req.APIKey,
		APIKeyEnv:     req.APIKeyEnv,
		Temperature:   req.Temperature,
		MaxTokens:     req.MaxTokens,
		SystemPrompt:  req.SystemPrompt,
		WorkspacePath: req.WorkspacePath,
		SpecDir:       req.SpecDir,
		SkillKeys:     req.SkillKeys,
		CreatedBy:     middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, toAssistantResp(a)))
}

// List 查询全部 AI 小助手（Spec 006 B2）。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	res, err := service.Get().Assistant.List(ctx, assistantsvc.ListFilter{
		Keyword: c.Query("keyword"),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]assistantResp, 0, len(res.Items))
	for _, item := range res.Items {
		items = append(items, toAssistantResp(item))
	}
	c.JSON(http.StatusOK, common.OK(reqID, listAssistantsResp{Items: items, Total: res.Total}))
}

// GetByID 按 ID 查询 AI 小助手（Spec 006 B3）。
func GetByID(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	a, err := service.Get().Assistant.GetByID(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toAssistantResp(a)))
}

// Update 更新 AI 小助手（Spec 006 B3）。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	var req updateAssistantReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	a, err := service.Get().Assistant.Update(ctx, assistantsvc.UpdateInput{
		ID:            id,
		Name:          req.Name,
		Description:   req.Description,
		Provider:      req.Provider,
		Model:         req.Model,
		BaseURL:       req.BaseURL,
		APIKey:        req.APIKey,
		ClearAPIKey:   req.ClearAPIKey,
		APIKeyEnv:     req.APIKeyEnv,
		Temperature:   req.Temperature,
		MaxTokens:     req.MaxTokens,
		SystemPrompt:  req.SystemPrompt,
		WorkspacePath: req.WorkspacePath,
		SpecDir:       req.SpecDir,
		SkillKeys:     req.SkillKeys,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toAssistantResp(a)))
}

// Delete 删除 AI 小助手（Spec 006 B3）。
func Delete(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	if err := service.Get().Assistant.Delete(ctx, id); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, deleteResp{Deleted: true, ID: id}))
}

// CreateSession 创建独立聊天会话（Spec 006 B4）。
func CreateSession(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	var req createSessionReq
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, errcode.InvalidParam(err.Error()))
			return
		}
	}
	sess, err := service.Get().Assistant.CreateSession(ctx, assistantsvc.CreateSessionInput{
		AssistantID:   id,
		Title:         req.Title,
		WorkerID:      req.WorkerID,
		WorkspacePath: req.WorkspacePath,
		SpecDir:       req.SpecDir,
		CreatedBy:     middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, toSessionResp(sess)))
}

// UpdateSession 更新会话绑定的节点/目录或标题（Spec 006 B4）。
func UpdateSession(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	sid, err := strconv.ParseInt(c.Param("session_id"), 10, 64)
	if err != nil || sid <= 0 {
		writeError(c, errcode.InvalidParam("invalid session id"))
		return
	}
	var rawMap map[string]json.RawMessage
	if err := c.ShouldBindJSON(&rawMap); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	in := assistantsvc.UpdateSessionInput{
		AssistantID: id,
		SessionID:   sid,
	}
	if rawTitle, ok := rawMap["title"]; ok {
		var t string
		if err := json.Unmarshal(rawTitle, &t); err != nil {
			writeError(c, errcode.InvalidParam("invalid title"))
			return
		}
		in.Title = &t
	}
	if rawWID, ok := rawMap["worker_id"]; ok {
		in.HasWorkerID = true
		if string(rawWID) != "null" {
			var wid int64
			if err := json.Unmarshal(rawWID, &wid); err != nil {
				writeError(c, errcode.InvalidParam("invalid worker_id"))
				return
			}
			in.WorkerID = &wid
		}
	}
	if rawWS, ok := rawMap["workspace_path"]; ok {
		var ws string
		if err := json.Unmarshal(rawWS, &ws); err != nil {
			writeError(c, errcode.InvalidParam("invalid workspace_path"))
			return
		}
		in.HasWorkspacePath = true
		in.WorkspacePath = ws
	}
	if rawSD, ok := rawMap["spec_dir"]; ok {
		var sd string
		if err := json.Unmarshal(rawSD, &sd); err != nil {
			writeError(c, errcode.InvalidParam("invalid spec_dir"))
			return
		}
		in.HasSpecDir = true
		in.SpecDir = sd
	}
	sess, err := service.Get().Assistant.UpdateSession(ctx, in)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toSessionResp(sess)))
}

// ListSessions 列出独立聊天会话（Spec 006 B4）。
func ListSessions(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	sessions, err := service.Get().Assistant.ListSessions(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]sessionResp, 0, len(sessions))
	for _, s := range sessions {
		items = append(items, toSessionResp(s))
	}
	c.JSON(http.StatusOK, common.OK(reqID, listSessionsResp{Items: items, Total: len(items)}))
}

// DeleteSession 删除独立聊天会话（Spec 006 B4）。
func DeleteSession(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	sid, err := strconv.ParseInt(c.Param("session_id"), 10, 64)
	if err != nil || sid <= 0 {
		writeError(c, errcode.InvalidParam("invalid session id"))
		return
	}
	if err := service.Get().Assistant.DeleteSession(ctx, id, sid); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, deleteResp{Deleted: true, ID: sid}))
}

// ListMessages 查询会话消息历史（Spec 006 B4）。
func ListMessages(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	sid, err := strconv.ParseInt(c.Param("session_id"), 10, 64)
	if err != nil || sid <= 0 {
		writeError(c, errcode.InvalidParam("invalid session id"))
		return
	}
	msgs, err := service.Get().Assistant.ListMessages(ctx, id, sid)
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]messageResp, 0, len(msgs))
	for _, m := range msgs {
		items = append(items, toMessageResp(m))
	}
	c.JSON(http.StatusOK, common.OK(reqID, listMessagesResp{Items: items, Total: len(items)}))
}

// SendMessage 发送消息（支持标准 JSON 与 SSE 流式响应，Spec 006 B5）。
func SendMessage(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	sid, err := strconv.ParseInt(c.Param("session_id"), 10, 64)
	if err != nil || sid <= 0 {
		writeError(c, errcode.InvalidParam("invalid session id"))
		return
	}
	var req sendMessageReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}

	// F09: 无论是流式还是非流式小助手推理，均放开 http.Server 全局 WriteTimeout，由请求上下文精确控制超时。
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetWriteDeadline(time.Time{})

	wantStream := req.Stream || strings.Contains(c.GetHeader("Accept"), "text/event-stream")
	if !wantStream {
		res, err := service.Get().Assistant.SendMessage(ctx, assistantsvc.SendMessageInput{
			AssistantID: id,
			SessionID:   sid,
			Content:     req.Content,
		}, nil)
		if err != nil {
			writeError(c, err)
			return
		}
		c.JSON(http.StatusOK, common.OK(reqID, sendMessageResp{
			UserMessage:      toMessageResp(res.UserMessage),
			AssistantMessage: toMessageResp(res.AssistantMessage),
			Session:          toSessionResp(res.Session),
		}))
		return
	}

	// 真正端到端 SSE 流式输出：随上游 token 到达即时 flush（Spec 006 B5）。

	flusher, canFlush := c.Writer.(http.Flusher)
	headerSent := false
	ensureSSEHeaders := func() {
		if headerSent {
			return
		}
		headerSent = true
		c.Writer.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		c.Writer.Header().Set("X-Accel-Buffering", "no")
		c.Writer.WriteHeader(http.StatusOK)
		if canFlush {
			flusher.Flush()
		}
	}

	res, err := service.Get().Assistant.SendMessage(ctx, assistantsvc.SendMessageInput{
		AssistantID: id,
		SessionID:   sid,
		Content:     req.Content,
	}, func(ev llm.StreamEvent) {
		ensureSSEHeaders()
		switch ev.Type {
		case "thinking":
			payload, _ := json.Marshal(sseContentPayload{Content: ev.Content})
			_, _ = fmt.Fprintf(c.Writer, "event: thinking\ndata: %s\n\n", payload)
		case "tool_call":
			if ev.ToolCall != nil {
				payload, _ := json.Marshal(ev.ToolCall)
				_, _ = fmt.Fprintf(c.Writer, "event: tool_call\ndata: %s\n\n", payload)
			}
		case "delta":
			payload, _ := json.Marshal(sseContentPayload{Content: ev.Content})
			_, _ = fmt.Fprintf(c.Writer, "event: delta\ndata: %s\n\n", payload)
		}
		if canFlush {
			flusher.Flush()
		}
	})
	if err != nil {
		if !headerSent {
			writeError(c, err)
			return
		}
		bizErr := errcode.FromError(err)
		errPayload, _ := json.Marshal(sseErrorPayload{Code: bizErr.Code, Message: bizErr.Message})
		_, _ = fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", errPayload)
		if canFlush {
			flusher.Flush()
		}
		return
	}

	ensureSSEHeaders()
	donePayload, _ := json.Marshal(sendMessageResp{
		UserMessage:      toMessageResp(res.UserMessage),
		AssistantMessage: toMessageResp(res.AssistantMessage),
		Session:          toSessionResp(res.Session),
	})
	_, _ = fmt.Fprintf(c.Writer, "event: done\ndata: %s\n\n", donePayload)
	if canFlush {
		flusher.Flush()
	}
}

// ListSpecs 列出绑定仓库 Spec 目录下的已有文件（Spec 006 B6）。
func ListSpecs(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	var sessionID *int64
	if rawSID := c.Query("session_id"); rawSID != "" {
		parsed, pErr := strconv.ParseInt(rawSID, 10, 64)
		if pErr != nil || parsed <= 0 {
			writeError(c, errcode.InvalidParam("invalid session_id"))
			return
		}
		sessionID = &parsed
	}
	var workerID *int64
	if rawWID := c.Query("worker_id"); rawWID != "" {
		parsed, pErr := strconv.ParseInt(rawWID, 10, 64)
		if pErr != nil || parsed <= 0 {
			writeError(c, errcode.InvalidParam("invalid worker_id"))
			return
		}
		workerID = &parsed
	}
	res, err := service.Get().Assistant.ListSpecs(ctx, assistantsvc.ListSpecsInput{
		AssistantID:   id,
		SessionID:     sessionID,
		WorkerID:      workerID,
		WorkspacePath: c.Query("workspace_path"),
		SpecDir:       c.Query("spec_dir"),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]specFileResp, 0, len(res.Items))
	for _, it := range res.Items {
		items = append(items, specFileResp{
			Name:         it.Name,
			RelativePath: it.RelativePath,
			Size:         it.Size,
			UpdatedAt:    it.UpdatedAt,
		})
	}
	c.JSON(http.StatusOK, common.OK(reqID, listSpecsResp{
		WorkspacePath: res.WorkspacePath,
		SpecDir:       res.SpecDir,
		Items:         items,
	}))
}

// WriteSpec 将生成的 Spec 直接写入绑定代码仓库目录（Spec 006 B6）。
func WriteSpec(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid assistant id"))
		return
	}
	var req writeSpecReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	res, err := service.Get().Assistant.WriteSpec(ctx, assistantsvc.WriteSpecInput{
		AssistantID:   id,
		SessionID:     req.SessionID,
		WorkerID:      req.WorkerID,
		WorkspacePath: req.WorkspacePath,
		SpecDir:       req.SpecDir,
		Filename:      req.Filename,
		Content:       req.Content,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, writeSpecResp{
		RelativePath: res.RelativePath,
		AbsolutePath: res.AbsolutePath,
		BytesWritten: res.BytesWritten,
	}))
}

func toAssistantResp(a assistantsvc.Assistant) assistantResp {
	skillKeys := a.SkillKeys
	if skillKeys == nil {
		skillKeys = make([]string, 0)
	}
	return assistantResp{
		ID:            a.ID,
		Key:           a.Key,
		Name:          a.Name,
		Description:   a.Description,
		Provider:      a.Provider,
		Model:         a.Model,
		BaseURL:       a.BaseURL,
		HasAPIKey:     a.HasAPIKey,
		APIKeyMasked:  a.APIKeyMasked,
		APIKeyEnv:     a.APIKeyEnv,
		Temperature:   a.Temperature,
		MaxTokens:     a.MaxTokens,
		SystemPrompt:  a.SystemPrompt,
		WorkspacePath: a.WorkspacePath,
		SpecDir:       a.SpecDir,
		SkillKeys:     skillKeys,
		CreatedBy:     a.CreatedBy,
		CreatedAt:     a.CreatedAt,
		UpdatedAt:     a.UpdatedAt,
	}
}

func toSessionResp(s assistantsvc.Session) sessionResp {
	return sessionResp{
		ID:            s.ID,
		AssistantID:   s.AssistantID,
		Title:         s.Title,
		WorkerID:      s.WorkerID,
		WorkspacePath: s.WorkspacePath,
		SpecDir:       s.SpecDir,
		CreatedBy:     s.CreatedBy,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
	}
}

func toMessageResp(m assistantsvc.Message) messageResp {
	return messageResp{
		ID:        m.ID,
		SessionID: m.SessionID,
		Role:      m.Role,
		Content:   m.Content,
		Thinking:  m.Thinking,
		ToolCalls: m.ToolCalls,
		CreatedAt: m.CreatedAt,
	}
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)
	logger.Error(ctx, "assistant handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
