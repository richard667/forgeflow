package spec003_ai_dev_workflow_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/richard667/forgeflow/conformance/harness"
)

const (
	testAnthropicSecret = "ant-real-secret-key-999"
	testHFSecret        = "hf-real-secret-token-888"
)

type apiEnvelope[T any] struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Data      T      `json:"data"`
}

type workflowDTO struct {
	ID int64 `json:"id"`
}

type stepRunDTO struct {
	StepKey      string         `json:"step_key"`
	Type         string         `json:"type"`
	Status       string         `json:"status"`
	Revision     int32          `json:"revision"`
	Attempt      int32          `json:"attempt"`
	ExitCode     *int32         `json:"exit_code"`
	Outputs      map[string]any `json:"outputs"`
	ErrorMessage *string        `json:"error_message"`
}

type runDTO struct {
	ID           int64          `json:"id"`
	Status       string         `json:"status"`
	Outputs      map[string]any `json:"outputs"`
	ErrorMessage *string        `json:"error_message"`
	Steps        []stepRunDTO   `json:"steps"`
}

type chatReplyDTO struct {
	Turn             int32   `json:"turn"`
	Revision         int32   `json:"revision"`
	AssistantMessage string  `json:"assistant_message"`
	ReadyToComplete  bool    `json:"ready_to_complete"`
	DraftSpec        *string `json:"draft_spec"`
}

type chatConfirmDTO struct {
	StepKey  string         `json:"step_key"`
	Revision int32          `json:"revision"`
	Status   string         `json:"status"`
	Outputs  map[string]any `json:"outputs"`
}

type chatMsgDTO struct {
	Revision        int32   `json:"revision"`
	Turn            int32   `json:"turn"`
	Role            string  `json:"role"`
	Content         string  `json:"content"`
	ReadyToComplete bool    `json:"ready_to_complete"`
	DraftSpec       *string `json:"draft_spec"`
}

type chatListDTO struct {
	Items []chatMsgDTO `json:"items"`
}

type mockLLMState struct {
	failNextChat atomic.Bool
	reviewCalls  atomic.Int32
	hfCalls      atomic.Int32
}

