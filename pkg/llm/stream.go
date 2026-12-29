package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"

	"github.com/richard667/forgeflow/utils"
)

// ChatStream 以真实 SSE 流式方式调用上游 LLM，实时回调 thinking / tool_call / delta 事件。
func (c *httpClient) ChatStream(ctx context.Context, req Request, onEvent func(StreamEvent)) (Response, error) {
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
		return c.streamOpenAICompatible(ctx, baseURL, apiKey, req, onEvent)
	case "huggingface":
		baseURL := req.BaseURL
		if strings.TrimSpace(baseURL) == "" {
			baseURL = "https://router.huggingface.co/v1"
		}
		if err := utils.ValidateLLMBaseURL(baseURL, allowPrivateLLMEndpoints()); err != nil {
			return Response{}, err
		}
		return c.streamOpenAICompatible(ctx, baseURL, apiKey, req, onEvent)
	case "anthropic":
		baseURL := req.BaseURL
		if strings.TrimSpace(baseURL) == "" {
			baseURL = "https://api.anthropic.com"
		}
		if err := utils.ValidateLLMBaseURL(baseURL, allowPrivateLLMEndpoints()); err != nil {
			return Response{}, err
		}
		return c.streamAnthropic(ctx, baseURL, apiKey, req, onEvent)
	default:
		return Response{}, fmt.Errorf("unsupported model provider %q", req.Provider)
	}
}

func (c *httpClient) streamOpenAICompatible(
	ctx context.Context,
	baseURL, apiKey string,
	req Request,
	onEvent func(StreamEvent),
) (Response, error) {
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
		"stream":   true,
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
		return Response{}, fmt.Errorf("marshal openai stream request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, fmt.Errorf("build openai stream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := c.doStreamRequest(httpReq, apiKey)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return Response{}, newHTTPStatusError(resp.StatusCode, SanitizeSecret(string(rawErr), apiKey))
	}

	// 若上游端点忽略 stream=true 直接返回了标准 JSON，优雅兼容解析并回放事件
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "application/json") {
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if rErr != nil {
			return Response{}, rErr
		}
		res, dErr := decodeOpenAIJSON(raw)
		if dErr != nil {
			return Response{}, dErr
		}
		emitFallbackEvents(res, onEvent)
		return res, nil
	}

	var contentBuf, thinkingBuf strings.Builder
	toolMap := make(map[int]*ToolCall)
	thinkSplitter := newInlineThinkSplitter(
		func(t string) {
			thinkingBuf.WriteString(t)
			if onEvent != nil {
				onEvent(StreamEvent{Type: "thinking", Content: t})
			}
		},
		func(d string) {
			contentBuf.WriteString(d)
			if onEvent != nil {
				onEvent(StreamEvent{Type: "delta", Content: d})
			}
		},
	)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	sawDone := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			sawDone = true
			break
		}

		var chunk struct {
			Error   any `json:"error"`
			Choices []struct {
				FinishReason *string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return Response{}, &UpstreamError{
				Transient: true,
				Message:   SanitizeSecret(fmt.Sprintf("invalid openai stream chunk: %v", err), apiKey),
			}
		}
		// R22: 流内错误帧必须立即判定失败，绝不当作完整回答落库。
		if chunk.Error != nil {
			errRaw, _ := json.Marshal(chunk.Error)
			return Response{}, &UpstreamError{
				Transient: true,
				Message:   SanitizeSecret(fmt.Sprintf("upstream openai stream error: %s", string(errRaw)), apiKey),
			}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		if chunk.Choices[0].FinishReason != nil && strings.TrimSpace(*chunk.Choices[0].FinishReason) != "" {
			sawDone = true
		}
		delta := chunk.Choices[0].Delta

		reason := delta.ReasoningContent
		if reason == "" {
			reason = delta.Reasoning
		}
		if reason != "" {
			thinkingBuf.WriteString(reason)
			if onEvent != nil {
				onEvent(StreamEvent{Type: "thinking", Content: reason})
			}
		}

		for _, tc := range delta.ToolCalls {
			entry, exists := toolMap[tc.Index]
			if !exists {
				entry = &ToolCall{}
				toolMap[tc.Index] = entry
			}
			if tc.ID != "" {
				entry.ID = tc.ID
			}
			if tc.Function.Name != "" {
				entry.Name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				entry.Arguments += tc.Function.Arguments
			}
			if onEvent != nil && entry.Name != "" {
				snap := *entry
				onEvent(StreamEvent{Type: "tool_call", ToolCall: &snap})
			}
		}

		if delta.Content != "" {
			thinkSplitter.Write(delta.Content)
		}
	}
	thinkSplitter.Flush()

	if err := scanner.Err(); err != nil {
		return Response{}, &UpstreamError{
			Transient: true,
			Message:   SanitizeSecret(fmt.Sprintf("read openai stream: %v", err), apiKey),
		}
	}
	// R22: 无 [DONE] 或 finish_reason 标志的普通 EOF 视为上游流中途截断失败。
	if !sawDone {
		return Response{}, &UpstreamError{
			Transient: true,
			Message:   "upstream openai stream closed prematurely without completion signal",
		}
	}

	toolCalls := sortedToolCalls(toolMap)
	return Response{
		Content:   contentBuf.String(),
		Thinking:  thinkingBuf.String(),
		ToolCalls: toolCalls,
	}, nil
}

