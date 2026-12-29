package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/utils"
)

// Message 表示发送给 LLM 的单条对话消息。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request 定义一次 LLM 推理调用的统一入参。
type Request struct {
	Provider    string
	Model       string
	BaseURL     string
	APIKey      string // 仅限服务端内存中解密后的临时凭据（如 AI 小助手），禁止落盘或打印
	APIKeyEnv   string
	System      string
	Messages    []Message
	Temperature *float64
	MaxTokens   *int
	JSONMode    bool
}

// ToolCall 表示模型在推理过程中产生的一次工具调用轨迹。
type ToolCall struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
	Result    string `json:"result,omitempty"`
}

// StreamEvent 表示实时流式推理过程中的单个增量事件。
type StreamEvent struct {
	Type     string    // thinking | tool_call | delta
	Content  string    // thinking 或 delta 文本增量
	ToolCall *ToolCall // tool_call 事件携带的工具调用信息
}

// Response 定义一次 LLM 推理调用的统一文本、思考过程与工具调用输出。
type Response struct {
	Content   string
	Thinking  string
	ToolCalls []ToolCall
}

// MissingAPIKeyError 表示运行期 api_key_env 指定的环境变量缺失或为空（Spec 003 E2）。
type MissingAPIKeyError struct {
	EnvName string
}

// Error 实现 error 接口（不包含任何敏感值）。
func (e *MissingAPIKeyError) Error() string {
	return fmt.Sprintf("model api_key_env %q is not set or empty", e.EnvName)
}

// UpstreamError 表示 LLM 上游返回 HTTP 错误或网络超时（Spec 003 E3）。
type UpstreamError struct {
	StatusCode int
	Timeout    bool
	Transient  bool
	Message    string
}

// Error 实现 error 接口。
func (e *UpstreamError) Error() string {
	return e.Message
}

// Client 定义统一 LLM 推理客户端接口（支持 openai_compatible / anthropic / huggingface）。
type Client interface {
	Chat(ctx context.Context, req Request) (Response, error)
	ChatStream(ctx context.Context, req Request, onEvent func(StreamEvent)) (Response, error)
}

var (
	once   sync.Once
	client Client
)

// Init 初始化全局 LLM 客户端单例。
func Init() {
	once.Do(func() {
		client = NewHTTPClient(nil)
	})
}

// Get 获取全局 LLM 客户端单例（未显式 Init 时自动使用默认 HTTP 客户端）。
func Get() Client {
	Init()
	return client
}

// SetForTest 仅用于单元测试替换全局 LLM 客户端，返回恢复函数。
func SetForTest(mock Client) (reset func()) {
	Init()
	prev := client
	client = mock
	return func() { client = prev }
}

type httpClient struct {
	hc *http.Client
}

// NewHTTPClient 构造基于标准 net/http 的多协议 LLM 客户端。
func allowPrivateLLMEndpoints() bool {
	if cfg := config.Get(); cfg != nil {
		return cfg.LLM.IsPrivateEndpointsAllowed(cfg.Env)
	}
	return true
}

func allowedAPIKeyEnvList() []string {
	if cfg := config.Get(); cfg != nil {
		return cfg.LLM.AllowedAPIKeyEnvs
	}
	return nil
}

// NewHTTPClient 构造标准多协议 LLM HTTP 客户端（内置防 SSRF / DNS Rebinding 拨号与重定向校验）。
func NewHTTPClient(hc *http.Client) Client {
	if hc == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = utils.SafeDialContext(allowPrivateLLMEndpoints)
		hc = &http.Client{
			Timeout:       120 * time.Second,
			Transport:     transport,
			CheckRedirect: utils.SafeCheckRedirect(allowPrivateLLMEndpoints),
		}
	}
	return &httpClient{hc: hc}
}

// Chat 根据 req.Provider 路由到对应协议端点并执行脱敏错误处理。
func (c *httpClient) Chat(ctx context.Context, req Request) (Response, error) {
	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" {
		var err error
		apiKey, err = ResolveAPIKey(req.APIKeyEnv)
		if err != nil {
			return Response{}, err
		}
	}

	switch req.Provider {
	case "openai_compatible":
		baseURL := req.BaseURL
		if strings.TrimSpace(baseURL) == "" {
			baseURL = "https://api.openai.com/v1"
		}
		if err := utils.ValidateLLMBaseURL(baseURL, allowPrivateLLMEndpoints()); err != nil {
			return Response{}, err
		}
		return c.callOpenAICompatible(ctx, baseURL, apiKey, req)
	case "huggingface":
		baseURL := req.BaseURL
		if strings.TrimSpace(baseURL) == "" {
			baseURL = "https://router.huggingface.co/v1"
		}
		if err := utils.ValidateLLMBaseURL(baseURL, allowPrivateLLMEndpoints()); err != nil {
			return Response{}, err
		}
		return c.callOpenAICompatible(ctx, baseURL, apiKey, req)
	case "anthropic":
		baseURL := req.BaseURL
		if strings.TrimSpace(baseURL) == "" {
			baseURL = "https://api.anthropic.com"
		}
		if err := utils.ValidateLLMBaseURL(baseURL, allowPrivateLLMEndpoints()); err != nil {
			return Response{}, err
		}
		return c.callAnthropic(ctx, baseURL, apiKey, req)
	default:
		return Response{}, fmt.Errorf("unsupported model provider %q", req.Provider)
	}
}

// ResolveAPIKey 从环境变量解析模型凭据；先拦截平台/系统敏感变量，声明了合法 api_key_env 但值为空时返回 MissingAPIKeyError。
func ResolveAPIKey(envName string) (string, error) {
	trimmed := strings.TrimSpace(envName)
	if trimmed == "" {
		return "", nil
	}
	if err := utils.ValidateAllowedAPIKeyEnv(trimmed, allowedAPIKeyEnvList()); err != nil {
		return "", err
	}
	val := strings.TrimSpace(os.Getenv(trimmed))
	if val == "" {
		return "", &MissingAPIKeyError{EnvName: trimmed}
	}
	return val, nil
}

