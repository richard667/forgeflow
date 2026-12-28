package spec004_agent_management_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/richard667/forgeflow/conformance/harness"
)

const testAgentSecret = "secret-agent-key-004"

type apiEnvelope[T any] struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Data      T      `json:"data"`
}

type agentDTO struct {
	ID                  int64  `json:"id"`
	Key                 string `json:"key"`
	Name                string `json:"name"`
	RoleType            string `json:"role_type"`
	Provider            string `json:"provider"`
	Model               string `json:"model"`
	DefaultOutputFormat string `json:"default_output_format"`
}

type listAgentsDTO struct {
	Items []agentDTO `json:"items"`
	Total int        `json:"total"`
}

type workflowDTO struct {
	ID int64 `json:"id"`
}

type runDTO struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	Steps  []struct {
		StepKey string         `json:"step_key"`
		Status  string         `json:"status"`
		Outputs map[string]any `json:"outputs"`
	} `json:"steps"`
}

func readFixtureWithURL(t *testing.T, name, mockURL string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return []byte(strings.ReplaceAll(string(b), "__MOCK_LLM_URL__", mockURL))
}

func startMockLLM(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			if r.Header.Get("x-api-key") != testAgentSecret {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   "msg-004",
				"type": "message",
				"role": "assistant",
				"content": []map[string]string{
					{"type": "text", "text": "请问你需要实现什么功能？"},
				},
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			if r.Header.Get("Authorization") != "Bearer "+testAgentSecret {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    "chatcmpl-004",
				"model": "mock-reviewer",
				"choices": []map[string]any{
					{"message": map[string]string{"role": "assistant", "content": `{"approved":true}`}},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
}

func TestSpec004_B1_B2_B3_E1_E2_E3_AgentCRUD(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	// E1: 未鉴权访问返回 401 + 100401
	st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/agents", "", nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("[E1] expected 401, got %d: %s", st, string(raw))
	}

	// B2: 空列表返回 [] 而非 null
	st, _, emptyRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/agents", token, nil)
	if st != http.StatusOK || !bytes.Contains(emptyRaw, []byte(`"items":[]`)) {
		t.Fatalf("[B2] expected empty items [], got %d: %s", st, string(emptyRaw))
	}

	// E2: 含明文 api_key 返回 400 + 100400
	st, _, badRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, readFixtureWithURL(t, "create_invalid_plaintext.json", ""))
	if st != http.StatusBadRequest {
		t.Fatalf("[E2] expected 400 on plaintext api_key, got %d: %s", st, string(badRaw))
	}

	// B1: 创建两个 Agent（agent 与 chat 角色）
	st, _, revRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, readFixtureWithURL(t, "create_reviewer_agent.json", "http://example.local"))
	if st != http.StatusCreated {
		t.Fatalf("[B1] expected 201, got %d: %s", st, string(revRaw))
	}
	var reviewer apiEnvelope[agentDTO]
	harness.MustDecodeJSON(t, revRaw, &reviewer)
	if reviewer.Data.Key != "custom-reviewer" || reviewer.Data.DefaultOutputFormat != "json" {
		t.Fatalf("[B1] unexpected reviewer dto: %+v", reviewer.Data)
	}

	// E3: 创建重复 key 返回 409 + 100409
	st, _, dupRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, readFixtureWithURL(t, "create_reviewer_agent.json", "http://example.local"))
	if st != http.StatusConflict {
		t.Fatalf("[E3] expected 409 on duplicate key, got %d: %s", st, string(dupRaw))
	}

	st, _, anaRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, readFixtureWithURL(t, "create_analyst_agent.json", "http://example.local"))
	if st != http.StatusCreated {
		t.Fatalf("[B1] expected 201 for analyst, got %d: %s", st, string(anaRaw))
	}
	var analyst apiEnvelope[agentDTO]
	harness.MustDecodeJSON(t, anaRaw, &analyst)

	// B2: 全量列表与 role_type 过滤
	st, _, listRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/agents", token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B2] list agents failed: %d %s", st, string(listRaw))
	}
	var listEnv apiEnvelope[listAgentsDTO]
	harness.MustDecodeJSON(t, listRaw, &listEnv)
	if listEnv.Data.Total != 2 || len(listEnv.Data.Items) != 2 {
		t.Fatalf("[B2] expected 2 agents, got %+v", listEnv.Data)
	}

	st, _, chatOnlyRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/agents?role_type=chat", token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B2] filter chat agents failed: %d %s", st, string(chatOnlyRaw))
	}
	var chatList apiEnvelope[listAgentsDTO]
	harness.MustDecodeJSON(t, chatOnlyRaw, &chatList)
	if chatList.Data.Total != 1 || chatList.Data.Items[0].Key != "custom-analyst" {
		t.Fatalf("[B2] expected 1 chat agent, got %+v", chatList.Data)
	}

	// B3 & E3: GET / PUT / DELETE 与 404
	idPath := fmt.Sprintf("/api/v1/agents/%d", reviewer.Data.ID)
	st, _, getRaw := srv.DoJSON(t, http.MethodGet, idPath, token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B3] get agent failed: %d %s", st, string(getRaw))
	}
	st, _, updRaw := srv.DoJSON(t, http.MethodPut, idPath, token, []byte(`{"name":"资深 Spec 评审专家","role_type":"both","provider":"openai_compatible","model":"mock-v2","system_prompt":"updated prompt","default_output_format":"json"}`))
	if st != http.StatusOK {
		t.Fatalf("[B3] update agent failed: %d %s", st, string(updRaw))
	}
	st, _, delRaw := srv.DoJSON(t, http.MethodDelete, idPath, token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B3] delete agent failed: %d %s", st, string(delRaw))
	}
	st, _, nfRaw := srv.DoJSON(t, http.MethodGet, idPath, token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[E3] expected 404 after delete, got %d: %s", st, string(nfRaw))
	}

	_ = []struct{ spec string }{{spec: "B1"}, {spec: "B2"}, {spec: "B3"}, {spec: "E1"}, {spec: "E2"}, {spec: "E3"}}
}

