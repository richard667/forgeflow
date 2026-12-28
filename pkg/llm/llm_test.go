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

	t.Run("huggingface_openai_compatible", func(t *testing.T) {
		const secret = "hf_super_secret_token_999"
		t.Setenv("TEST_HF_TOKEN", secret)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/chat/completions" {
				t.Errorf("unexpected path: %s", r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer "+secret {
				t.Errorf("unexpected auth header: %s", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"content": "hello from hf"}},
				},
			})
		}))
		defer srv.Close()

		c := NewHTTPClient(srv.Client())
		resp, err := c.Chat(context.Background(), Request{
			Provider:  "huggingface",
			Model:     "Qwen/Qwen2.5-Coder-32B-Instruct",
			BaseURL:   srv.URL + "/v1",
			APIKeyEnv: "TEST_HF_TOKEN",
			System:    "sys",
			Messages:  []Message{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "hello from hf" {
			t.Fatalf("unexpected content: %q", resp.Content)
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
