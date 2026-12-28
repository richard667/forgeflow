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