func startMockLLMServer(t *testing.T, st *mockLLMState) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		bodyStr := string(rawBody)

		// 1. Anthropic /v1/messages 端点
		if strings.HasSuffix(r.URL.Path, "/messages") {
			if r.Header.Get("x-api-key") != testAnthropicSecret {
				http.Error(w, "invalid anthropic api key", http.StatusUnauthorized)
				return
			}
			var payload struct {
				System   string `json:"system"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.Unmarshal(rawBody, &payload)

			replyText := handleAnthropicRole(st, payload.System, payload.Messages, bodyStr)
			if replyText == "__FAIL_503__" {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("upstream overloaded " + testAnthropicSecret))
				return
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   "msg_mock",
				"type": "message",
				"role": "assistant",
				"content": []map[string]string{
					{"type": "text", "text": replyText},
				},
			})
			return
		}

		// 2. OpenAI / Hugging Face /v1/chat/completions 端点
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			if r.Header.Get("Authorization") != "Bearer "+testHFSecret {
				http.Error(w, "invalid hf bearer token", http.StatusUnauthorized)
				return
			}
			st.hfCalls.Add(1)
			content := "proxy-bridged-code-ok"
			if strings.Contains(bodyStr, "INVALID_JSON_ROLE") {
				content = "this is definitely not json"
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    "chatcmpl-mock",
				"model": "Qwen/Qwen2.5-Coder-32B-Instruct",
				"choices": []map[string]any{
					{"message": map[string]string{"role": "assistant", "content": content}},
				},
			})
			return
		}

		http.NotFound(w, r)
	}))
}

func handleAnthropicRole(
	st *mockLLMState,
	system string,
	messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	},
	_ string,
) string {
	switch {
	case strings.Contains(system, "ANALYST_ROLE"):
		if st.failNextChat.Swap(false) {
			return "__FAIL_503__"
		}
		lastMsg := ""
		if len(messages) > 0 {
			lastMsg = messages[len(messages)-1].Content
		}
		if strings.Contains(lastMsg, "cursor 分页") {
			b, _ := json.Marshal(map[string]any{
				"assistant_message": "需求边界和分页契约已清晰，我已整理好 Spec 草案，请确认是否定稿进入评审。",
				"ready_to_complete": true,
				"draft_spec":        "# Spec: 测试报告查询\n\n支持按项目查询与 cursor 分页。",
			})
			return string(b)
		}
		if strings.Contains(lastMsg, "Spec 评审未通过") {
			return "收到评审意见，请补充 cursor 翻页边界与空结果格式。"
		}
		return "请补充查询过滤条件与分页方式。"

	case strings.Contains(system, "ALWAYS_PLAIN_CHAT_ROLE"):
		if st.failNextChat.Swap(false) {
			return "__FAIL_503__"
		}
		if len(messages) > 0 && strings.Contains(messages[len(messages)-1].Content, "最终完整定稿") {
			return "# Spec: Auto Summarized Final Spec\n\nGenerated on confirm priority #3."
		}
		return "好的，已记录你的需求，可继续补充或直接定稿。"

	case strings.Contains(system, "REVIEWER_ROLE"):
		n := st.reviewCalls.Add(1)
		if n == 1 {
			return `{"approved":false,"comments":"缺少空结果与 cursor 边界定义"}`
		}
		return `{"approved":true,"comments":"Spec 完整清晰，通过评审"}`

	case strings.Contains(system, "ALWAYS_REJECT_ROLE"):
		return `{"approved":false,"comments":"依然缺少细节"}`

	case strings.Contains(system, "DEV_PLAN_ROLE"):
		return "# Dev Plan\n\nImplement cmd/app.go according to spec."

	case strings.Contains(system, "TEST_PLAN_ROLE"):
		return "# Test Plan\n\nImplement tests/app_test.go according to spec."

	default:
		return "ok"
	}
}

func readFixtureWithURL(t *testing.T, name, mockURL string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return []byte(strings.ReplaceAll(string(b), "__MOCK_LLM_URL__", mockURL))
}

func pollRunStatus(t *testing.T, srv *harness.ServerInstance, token string, runID int64, wantStatuses ...string) runDTO {
	t.Helper()
	want := make(map[string]bool, len(wantStatuses))
	for _, s := range wantStatuses {
		want[s] = true
	}
	deadline := time.Now().Add(20 * time.Second)
	var last runDTO
	for time.Now().Before(deadline) {
		st, _, raw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", runID), token, nil)
		if st != http.StatusOK {
			t.Fatalf("poll run %d got %d: %s", runID, st, string(raw))
		}
		var env apiEnvelope[runDTO]
		harness.MustDecodeJSON(t, raw, &env)
		last = env.Data
		if want[last.Status] {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("run %d did not reach %v within timeout, last=%+v", runID, wantStatuses, last)
	return last
}

func findStep(t *testing.T, r runDTO, key string) stepRunDTO {
	t.Helper()
	for _, s := range r.Steps {
		if s.StepKey == key {
			return s
		}
	}
	t.Fatalf("step %q not found in run %+v", key, r)
	return stepRunDTO{}
}

func TestSpec003_B1_B2_E1_StaticValidation(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "architect")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixtureWithURL(t, "create_draft.json", ""))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	for _, tc := range []struct {
		name    string
		spec    string
		fixture string
	}{
		{name: "plaintext_api_key", spec: "E1", fixture: "invalid_plaintext_key.json"},
		{name: "parallel_harness_overlap", spec: "E1", fixture: "invalid_parallel_harness_overlap.json"},
		{name: "parallel_harness_missing_paths", spec: "E1", fixture: "invalid_parallel_harness_missing_paths.json"},
		{name: "on_reject_non_chat", spec: "E1", fixture: "invalid_on_reject_non_chat.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _, raw := srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, tc.fixture, ""))
			if st != http.StatusBadRequest {
				t.Fatalf("[%s] expected 400, got %d: %s", tc.spec, st, string(raw))
			}
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, raw, &env)
			if env.Code != 100400 {
				t.Fatalf("[%s] expected 100400, got %d", tc.spec, env.Code)
			}
		})
	}
}

func TestSpec003_B3_B4_B5_B6_B7_B8_B9_B10_E4_EndToEndAIDevWorkflow(t *testing.T) {
	harness.ResetDB(t, "")
	mockState := &mockLLMState{}
	mockLLM := startMockLLMServer(t, mockState)
	defer mockLLM.Close()

	fakeBin, err := filepath.Abs(filepath.Join("testdata", "fake_harness.sh"))
	if err != nil {
		t.Fatalf("abs fake_harness.sh: %v", err)
	}

	workDir := t.TempDir()
	serverEnv := []string{
		"TEST_ANTHROPIC_KEY=" + testAnthropicSecret,
		"TEST_HF_TOKEN=" + testHFSecret,
		"FORGEFLOW_HARNESS_CLAUDE_BIN=" + fakeBin,
		"FORGEFLOW_HARNESS_CODEX_BIN=" + fakeBin,
	}
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkDir: workDir,
		Env:     serverEnv,
	})
	token := srv.SignToken(t, "ai-dev")

	// 创建并激活完整三阶段 AI 研发工作流
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixtureWithURL(t, "create_draft.json", mockLLM.URL))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, "activate_ai_dev_workflow.json", mockLLM.URL))
	if st != http.StatusOK {
		t.Fatalf("activate ai workflow: %d %s", st, string(raw))
	}

	// 触发 Run -> B3 clarify_spec 启动首轮 AI 回复并进入 waiting_input
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"trigger_type":"manual","params":{"deploy_env":"prod"}}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var createdRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &createdRun)
	runID := createdRun.Data.ID

	waiting := pollRunStatus(t, srv, token, runID, "waiting_input")
	if findStep(t, waiting, "clarify_spec").Revision != 1 {
		t.Fatalf("[B3] expected initial revision=1, got %+v", waiting.Steps)
	}

	// B3/B6: 重启服务验证首轮对话历史不丢失
	srv.Stop()
	srv = harness.StartServerWithOptions(t, harness.ServerOptions{WorkDir: workDir, Env: serverEnv})

	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/messages", runID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B6] list messages after restart failed: %d %s", st, string(raw))
	}
	var initMsgs apiEnvelope[chatListDTO]
	harness.MustDecodeJSON(t, raw, &initMsgs)
	if len(initMsgs.Data.Items) != 1 || initMsgs.Data.Items[0].Role != "assistant" {
		t.Fatalf("[B3/B6] expected 1 initial assistant message, got %+v", initMsgs.Data.Items)
	}

	// E4: 未鉴权返回 401，不存在返回 404，对非 chat 节点调用 messages 返回 409
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/messages", runID), "", []byte(`{"content":"hi"}`))
	if st != http.StatusUnauthorized {
		t.Fatalf("[E4] expected 401, got %d", st)
	}
	st, _, _ = srv.DoJSON(t, http.MethodPost, "/api/v1/runs/999999/steps/clarify_spec/messages", token, []byte(`{"content":"hi"}`))
	if st != http.StatusNotFound {
		t.Fatalf("[E4] expected 404, got %d", st)
	}
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/review_spec/messages", runID), token, []byte(`{"content":"hi"}`))
	if st != http.StatusConflict {
		t.Fatalf("[E4] expected 409 on non-chat step, got %d", st)
	}

	// B4: 模拟一次同步 LLM 失败 -> 验证返回 503 且保持 waiting_input，随后重试成功
	mockState.failNextChat.Store(true)
	st, _, failRaw := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/messages", runID), token, []byte(`{"content":"需要支持 cursor 分页"}`))
	if st != http.StatusServiceUnavailable {
		t.Fatalf("[E3/B4] expected 503 on upstream failure, got %d: %s", st, string(failRaw))
	}
	if strings.Contains(string(failRaw), testAnthropicSecret) {
		t.Fatalf("[B10] secret leaked in error response")
	}

	// 重试发送消息 -> AI 提议定稿（ready_to_complete=true + draft_spec）
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/messages", runID), token, []byte(`{"content":"需要支持按项目维度查询历史测试报告，采用 cursor 分页。"}`))
	if st != http.StatusOK {
		t.Fatalf("[B4] send message failed: %d %s", st, string(raw))
	}
	var replyEnv apiEnvelope[chatReplyDTO]
	harness.MustDecodeJSON(t, raw, &replyEnv)
	if !replyEnv.Data.ReadyToComplete || replyEnv.Data.DraftSpec == nil || replyEnv.Data.Revision != 1 {
		t.Fatalf("[B4] expected ready_to_complete=true with draft_spec, got %+v", replyEnv.Data)
	}

	// B5: 首次定稿（空体，采用 draft_spec）-> review_spec 第 1 次评审打回 -> B8 自动 push_back 至 revision=2！
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/confirm", runID), token, []byte(`{}`))
	if st != http.StatusOK {
		t.Fatalf("[B5] confirm rev 1 failed: %d %s", st, string(raw))
	}
	var conf1 apiEnvelope[chatConfirmDTO]
	harness.MustDecodeJSON(t, raw, &conf1)
	if conf1.Data.Status != "succeeded" || conf1.Data.Outputs["spec_path"] != "artifacts/spec.md" {
		t.Fatalf("[B5] unexpected confirm response: %+v", conf1.Data)
	}

	// 等待 review_spec 跑完并自动打回 clarify_spec 回到 waiting_input（revision=2）
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r := pollRunStatus(t, srv, token, runID, "waiting_input", "running")
		cs := findStep(t, r, "clarify_spec")
		if r.Status == "waiting_input" && cs.Status == "waiting_input" && cs.Revision == 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// B6/B8: 校验历史消息完整保留 + 新增 review_feedback 与 AI 追问
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/messages", runID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B6] list messages after push_back: %d %s", st, string(raw))
	}
	var afterPushBack apiEnvelope[chatListDTO]
	harness.MustDecodeJSON(t, raw, &afterPushBack)
	hasFeedback := false
	for _, m := range afterPushBack.Data.Items {
		if m.Role == "review_feedback" && m.Revision == 2 && strings.Contains(m.Content, "cursor 边界") {
			hasFeedback = true
		}
	}
	if !hasFeedback || len(afterPushBack.Data.Items) < 5 {
		t.Fatalf("[B8] expected preserved history + review_feedback + follow-up, got %+v", afterPushBack.Data.Items)
	}

	// B5（优先级 ①）：续聊并传入人工微调后的 spec_content 定稿 -> 第 2 次 review_spec 通过 -> 并行方案 + 双并行 Harness + 汇聚部署测试全链路成功！
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/confirm", runID), token, []byte(`{"spec_content":"# Spec v2\n\n已补充空结果 [] 与 cursor 边界定义。"}`))
	if st != http.StatusOK {
		t.Fatalf("[B5] confirm rev 2 with custom spec_content failed: %d %s", st, string(raw))
	}

	done := pollRunStatus(t, srv, token, runID, "succeeded")
	if done.Outputs["spec"] != "artifacts/spec.md" ||
		done.Outputs["dev_plan"] != "artifacts/dev_plan.md" ||
		done.Outputs["test_plan"] != "artifacts/test_plan.md" ||
		done.Outputs["test_report"] != "artifacts/test_report.json" {
		t.Fatalf("[B7/B9] unexpected final outputs: %+v", done.Outputs)
	}

	// 验证双并行 Harness 的 builtin changed_files 输出与跨协议代理调用（claude -> huggingface）
	codeStep := findStep(t, done, "implement_code")
	testStep := findStep(t, done, "implement_tests")
	if fmt.Sprint(codeStep.Outputs["changed_files"]) != "[cmd/app.go]" ||
		fmt.Sprint(testStep.Outputs["test_files"]) != "[tests/app_test.go]" {
		t.Fatalf("[B9] unexpected harness changed_files: code=%+v test=%+v", codeStep.Outputs, testStep.Outputs)
	}
	if mockState.hfCalls.Load() < 2 {
		t.Fatalf("[B10] expected both claude harnesses to call huggingface upstream via proxy, got %d", mockState.hfCalls.Load())
	}

	// B10: 校验节点日志与产物中均不含真实 API Key
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/implement_code/logs", runID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("get implement_code logs: %d %s", st, string(raw))
	}
	if strings.Contains(string(raw), testHFSecret) || strings.Contains(string(raw), testAnthropicSecret) {
		t.Fatalf("[B10] real secret leaked in harness logs: %s", string(raw))
	}

	// 读取 deploy_and_test 生成的报告文件，验证汇聚成功
	st, _, repBody := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/test_report.json", runID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(repBody), `"passed":true`) {
		t.Fatalf("unexpected test report artifact: %d %s", st, string(repBody))
	}
}

func TestSpec003_E2_E3_E5_E6_E7_ErrorContractsAndFallback(t *testing.T) {
	harness.ResetDB(t, "")
	mockState := &mockLLMState{}
	mockLLM := startMockLLMServer(t, mockState)
	defer mockLLM.Close()

	fakeBin, err := filepath.Abs(filepath.Join("testdata", "fake_harness.sh"))
	if err != nil {
		t.Fatalf("abs fake_harness.sh: %v", err)
	}

	// 故意把 claude 指向不存在路径、codex 指向 fake_harness.sh，验证 B9 fallback 与 E7 越界失败！
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		Env: []string{
			"TEST_ANTHROPIC_KEY=" + testAnthropicSecret,
			"TEST_HF_TOKEN=" + testHFSecret,
			"FORGEFLOW_HARNESS_CLAUDE_BIN=/nonexistent/claude-cli-missing",
			"FORGEFLOW_HARNESS_CODEX_BIN=" + fakeBin,
		},
	})
	token := srv.SignToken(t, "qa-ai")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixtureWithURL(t, "create_draft.json", mockLLM.URL))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	// 1. E2: 运行期 api_key_env 缺失 -> 节点置 failed 且错误脱敏
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, "activate_missing_key.json", mockLLM.URL))
	if st != http.StatusOK {
		t.Fatalf("activate missing key: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger missing key: %d %s", st, string(raw))
	}
	var e2Run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &e2Run)
	e2Done := pollRunStatus(t, srv, token, e2Run.Data.ID, "failed")
	if findStep(t, e2Done, "agent_missing_key").Status != "failed" {
		t.Fatalf("[E2] expected agent_missing_key failed, got %+v", e2Done.Steps)
	}

	// 2. E5: agent output_format=json 返回非 JSON，重试耗尽后 failed
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, "activate_invalid_json_agent.json", mockLLM.URL))
	if st != http.StatusOK {
		t.Fatalf("activate invalid json agent: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger invalid json agent: %d %s", st, string(raw))
	}
	var e5Run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &e5Run)
	e5Done := pollRunStatus(t, srv, token, e5Run.Data.ID, "failed")
	badJSONStep := findStep(t, e5Done, "bad_json_agent")
	if badJSONStep.Status != "failed" || badJSONStep.Attempt != 2 {
		t.Fatalf("[E5] expected bad_json_agent failed after 2 attempts, got %+v", badJSONStep)
	}

	// 3. E6 + B5 优先级③（无 draft_spec 直接 confirm 调模型汇总）+ E3（confirm 调模型失败回退 waiting_input）
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, "activate_max_revisions.json", mockLLM.URL))
	if st != http.StatusOK {
		t.Fatalf("activate max_revisions: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger max_revisions: %d %s", st, string(raw))
	}
	var e6Run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &e6Run)
	pollRunStatus(t, srv, token, e6Run.Data.ID, "waiting_input")

	// E3: confirm 需调模型但上游失败 -> 返回 503 且保持 waiting_input
	mockState.failNextChat.Store(true)
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/confirm", e6Run.Data.ID), token, []byte(`{}`))
	if st != http.StatusServiceUnavailable {
		t.Fatalf("[E3] expected 503 when confirm model call fails, got %d", st)
	}

	// 再次 confirm（rev 1，无 draft_spec，自动调用模型汇总）-> 被打回至 rev 2
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/confirm", e6Run.Data.ID), token, []byte(`{}`))
	if st != http.StatusOK {
		t.Fatalf("[B5] confirm priority #3 failed: %d %s", st, string(raw))
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r := pollRunStatus(t, srv, token, e6Run.Data.ID, "waiting_input", "running")
		if r.Status == "waiting_input" && findStep(t, r, "clarify_spec").Revision == 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 第 2 次定稿（rev 2 == max_revisions 2）-> 评审再拒 -> 触发 E6 max_revisions_exceeded 阻断下游！
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_spec/confirm", e6Run.Data.ID), token, []byte(`{"spec_content":"# Spec rev 2"}`))
	if st != http.StatusOK {
		t.Fatalf("confirm rev 2 failed: %d %s", st, string(raw))
	}
	e6Done := pollRunStatus(t, srv, token, e6Run.Data.ID, "failed")
	revStep := findStep(t, e6Done, "review_spec")
	if revStep.Status != "failed" || revStep.ErrorMessage == nil || !strings.Contains(*revStep.ErrorMessage, "max_revisions_exceeded") {
		t.Fatalf("[E6] expected review_spec failed with max_revisions_exceeded, got %+v", revStep)
	}
	if findStep(t, e6Done, "blocked_downstream").Status != "skipped" {
		t.Fatalf("[E6] expected blocked_downstream skipped, got %+v", e6Done.Steps)
	}

	// 4. B9 fallback 成功 + E7 write_paths 越界失败（且越界文件不污染主工作区）
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, "activate_harness_fallback_and_oob.json", mockLLM.URL))
	if st != http.StatusOK {
		t.Fatalf("activate harness fallback/oob: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger harness fallback/oob: %d %s", st, string(raw))
	}
	var e7Run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &e7Run)
	e7Done := pollRunStatus(t, srv, token, e7Run.Data.ID, "failed")
	if findStep(t, e7Done, "fallback_ok").Status != "succeeded" {
		t.Fatalf("[B9] expected fallback_ok succeeded via codex fallback, got %+v", e7Done.Steps)
	}
	if findStep(t, e7Done, "out_of_bounds").Status != "failed" {
		t.Fatalf("[E7] expected out_of_bounds failed on write_paths violation, got %+v", e7Done.Steps)
	}
	// 验证越界文件 forbidden/escape.txt 没有污染主工作区（读取返回 404）
	st, _, _ = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/forbidden/escape.txt", e7Run.Data.ID), token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[E7] out-of-bounds file must not be synced to workspace, got status %d", st)
	}
}

func TestSpec003_B11_B12_DualModeAssistantAndCLIAgent(t *testing.T) {
	harness.ResetDB(t, "")

	const assistantSecret = "sk-dual-mode-secret-4321"
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-dual",
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": `{"reply":"需求已明确","ready_to_complete":true,"draft_spec":"# Assistant Draft Spec\n- Dual mode works"}`,
					},
					"finish_reason": "stop",
				},
			},
		})
	}))
	defer mockLLM.Close()

	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "architect")

	// 1. Create a Skill
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/skills", token, []byte(`{
		"key":"dual-skill",
		"name":"双模式规范",
		"content":"# Dual Skill\nVerify workspace injection."
	}`))
	if st != http.StatusCreated {
		t.Fatalf("create skill: %d %s", st, string(raw))
	}

	// 2. Enroll a Worker with claude CLI
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"b11"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	enrollBody, _ := json.Marshal(map[string]any{
		"enroll_token": et.Data.Token,
		"name":         "cli-agent-worker",
		"labels":       []string{"mac"},
		"work_root":    "/tmp/ff-b11-work",
		"runtimes":     []map[string]any{{"cli_type": "claude", "binary_path": "/usr/bin/claude", "version": "1.2.0", "available": true}},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll worker: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	// 3. Create an Independent CLI Agent (Spec 004) & an AI Assistant (Spec 006)
	cliAgentBody, _ := json.Marshal(map[string]any{
		"key":              "worker-claude-coder",
		"name":             "Worker Claude Coder",
		"pinned_worker_id": enrolled.Data.WorkerID,
		"cli_type":         "claude",
		"skill_keys":       []string{"dual-skill"},
		"agents_md":        "# AGENTS.md\nAlways verify skills.",
		"system_prompt":    "Implement cleanly.",
		"permission_mode":  "write_paths",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, cliAgentBody)
	if st != http.StatusCreated {
		t.Fatalf("create cli agent: %d %s", st, string(raw))
	}

	assistantBody, _ := json.Marshal(map[string]any{
		"key":           "platform-req-helper",
		"name":          "平台需求小助手",
		"provider":      "openai_compatible",
		"base_url":      mockLLM.URL + "/v1",
		"model":         "gpt-4o-mini",
		"api_key":       assistantSecret,
		"system_prompt": "你是平台需求小助手。",
		"skill_keys":    []string{"dual-skill"},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistants", token, assistantBody)
	if st != http.StatusCreated {
		t.Fatalf("create assistant: %d %s", st, string(raw))
	}

	// 4. B11 static check: workflow using agent_ref WITHOUT worker_id must fail activation with 400
	draftWF, _ := json.Marshal(map[string]any{
		"key":        "dual-mode-wf",
		"name":       "Dual Mode AI Workflow",
		"definition": map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, draftWF)
	if st != http.StatusCreated {
		t.Fatalf("create draft wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	badAct, _ := json.Marshal(map[string]any{
		"name":   "Dual Mode AI Workflow",
		"status": "active",
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{
					"key":  "code_step",
					"name": "CLI Code",
					"type": "agent",
					"with": map[string]any{"agent_ref": "worker-claude-coder", "prompt": "write code"},
				},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, badAct)
	if st != http.StatusBadRequest {
		t.Fatalf("[B11] agent_ref without bound worker_id expected 400, got %d body=%s", st, string(raw))
	}

	// 5. Activate valid dual-mode workflow: chat(assistant_ref) -> agent(agent_ref) -> agent(agent_ref repeated!)
	validAct, _ := json.Marshal(map[string]any{
		"name":           "Dual Mode AI Workflow",
		"status":         "active",
		"worker_id":      enrolled.Data.WorkerID,
		"workspace_path": "/tmp/dual-repo",
		"workspace_mode": "isolated_copy",
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{
					"key":  "clarify",
					"name": "需求澄清（平台小助手）",
					"type": "chat",
					"with": map[string]any{
						"assistant_ref": "platform-req-helper",
						"output_file":   "artifacts/spec.md",
					},
					"outputs": map[string]any{
						"spec_path": map[string]any{"from": "file", "path": "artifacts/spec.md"},
					},
				},
				{
					"key":        "cli_step_1",
					"name":       "CLI 执行 1",
					"type":       "agent",
					"depends_on": []string{"clarify"},
					"with": map[string]any{
						"agent_ref": "worker-claude-coder",
						"prompt":    "Review the spec",
					},
				},
				{
					"key":        "cli_step_2",
					"name":       "CLI 执行 2（复用同一 Agent）",
					"type":       "agent",
					"depends_on": []string{"cli_step_1"},
					"with": map[string]any{
						"agent_ref": "worker-claude-coder",
						"prompt":    "Implement the spec",
					},
				},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, validAct)
	if st != http.StatusOK {
		t.Fatalf("[B11] activate dual-mode workflow expected 200, got %d body=%s", st, string(raw))
	}

	// Trigger Run
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("[B11] trigger dual-mode run expected 201, got %d body=%s", st, string(raw))
	}
	if strings.Contains(string(raw), assistantSecret) {
		t.Fatalf("[B11] plaintext assistant api_key leaked in trigger run response!")
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	// B12: chat step with assistant_ref enters waiting_input automatically via Server LLM
	pollRunStatus(t, srv, token, run.Data.ID, "waiting_input")

	// Confirm chat step -> unlocks cli_step_1 dispatched to Worker!
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run.Data.ID), token, []byte(`{}`))
	if st != http.StatusOK {
		t.Fatalf("[B12] confirm assistant_ref chat step expected 200, got %d body=%s", st, string(raw))
	}

	// Worker polls cli_step_1 and receives materialized Skills & AGENTS.md!
	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	for _, expectedStep := range []string{"cli_step_1", "cli_step_2"} {
		st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
		if st != http.StatusOK {
			t.Fatalf("[B12] poll %s expected 200, got %d body=%s", expectedStep, st, string(raw))
		}
		var pr struct {
			Data struct {
				Task *struct {
					ID           int64  `json:"id"`
					LeaseID      string `json:"lease_id"`
					StepKey      string `json:"step_key"`
					AgentProfile *struct {
						Key      string `json:"key"`
						CLIType  string `json:"cli_type"`
						AgentsMD string `json:"agents_md"`
						Skills   []struct {
							Key     string `json:"key"`
							Content string `json:"content"`
						} `json:"skills"`
					} `json:"agent_profile"`
				} `json:"task"`
			} `json:"data"`
		}
		harness.MustDecodeJSON(t, raw, &pr)
		if pr.Data.Task == nil || pr.Data.Task.StepKey != expectedStep {
			t.Fatalf("[B12] expected polled task %s, got %s", expectedStep, string(raw))
		}
		if pr.Data.Task.AgentProfile == nil || pr.Data.Task.AgentProfile.CLIType != "claude" ||
			!strings.Contains(pr.Data.Task.AgentProfile.AgentsMD, "AGENTS.md") ||
			len(pr.Data.Task.AgentProfile.Skills) != 1 || pr.Data.Task.AgentProfile.Skills[0].Key != "dual-skill" {
			t.Fatalf("[B12] expected materialized agent profile with skills and agents_md, got %s", string(raw))
		}
		compPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, pr.Data.Task.ID)
		st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"output_text":"ok"}`, pr.Data.Task.LeaseID)))
		if st != http.StatusOK {
			t.Fatalf("[B12] complete %s expected 200, got %d body=%s", expectedStep, st, string(raw))
		}
	}

	done := pollRunStatus(t, srv, token, run.Data.ID, "succeeded")
	if findStep(t, done, "cli_step_2").Status != "succeeded" {
		t.Fatalf("[B12] expected cli_step_2 succeeded, got %+v", done.Steps)
	}
}

