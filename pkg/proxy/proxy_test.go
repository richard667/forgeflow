package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxy_AnthropicToHuggingFaceBridgeAndSecretIsolation(t *testing.T) {
	const realKey = "hf_real_upstream_secret_xyz"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("expected /v1/chat/completions, got %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+realKey {
			t.Errorf("expected real bearer key at upstream, got %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-1",
			"model": "Qwen/Qwen2.5-Coder-32B-Instruct",
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": "bridged ok"}},
			},
		})
	}))
	defer upstream.Close()

	ps, err := Start(UpstreamConfig{
		Provider: "huggingface",
		Model:    "Qwen/Qwen2.5-Coder-32B-Instruct",
		BaseURL:  upstream.URL + "/v1",
		APIKey:   realKey,
	})
	if err != nil {
		t.Fatalf("start proxy: %v", err)
	}
	defer ps.Close()

	if strings.Contains(ps.Placeholder, realKey) {
		t.Fatalf("placeholder must not contain real key")
	}

	// 1. 拒绝错误占位 token
	badReq, _ := http.NewRequest(http.MethodPost, ps.BaseURL+"/v1/messages", bytes.NewBufferString(`{}`))
	badReq.Header.Set("x-api-key", "wrong-token")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("do bad req: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong token, got %d", badResp.StatusCode)
	}

	// 2. 用 Anthropic /v1/messages 协议调用代理，透明桥接到 Hugging Face OpenAI 端点
	anthBody := `{"model":"claude-sonnet-4-20250514","max_tokens":100,"system":"sys","messages":[{"role":"user","content":"hello"}]}`
	req, _ := http.NewRequest(http.MethodPost, ps.BaseURL+"/v1/messages", bytes.NewBufferString(anthBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", ps.Placeholder)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do bridged req: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, string(raw))
	}
	if strings.Contains(string(raw), realKey) {
		t.Fatalf("real key leaked in proxy response")
	}
	if !strings.Contains(string(raw), "bridged ok") {
		t.Fatalf("expected bridged ok in response, got %s", string(raw))
	}
}

func TestProxy_R21_ToolCallsBidirectionalAndStreamRejection(t *testing.T) {
	// 1. Anthropic client -> OpenAI upstream with tool_use & tool_result
	oaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		tools, _ := body["tools"].([]any)
		if len(tools) != 1 {
			t.Errorf("expected 1 bridged OpenAI tool, got %+v", body["tools"])
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-tool",
			"model": "gpt-4o-mini",
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"role":    "assistant",
						"content": "",
						"tool_calls": []map[string]any{
							{
								"id":   "call_1",
								"type": "function",
								"function": map[string]any{
									"name":      "read_file",
									"arguments": `{"path":"README.md"}`,
								},
							},
						},
					},
				},
			},
		})
	}))
	defer oaUpstream.Close()

	ps, err := Start(UpstreamConfig{
		Provider: "openai_compatible",
		Model:    "gpt-4o-mini",
		BaseURL:  oaUpstream.URL + "/v1",
		APIKey:   "sk-real-tool-key",
	})
	if err != nil {
		t.Fatalf("start proxy: %v", err)
	}
	defer ps.Close()

	// Stream=true on cross-protocol bridge must explicitly fail with 400
	streamReq, _ := http.NewRequest(http.MethodPost, ps.BaseURL+"/v1/messages", bytes.NewBufferString(`{"model":"claude","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	streamReq.Header.Set("Content-Type", "application/json")
	streamReq.Header.Set("x-api-key", ps.Placeholder)
	sResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("stream req: %v", err)
	}
	_ = sResp.Body.Close()
	if sResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("[R21] expected 400 on unsupported cross-protocol stream, got %d", sResp.StatusCode)
	}

	// Tool call bridge returns Anthropic tool_use block & stop_reason="tool_use"
	toolReqBody := `{"model":"claude","max_tokens":100,"tools":[{"name":"read_file","description":"read","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"read README"}]}`
	req, _ := http.NewRequest(http.MethodPost, ps.BaseURL+"/v1/messages", bytes.NewBufferString(toolReqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", ps.Placeholder)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("tool req: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("[R21] expected 200, got %d: %s", resp.StatusCode, string(raw))
	}
	if !strings.Contains(string(raw), `"stop_reason":"tool_use"`) || !strings.Contains(string(raw), `"name":"read_file"`) {
		t.Fatalf("[R21] expected Anthropic tool_use response, got %s", string(raw))
	}
}
