package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

// RegisterRoutes 注册全局单实例 Spec 需求小助手与成员隔离会话 HTTP 路由（Spec 006 B1–B4）。
func RegisterRoutes(r gin.IRouter) {
	v1 := r.Group("/api/v1/assistant", middleware.Authn())
	v1.GET("", GetConfig)
	v1.PUT("", middleware.RequireAdmin(), UpdateConfig)

	v1.POST("/sessions", CreateSession)
	v1.GET("/sessions", ListSessions)
	v1.PUT("/sessions/:session_id", UpdateSession)
	v1.DELETE("/sessions/:session_id", DeleteSession)
	v1.GET("/sessions/:session_id/messages", ListMessages)
	v1.POST("/sessions/:session_id/messages", SendMessage)
}

type updateConfigReq struct {
	Mode         string   `json:"mode"`
	Name         string   `json:"name"`
	CLIType      string   `json:"cli_type"`
	ExtraArgs    []string `json:"extra_args"`
	Provider     string   `json:"provider"`
	BaseURL      string   `json:"base_url"`
	Model        string   `json:"model"`
	APIKey       string   `json:"api_key"`
	ClearAPIKey  bool     `json:"clear_api_key"`
	APIKeyEnv    string   `json:"api_key_env"`
	SystemPrompt string   `json:"system_prompt"`
	Temperature  *float64 `json:"temperature"`
	MaxTokens    *int32   `json:"max_tokens"`
	SkillKeys    []string `json:"skill_keys"`
}

