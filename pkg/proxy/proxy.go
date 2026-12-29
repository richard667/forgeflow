package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/utils"
)

// UpstreamConfig 描述密钥隔离代理对应的真实上游模型配置。
type UpstreamConfig struct {
	Provider string
	Model    string
	BaseURL  string
	APIKey   string
}

// Server 表示仅监听本机回环地址的一次性密钥隔离模型代理服务器（Spec 003 B10）。
type Server struct {
	BaseURL     string
	Placeholder string

	srv      *http.Server
	upstream UpstreamConfig
	hc       *http.Client
	streamHC *http.Client
}

func allowPrivateProxyUpstreams() bool {
	if cfg := config.Get(); cfg != nil {
		return cfg.LLM.IsPrivateEndpointsAllowed(cfg.Env)
	}
	return true
}

// Start 启动监听 127.0.0.1:0 的本地密钥隔离代理，供外部 harness CLI 使用占位凭证透明访问模型。
func Start(upstream UpstreamConfig) (*Server, error) {
	if err := utils.ValidateLLMBaseURL(upstream.BaseURL, allowPrivateProxyUpstreams()); err != nil {
		return nil, fmt.Errorf("invalid proxy upstream base_url: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen local model proxy: %w", err)
	}
	placeholder := generatePlaceholderToken()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = utils.SafeDialContext(allowPrivateProxyUpstreams)
	checkRedirect := utils.SafeCheckRedirect(allowPrivateProxyUpstreams)
	ps := &Server{
		BaseURL:     "http://" + ln.Addr().String(),
		Placeholder: placeholder,
		upstream:    upstream,
		hc: &http.Client{
			Timeout:       120 * time.Second,
			Transport:     transport,
			CheckRedirect: checkRedirect,
		},
		streamHC: &http.Client{
			Transport:     transport,
			CheckRedirect: checkRedirect,
		}, // F12: 流式透传不设总超时，由请求 ctx 生命周期控制，同时防 SSRF/DNS Rebinding。
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", ps.handle)
	ps.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		_ = ps.srv.Serve(ln) // 停止时返回 http.ErrServerClosed，安全忽略
	}()

	return ps, nil
}

// Close 优雅关闭本地密钥隔离代理。
func (s *Server) Close() {
	if s == nil || s.srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx) // 清理临时本地代理
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(r) {
		http.Error(w, `{"error":"invalid proxy token"}`, http.StatusUnauthorized)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, `{"error":"read request body failed"}`, http.StatusBadRequest)
		return
	}

	isAnthropicIn := strings.HasSuffix(r.URL.Path, "/messages")
	isAnthropicUp := s.upstream.Provider == "anthropic"

	switch {
	case isAnthropicIn && !isAnthropicUp:
		// 跨协议转换：Anthropic /v1/messages -> OpenAI /chat/completions -> Anthropic response
		s.bridgeAnthropicToOpenAI(r.Context(), w, body)
	case !isAnthropicIn && isAnthropicUp:
		// 跨协议转换：OpenAI /v1/chat/completions -> Anthropic /v1/messages -> OpenAI response
		s.bridgeOpenAIToAnthropic(r.Context(), w, body)
	default:
		// 同协议透传，仅在代理侧注入真实 API Key。
		s.forwardSameProtocol(w, r, body, isAnthropicUp)
	}
}

func (s *Server) authorize(r *http.Request) bool {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(auth, "Bearer ") {
		if strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")) == s.Placeholder {
			return true
		}
	}
	if key := strings.TrimSpace(r.Header.Get("x-api-key")); key == s.Placeholder {
		return true
	}
	return false
}

