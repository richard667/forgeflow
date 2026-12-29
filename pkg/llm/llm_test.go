package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPClient_ProvidersAndSanitization(t *testing.T) {
	t.Run("missing_api_key_env", func(t *testing.T) {
		t.Setenv("TEST_MISSING_KEY_XYZ", "")
		c := NewHTTPClient(nil)
		_, err := c.Chat(context.Background(), Request{
			Provider:  "anthropic",
			Model:     "claude-sonnet-4-20250514",
			APIKeyEnv: "TEST_MISSING_KEY_XYZ",
		})
		var missing *MissingAPIKeyError
		if !errors.As(err, &missing) {
			t.Fatalf("expected MissingAPIKeyError, got %v", err)
		}
	})

	t.Run("openai_compatible_and_reject_huggingface", func(t *testing.T) {
		const secret = "sk-openai-super-secret-token-999"
		t.Setenv("TEST_OPENAI_TOKEN", secret)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/chat/completions" {
				t.Errorf("unexpected path: %s", r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer "+secret {
				t.Errorf("unexpected auth header: %s", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"content": "hello from openai"}},
				},
			})
		}))
		defer srv.Close()

		c := NewHTTPClient(srv.Client())
		resp, err := c.Chat(context.Background(), Request{
			Provider:  "openai_compatible",
			Model:     "gpt-4o-mini",
			BaseURL:   srv.URL + "/v1",
			APIKeyEnv: "TEST_OPENAI_TOKEN",
			System:    "sys",
			Messages:  []Message{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "hello from openai" {
			t.Fatalf("unexpected content: %q", resp.Content)
		}

		// Spec 006 B2/Must Not: huggingface provider is no longer supported
		if _, err := c.Chat(context.Background(), Request{
			Provider: "huggingface",
			Model:    "qwen",
			APIKey:   secret,
			Messages: []Message{{Role: "user", Content: "hi"}},
		}); err == nil {
			t.Fatalf("expected error for removed huggingface provider")
		}
	})

	t.Run("anthropic_and_error_sanitization", func(t *testing.T) {
		const secret = "sk-ant-very-secret-12345"
		t.Setenv("TEST_ANT_KEY", secret)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("x-api-key") != secret {
				t.Errorf("expected x-api-key header")
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("rate limited for key " + secret))
		}))
		defer srv.Close()

		c := NewHTTPClient(srv.Client())
		_, err := c.Chat(context.Background(), Request{
			Provider:  "anthropic",
			Model:     "claude-sonnet-4-20250514",
			BaseURL:   srv.URL,
			APIKeyEnv: "TEST_ANT_KEY",
			Messages:  []Message{{Role: "user", Content: "hi"}},
		})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) {
			t.Fatalf("expected UpstreamError, got %v", err)
		}
		if !upErr.Transient || upErr.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected transient 429 error, got %+v", upErr)
		}
		if strings.Contains(upErr.Error(), secret) {
			t.Fatalf("secret leaked in error message: %s", upErr.Error())
		}
	})
}

func TestInlineThinkSplitterAndAnthropicStream(t *testing.T) {
	var thinkBuf, deltaBuf strings.Builder
	sp := newInlineThinkSplitter(
		func(s string) { thinkBuf.WriteString(s) },
		func(s string) { deltaBuf.WriteString(s) },
	)
	for _, piece := range []string{"<thi", "nk>先思考", "边界</thi", "nk>最终答复"} {
		sp.Write(piece)
	}
	sp.Flush()
	if thinkBuf.String() != "先思考边界" || deltaBuf.String() != "最终答复" {
		t.Fatalf("unexpected split: think=%q delta=%q", thinkBuf.String(), deltaBuf.String())
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		lines := []string{
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"分析步骤"}}`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"read_file"}}`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"a.go\"}"}}`,
			`data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"完成！"}}`,
			`data: {"type":"message_stop"}`,
		}
		for _, l := range lines {
			_, _ = w.Write([]byte(l + "\n\n"))
		}
	}))
	defer srv.Close()

	c := NewHTTPClient(srv.Client())
	var events []string
	res, err := c.ChatStream(context.Background(), Request{
		Provider: "anthropic",
		Model:    "claude-sonnet-4-20250514",
		BaseURL:  srv.URL,
		APIKey:   "sk-ant-test",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, func(ev StreamEvent) {
		events = append(events, ev.Type)
	})
	if err != nil {
		t.Fatalf("anthropic stream failed: %v", err)
	}
	if res.Thinking != "分析步骤" || res.Content != "完成！" || len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "read_file" {
		t.Fatalf("unexpected anthropic stream result: %+v", res)
	}
	if len(events) < 4 {
		t.Fatalf("expected >=4 stream events, got %v", events)
	}
}

func TestChatStream_R22_ErrorFramesAndPrematureEOF(t *testing.T) {
	t.Run("openai_error_frame_rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"upstream overloaded\"}}\n\n"))
		}))
		defer srv.Close()
		c := NewHTTPClient(srv.Client())
		_, err := c.ChatStream(context.Background(), Request{
			Provider: "openai_compatible", Model: "m", BaseURL: srv.URL, APIKey: "sk-test",
			Messages: []Message{{Role: "user", Content: "hi"}},
		}, nil)
		if err == nil {
			t.Fatalf("[R22] expected error on OpenAI in-stream error frame")
		}
	})

	t.Run("openai_premature_eof_rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"halfway\"}}]}\n\n"))
		}))
		defer srv.Close()
		c := NewHTTPClient(srv.Client())
		_, err := c.ChatStream(context.Background(), Request{
			Provider: "openai_compatible", Model: "m", BaseURL: srv.URL, APIKey: "sk-test",
			Messages: []Message{{Role: "user", Content: "hi"}},
		}, nil)
		if err == nil {
			t.Fatalf("[R22] expected error on OpenAI premature EOF without [DONE]")
		}
	})

	t.Run("anthropic_error_event_rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"rate_limit\"}}\n\n"))
		}))
		defer srv.Close()
		c := NewHTTPClient(srv.Client())
		_, err := c.ChatStream(context.Background(), Request{
			Provider: "anthropic", Model: "claude", BaseURL: srv.URL, APIKey: "sk-test",
			Messages: []Message{{Role: "user", Content: "hi"}},
		}, nil)
		if err == nil {
			t.Fatalf("[R22] expected error on Anthropic error event")
		}
	})
}
