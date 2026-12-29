package spec006_ai_assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/richard667/forgeflow/conformance/harness"
)

type apiEnvelope struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

type assistantDTO struct {
	ID            int64    `json:"id"`
	Key           string   `json:"key"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Provider      string   `json:"provider"`
	Model         string   `json:"model"`
	BaseURL       string   `json:"base_url"`
	APIKeyEnv     string   `json:"api_key_env"`
	HasAPIKey     bool     `json:"has_api_key"`
	APIKeyMasked  string   `json:"api_key_masked"`
	SystemPrompt  string   `json:"system_prompt"`
	WorkspacePath string   `json:"workspace_path"`
	SpecDir       string   `json:"spec_dir"`
	SkillKeys     []string `json:"skill_keys"`
}

type assistantSingleResp struct {
	apiEnvelope
	Data assistantDTO `json:"data"`
}

type assistantListResp struct {
	apiEnvelope
	Data struct {
		Items []assistantDTO `json:"items"`
		Total int            `json:"total"`
	} `json:"data"`
}

type sessionDTO struct {
	ID          int64  `json:"id"`
	AssistantID int64  `json:"assistant_id"`
	Title       string `json:"title"`
}

type toolCallDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Result    string `json:"result,omitempty"`
}

type messageDTO struct {
	ID        int64         `json:"id"`
	Role      string        `json:"role"`
	Content   string        `json:"content"`
	Thinking  string        `json:"thinking,omitempty"`
	ToolCalls []toolCallDTO `json:"tool_calls,omitempty"`
}

func mustReadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return raw
}

func TestSpec006_E1_Unauthorized(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")

	status, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/assistants", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d body=%s", status, string(raw))
	}
	var env apiEnvelope
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100401 {
		t.Fatalf("expected code 100401, got %d", env.Code)
	}
}

func TestSpec006_B1_B2_B3_B4_B5_AssistantCRUDAndStandaloneChat(t *testing.T) {
	harness.ResetDB(t, "")

	const secretKey = "sk-super-secret-assistant-key-9876"
	var mu sync.Mutex
	var capturedAuth string
	var capturedSystem string

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		capturedAuth = r.Header.Get("Authorization")
		for _, m := range payload.Messages {
			if m.Role == "system" {
				capturedSystem = m.Content
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-test",
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": "已收到你的需求，我将按验收标准为你拆解。",
					},
					"finish_reason": "stop",
				},
			},
		})
	}))
	defer mockLLM.Close()

	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "alice")

	// Prepare a Skill
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/skills", token, mustReadFixture(t, "create_skill.json"))
	if status != http.StatusCreated {
		t.Fatalf("create skill expected 201, got %d body=%s", status, string(raw))
	}

	// B1: Create assistant with plaintext api_key -> stored encrypted, response masked, never echoes plaintext
	createBody, _ := json.Marshal(map[string]any{
		"key":           "req-assistant",
		"name":          "需求分析小助手",
		"description":   "支持独立聊天与工作流联动",
		"provider":      "openai_compatible",
		"base_url":      mockLLM.URL + "/v1",
		"model":         "gpt-4o-mini",
		"api_key":       secretKey,
		"system_prompt": "你是研发需求专家。",
		"skill_keys":    []string{"assistant-skill"},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createBody)
	if status != http.StatusCreated {
		t.Fatalf("create assistant expected 201, got %d body=%s", status, string(raw))
	}
	if strings.Contains(string(raw), secretKey) {
		t.Fatalf("plaintext api_key leaked in create response!")
	}
	var created assistantSingleResp
	harness.MustDecodeJSON(t, raw, &created)
	if !created.Data.HasAPIKey || created.Data.APIKeyMasked == "" || len(created.Data.SkillKeys) != 1 {
		t.Fatalf("unexpected created assistant: %+v", created.Data)
	}

	// B2: List assistants
	status, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/assistants?keyword=需求", token, nil)
	if status != http.StatusOK {
		t.Fatalf("list assistants expected 200, got %d body=%s", status, string(raw))
	}
	if strings.Contains(string(raw), secretKey) {
		t.Fatalf("plaintext api_key leaked in list response!")
	}
	var listed assistantListResp
	harness.MustDecodeJSON(t, raw, &listed)
	if listed.Data.Total != 1 || listed.Data.Items[0].Key != "req-assistant" {
		t.Fatalf("unexpected assistant list: %+v", listed.Data)
	}

	// B3: Update assistant omitting api_key -> preserves existing encrypted key
	assistantPath := fmt.Sprintf("/api/v1/assistants/%d", created.Data.ID)
	updBody, _ := json.Marshal(map[string]any{
		"name":          "需求分析小助手 Pro",
		"description":   "updated",
		"provider":      "openai_compatible",
		"base_url":      mockLLM.URL + "/v1",
		"model":         "gpt-4o-mini",
		"system_prompt": "你是资深研发需求专家。",
		"skill_keys":    []string{"assistant-skill"},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPut, assistantPath, token, updBody)
	if status != http.StatusOK {
		t.Fatalf("update assistant expected 200, got %d body=%s", status, string(raw))
	}
	var updated assistantSingleResp
	harness.MustDecodeJSON(t, raw, &updated)
	if !updated.Data.HasAPIKey || updated.Data.Name != "需求分析小助手 Pro" {
		t.Fatalf("expected preserved encrypted key and updated name, got %+v", updated.Data)
	}

	// B4: Create standalone chat session
	sessPath := fmt.Sprintf("/api/v1/assistants/%d/sessions", created.Data.ID)
	status, _, raw = srv.DoJSON(t, http.MethodPost, sessPath, token, []byte(`{"title":"新需求讨论"}`))
	if status != http.StatusCreated {
		t.Fatalf("create session expected 201, got %d body=%s", status, string(raw))
	}
	var sessResp struct {
		apiEnvelope
		Data sessionDTO `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &sessResp)
	if sessResp.Data.ID <= 0 {
		t.Fatalf("invalid session id: %+v", sessResp.Data)
	}

	// B5: Standard JSON message -> decrypts key in memory, injects skill, persists messages
	msgPath := fmt.Sprintf("/api/v1/assistants/%d/sessions/%d/messages", created.Data.ID, sessResp.Data.ID)
	status, _, raw = srv.DoJSON(t, http.MethodPost, msgPath, token, []byte(`{"content":"帮我梳理登录模块需求","stream":false}`))
	if status != http.StatusOK {
		t.Fatalf("send message expected 200, got %d body=%s", status, string(raw))
	}
	mu.Lock()
	gotAuth := capturedAuth
	gotSys := capturedSystem
	mu.Unlock()
	if gotAuth != "Bearer "+secretKey {
		t.Fatalf("expected decrypted Bearer key sent to LLM, got %q", gotAuth)
	}
	if !strings.Contains(gotSys, "验收标准") {
		t.Fatalf("expected bound Skill content injected into system prompt, got %q", gotSys)
	}

	// B5: SSE streaming message
	sseReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.BaseURL+msgPath, bytes.NewReader([]byte(`{"content":"继续补充异常场景","stream":true}`)))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("Authorization", "Bearer "+token)
	sseResp, err := srv.Client.Do(sseReq)
	if err != nil {
		t.Fatalf("sse request failed: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		body, _ := io.ReadAll(sseResp.Body)
		t.Fatalf("expected 200 text/event-stream, got %d ct=%s body=%s", sseResp.StatusCode, sseResp.Header.Get("Content-Type"), string(body))
	}
	sawDelta := false
	sawDone := false
	scanner := bufio.NewScanner(sseResp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: delta") {
			sawDelta = true
		}
		if strings.HasPrefix(line, "event: done") {
			sawDone = true
		}
	}
	if !sawDelta || !sawDone {
		t.Fatalf("expected SSE delta and done events, sawDelta=%v sawDone=%v", sawDelta, sawDone)
	}

	// B4: List messages shows all 4 persisted messages (2 turns)
	status, _, raw = srv.DoJSON(t, http.MethodGet, msgPath, token, nil)
	if status != http.StatusOK {
		t.Fatalf("list messages expected 200, got %d body=%s", status, string(raw))
	}
	var msgList struct {
		apiEnvelope
		Data struct {
			Items []messageDTO `json:"items"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &msgList)
	if len(msgList.Data.Items) != 4 {
		t.Fatalf("expected 4 persisted messages, got %d", len(msgList.Data.Items))
	}

	// B4: List sessions & delete session
	status, _, raw = srv.DoJSON(t, http.MethodGet, sessPath, token, nil)
	if status != http.StatusOK {
		t.Fatalf("list sessions expected 200, got %d body=%s", status, string(raw))
	}
	singleSessPath := fmt.Sprintf("%s/%d", sessPath, sessResp.Data.ID)
	status, _, _ = srv.DoJSON(t, http.MethodDelete, singleSessPath, token, nil)
	if status != http.StatusOK {
		t.Fatalf("delete session expected 200, got %d", status)
	}

	// B3: Delete assistant
	status, _, _ = srv.DoJSON(t, http.MethodDelete, assistantPath, token, nil)
	if status != http.StatusOK {
		t.Fatalf("delete assistant expected 200, got %d", status)
	}
}

func TestSpec006_E2_E3_E4_ErrorsAndUpstreamFailure(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "alice")

	// E2: Invalid provider
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, mustReadFixture(t, "create_invalid_provider.json"))
	if status != http.StatusBadRequest {
		t.Fatalf("invalid provider expected 400, got %d body=%s", status, string(raw))
	}

	// E3: Non-existent assistant
	status, _, _ = srv.DoJSON(t, http.MethodGet, "/api/v1/assistants/999999", token, nil)
	if status != http.StatusNotFound {
		t.Fatalf("missing assistant expected 404, got %d", status)
	}

	// E4: Upstream failure does not leak key and does not persist broken message
	failLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"upstream boom"}`))
	}))
	defer failLLM.Close()

	const errSecret = "sk-do-not-leak-on-error-5555"
	createBody, _ := json.Marshal(map[string]any{
		"key":      "err-assistant",
		"name":     "故障测试小助手",
		"provider": "openai_compatible",
		"base_url": failLLM.URL + "/v1",
		"model":    "gpt-4o-mini",
		"api_key":  errSecret,
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createBody)
	if status != http.StatusCreated {
		t.Fatalf("create err assistant expected 201, got %d body=%s", status, string(raw))
	}
	var created assistantSingleResp
	harness.MustDecodeJSON(t, raw, &created)

	// E3: Duplicate key returns 409
	status, _, _ = srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createBody)
	if status != http.StatusConflict {
		t.Fatalf("duplicate key expected 409, got %d", status)
	}

	sessPath := fmt.Sprintf("/api/v1/assistants/%d/sessions", created.Data.ID)
	status, _, raw = srv.DoJSON(t, http.MethodPost, sessPath, token, []byte(`{}`))
	if status != http.StatusCreated {
		t.Fatalf("create session expected 201, got %d body=%s", status, string(raw))
	}
	var sessResp struct {
		apiEnvelope
		Data sessionDTO `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &sessResp)

	msgPath := fmt.Sprintf("/api/v1/assistants/%d/sessions/%d/messages", created.Data.ID, sessResp.Data.ID)
	status, _, raw = srv.DoJSON(t, http.MethodPost, msgPath, token, []byte(`{"content":"hello"}`))
	if status != http.StatusServiceUnavailable && status != http.StatusGatewayTimeout {
		t.Fatalf("upstream failure expected 503/504, got %d body=%s", status, string(raw))
	}
	if strings.Contains(string(raw), errSecret) {
		t.Fatalf("secret leaked in error response!")
	}

	// Verify 0 messages persisted
	status, _, raw = srv.DoJSON(t, http.MethodGet, msgPath, token, nil)
	if status != http.StatusOK {
		t.Fatalf("list messages expected 200, got %d body=%s", status, string(raw))
	}
	var msgList struct {
		apiEnvelope
		Data struct {
			Items []messageDTO `json:"items"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &msgList)
	if len(msgList.Data.Items) != 0 {
		t.Fatalf("expected 0 messages persisted on upstream failure, got %d", len(msgList.Data.Items))
	}
}