type assistantConfigResp struct {
	Mode         string    `json:"mode"`
	Name         string    `json:"name"`
	CLIType      string    `json:"cli_type"`
	ExtraArgs    []string  `json:"extra_args"`
	Provider     string    `json:"provider"`
	BaseURL      string    `json:"base_url"`
	Model        string    `json:"model"`
	HasAPIKey    bool      `json:"has_api_key"`
	APIKeyMasked string    `json:"api_key_masked"`
	APIKeyEnv    string    `json:"api_key_env"`
	SystemPrompt string    `json:"system_prompt"`
	Temperature  *float64  `json:"temperature,omitempty"`
	MaxTokens    *int32    `json:"max_tokens,omitempty"`
	SkillKeys    []string  `json:"skill_keys"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type createSessionReq struct {
	Title     string `json:"title"`
	ProjectID *int64 `json:"project_id"`
	SpecDir   string `json:"spec_dir"`
}

type sessionResp struct {
	ID           int64     `json:"id"`
	Title        string    `json:"title"`
	ProjectID    *int64    `json:"project_id"`
	SpecDir      string    `json:"spec_dir"`
	CLISessionID string    `json:"cli_session_id"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type listSessionsResp struct {
	Items []sessionResp `json:"items"`
	Total int           `json:"total"`
}

type deleteResp struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

type messageResp struct {
	ID           int64          `json:"id"`
	SessionID    int64          `json:"session_id"`
	Role         string         `json:"role"`
	Content      string         `json:"content"`
	Thinking     string         `json:"thinking,omitempty"`
	ToolCalls    []llm.ToolCall `json:"tool_calls,omitempty"`
	WrittenSpecs []string       `json:"written_specs"`
	CreatedAt    time.Time      `json:"created_at"`
}

type listMessagesResp struct {
	Items []messageResp `json:"items"`
	Total int           `json:"total"`
}

type sendMessageReq struct {
	Content string `json:"content"`
	Stream  bool   `json:"stream"`
}

type sendMessageResp struct {
	UserMessage      messageResp `json:"user_message"`
	AssistantMessage messageResp `json:"assistant_message"`
	Session          sessionResp `json:"session"`
	WrittenSpecs     []string    `json:"written_specs"`
}

type sseContentPayload struct {
	Seq     int64  `json:"seq"`
	Content string `json:"content"`
}

type sseToolPayload struct {
	Seq       int64  `json:"seq"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
	Result    string `json:"result,omitempty"`
}

type sseDonePayload struct {
	Seq              int64       `json:"seq"`
	UserMessage      messageResp `json:"user_message"`
	AssistantMessage messageResp `json:"assistant_message"`
	Session          sessionResp `json:"session"`
	WrittenSpecs     []string    `json:"written_specs"`
}

type sseErrorPayload struct {
	Seq     int64  `json:"seq"`
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// GetConfig 返回平台全局唯一的 Spec 需求小助手配置（任意已登录成员可读，Spec 006 B1）。
func GetConfig(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	cfg, err := service.Get().Assistant.GetConfig(ctx)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toConfigResp(cfg)))
}

// UpdateConfig 更新全局单实例 Spec 需求小助手配置（仅 admin 可写，Spec 006 B2/E1）。
func UpdateConfig(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req updateConfigReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	cfg, err := service.Get().Assistant.UpdateConfig(ctx, assistantsvc.UpdateConfigInput{
		Mode:         req.Mode,
		Name:         req.Name,
		CLIType:      req.CLIType,
		ExtraArgs:    req.ExtraArgs,
		Provider:     req.Provider,
		BaseURL:      req.BaseURL,
		Model:        req.Model,
		APIKey:       req.APIKey,
		ClearAPIKey:  req.ClearAPIKey,
		APIKeyEnv:    req.APIKeyEnv,
		SystemPrompt: req.SystemPrompt,
		Temperature:  req.Temperature,
		MaxTokens:    req.MaxTokens,
		SkillKeys:    req.SkillKeys,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toConfigResp(cfg)))
}

// CreateSession 创建当前成员名下的隔离对话会话（Spec 006 B3）。
func CreateSession(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	user, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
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
		OwnerUserID: user.ID,
		Title:       req.Title,
		ProjectID:   req.ProjectID,
		SpecDir:     req.SpecDir,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, toSessionResp(sess)))
}

// ListSessions 列出当前登录成员名下的全部会话（Spec 006 B3）。
func ListSessions(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	user, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
		return
	}

	sessions, err := service.Get().Assistant.ListSessions(ctx, user.ID)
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

// UpdateSession 局部更新当前成员指定会话的标题、绑定项目或 spec_dir（跨用户统一 404，Spec 006 B3/E3）。
func UpdateSession(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	user, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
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
		OwnerUserID: user.ID,
		SessionID:   sid,
	}
	if rawTitle, exists := rawMap["title"]; exists {
		var t string
		if err := json.Unmarshal(rawTitle, &t); err != nil {
			writeError(c, errcode.InvalidParam("invalid title"))
			return
		}
		in.Title = &t
	}
	if rawPID, exists := rawMap["project_id"]; exists {
		in.HasProjectID = true
		if strings.TrimSpace(string(rawPID)) != "null" {
			var pid int64
			if err := json.Unmarshal(rawPID, &pid); err != nil {
				writeError(c, errcode.InvalidParam("invalid project_id"))
				return
			}
			in.ProjectID = &pid
		}
	}
	if rawSD, exists := rawMap["spec_dir"]; exists {
		in.HasSpecDir = true
		if strings.TrimSpace(string(rawSD)) != "null" {
			var sd string
			if err := json.Unmarshal(rawSD, &sd); err != nil {
				writeError(c, errcode.InvalidParam("invalid spec_dir"))
				return
			}
			in.SpecDir = sd
		}
	}

	sess, err := service.Get().Assistant.UpdateSession(ctx, in)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toSessionResp(sess)))
}

// DeleteSession 删除当前成员指定会话（跨用户统一 404，Spec 006 B3/E3）。
func DeleteSession(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	user, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
		return
	}

	sid, err := strconv.ParseInt(c.Param("session_id"), 10, 64)
	if err != nil || sid <= 0 {
		writeError(c, errcode.InvalidParam("invalid session id"))
		return
	}
	if err := service.Get().Assistant.DeleteSession(ctx, user.ID, sid); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, deleteResp{Deleted: true, ID: sid}))
}

// ListMessages 查询当前成员指定会话的历史消息（跨用户统一 404，Spec 006 B3/E3）。
func ListMessages(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	user, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
		return
	}

	sid, err := strconv.ParseInt(c.Param("session_id"), 10, 64)
	if err != nil || sid <= 0 {
		writeError(c, errcode.InvalidParam("invalid session id"))
		return
	}
	msgs, err := service.Get().Assistant.ListMessages(ctx, user.ID, sid)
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

// SendMessage 向当前成员指定会话发送消息（支持 JSON 与带单调 seq + 15s 心跳的真流式 SSE，Spec 006 B4）。
func SendMessage(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	user, ok := middleware.AuthUserFromContext(ctx)
	if !ok {
		writeError(c, errcode.Unauthorized("unauthorized"))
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

	// 放开全局短 WriteTimeout，由中间件 300s 请求超时与客户端断连 ctx 精确控制。
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetWriteDeadline(time.Time{})

	wantStream := req.Stream || strings.Contains(c.GetHeader("Accept"), "text/event-stream")
	if !wantStream {
		res, err := service.Get().Assistant.SendMessage(ctx, assistantsvc.SendMessageInput{
			OwnerUserID: user.ID,
			SessionID:   sid,
			Content:     req.Content,
		}, nil)
		if err != nil {
			writeError(c, err)
			return
		}
		written := res.WrittenSpecs
		if written == nil {
			written = make([]string, 0)
		}
		c.JSON(http.StatusOK, common.OK(reqID, sendMessageResp{
			UserMessage:      toMessageResp(res.UserMessage),
			AssistantMessage: toMessageResp(res.AssistantMessage),
			Session:          toSessionResp(res.Session),
			WrittenSpecs:     written,
		}))
		return
	}

	flusher, canFlush := c.Writer.(http.Flusher)
	var writeMu sync.Mutex
	var seqCounter atomic.Int64
	headerSent := false
	pingStop := make(chan struct{})
	var pingWG sync.WaitGroup
	var pingOnce sync.Once
	stopPing := func() {
		pingOnce.Do(func() {
			close(pingStop)
		})
		pingWG.Wait()
	}
	defer stopPing()

	ensureSSEHeadersLocked := func() {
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
		// 15s SSE 心跳注释防止反向代理空闲断开（Spec 006 B4）。
		pingWG.Add(1)
		go func() {
			defer pingWG.Done()
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-pingStop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					writeMu.Lock()
					_, _ = fmt.Fprint(c.Writer, ": ping\n\n")
					if canFlush {
						flusher.Flush()
					}
					writeMu.Unlock()
				}
			}
		}()
	}

	writeSSE := func(eventName string, seq int64, payload []byte) {
		writeMu.Lock()
		defer writeMu.Unlock()
		ensureSSEHeadersLocked()
		_, _ = fmt.Fprintf(c.Writer, "id: %d\nevent: %s\ndata: %s\n\n", seq, eventName, payload)
		if canFlush {
			flusher.Flush()
		}
	}

	res, err := service.Get().Assistant.SendMessage(ctx, assistantsvc.SendMessageInput{
		OwnerUserID: user.ID,
		SessionID:   sid,
		Content:     req.Content,
	}, func(ev assistantsvc.StreamEvent) {
		seq := seqCounter.Add(1)
		switch ev.Type {
		case "thinking", "delta":
			payload, _ := json.Marshal(sseContentPayload{Seq: seq, Content: ev.Content})
			writeSSE(ev.Type, seq, payload)
		case "tool_call":
			if ev.ToolCall != nil {
				payload, _ := json.Marshal(sseToolPayload{
					Seq:       seq,
					ID:        ev.ToolCall.ID,
					Name:      ev.ToolCall.Name,
					Arguments: ev.ToolCall.Arguments,
				})
				writeSSE("tool_call", seq, payload)
			}
		case "tool_result":
			if ev.ToolCall != nil {
				payload, _ := json.Marshal(sseToolPayload{
					Seq:    seq,
					ID:     ev.ToolCall.ID,
					Name:   ev.ToolCall.Name,
					Result: ev.ToolCall.Result,
				})
				writeSSE("tool_result", seq, payload)
			}
		}
	})
	stopPing()

	if err != nil {
		writeMu.Lock()
		sent := headerSent
		writeMu.Unlock()
		if !sent {
			writeError(c, err)
			return
		}
		bizErr := errcode.FromError(err)
		seq := seqCounter.Add(1)
		errPayload, _ := json.Marshal(sseErrorPayload{
			Seq:     seq,
			Code:    bizErr.Code,
			Message: bizErr.Message,
		})
		writeSSE("error", seq, errPayload)
		return
	}

	written := res.WrittenSpecs
	if written == nil {
		written = make([]string, 0)
	}
	seq := seqCounter.Add(1)
	donePayload, _ := json.Marshal(sseDonePayload{
		Seq:              seq,
		UserMessage:      toMessageResp(res.UserMessage),
		AssistantMessage: toMessageResp(res.AssistantMessage),
		Session:          toSessionResp(res.Session),
		WrittenSpecs:     written,
	})
	writeSSE("done", seq, donePayload)
}

func toConfigResp(a assistantsvc.Config) assistantConfigResp {
	skillKeys := a.SkillKeys
	if skillKeys == nil {
		skillKeys = make([]string, 0)
	}
	extraArgs := a.ExtraArgs
	if extraArgs == nil {
		extraArgs = make([]string, 0)
	}
	return assistantConfigResp{
		Mode:         a.Mode,
		Name:         a.Name,
		CLIType:      a.CLIType,
		ExtraArgs:    extraArgs,
		Provider:     a.Provider,
		BaseURL:      a.BaseURL,
		Model:        a.Model,
		HasAPIKey:    a.HasAPIKey,
		APIKeyMasked: a.APIKeyMasked,
		APIKeyEnv:    a.APIKeyEnv,
		SystemPrompt: a.SystemPrompt,
		Temperature:  a.Temperature,
		MaxTokens:    a.MaxTokens,
		SkillKeys:    skillKeys,
		UpdatedAt:    a.UpdatedAt,
	}
}

func toSessionResp(s assistantsvc.Session) sessionResp {
	return sessionResp{
		ID:           s.ID,
		Title:        s.Title,
		ProjectID:    s.ProjectID,
		SpecDir:      s.SpecDir,
		CLISessionID: s.CLISessionID,
		CreatedAt:    s.CreatedAt,
		UpdatedAt:    s.UpdatedAt,
	}
}

func toMessageResp(m assistantsvc.Message) messageResp {
	ws := m.WrittenSpecs
	if ws == nil {
		ws = make([]string, 0)
	}
	return messageResp{
		ID:           m.ID,
		SessionID:    m.SessionID,
		Role:         m.Role,
		Content:      m.Content,
		Thinking:     m.Thinking,
		ToolCalls:    m.ToolCalls,
		WrittenSpecs: ws,
		CreatedAt:    m.CreatedAt,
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