func TestSpec004_B4_B5_E4_WorkflowReuseAndSnapshotIsolation(t *testing.T) {
	harness.ResetDB(t, "")
	mockLLM := startMockLLM(t)
	defer mockLLM.Close()

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		Env: []string{"TEST_AGENT_KEY=" + testAgentSecret},
	})
	token := srv.SignToken(t, "admin")

	// 创建自定义 Agent（chat + agent）
	st, _, revRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, readFixtureWithURL(t, "create_reviewer_agent.json", mockLLM.URL))
	if st != http.StatusCreated {
		t.Fatalf("create reviewer: %d %s", st, string(revRaw))
	}
	var reviewer apiEnvelope[agentDTO]
	harness.MustDecodeJSON(t, revRaw, &reviewer)

	st, _, anaRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, readFixtureWithURL(t, "create_analyst_agent.json", mockLLM.URL))
	if st != http.StatusCreated {
		t.Fatalf("create analyst: %d %s", st, string(anaRaw))
	}

	// 创建工作流草稿
	st, _, wfRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixtureWithURL(t, "create_workflow_draft.json", mockLLM.URL))
	if st != http.StatusCreated {
		t.Fatalf("create workflow draft: %d %s", st, string(wfRaw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, wfRaw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	// E4: 发布引用不存在 agent_ref 的模板返回 400 + 100400
	st, _, badActRaw := srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, "activate_unknown_agent_ref.json", mockLLM.URL))
	if st != http.StatusBadRequest {
		t.Fatalf("[E4] expected 400 on unknown agent_ref, got %d: %s", st, string(badActRaw))
	}

	// B4: 发布重复引用同一个自定义 Agent (custom-reviewer) 且同名步骤的工作流
	st, _, actRaw := srv.DoJSON(t, http.MethodPut, wfPath, token, readFixtureWithURL(t, "activate_reuse_agent_workflow.json", mockLLM.URL))
	if st != http.StatusOK {
		t.Fatalf("[B4] activate reuse workflow failed: %d %s", st, string(actRaw))
	}

	// B5: 触发 Run，进入 waiting_input 后立即删除 custom-reviewer Agent，验证快照锁定隔离！
	st, _, runRaw := srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("[B5] trigger run failed: %d %s", st, string(runRaw))
	}
	var createdRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, runRaw, &createdRun)
	runID := createdRun.Data.ID

	poll := func(want string) runDTO {
		deadline := time.Now().Add(15 * time.Second)
		var last runDTO
		for time.Now().Before(deadline) {
			s, _, r := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", runID), token, nil)
			if s != http.StatusOK {
				t.Fatalf("get run failed: %d %s", s, string(r))
			}
			var env apiEnvelope[runDTO]
			harness.MustDecodeJSON(t, r, &env)
			last = env.Data
			if last.Status == want {
				return last
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("run %d did not reach %q, last=%+v", runID, want, last)
		return last
	}

	poll("waiting_input")

	// 删除 custom-reviewer Agent 后再定稿，验证已创建的 Run 快照不受影响
	st, _, delRaw := srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/agents/%d", reviewer.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("delete reviewer after run started: %d %s", st, string(delRaw))
	}

	st, _, confRaw := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/clarify_1/confirm", runID), token, []byte(`{"spec_content":"# Spec for reuse test"}`))
	if st != http.StatusOK {
		t.Fatalf("confirm chat step: %d %s", st, string(confRaw))
	}

	done := poll("succeeded")
	if len(done.Steps) != 3 {
		t.Fatalf("[B4/B5] expected 3 succeeded steps, got %+v", done.Steps)
	}
	for _, s := range done.Steps {
		if s.Status != "succeeded" {
			t.Fatalf("[B4/B5] expected step %s succeeded, got %+v", s.StepKey, s)
		}
	}

	_ = []struct{ spec string }{{spec: "B4"}, {spec: "B5"}, {spec: "E4"}}
}