// TestSpec003_B5_B8_R13_R14_StaleDraftAndFailOnRejectGate 验证新需求追问后不误定稿旧草案（R13）及独立门禁 fail_on_reject 阻断下游（R14）。
func TestSpec003_B5_B8_R13_R14_StaleDraftAndFailOnRejectGate(t *testing.T) {
	harness.ResetDB(t, "")
	var turnCount int
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turnCount++
		w.Header().Set("Content-Type", "application/json")
		switch turnCount {
		case 1:
			// Initial chat turn produces a v1 draft
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]string{
					"role":    "assistant",
					"content": `{"assistant_message":"初版草案","ready_to_complete":true,"draft_spec":"# Old Draft v1"}`,
				}}},
			})
		case 2:
			// Follow-up turn adds requirement and returns NO draft (ready_to_complete=false)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]string{
					"role":    "assistant",
					"content": `{"assistant_message":"收到补充要求，继续细化","ready_to_complete":false}`,
				}}},
			})
		case 3:
			// Confirm must invoke LLM full-history summary instead of grabbing stale "# Old Draft v1"!
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]string{
					"role":    "assistant",
					"content": "# Summarized Spec With New Audit Requirement",
				}}},
			})
		default:
			// Standalone review gate rejects with approved=false -> must fail and block downstream!
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]string{
					"role":    "assistant",
					"content": `{"approved":false,"comments":"missing rollback strategy"}`,
				}}},
			})
		}
	}))
	defer mockLLM.Close()

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		Env: []string{"TEST_LLM_KEY=sk-r13-r14"},
	})
	token := srv.SignToken(t, "admin")

	def := map[string]any{
		"schema_version": "v1",
		"models": map[string]any{
			"m1": map[string]any{
				"provider":    "openai_compatible",
				"model":       "gpt-4o-mini",
				"base_url":    mockLLM.URL + "/v1",
				"api_key_env": "TEST_LLM_KEY",
			},
		},
		"steps": []map[string]any{
			{
				"key":  "clarify",
				"name": "Clarify",
				"type": "chat",
				"with": map[string]any{
					"model_ref":     "m1",
					"system_prompt": "Clarify spec",
					"output_file":   "artifacts/spec.md",
				},
				"outputs": map[string]any{
					"spec": map[string]any{"from": "file", "path": "artifacts/spec.md"},
				},
			},
			{
				"key":        "review_gate",
				"name":       "Standalone Review Gate",
				"type":       "agent",
				"depends_on": []string{"clarify"},
				"with": map[string]any{
					"model_ref":      "m1",
					"system_prompt":  "Review spec",
					"input_files":    []string{"artifacts/spec.md"},
					"output_format":  "json",
					"fail_on_reject": true,
				},
				"outputs": map[string]any{
					"approved": map[string]any{"from": "json", "path": "$.approved"},
					"comments": map[string]any{"from": "json", "path": "$.comments"},
				},
			},
			{
				"key":        "deploy",
				"name":       "Deploy",
				"type":       "command",
				"depends_on": []string{"review_gate"},
				"with":       map[string]any{"cmd": "echo must-not-deploy"},
			},
		},
	}

	wfBody, _ := json.Marshal(map[string]any{"name": "R13 R14 WF", "definition": def})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{"name": "R13 R14 WF", "status": "active", "definition": def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	pollRunStatus(t, srv, token, run.Data.ID, "waiting_input")

	// Send follow-up requirement (turn 2 returns no draft)
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/messages", run.Data.ID), token, []byte(`{"content":"请补充审计日志需求"}`))
	if st != http.StatusOK {
		t.Fatalf("send follow-up: %d %s", st, string(raw))
	}

	// Empty confirm MUST summarize full history (turn 3), NOT write stale "# Old Draft v1"
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run.Data.ID), token, []byte(`{}`))
	if st != http.StatusOK {
		t.Fatalf("confirm: %d %s", st, string(raw))
	}

	// R14: review_gate rejects with approved=false -> Run fails and deploy remains pending (blocked!)
	done := pollRunStatus(t, srv, token, run.Data.ID, "failed")
	if findStep(t, done, "review_gate").Status != "failed" {
		t.Fatalf("[R14] expected review_gate failed, got %+v", done.Steps)
	}
	if deployStep := findStep(t, done, "deploy"); deployStep.Status != "skipped" || deployStep.Attempt != 0 {
		t.Fatalf("[R14] expected deploy blocked (skipped, attempt=0), got %+v", deployStep)
	}

	// R13: Verify written artifact contains summarized spec, NOT stale v1 draft
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/spec.md", run.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), "New Audit Requirement") || strings.Contains(string(raw), "Old Draft v1") {
		t.Fatalf("[R13] expected fresh summarized spec, got %d %q", st, string(raw))
	}
}