func (c *httpClient) streamAnthropic(
	ctx context.Context,
	baseURL, apiKey string,
	req Request,
	onEvent func(StreamEvent),
) (Response, error) {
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
		"stream":     true,
	}
	if strings.TrimSpace(req.System) != "" {
		payload["system"] = req.System
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Response{}, fmt.Errorf("marshal anthropic stream request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, fmt.Errorf("build anthropic stream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	if apiKey != "" {
		httpReq.Header.Set("x-api-key", apiKey)
	}

	resp, err := c.doStreamRequest(httpReq, apiKey)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return Response{}, newHTTPStatusError(resp.StatusCode, SanitizeSecret(string(rawErr), apiKey))
	}

	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "application/json") {
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if rErr != nil {
			return Response{}, rErr
		}
		res, dErr := decodeAnthropicJSON(raw)
		if dErr != nil {
			return Response{}, dErr
		}
		emitFallbackEvents(res, onEvent)
		return res, nil
	}

	var contentBuf, thinkingBuf strings.Builder
	toolMap := make(map[int]*ToolCall)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	sawStop := false
	lastEventName := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "event:") {
			lastEventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}

		var ev struct {
			Type         string `json:"type"`
			Error        any    `json:"error"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return Response{}, &UpstreamError{
				Transient: true,
				Message:   SanitizeSecret(fmt.Sprintf("invalid anthropic stream chunk: %v", err), apiKey),
			}
		}

		// R22: Anthropic error 事件立即判定失败。
		if ev.Type == "error" || lastEventName == "error" || ev.Error != nil {
			return Response{}, &UpstreamError{
				Transient: true,
				Message:   SanitizeSecret(fmt.Sprintf("upstream anthropic stream error: %s", data), apiKey),
			}
		}

		switch ev.Type {
		case "message_stop":
			sawStop = true
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				tc := &ToolCall{
					ID:   ev.ContentBlock.ID,
					Name: ev.ContentBlock.Name,
				}
				toolMap[ev.Index] = tc
				if onEvent != nil {
					snap := *tc
					onEvent(StreamEvent{Type: "tool_call", ToolCall: &snap})
				}
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "thinking_delta":
				if ev.Delta.Thinking != "" {
					thinkingBuf.WriteString(ev.Delta.Thinking)
					if onEvent != nil {
						onEvent(StreamEvent{Type: "thinking", Content: ev.Delta.Thinking})
					}
				}
			case "text_delta":
				if ev.Delta.Text != "" {
					contentBuf.WriteString(ev.Delta.Text)
					if onEvent != nil {
						onEvent(StreamEvent{Type: "delta", Content: ev.Delta.Text})
					}
				}
			case "input_json_delta":
				if tc, ok := toolMap[ev.Index]; ok && ev.Delta.PartialJSON != "" {
					tc.Arguments += ev.Delta.PartialJSON
					if onEvent != nil {
						snap := *tc
						onEvent(StreamEvent{Type: "tool_call", ToolCall: &snap})
					}
				}
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return Response{}, &UpstreamError{
			Transient: true,
			Message:   SanitizeSecret(fmt.Sprintf("read anthropic stream: %v", err), apiKey),
		}
	}
	// R22: 未收到 message_stop 的连接关闭视为流中途异常。
	if !sawStop {
		return Response{}, &UpstreamError{
			Transient: true,
			Message:   "upstream anthropic stream closed prematurely without message_stop",
		}
	}

	return Response{
		Content:   contentBuf.String(),
		Thinking:  thinkingBuf.String(),
		ToolCalls: sortedToolCalls(toolMap),
	}, nil
}

func (c *httpClient) doStreamRequest(httpReq *http.Request, apiKey string) (*http.Response, error) {
	// 流式客户端不设全局 120s 死超时，交由请求 ctx 控制生命周期，同时继承安全 Transport 与防重定向 SSRF 校验。
	streamHC := &http.Client{
		Transport:     c.hc.Transport,
		CheckRedirect: c.hc.CheckRedirect,
	}
	resp, err := streamHC.Do(httpReq)
	if err != nil {
		isTimeout := errors.Is(err, context.DeadlineExceeded)
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			isTimeout = true
		}
		return nil, &UpstreamError{
			Timeout:   isTimeout,
			Transient: true,
			Message:   SanitizeSecret(fmt.Sprintf("model stream request failed: %v", err), apiKey),
		}
	}
	return resp, nil
}

func decodeOpenAIJSON(rawResp []byte) (Response, error) {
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

func decodeAnthropicJSON(rawResp []byte) (Response, error) {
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
	return Response{Content: sb.String(), Thinking: thinkSB.String(), ToolCalls: toolCalls}, nil
}

func emitFallbackEvents(res Response, onEvent func(StreamEvent)) {
	if onEvent == nil {
		return
	}
	if res.Thinking != "" {
		onEvent(StreamEvent{Type: "thinking", Content: res.Thinking})
	}
	for i := range res.ToolCalls {
		tc := res.ToolCalls[i]
		onEvent(StreamEvent{Type: "tool_call", ToolCall: &tc})
	}
	if res.Content != "" {
		onEvent(StreamEvent{Type: "delta", Content: res.Content})
	}
}

func sortedToolCalls(m map[int]*ToolCall) []ToolCall {
	if len(m) == 0 {
		return nil
	}
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make([]ToolCall, 0, len(keys))
	for _, k := range keys {
		out = append(out, *m[k])
	}
	return out
}

// splitInlineThinkTags 提取非流式回复中嵌入的 <think>...</think> 思考段。
func splitInlineThinkTags(raw string) (string, string) {
	const openTag = "<think>"
	const closeTag = "</think>"
	start := strings.Index(raw, openTag)
	if start == -1 {
		return "", raw
	}
	end := strings.Index(raw[start+len(openTag):], closeTag)
	if end == -1 {
		return "", raw
	}
	end += start + len(openTag)
	think := strings.TrimSpace(raw[start+len(openTag) : end])
	cleaned := strings.TrimSpace(raw[:start] + raw[end+len(closeTag):])
	return think, cleaned
}

// inlineThinkSplitter 在流式 delta.content 中实时识别并拆分 <think>...</think> 思考过程与正文。
type inlineThinkSplitter struct {
	inThink bool
	buf     string
	onThink func(string)
	onDelta func(string)
}

func newInlineThinkSplitter(onThink, onDelta func(string)) *inlineThinkSplitter {
	return &inlineThinkSplitter{onThink: onThink, onDelta: onDelta}
}

func (s *inlineThinkSplitter) Write(chunk string) {
	s.buf += chunk
	for len(s.buf) > 0 {
		if !s.inThink {
			idx := strings.Index(s.buf, "<think>")
			if idx >= 0 {
				if idx > 0 {
					s.onDelta(s.buf[:idx])
				}
				s.buf = s.buf[idx+len("<think>"):]
				s.inThink = true
				continue
			}
			// 保留末尾可能是 "<think>" 前缀的极短字符防止跨片截断
			keep := partialTagPrefixLen(s.buf, "<think>")
			if len(s.buf) > keep {
				s.onDelta(s.buf[:len(s.buf)-keep])
				s.buf = s.buf[len(s.buf)-keep:]
			}
			return
		}
		idx := strings.Index(s.buf, "</think>")
		if idx >= 0 {
			if idx > 0 {
				s.onThink(s.buf[:idx])
			}
			s.buf = s.buf[idx+len("</think>"):]
			s.inThink = false
			continue
		}
		keep := partialTagPrefixLen(s.buf, "</think>")
		if len(s.buf) > keep {
			s.onThink(s.buf[:len(s.buf)-keep])
			s.buf = s.buf[len(s.buf)-keep:]
		}
		return
	}
}

func (s *inlineThinkSplitter) Flush() {
	if s.buf == "" {
		return
	}
	if s.inThink {
		s.onThink(s.buf)
	} else {
		s.onDelta(s.buf)
	}
	s.buf = ""
}

func partialTagPrefixLen(text, tag string) int {
	maxLen := len(tag) - 1
	if len(text) < maxLen {
		maxLen = len(text)
	}
	for l := maxLen; l > 0; l-- {
		if strings.HasSuffix(text, tag[:l]) {
			return l
		}
	}
	return 0
}