func (s *Server) forwardSameProtocol(w http.ResponseWriter, r *http.Request, body []byte, isAnthropic bool) {
	targetURL := s.resolveUpstreamEndpoint(r.URL.Path, isAnthropic)
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bytes.NewReader(body))
	if err != nil {
		http.Error(w, `{"error":"build upstream request failed"}`, http.StatusBadGateway)
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	if isAnthropic {
		ver := r.Header.Get("anthropic-version")
		if ver == "" {
			ver = "2023-06-01"
		}
		upReq.Header.Set("anthropic-version", ver)
		if s.upstream.APIKey != "" {
			upReq.Header.Set("x-api-key", s.upstream.APIKey)
		}
	} else if s.upstream.APIKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+s.upstream.APIKey)
	}

	resp, err := s.streamHC.Do(upReq)
	if err != nil {
		msg := llm.SanitizeSecret(err.Error(), s.upstream.APIKey)
		http.Error(w, fmt.Sprintf(`{"error":%q}`, msg), http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }() // 关闭上游响应

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}

	// F12: 同协议 SSE 流式响应逐行脱敏透传并即时 Flush，杜绝整包缓冲、8MB 截断与 120s 总超时断开。
	if strings.Contains(strings.ToLower(ct), "text/event-stream") {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		flusher, canFlush := w.(http.Flusher)
		if canFlush {
			flusher.Flush()
		}
		reader := bufio.NewReader(resp.Body)
		for {
			chunk, readErr := reader.ReadString('\n')
			if len(chunk) > 0 {
				sanitized := llm.SanitizeSecret(chunk, s.upstream.APIKey)
				_, _ = io.WriteString(w, sanitized)
				if canFlush {
					flusher.Flush()
				}
			}
			if readErr != nil {
				break
			}
		}
		return
	}

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	sanitized := llm.SanitizeSecret(string(raw), s.upstream.APIKey)
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write([]byte(sanitized))
}