func TestSpec003_B8_F03_PushBackWithParallelStepDoesNotDeadlock(t *testing.T) {
	harness.ResetDB(t, "")
	ws := t.TempDir()

	var reviewCalls int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		allText := ""
		for _, m := range body.Messages {
			allText += m.Role + ":" + m.Content + "\n"
		}
		var content string
		switch {
		case strings.Contains(allText, "ReviewParallelSpec"):
			c := atomic.AddInt32(&reviewCalls, 1)
			if c == 1 {
				content = `{"approved":false,"comments":"need revision 2"}`
			} else {
				content = `{"approved":true,"comments":"looks good now"}`
			}
		default:
			content = `{"assistant_message":"Draft ready","ready_to_complete":true,"draft_spec":"# Parallel Spec"}`
		}
		w.Header().Set("Content-Type", "application/json")
		resp, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
		})
		_, _ = w.Write(resp)
	}))
	defer mockLLM.Close()

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		Env: []string{"TEST_LLM_KEY=test-f03-key"},
	})
	token := srv.SignToken(t, "admin")

	// clarify -> parallel(review [on_reject: clarify], slow_cmd [sleeps 3s before writing marker])
	def := map[string]any{
		"schema_version": "v1",
		"workspace":      ws,
		"models": map[string]any{
			"m1": map[string]any{
				"provider":    "openai_compatible",
				"model":       "gpt-4o-mini",
				"base_url":    mockLLM.URL + "/v1",
				"api_key_env": "TEST_LLM_KEY",
			},
		},
		"steps": []map[string]any{
			{
				"key":  "clarify",
				"name": "Clarify",
				"type": "chat",
				"with": map[string]any{
					"model_ref":     "m1",
					"system_prompt": "Clarify",
					"output_file":   "artifacts/spec.md",
				},
				"outputs": map[string]any{
					"spec": map[string]any{"from": "file", "path": "artifacts/spec.md"},
				},
			},
			{
				"key":        "review",
				"name":       "Review",
				"type":       "agent",
				"depends_on": []string{"clarify"},
				"with": map[string]any{
					"model_ref":     "m1",
					"system_prompt": "Review",
					"prompt":        "ReviewParallelSpec",
					"input_files":   []string{"artifacts/spec.md"},
					"output_format": "json",
					"on_reject":     map[string]any{"target_step_key": "clarify", "max_revisions": 3},
				},
				"outputs": map[string]any{
					"approved": map[string]any{"from": "json", "path": "$.approved"},
					"comments": map[string]any{"from": "json", "path": "$.comments"},
				},
			},
			{
				"key":        "slow_cmd",
				"name":       "Slow Parallel Step",
				"type":       "command",
				"depends_on": []string{"clarify"},
				"with": map[string]any{
					// rev 1 sleeps 2s; rev 2 (after push_back) completes fast once rev 1 is cancelled!
					"cmd": "if [ ! -f rev1_started ]; then touch rev1_started; sleep 2; echo slow-rev1; else echo fast-rev2; fi",
				},
			},
		},
	}

	wfBody, _ := json.Marshal(map[string]any{"name": "F03 PushBack Parallel WF", "definition": def})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{"name": "F03 PushBack Parallel WF", "status": "active", "definition": def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	// Rev 1: wait for clarify -> confirm -> review rejects while slow_cmd (rev 1) is sleeping
	pollRunStatus(t, srv, token, run.Data.ID, "waiting_input")
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run.Data.ID), token, []byte(`{"spec_content":"# Spec rev 1"}`))
	if st != http.StatusOK {
		t.Fatalf("confirm rev 1: %d %s", st, string(raw))
	}

	// Wait for push_back to reset clarify to waiting_input (revision 2)
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", run.Data.ID), token, nil)
		if st == http.StatusOK {
			var detail apiEnvelope[runDTO]
			harness.MustDecodeJSON(t, raw, &detail)
			clarify := findStep(t, detail.Data, "clarify")
			if clarify.Revision == 2 && clarify.Status == "waiting_input" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("[F03] timed out waiting for clarify revision=2 waiting_input")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Immediately confirm rev 2 -> review approves & slow_cmd (rev 2) MUST start and succeed without deadlocking!
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run.Data.ID), token, []byte(`{"spec_content":"# Spec rev 2"}`))
	if st != http.StatusOK {
		t.Fatalf("confirm rev 2: %d %s", st, string(raw))
	}

	done := pollRunStatus(t, srv, token, run.Data.ID, "succeeded")
	slow := findStep(t, done, "slow_cmd")
	if slow.Status != "succeeded" || slow.Revision != 2 {
		t.Fatalf("[F03] expected slow_cmd revision=2 succeeded, got %+v", slow)
	}
}