// SanitizeSecret 将文本中出现的真实密钥全部替换为 [REDACTED]。
func SanitizeSecret(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[REDACTED]")
}

func (c *httpClient) callOpenAICompatible(ctx context.Context, baseURL, apiKey string, req Request) (Response, error) {
	endpoint := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}

	msgs := make([]map[string]string, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.System) != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": req.System})
	}
	for _, m := range req.Messages {
		role := m.Role
		if role != "system" && role != "user" && role != "assistant" {
			role = "user"
		}
		msgs = append(msgs, map[string]string{"role": role, "content": m.Content})
	}

	payload := map[string]any{
		"model":    req.Model,
		"messages": msgs,
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens != nil {
		payload["max_tokens"] = *req.MaxTokens
	}
	if req.JSONMode {
		payload["response_format"] = map[string]string{"type": "json_object"}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Response{}, fmt.Errorf("marshal openai request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, fmt.Errorf("build openai request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	rawResp, status, err := c.do(httpReq, apiKey)
	if err != nil {
		return Response{}, err
	}
	if status < 200 || status >= 300 {
		return Response{}, newHTTPStatusError(status, SanitizeSecret(string(rawResp), apiKey))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return Response{}, fmt.Errorf("decode openai response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return Response{}, errors.New("empty choices in openai response")
	}
	msg := parsed.Choices[0].Message
	thinking := msg.ReasoningContent
	if thinking == "" {
		thinking = msg.Reasoning
	}
	content := msg.Content
	if thinking == "" {
		extractedThink, cleaned := splitInlineThinkTags(content)
		if extractedThink != "" {
			thinking = extractedThink
			content = cleaned
		}
	}
	toolCalls := make([]ToolCall, 0, len(msg.ToolCalls))
	for _, tc := range msg.ToolCalls {
		toolCalls = append(toolCalls, ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		})
	}
	return Response{Content: content, Thinking: thinking, ToolCalls: toolCalls}, nil
}

func (c *httpClient) callAnthropic(ctx context.Context, baseURL, apiKey string, req Request) (Response, error) {
	endpoint := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(endpoint, "/messages") {
		if strings.HasSuffix(endpoint, "/v1") {
			endpoint += "/messages"
		} else {
			endpoint += "/v1/messages"
		}
	}

	msgs := make([]map[string]string, 0, len(req.Messages))
	for _, m := range req.Messages {
		role := m.Role
		if role != "user" && role != "assistant" {
			role = "user"
		}
		msgs = append(msgs, map[string]string{"role": role, "content": m.Content})
	}
	if len(msgs) == 0 {
		msgs = append(msgs, map[string]string{"role": "user", "content": "Please begin."})
	}

	maxTokens := 4096
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTokens = *req.MaxTokens
	}

	payload := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTokens,
		"messages":   msgs,
	}
	if strings.TrimSpace(req.System) != "" {
		payload["system"] = req.System
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Response{}, fmt.Errorf("marshal anthropic request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, fmt.Errorf("build anthropic request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	if apiKey != "" {
		httpReq.Header.Set("x-api-key", apiKey)
	}

	rawResp, status, err := c.do(httpReq, apiKey)
	if err != nil {
		return Response{}, err
	}
	if status < 200 || status >= 300 {
		return Response{}, newHTTPStatusError(status, SanitizeSecret(string(rawResp), apiKey))
	}

	var parsed struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return Response{}, fmt.Errorf("decode anthropic response: %w", err)
	}
	var sb, thinkSB strings.Builder
	var toolCalls []ToolCall
	for _, blk := range parsed.Content {
		switch blk.Type {
		case "thinking":
			thinkSB.WriteString(blk.Thinking)
		case "tool_use":
			toolCalls = append(toolCalls, ToolCall{
				ID:        blk.ID,
				Name:      blk.Name,
				Arguments: string(blk.Input),
			})
		default:
			sb.WriteString(blk.Text)
		}
	}
	if sb.Len() == 0 && len(toolCalls) == 0 {
		return Response{}, errors.New("empty text content in anthropic response")
	}
	return Response{Content: sb.String(), Thinking: thinkSB.String(), ToolCalls: toolCalls}, nil
}

func (c *httpClient) do(httpReq *http.Request, apiKey string) ([]byte, int, error) {
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		isTimeout := errors.Is(err, context.DeadlineExceeded)
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			isTimeout = true
		}
		return nil, 0, &UpstreamError{
			Timeout:   isTimeout,
			Transient: true,
			Message:   SanitizeSecret(fmt.Sprintf("model request failed: %v", err), apiKey),
		}
	}
	defer func() { _ = resp.Body.Close() }() // 关闭上游响应体

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, &UpstreamError{
			StatusCode: resp.StatusCode,
			Transient:  true,
			Message:    SanitizeSecret(fmt.Sprintf("read model response: %v", err), apiKey),
		}
	}
	return raw, resp.StatusCode, nil
}

func newHTTPStatusError(status int, body string) *UpstreamError {
	snippet := strings.TrimSpace(body)
	if len(snippet) > 300 {
		snippet = snippet[:300]
	}
	transient := status == http.StatusTooManyRequests || status >= 500
	return &UpstreamError{
		StatusCode: status,
		Timeout:    status == http.StatusGatewayTimeout,
		Transient:  transient,
		Message:    fmt.Sprintf("model upstream returned HTTP %d: %s", status, snippet),
	}
}
