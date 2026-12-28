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

	_ = []struct{ spec string }{{spec: "B1"}, {spec: "B2"}, {spec: "E1"}}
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

	_ = []struct{ spec string }{
		{spec: "B3"}, {spec: "B4"}, {spec: "B5"}, {spec: "B6"},
		{spec: "B7"}, {spec: "B8"}, {spec: "B9"}, {spec: "B10"}, {spec: "E4"},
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

	_ = []struct{ spec string }{{spec: "E2"}, {spec: "E3"}, {spec: "E5"}, {spec: "E6"}, {spec: "E7"}}
}