func TestSpec003_B4_B5_F09_WorkflowSyncChatNotCutByShortGlobalTimeout(t *testing.T) {
	harness.ResetDB(t, "")
	ws := t.TempDir()

	var calls int32
	slowLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n >= 2 {
			// Delay sync /messages and /confirm calls beyond the 1s global timeout
			time.Sleep(1500 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		var content string
		switch n {
		case 1:
			content = `{"assistant_message":"initial prompt","ready_to_complete":false}`
		case 2:
			content = `{"assistant_message":"delayed reply ok","ready_to_complete":false}`
		default:
			content = "# Final Spec From Slow Confirm"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": content}}},
		})
	}))
	defer slowLLM.Close()

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		Env:               []string{"TEST_LLM_KEY=sk-f09-wf"},
		RequestTimeoutSec: 1,
		WriteTimeoutSec:   1,
	})
	token := srv.SignToken(t, "admin")

	def := map[string]any{
		"schema_version": "v1",
		"workspace":      ws,
		"models": map[string]any{
			"m1": map[string]any{
				"provider":    "openai_compatible",
				"model":       "gpt-4o-mini",
				"base_url":    slowLLM.URL + "/v1",
				"api_key_env": "TEST_LLM_KEY",
			},
		},
		"steps": []map[string]any{
			{
				"key":  "clarify",
				"name": "Clarify",
				"type": "chat",
				"with": map[string]any{
					"model_ref":     "m1",
					"system_prompt": "Clarify",
					"output_file":   "artifacts/spec.md",
				},
			},
		},
	}

	wfBody, _ := json.Marshal(map[string]any{"name": "F09 Sync Chat WF", "definition": def})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{"name": "F09 Sync Chat WF", "status": "active", "definition": def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	pollRunStatus(t, srv, token, run.Data.ID, "waiting_input")

	// Sync /messages taking 1.5s > 1s global timeout MUST succeed
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/messages", run.Data.ID), token, []byte(`{"content":"please elaborate"}`))
	if st != http.StatusOK || !strings.Contains(string(raw), "delayed reply ok") {
		t.Fatalf("[F09] workflow sync chat /messages cut off by global timeout: %d %s", st, string(raw))
	}

	// Sync /confirm summarizing via LLM taking 1.5s > 1s global timeout MUST succeed
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run.Data.ID), token, []byte(`{}`))
	if st != http.StatusOK {
		t.Fatalf("[F09] workflow sync chat /confirm cut off by global timeout: %d %s", st, string(raw))
	}
	pollRunStatus(t, srv, token, run.Data.ID, "succeeded")
}