func (s *Server) bridgeAnthropicToOpenAI(ctx context.Context, w http.ResponseWriter, body []byte) {
	var in struct {
		Model       string   `json:"model"`
		System      any      `json:"system"`
		MaxTokens   *int     `json:"max_tokens"`
		Temperature *float64 `json:"temperature"`
		Stream      bool     `json:"stream"`
		Tools       []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema any    `json:"input_schema"`
		} `json:"tools"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		http.Error(w, `{"error":"invalid anthropic request"}`, http.StatusBadRequest)
		return
	}
	if in.Stream {
		http.Error(w, `{"error":"cross-protocol streaming bridge is not supported; disable stream"}`, http.StatusBadRequest)
		return
	}

	msgs := make([]map[string]any, 0, len(in.Messages)+1)
	if sysStr := extractTextAny(in.System); sysStr != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": sysStr})
	}
	for _, m := range in.Messages {
		if blocks, ok := m.Content.([]any); ok {
			var textParts []string
			var toolCalls []map[string]any
			var toolResults []map[string]any
			for _, rawBlk := range blocks {
				blk, ok := rawBlk.(map[string]any)
				if !ok {
					continue
				}
				switch blk["type"] {
				case "text":
					if t, _ := blk["text"].(string); t != "" {
						textParts = append(textParts, t)
					}
				case "tool_use":
					id, _ := blk["id"].(string)
					name, _ := blk["name"].(string)
					argsBytes, _ := json.Marshal(blk["input"])
					toolCalls = append(toolCalls, map[string]any{
						"id":   id,
						"type": "function",
						"function": map[string]any{
							"name":      name,
							"arguments": string(argsBytes),
						},
					})
				case "tool_result":
					id, _ := blk["tool_use_id"].(string)
					toolResults = append(toolResults, map[string]any{
						"role":         "tool",
						"tool_call_id": id,
						"content":      extractTextAny(blk["content"]),
					})
				}
			}
			if len(toolCalls) > 0 {
				msg := map[string]any{"role": "assistant", "tool_calls": toolCalls}
				if len(textParts) > 0 {
					msg["content"] = strings.Join(textParts, "\n")
				}
				msgs = append(msgs, msg)
			} else if len(textParts) > 0 {
				msgs = append(msgs, map[string]any{"role": m.Role, "content": strings.Join(textParts, "\n")})
			}
			msgs = append(msgs, toolResults...)
		} else {
			msgs = append(msgs, map[string]any{
				"role":    m.Role,
				"content": extractTextAny(m.Content),
			})
		}
	}

	modelName := s.upstream.Model
	if modelName == "" {
		modelName = in.Model
	}
	outPayload := map[string]any{
		"model":    modelName,
		"messages": msgs,
	}
	if len(in.Tools) > 0 {
		oaTools := make([]map[string]any, 0, len(in.Tools))
		for _, t := range in.Tools {
			oaTools = append(oaTools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  t.InputSchema,
				},
			})
		}
		outPayload["tools"] = oaTools
	}
	if in.MaxTokens != nil {
		outPayload["max_tokens"] = *in.MaxTokens
	}
	if in.Temperature != nil {
		outPayload["temperature"] = *in.Temperature
	}
	encoded, _ := json.Marshal(outPayload)

	targetURL := s.resolveUpstreamEndpoint("/v1/chat/completions", false)
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(encoded))
	if err != nil {
		http.Error(w, `{"error":"build upstream openai request failed"}`, http.StatusBadGateway)
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	if s.upstream.APIKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+s.upstream.APIKey)
	}

	resp, err := s.hc.Do(upReq)
	if err != nil {
		msg := llm.SanitizeSecret(err.Error(), s.upstream.APIKey)
		http.Error(w, fmt.Sprintf(`{"error":%q}`, msg), http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }() // 关闭上游响应

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write([]byte(llm.SanitizeSecret(string(raw), s.upstream.APIKey)))
		return
	}

	var oaResp struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &oaResp); err != nil {
		http.Error(w, `{"error":"decode upstream openai response failed"}`, http.StatusBadGateway)
		return
	}
	contentBlocks := make([]map[string]any, 0)
	stopReason := "end_turn"
	if len(oaResp.Choices) > 0 {
		msg := oaResp.Choices[0].Message
		if msg.Content != "" {
			contentBlocks = append(contentBlocks, map[string]any{"type": "text", "text": msg.Content})
		}
		if len(msg.ToolCalls) > 0 {
			stopReason = "tool_use"
			for _, tc := range msg.ToolCalls {
				var inputObj any
				if err := json.Unmarshal([]byte(tc.Function.Arguments), &inputObj); err != nil {
					inputObj = map[string]any{"raw": tc.Function.Arguments}
				}
				contentBlocks = append(contentBlocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Function.Name,
					"input": inputObj,
				})
			}
		}
	}
	if len(contentBlocks) == 0 {
		contentBlocks = append(contentBlocks, map[string]any{"type": "text", "text": ""})
	}
	anthResp := map[string]any{
		"id":          oaResp.ID,
		"type":        "message",
		"role":        "assistant",
		"model":       modelName,
		"stop_reason": stopReason,
		"content":     contentBlocks,
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(anthResp)
}

func (s *Server) bridgeOpenAIToAnthropic(ctx context.Context, w http.ResponseWriter, body []byte) {
	var in struct {
		Model       string   `json:"model"`
		MaxTokens   *int     `json:"max_tokens"`
		Temperature *float64 `json:"temperature"`
		Stream      bool     `json:"stream"`
		Tools       []struct {
			Type     string `json:"type"`
			Function struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Parameters  any    `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
		Messages []struct {
			Role       string `json:"role"`
			Content    any    `json:"content"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		http.Error(w, `{"error":"invalid openai request"}`, http.StatusBadRequest)
		return
	}
	if in.Stream {
		http.Error(w, `{"error":"cross-protocol streaming bridge is not supported; disable stream"}`, http.StatusBadRequest)
		return
	}

	var sysParts []string
	var msgs []map[string]any
	for _, m := range in.Messages {
		text := extractTextAny(m.Content)
		if m.Role == "system" {
			sysParts = append(sysParts, text)
			continue
		}
		if m.Role == "tool" {
			blk := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     text,
			}
			// F12: 将连续多条并行 tool 结果合并进同一条 role=user 消息，满足 Anthropic 严格角色交替协议。
			if len(msgs) > 0 && msgs[len(msgs)-1]["role"] == "user" {
				if existingBlocks, ok := msgs[len(msgs)-1]["content"].([]map[string]any); ok {
					msgs[len(msgs)-1]["content"] = append(existingBlocks, blk)
					continue
				}
			}
			msgs = append(msgs, map[string]any{
				"role":    "user",
				"content": []map[string]any{blk},
			})
			continue
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			blocks := make([]map[string]any, 0, len(m.ToolCalls)+1)
			if text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
			for _, tc := range m.ToolCalls {
				var inputObj any
				if err := json.Unmarshal([]byte(tc.Function.Arguments), &inputObj); err != nil {
					inputObj = map[string]any{"raw": tc.Function.Arguments}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Function.Name,
					"input": inputObj,
				})
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
			continue
		}
		role := m.Role
		if role != "user" && role != "assistant" {
			role = "user"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": text})
	}
	if len(msgs) == 0 {
		msgs = append(msgs, map[string]any{"role": "user", "content": ""})
	}

	maxTokens := 4096
	if in.MaxTokens != nil && *in.MaxTokens > 0 {
		maxTokens = *in.MaxTokens
	}
	modelName := s.upstream.Model
	if modelName == "" {
		modelName = in.Model
	}
	outPayload := map[string]any{
		"model":      modelName,
		"max_tokens": maxTokens,
		"messages":   msgs,
	}
	if len(in.Tools) > 0 {
		anthTools := make([]map[string]any, 0, len(in.Tools))
		for _, t := range in.Tools {
			anthTools = append(anthTools, map[string]any{
				"name":         t.Function.Name,
				"description":  t.Function.Description,
				"input_schema": t.Function.Parameters,
			})
		}
		outPayload["tools"] = anthTools
	}
	if len(sysParts) > 0 {
		outPayload["system"] = strings.Join(sysParts, "\n")
	}
	if in.Temperature != nil {
		outPayload["temperature"] = *in.Temperature
	}
	encoded, _ := json.Marshal(outPayload)

	targetURL := s.resolveUpstreamEndpoint("/v1/messages", true)
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(encoded))
	if err != nil {
		http.Error(w, `{"error":"build upstream anthropic request failed"}`, http.StatusBadGateway)
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("anthropic-version", "2023-06-01")
	if s.upstream.APIKey != "" {
		upReq.Header.Set("x-api-key", s.upstream.APIKey)
	}

	resp, err := s.hc.Do(upReq)
	if err != nil {
		msg := llm.SanitizeSecret(err.Error(), s.upstream.APIKey)
		http.Error(w, fmt.Sprintf(`{"error":%q}`, msg), http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }() // 关闭上游响应

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write([]byte(llm.SanitizeSecret(string(raw), s.upstream.APIKey)))
		return
	}

	var anthResp struct {
		ID      string `json:"id"`
		Content []struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			ID    string `json:"id"`
			Name  string `json:"name"`
			Input any    `json:"input"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &anthResp); err != nil {
		http.Error(w, `{"error":"decode upstream anthropic response failed"}`, http.StatusBadGateway)
		return
	}
	var sb strings.Builder
	var oaToolCalls []map[string]any
	for _, blk := range anthResp.Content {
		switch blk.Type {
		case "tool_use":
			argsBytes, _ := json.Marshal(blk.Input)
			oaToolCalls = append(oaToolCalls, map[string]any{
				"id":   blk.ID,
				"type": "function",
				"function": map[string]any{
					"name":      blk.Name,
					"arguments": string(argsBytes),
				},
			})
		default:
			sb.WriteString(blk.Text)
		}
	}
	msgObj := map[string]any{
		"role":    "assistant",
		"content": sb.String(),
	}
	finishReason := "stop"
	if len(oaToolCalls) > 0 {
		msgObj["tool_calls"] = oaToolCalls
		finishReason = "tool_calls"
	}
	oaResp := map[string]any{
		"id":     anthResp.ID,
		"object": "chat.completion",
		"model":  modelName,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       msgObj,
				"finish_reason": finishReason,
			},
		},
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(oaResp)
}

func (s *Server) resolveUpstreamEndpoint(inPath string, isAnthropic bool) string {
	base := strings.TrimRight(s.upstream.BaseURL, "/")
	if base == "" {
		switch s.upstream.Provider {
		case "anthropic":
			base = "https://api.anthropic.com"
		case "huggingface":
			base = "https://router.huggingface.co/v1"
		default:
			base = "https://api.openai.com/v1"
		}
	}
	if isAnthropic {
		if strings.HasSuffix(base, "/messages") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/messages"
		}
		return base + "/v1/messages"
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(inPath, "/chat/completions") {
		return base + "/chat/completions"
	}
	return base + inPath
}

func extractTextAny(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []any:
		var parts []string
		for _, item := range val {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func generatePlaceholderToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ff-proxy-%d", time.Now().UnixNano())
	}
	return "ff-proxy-" + hex.EncodeToString(b[:])
}