func TestSpec006_B5_TrueStreamingThinkingAndToolCalls(t *testing.T) {
	harness.ResetDB(t, "")

	var sawStreamFlag bool
	var mu sync.Mutex

	// 模拟上游 OpenAI-compatible 真实 SSE 流式响应，包含 reasoning_content（思考）、tool_calls 与 content（正文）
	mockStreamLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reqBody struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		mu.Lock()
		sawStreamFlag = reqBody.Stream
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		events := []string{
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"reasoning_content":"先分析需求边界，"}}]}`,
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"reasoning_content":"再检查接口契约。"}}]}`,
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"search_docs","arguments":"{\"q\":\"spec\"}"}}]}}]}`,
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"content":"这是实时流式"}}]}`,
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"content":"生成的回复。"}}]}`,
		}
		for _, ev := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockStreamLLM.Close()

	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "alice")

	createBody, _ := json.Marshal(map[string]any{
		"key":      "stream-trace-assistant",
		"name":     "流式思考小助手",
		"provider": "openai_compatible",
		"base_url": mockStreamLLM.URL + "/v1",
		"model":    "deepseek-reasoner",
		"api_key":  "sk-stream-test-9999",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createBody)
	if st != http.StatusCreated {
		t.Fatalf("create assistant: %d %s", st, string(raw))
	}
	var created assistantSingleResp
	harness.MustDecodeJSON(t, raw, &created)

	sessPath := fmt.Sprintf("/api/v1/assistants/%d/sessions", created.Data.ID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, sessPath, token, []byte(`{"title":"流式测试"}`))
	if st != http.StatusCreated {
		t.Fatalf("create session: %d %s", st, string(raw))
	}
	var sessResp struct {
		apiEnvelope
		Data sessionDTO `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &sessResp)

	msgPath := fmt.Sprintf("/api/v1/assistants/%d/sessions/%d/messages", created.Data.ID, sessResp.Data.ID)
	sseReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.BaseURL+msgPath, bytes.NewReader([]byte(`{"content":"分析登录需求","stream":true}`)))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("Authorization", "Bearer "+token)
	sseResp, err := srv.Client.Do(sseReq)
	if err != nil {
		t.Fatalf("sse request failed: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		body, _ := io.ReadAll(sseResp.Body)
		t.Fatalf("expected 200 text/event-stream, got %d body=%s", sseResp.StatusCode, string(body))
	}

	var sawThinking, sawToolCall, sawDelta, sawDone bool
	scanner := bufio.NewScanner(sseResp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: thinking"):
			sawThinking = true
		case strings.HasPrefix(line, "event: tool_call"):
			sawToolCall = true
		case strings.HasPrefix(line, "event: delta"):
			sawDelta = true
		case strings.HasPrefix(line, "event: done"):
			sawDone = true
		}
	}

	mu.Lock()
	upstreamStreamed := sawStreamFlag
	mu.Unlock()
	if !upstreamStreamed {
		t.Fatalf("[B5] expected upstream LLM request to set stream=true")
	}
	if !sawThinking || !sawToolCall || !sawDelta || !sawDone {
		t.Fatalf("[B5] expected SSE events thinking=%v tool_call=%v delta=%v done=%v", sawThinking, sawToolCall, sawDelta, sawDone)
	}

	// 验证刷新后 GET messages 仍持久化返回 thinking 与 tool_calls
	st, _, raw = srv.DoJSON(t, http.MethodGet, msgPath, token, nil)
	if st != http.StatusOK {
		t.Fatalf("list messages: %d %s", st, string(raw))
	}
	var msgList struct {
		apiEnvelope
		Data struct {
			Items []messageDTO `json:"items"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &msgList)
	if len(msgList.Data.Items) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(msgList.Data.Items))
	}
	aiMsg := msgList.Data.Items[1]
	if !strings.Contains(aiMsg.Thinking, "先分析需求边界") || len(aiMsg.ToolCalls) != 1 || aiMsg.ToolCalls[0].Name != "search_docs" {
		t.Fatalf("[B4/B5] expected persisted thinking & tool_calls, got %+v", aiMsg)
	}
}

func TestSpec006_B1_AutoKeyAndDefaultGrillMeSkill(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "alice")

	// Omitting key and skill_keys -> auto-generates unique key and binds built-in grill-me skill
	body, _ := json.Marshal(map[string]any{
		"name":     "默认访谈小助手",
		"provider": "openai_compatible",
		"model":    "gpt-4o-mini",
		"api_key":  "sk-auto-key-test-1234",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, body)
	if st != http.StatusCreated {
		t.Fatalf("create assistant without key expected 201, got %d body=%s", st, string(raw))
	}
	var created assistantSingleResp
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.Key == "" {
		t.Fatalf("expected auto-generated assistant key, got empty")
	}
	if len(created.Data.SkillKeys) != 1 || created.Data.SkillKeys[0] != "grill-me" {
		t.Fatalf("expected default grill-me skill bound, got %v", created.Data.SkillKeys)
	}

	// Explicit empty skill_keys: [] -> binds no skills
	noSkillBody, _ := json.Marshal(map[string]any{
		"name":       "无 Skill 小助手",
		"provider":   "openai_compatible",
		"model":      "gpt-4o-mini",
		"skill_keys": []string{},
	})
	st2, _, raw2 := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, noSkillBody)
	if st2 != http.StatusCreated {
		t.Fatalf("create assistant with empty skill_keys expected 201, got %d body=%s", st2, string(raw2))
	}
	var created2 assistantSingleResp
	harness.MustDecodeJSON(t, raw2, &created2)
	if created2.Data.Key == "" || created2.Data.Key == created.Data.Key {
		t.Fatalf("expected distinct auto-generated key, got %q vs %q", created2.Data.Key, created.Data.Key)
	}
	if len(created2.Data.SkillKeys) != 0 {
		t.Fatalf("expected empty skill_keys when explicitly [], got %v", created2.Data.SkillKeys)
	}
}

func TestSpec006_B6_WorkspaceSpecListAndWrite(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "alice")

	repoDir := t.TempDir()

	// Create assistant bound to local repository workspace
	createBody, _ := json.Marshal(map[string]any{
		"name":           "仓库 Spec 小助手",
		"provider":       "openai_compatible",
		"model":          "gpt-4o-mini",
		"workspace_path": repoDir,
		"spec_dir":       "docs/specs",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createBody)
	if st != http.StatusCreated {
		t.Fatalf("create repo-bound assistant expected 201, got %d body=%s", st, string(raw))
	}
	var created assistantSingleResp
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.WorkspacePath != repoDir || created.Data.SpecDir != "docs/specs" {
		t.Fatalf("expected workspace_path=%q spec_dir=docs/specs, got %+v", repoDir, created.Data)
	}

	specsPath := fmt.Sprintf("/api/v1/assistants/%d/specs", created.Data.ID)

	// Initially empty list
	st, _, raw = srv.DoJSON(t, http.MethodGet, specsPath, token, nil)
	if st != http.StatusOK {
		t.Fatalf("list specs expected 200, got %d body=%s", st, string(raw))
	}

	// Write spec directly into bound repository
	specContent := "# Spec: Notifications\n\n## Behavior\n- **B1**: Send notifications.\n"
	writeBody, _ := json.Marshal(map[string]any{
		"filename": "001-notifications.md",
		"content":  specContent,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, specsPath, token, writeBody)
	if st != http.StatusOK {
		t.Fatalf("write spec expected 200, got %d body=%s", st, string(raw))
	}
	var writeResp struct {
		apiEnvelope
		Data struct {
			RelativePath string `json:"relative_path"`
			AbsolutePath string `json:"absolute_path"`
			BytesWritten int    `json:"bytes_written"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &writeResp)
	if writeResp.Data.RelativePath != "docs/specs/001-notifications.md" || writeResp.Data.BytesWritten != len(specContent) {
		t.Fatalf("unexpected write spec response: %+v", writeResp.Data)
	}

	// Verify file truly exists on disk inside repoDir
	onDisk, err := os.ReadFile(filepath.Join(repoDir, "docs", "specs", "001-notifications.md"))
	if err != nil {
		t.Fatalf("expected spec file on disk: %v", err)
	}
	if string(onDisk) != specContent {
		t.Fatalf("file content mismatch: got %q", string(onDisk))
	}

	// List specs now includes 001-notifications.md
	st, _, raw = srv.DoJSON(t, http.MethodGet, specsPath, token, nil)
	if st != http.StatusOK {
		t.Fatalf("list specs after write expected 200, got %d body=%s", st, string(raw))
	}
	var listResp struct {
		apiEnvelope
		Data struct {
			Items []struct {
				Name         string `json:"name"`
				RelativePath string `json:"relative_path"`
			} `json:"items"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &listResp)
	if len(listResp.Data.Items) != 1 || listResp.Data.Items[0].Name != "001-notifications.md" {
		t.Fatalf("expected 001-notifications.md in list, got %+v", listResp.Data.Items)
	}

	// Path traversal rejected with 400
	badBody, _ := json.Marshal(map[string]any{
		"filename": "../../../escape.md",
		"content":  "evil",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, specsPath, token, badBody)
	if st != http.StatusBadRequest {
		t.Fatalf("path traversal expected 400, got %d body=%s", st, string(raw))
	}

	// Assistant without workspace_path cannot write spec (400)
	unboundBody, _ := json.Marshal(map[string]any{
		"name":     "未绑定目录小助手",
		"provider": "openai_compatible",
		"model":    "gpt-4o-mini",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, unboundBody)
	if st != http.StatusCreated {
		t.Fatalf("create unbound assistant expected 201, got %d", st)
	}
	var unbound assistantSingleResp
	harness.MustDecodeJSON(t, raw, &unbound)
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/specs", unbound.Data.ID), token, writeBody)
	if st != http.StatusBadRequest {
		t.Fatalf("write spec without workspace_path expected 400, got %d body=%s", st, string(raw))
	}

	// Session-level workspace_path binding overrides unbound assistant
	sessRepoDir := t.TempDir()
	sessCreateBody, _ := json.Marshal(map[string]any{
		"title":          "会话级仓库测试",
		"workspace_path": sessRepoDir,
		"spec_dir":       "docs/specs",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions", unbound.Data.ID), token, sessCreateBody)
	if st != http.StatusCreated {
		t.Fatalf("create session with workspace_path expected 201, got %d body=%s", st, string(raw))
	}
	var sessCreated struct {
		apiEnvelope
		Data struct {
			ID            int64  `json:"id"`
			WorkspacePath string `json:"workspace_path"`
			SpecDir       string `json:"spec_dir"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &sessCreated)
	if sessCreated.Data.WorkspacePath != sessRepoDir {
		t.Fatalf("expected session workspace_path=%q, got %q", sessRepoDir, sessCreated.Data.WorkspacePath)
	}

	sessWriteBody, _ := json.Marshal(map[string]any{
		"session_id": sessCreated.Data.ID,
		"filename":   "002-session-spec.md",
		"content":    "# Session Spec\n",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/specs", unbound.Data.ID), token, sessWriteBody)
	if st != http.StatusOK {
		t.Fatalf("write spec via session workspace expected 200, got %d body=%s", st, string(raw))
	}
	if _, err := os.Stat(filepath.Join(sessRepoDir, "docs", "specs", "002-session-spec.md")); err != nil {
		t.Fatalf("expected session spec file on disk: %v", err)
	}

	// R25: Title-only update MUST preserve workspace_path and spec_dir!
	titleOnly, _ := json.Marshal(map[string]any{"title": "仅改标题"})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/assistants/%d/sessions/%d", unbound.Data.ID, sessCreated.Data.ID), token, titleOnly)
	if st != http.StatusOK {
		t.Fatalf("[R25] title-only update expected 200, got %d body=%s", st, string(raw))
	}
	var sessUpdated struct {
		Data struct {
			Title         string `json:"title"`
			WorkspacePath string `json:"workspace_path"`
			SpecDir       string `json:"spec_dir"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &sessUpdated)
	if sessUpdated.Data.Title != "仅改标题" || sessUpdated.Data.WorkspacePath != sessRepoDir || sessUpdated.Data.SpecDir != "docs/specs" {
		t.Fatalf("[R25] title-only update wiped workspace fields: %+v", sessUpdated.Data)
	}

	// R25: Session created without spec_dir MUST inherit assistant's custom spec_dir ("design/proposals")!
	customRepo := t.TempDir()
	customAsstBody, _ := json.Marshal(map[string]any{
		"name":           "自定义目录小助手",
		"provider":       "openai_compatible",
		"model":          "gpt-4o-mini",
		"workspace_path": customRepo,
		"spec_dir":       "design/proposals",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, customAsstBody)
	if st != http.StatusCreated {
		t.Fatalf("create custom spec_dir assistant: %d %s", st, string(raw))
	}
	var customAsst assistantSingleResp
	harness.MustDecodeJSON(t, raw, &customAsst)

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions", customAsst.Data.ID), token, []byte(`{"title":"继承子目录"}`))
	if st != http.StatusCreated {
		t.Fatalf("create inheriting session: %d %s", st, string(raw))
	}
	var inheritSess struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &inheritSess)

	inheritWrite, _ := json.Marshal(map[string]any{
		"session_id": inheritSess.Data.ID,
		"filename":   "proposal.md",
		"content":    "# Proposal\n",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/specs", customAsst.Data.ID), token, inheritWrite)
	if st != http.StatusOK {
		t.Fatalf("[R25] write inherited spec_dir expected 200, got %d body=%s", st, string(raw))
	}
	if _, err := os.Stat(filepath.Join(customRepo, "design", "proposals", "proposal.md")); err != nil {
		t.Fatalf("[R25] expected file written under inherited design/proposals, err=%v", err)
	}

	// R24: Assistant without api_key and api_key_env MUST return 503 instead of calling upstream anonymously
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions/%d/messages", customAsst.Data.ID, inheritSess.Data.ID), token, []byte(`{"content":"hello"}`))
	if st != http.StatusServiceUnavailable {
		t.Fatalf("[R24] missing credentials expected 503, got %d body=%s", st, string(raw))
	}

	// F02: WriteSpec MUST reject symlinked spec_dir or symlinked target .md escaping workspace (400)
	outsideDir := t.TempDir()
	symlinkWS := t.TempDir()
	if err := os.Symlink(outsideDir, filepath.Join(symlinkWS, "docs")); err != nil {
		t.Fatalf("symlink docs: %v", err)
	}
	symWriteBody, _ := json.Marshal(map[string]any{
		"workspace_path": symlinkWS,
		"spec_dir":       "docs/specs",
		"filename":       "escape.md",
		"content":        "# Escape\n",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/specs", customAsst.Data.ID), token, symWriteBody)
	if st != http.StatusBadRequest {
		t.Fatalf("[F02] symlinked spec_dir write expected 400, got %d body=%s", st, string(raw))
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "specs", "escape.md")); !os.IsNotExist(err) {
		t.Fatalf("[F02] spec file escaped workspace via symlink!")
	}

	// R26: Enroll remote worker, bind session to it -> WriteSpec returns 400, deleting worker returns 409 (cannot redirect session to local!),
	// and WriteSpec without session_id but with explicit remote worker_id also returns 400 with zero local write!
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"r26"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	regBody, _ := json.Marshal(map[string]any{"enroll_token": et.Data.Token, "name": "r26-remote-worker", "work_root": "/tmp/ff-r26-work", "runtimes": []map[string]any{}})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", regBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll remote worker: %d %s", st, string(raw))
	}
	var remoteW struct {
		Data struct {
			WorkerID int64 `json:"worker_id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &remoteW)

	remoteLocalDir := t.TempDir()
	// 1. WriteSpec without session_id passing explicit remote worker_id -> 400
	directRemoteWrite, _ := json.Marshal(map[string]any{
		"worker_id":      remoteW.Data.WorkerID,
		"workspace_path": remoteLocalDir,
		"filename":       "should-not-exist.md",
		"content":        "# Nope",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/specs", customAsst.Data.ID), token, directRemoteWrite)
	if st != http.StatusBadRequest {
		t.Fatalf("[R26] explicit remote worker_id without session expected 400, got %d body=%s", st, string(raw))
	}

	// 2. Bind session to remote worker -> WriteSpec returns 400, DELETE worker returns 409 Conflict!
	remSessBody, _ := json.Marshal(map[string]any{
		"title":          "远程会话",
		"worker_id":      remoteW.Data.WorkerID,
		"workspace_path": remoteLocalDir,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions", customAsst.Data.ID), token, remSessBody)
	if st != http.StatusCreated {
		t.Fatalf("create remote session: %d %s", st, string(raw))
	}
	var remSess struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &remSess)

	remSessWrite, _ := json.Marshal(map[string]any{
		"session_id": remSess.Data.ID,
		"filename":   "should-not-exist.md",
		"content":    "# Nope",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/specs", customAsst.Data.ID), token, remSessWrite)
	if st != http.StatusBadRequest {
		t.Fatalf("[R26] remote session WriteSpec expected 400, got %d body=%s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/workers/%d", remoteW.Data.WorkerID), token, nil)
	if st != http.StatusConflict {
		t.Fatalf("[R26] deleting worker referenced by assistant session expected 409, got %d body=%s", st, string(raw))
	}
	if _, err := os.Stat(filepath.Join(remoteLocalDir, "docs", "specs", "should-not-exist.md")); !os.IsNotExist(err) {
		t.Fatalf("[R26] local file must not be created for remote worker target!")
	}
}

func TestSpec006_B4_F09_NonStreamingAssistantNotCutByShortGlobalTimeout(t *testing.T) {
	harness.ResetDB(t, "")
	slowLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": "slow non-stream ok"}},
			},
		})
	}))
	defer slowLLM.Close()

	// Configure very short global 1s RequestTimeout and 1s WriteTimeout -> non-streaming assistant call taking 1.5s MUST still succeed!
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		RequestTimeoutSec: 1,
		WriteTimeoutSec:   1,
	})
	token := srv.SignToken(t, "admin")

	createBody, _ := json.Marshal(map[string]any{
		"name":     "F09 慢推理小助手",
		"provider": "openai_compatible",
		"base_url": slowLLM.URL + "/v1",
		"model":    "gpt-4o-mini",
		"api_key":  "sk-f09-test",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createBody)
	if st != http.StatusCreated {
		t.Fatalf("create assistant: %d %s", st, string(raw))
	}
	var created assistantSingleResp
	harness.MustDecodeJSON(t, raw, &created)

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions", created.Data.ID), token, []byte(`{"title":"f09"}`))
	if st != http.StatusCreated {
		t.Fatalf("create session: %d %s", st, string(raw))
	}
	var sess struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &sess)

	// stream=false taking 1.5s > 1s global write/request timeout MUST succeed with 200
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions/%d/messages", created.Data.ID, sess.Data.ID), token, []byte(`{"content":"take your time","stream":false}`))
	if st != http.StatusOK || !strings.Contains(string(raw), "slow non-stream ok") {
		t.Fatalf("[F09] non-streaming assistant call cut off by global timeout: status=%d body=%s", st, string(raw))
	}
}

// TestSpec006_B5_E2_E3_E4_SSRFEnvSanitizedUpstreamAndSessionMutex 验证小助手拦截敏感 env 与 SSRF 地址、上游错误不透传原文、以及同会话并发发送返回 409 互斥。
func TestSpec006_B5_E2_E3_E4_SSRFEnvSanitizedUpstreamAndSessionMutex(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	// 1. E2: Protected api_key_env & SSRF base_url rejected with 400
	badPayloads := []map[string]any{
		{"name": "Bad Env", "provider": "openai_compatible", "model": "gpt-4o", "api_key_env": "FORGEFLOW_MASTER_KEY"},
		{"name": "Bad IMDS", "provider": "openai_compatible", "model": "gpt-4o", "base_url": "http://169.254.169.254/latest/meta-data/"},
		{"name": "Bad Scheme", "provider": "openai_compatible", "model": "gpt-4o", "base_url": "file:///etc/passwd"},
	}
	for i, bp := range badPayloads {
		b, _ := json.Marshal(bp)
		st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, b)
		if st != http.StatusBadRequest {
			t.Fatalf("bad payload %d expected 400, got %d body=%s", i, st, string(raw))
		}
	}

	// 2. E4: Upstream raw body (internal trace/account) MUST NOT leak to client
	failLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal-account-trace-xyz-999"}`))
	}))
	defer failLLM.Close()

	createFail, _ := json.Marshal(map[string]any{
		"name":     "Err Sanitize Bot",
		"provider": "openai_compatible",
		"base_url": failLLM.URL + "/v1",
		"model":    "gpt-4o-mini",
		"api_key":  "sk-err-test",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createFail)
	if st != http.StatusCreated {
		t.Fatalf("create err bot: %d %s", st, string(raw))
	}
	var errBot assistantSingleResp
	harness.MustDecodeJSON(t, raw, &errBot)

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions", errBot.Data.ID), token, []byte(`{"title":"err"}`))
	if st != http.StatusCreated {
		t.Fatalf("create session: %d %s", st, string(raw))
	}
	var errSess struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &errSess)

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions/%d/messages", errBot.Data.ID, errSess.Data.ID), token, []byte(`{"content":"hi"}`))
	if st != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on upstream 500, got %d body=%s", st, string(raw))
	}
	if strings.Contains(string(raw), "internal-account-trace-xyz-999") {
		t.Fatalf("raw upstream error trace leaked to client: %s", string(raw))
	}

	// 3. B5/E3: Concurrent SendMessage on the SAME session returns 409 Conflict
	entered := make(chan struct{})
	release := make(chan struct{})
	slowLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "done"}}},
		})
	}))
	defer slowLLM.Close()

	createSlow, _ := json.Marshal(map[string]any{
		"name":     "Mutex Bot",
		"provider": "openai_compatible",
		"base_url": slowLLM.URL + "/v1",
		"model":    "gpt-4o-mini",
		"api_key":  "sk-mutex-test",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, createSlow)
	if st != http.StatusCreated {
		t.Fatalf("create mutex bot: %d %s", st, string(raw))
	}
	var slowBot assistantSingleResp
	harness.MustDecodeJSON(t, raw, &slowBot)

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistants/%d/sessions", slowBot.Data.ID), token, []byte(`{"title":"mutex"}`))
	if st != http.StatusCreated {
		t.Fatalf("create mutex session: %d %s", st, string(raw))
	}
	var slowSess struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &slowSess)

	msgURL := fmt.Sprintf("/api/v1/assistants/%d/sessions/%d/messages", slowBot.Data.ID, slowSess.Data.ID)
	firstDone := make(chan int, 1)
	go func() {
		st1, _, _ := srv.DoJSON(t, http.MethodPost, msgURL, token, []byte(`{"content":"first"}`))
		firstDone <- st1
	}()
	<-entered
	st2, _, raw2 := srv.DoJSON(t, http.MethodPost, msgURL, token, []byte(`{"content":"second concurrent"}`))
	close(release)
	st1 := <-firstDone
	if st1 != http.StatusOK {
		t.Fatalf("first message expected 200, got %d", st1)
	}
	if st2 != http.StatusConflict {
		t.Fatalf("concurrent second message on same session expected 409, got %d body=%s", st2, string(raw2))
	}
}