func TestSpec003_B8_E5_R50_R51_InvalidReviewBlockedAndIndependentBranchUntouched(t *testing.T) {
	harness.ResetDB(t, "")

	var reviewCalls int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		all := ""
		for _, m := range body.Messages {
			all += m.Content + "\n"
		}
		w.Header().Set("Content-Type", "application/json")
		var content string
		switch {
		case strings.Contains(all, "StringFalseReview"):
			// R51: Non-boolean string "false" MUST NOT pass review gate!
			content = `{"approved":"false","comments":"string false must fail"}`
		case strings.Contains(all, "PushBackReview"):
			if atomic.AddInt32(&reviewCalls, 1) == 1 {
				content = `{"approved":false,"comments":"push back only chat branch"}`
			} else {
				content = `{"approved":true,"comments":"ok"}`
			}
		default:
			content = `{"assistant_message":"draft ready","ready_to_complete":true,"draft_spec":"# Spec"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": content}}},
		})
	}))
	defer mockLLM.Close()

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		Env: []string{"TEST_LLM_KEY=sk-r50-r51"},
	})
	token := srv.SignToken(t, "admin")

	// Enroll remote worker
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"r50"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	regBody, _ := json.Marshal(map[string]any{"enroll_token": et.Data.Token, "name": "r50-worker", "work_root": "/tmp/ff-r50-work", "runtimes": []map[string]any{}})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", regBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll worker: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	// Part 1 (R51): on_reject review returning string "false" MUST fail and NEVER dispatch downstream deploy!
	r51Def := map[string]any{
		"schema_version": "v1",
		"models": map[string]any{
			"m1": map[string]any{"provider": "openai_compatible", "model": "gpt-4o-mini", "base_url": mockLLM.URL + "/v1", "api_key_env": "TEST_LLM_KEY"},
		},
		"steps": []map[string]any{
			{
				"key": "clarify", "name": "Clarify", "type": "chat",
				"with":    map[string]any{"model_ref": "m1", "system_prompt": "Clarify", "output_file": "artifacts/spec.md"},
				"outputs": map[string]any{"spec": map[string]any{"from": "file", "path": "artifacts/spec.md"}},
			},
			{
				"key": "review", "name": "Review", "type": "agent", "depends_on": []string{"clarify"},
				"with": map[string]any{
					"model_ref": "m1", "system_prompt": "Review", "prompt": "StringFalseReview",
					"output_format": "json",
					"on_reject":     map[string]any{"target_step_key": "clarify", "max_revisions": 3},
				},
				"outputs": map[string]any{
					"approved": map[string]any{"from": "json", "path": "$.approved"},
					"comments": map[string]any{"from": "json", "path": "$.comments"},
				},
			},
			{
				"key": "deploy", "name": "Deploy", "type": "command", "depends_on": []string{"review"},
				"with": map[string]any{"cmd": "echo must-not-run"},
			},
		},
	}
	wf1Body, _ := json.Marshal(map[string]any{"name": "R51 NonBool Review WF", "worker_id": enrolled.Data.WorkerID, "workspace_path": t.TempDir(), "definition": r51Def})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wf1Body)
	if st != http.StatusCreated {
		t.Fatalf("create r51 wf: %d %s", st, string(raw))
	}
	var wf1 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf1)
	act1Body, _ := json.Marshal(map[string]any{"name": "R51 NonBool Review WF", "status": "active", "worker_id": enrolled.Data.WorkerID, "workspace_path": t.TempDir(), "definition": r51Def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf1.Data.ID), token, act1Body)
	if st != http.StatusOK {
		t.Fatalf("activate r51 wf: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf1.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("run r51: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)

	pollRunStatus(t, srv, token, run1.Data.ID, "waiting_input")
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run1.Data.ID), token, []byte(`{"spec_content":"# Spec"}`))
	if st != http.StatusOK {
		t.Fatalf("confirm r51: %d %s", st, string(raw))
	}
	done1 := pollRunStatus(t, srv, token, run1.Data.ID, "failed")
	if findStep(t, done1, "review").Status != "failed" {
		t.Fatalf("[R51] expected review failed on string 'false', got %+v", done1.Steps)
	}
	if dep := findStep(t, done1, "deploy"); dep.Status != "skipped" || dep.Attempt != 0 {
		t.Fatalf("[R51] expected downstream deploy skipped (attempt=0), got %+v", dep)
	}

	// Part 2 (R50): Independent parallel worker command MUST NOT be cancelled when review pushes back clarify!
	r50Def := map[string]any{
		"schema_version": "v1",
		"models": map[string]any{
			"m1": map[string]any{"provider": "openai_compatible", "model": "gpt-4o-mini", "base_url": mockLLM.URL + "/v1", "api_key_env": "TEST_LLM_KEY"},
		},
		"steps": []map[string]any{
			{
				"key": "independent_cmd", "name": "Independent", "type": "command",
				"with": map[string]any{"cmd": "echo independent"},
			},
			{
				"key": "clarify", "name": "Clarify", "type": "chat",
				"with": map[string]any{"model_ref": "m1", "system_prompt": "Clarify", "output_file": "artifacts/spec.md"},
			},
			{
				"key": "review", "name": "Review", "type": "agent", "depends_on": []string{"clarify"},
				"with": map[string]any{
					"model_ref": "m1", "system_prompt": "Review", "prompt": "PushBackReview",
					"output_format": "json",
					"on_reject":     map[string]any{"target_step_key": "clarify", "max_revisions": 3},
				},
				"outputs": map[string]any{
					"approved": map[string]any{"from": "json", "path": "$.approved"},
					"comments": map[string]any{"from": "json", "path": "$.comments"},
				},
			},
		},
	}
	wf2Body, _ := json.Marshal(map[string]any{"name": "R50 Independent Branch WF", "worker_id": enrolled.Data.WorkerID, "workspace_path": t.TempDir(), "definition": r50Def})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wf2Body)
	if st != http.StatusCreated {
		t.Fatalf("create r50 wf: %d %s", st, string(raw))
	}
	var wf2 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf2)
	act2Body, _ := json.Marshal(map[string]any{"name": "R50 Independent Branch WF", "status": "active", "worker_id": enrolled.Data.WorkerID, "workspace_path": t.TempDir(), "definition": r50Def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf2.Data.ID), token, act2Body)
	if st != http.StatusOK {
		t.Fatalf("activate r50 wf: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf2.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("run r50: %d %s", st, string(raw))
	}
	var run2 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run2)

	// Worker claims independent_cmd task
	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll independent_cmd: %d %s", st, string(raw))
	}
	var indPoll struct {
		Data struct {
			Task *struct {
				ID      int64  `json:"id"`
				LeaseID string `json:"lease_id"`
				StepKey string `json:"step_key"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &indPoll)
	if indPoll.Data.Task == nil || indPoll.Data.Task.StepKey != "independent_cmd" {
		t.Fatalf("expected independent_cmd task, got %s", string(raw))
	}

	// Wait for clarify to enter waiting_input, then confirm rev 1 -> review pushes back clarify to rev 2
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", run2.Data.ID), token, nil)
		if st == http.StatusOK {
			var d apiEnvelope[runDTO]
			harness.MustDecodeJSON(t, raw, &d)
			if findStep(t, d.Data, "clarify").Status == "waiting_input" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for clarify waiting_input")
		}
		time.Sleep(50 * time.Millisecond)
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run2.Data.ID), token, []byte(`{"spec_content":"# Rev 1"}`))
	if st != http.StatusOK {
		t.Fatalf("confirm r50 rev1: %d %s", st, string(raw))
	}

	// Wait for clarify to be pushed back to revision=2
	deadline = time.Now().Add(10 * time.Second)
	for {
		st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", run2.Data.ID), token, nil)
		if st == http.StatusOK {
			var d apiEnvelope[runDTO]
			harness.MustDecodeJSON(t, raw, &d)
			if c := findStep(t, d.Data, "clarify"); c.Revision == 2 && c.Status == "waiting_input" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for clarify rev 2")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// R50: Verify independent_cmd worker task is STILL "running" (NOT cancelled by push_back!)
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/status", enrolled.Data.WorkerID, indPoll.Data.Task.ID), enrolled.Data.WorkerToken, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"status":"running"`) {
		t.Fatalf("[R50] push_back cancelled unrelated parallel worker task! status=%d body=%s", st, string(raw))
	}

	// Complete independent_cmd and confirm rev 2 -> entire run succeeds!
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, indPoll.Data.Task.ID), enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"stdout":"ind-ok"}`, indPoll.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete independent_cmd: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify/confirm", run2.Data.ID), token, []byte(`{"spec_content":"# Rev 2"}`))
	if st != http.StatusOK {
		t.Fatalf("confirm r50 rev2: %d %s", st, string(raw))
	}
	done2 := pollRunStatus(t, srv, token, run2.Data.ID, "succeeded")
	if ind := findStep(t, done2, "independent_cmd"); ind.Status != "succeeded" || ind.Attempt != 1 {
		t.Fatalf("[R50] expected independent_cmd succeeded once (attempt=1), got %+v", ind)
	}
}

// TestSpec003_B1_B2_E1_ProtectedAPIKeyEnvAndSSRFBaseURLRejected 验证工作流模型配置禁止读取平台敏感环境变量及云元数据/非 http(s) SSRF 地址。
func TestSpec003_B1_B2_E1_ProtectedAPIKeyEnvAndSSRFBaseURLRejected(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(`{"name":"SSRF Guard WF","definition":{}}`))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	badCases := []struct {
		name  string
		model map[string]any
	}{
		{
			name:  "protected_jwt_secret_env",
			model: map[string]any{"provider": "openai_compatible", "model": "gpt-4o", "api_key_env": "FORGEFLOW_JWT_SECRET"},
		},
		{
			name:  "protected_master_key_env",
			model: map[string]any{"provider": "openai_compatible", "model": "gpt-4o", "api_key_env": "FORGEFLOW_MASTER_KEY"},
		},
		{
			name:  "imds_base_url",
			model: map[string]any{"provider": "openai_compatible", "model": "gpt-4o", "base_url": "http://169.254.169.254/latest/meta-data/"},
		},
		{
			name:  "file_scheme_base_url",
			model: map[string]any{"provider": "openai_compatible", "model": "gpt-4o", "base_url": "file:///etc/passwd"},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{
				"name":   "SSRF Guard WF",
				"status": "active",
				"definition": map[string]any{
					"schema_version": "v1",
					"models":         map[string]any{"m1": tc.model},
					"steps": []map[string]any{
						{"key": "s1", "name": "S1", "type": "agent", "with": map[string]any{"model_ref": "m1", "prompt": "hi"}},
					},
				},
			})
			st, _, raw := srv.DoJSON(t, http.MethodPut, wfPath, token, body)
			if st != http.StatusBadRequest {
				t.Fatalf("[%s] expected 400 on activation, got %d body=%s", tc.name, st, string(raw))
			}
		})
	}
}
