package spec004_agent_management

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/richard667/forgeflow/conformance/harness"
)

type apiEnvelope struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

type enrollTokenResp struct {
	apiEnvelope
	Data struct {
		ID             int64  `json:"id"`
		Token          string `json:"token"`
		ExpiresAt      string `json:"expires_at"`
		InstallCommand string `json:"install_command"`
	} `json:"data"`
}

type runtimeDTO struct {
	CLIType       string `json:"cli_type"`
	BinaryPath    string `json:"binary_path"`
	Version       string `json:"version"`
	Available     bool   `json:"available"`
	CustomCommand string `json:"custom_command,omitempty"`
}

type workerDTO struct {
	ID              int64          `json:"id"`
	Name            string         `json:"name"`
	Status          string         `json:"status"`
	IsBuiltin       bool           `json:"is_builtin"`
	Labels          []string       `json:"labels"`
	HostInfo        map[string]any `json:"host_info"`
	WorkRoot        string         `json:"work_root"`
	Runtimes        []runtimeDTO   `json:"runtimes"`
	LastHeartbeatAt string         `json:"last_heartbeat_at"`
}

type enrollResp struct {
	apiEnvelope
	Data struct {
		WorkerID    int64     `json:"worker_id"`
		WorkerToken string    `json:"worker_token"`
		Worker      workerDTO `json:"worker"`
	} `json:"data"`
}

type workerListResp struct {
	apiEnvelope
	Data struct {
		Items []workerDTO `json:"items"`
		Total int         `json:"total"`
	} `json:"data"`
}

type agentDTO struct {
	ID             int64    `json:"id"`
	Key            string   `json:"key"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	BindingMode    string   `json:"binding_mode"`
	WorkerID       *int64   `json:"worker_id"`
	CLIType        string   `json:"cli_type"`
	NodeLabels     []string `json:"node_labels"`
	SkillKeys      []string `json:"skill_keys"`
	AgentsMD       string   `json:"agents_md"`
	SystemPrompt   string   `json:"system_prompt"`
	PermissionMode string   `json:"permission_mode"`
	ExtraArgs      []string `json:"extra_args"`
}

type agentSingleResp struct {
	apiEnvelope
	Data agentDTO `json:"data"`
}

type agentListResp struct {
	apiEnvelope
	Data struct {
		Items []agentDTO `json:"items"`
		Total int        `json:"total"`
	} `json:"data"`
}

func mustReadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return raw
}

func TestSpec004_E1_Unauthorized(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")

	for _, path := range []string{"/api/v1/workers", "/api/v1/agents"} {
		status, _, raw := srv.DoJSON(t, http.MethodGet, path, "", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("%s expected 401, got %d body=%s", path, status, string(raw))
		}
		var env apiEnvelope
		harness.MustDecodeJSON(t, raw, &env)
		if env.Code != 100401 {
			t.Fatalf("%s expected code 100401, got %d", path, env.Code)
		}
	}
}

func TestSpec004_B1_B2_B3_B4_WorkerEnrollHeartbeatRevoke(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	userToken := srv.SignToken(t, "admin")

	// B1: Generate one-time enrollment token
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", userToken, mustReadFixture(t, "create_enroll_token.json"))
	if status != http.StatusCreated {
		t.Fatalf("create enroll token expected 201, got %d body=%s", status, string(raw))
	}
	var etResp enrollTokenResp
	harness.MustDecodeJSON(t, raw, &etResp)
	if etResp.Data.Token == "" || etResp.Data.InstallCommand == "" {
		t.Fatalf("expected non-empty token and install_command, got %+v", etResp.Data)
	}

	// B2: Enroll worker with discovered CLIs (public endpoint authenticated by one-time token)
	enrollPayload, _ := json.Marshal(map[string]any{
		"enroll_token": etResp.Data.Token,
		"name":         "mac-node-01",
		"labels":       []string{"mac", "arm64"},
		"host_info":    map[string]any{"os": "darwin", "arch": "arm64", "hostname": "mac-dev"},
		"work_root":    "/tmp/worker-runs",
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/opt/homebrew/bin/claude", "version": "1.0.40", "available": true},
			{"cli_type": "codex", "binary_path": "/opt/homebrew/bin/codex", "version": "0.21.0", "available": true},
		},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollPayload)
	if status != http.StatusCreated {
		t.Fatalf("worker enroll expected 201, got %d body=%s", status, string(raw))
	}
	var enrolled enrollResp
	harness.MustDecodeJSON(t, raw, &enrolled)
	if enrolled.Data.WorkerID <= 0 || enrolled.Data.WorkerToken == "" || len(enrolled.Data.Worker.Runtimes) != 2 {
		t.Fatalf("unexpected enroll response: %+v", enrolled.Data)
	}

	// E2: Reusing consumed one-time token must fail with 400
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollPayload)
	if status != http.StatusBadRequest {
		t.Fatalf("reusing enroll token expected 400, got %d body=%s", status, string(raw))
	}

	// B3: Worker heartbeat refreshes runtimes
	hbPayload, _ := json.Marshal(map[string]any{
		"labels":    []string{"mac", "arm64", "gpu"},
		"host_info": map[string]any{"os": "darwin", "arch": "arm64"},
		"work_root": "/tmp/worker-runs",
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/opt/homebrew/bin/claude", "version": "1.0.41", "available": true},
		},
	})
	hbPath := fmt.Sprintf("/api/v1/workers/%d/heartbeat", enrolled.Data.WorkerID)
	status, _, raw = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, hbPayload)
	if status != http.StatusOK {
		t.Fatalf("heartbeat expected 200, got %d body=%s", status, string(raw))
	}

	// B4: List & Get workers
	status, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/workers?status=online", userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("list workers expected 200, got %d body=%s", status, string(raw))
	}
	var wList workerListResp
	harness.MustDecodeJSON(t, raw, &wList)
	found := false
	for _, w := range wList.Data.Items {
		if w.ID == enrolled.Data.WorkerID && w.Status == "online" && len(w.Runtimes) == 1 && w.Runtimes[0].Version == "1.0.41" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected updated online worker in list, got %+v", wList.Data.Items)
	}

	// B4: Revoke worker credential -> subsequent heartbeat must return 401 (E1)
	revokePath := fmt.Sprintf("/api/v1/workers/%d/revoke", enrolled.Data.WorkerID)
	status, _, raw = srv.DoJSON(t, http.MethodPost, revokePath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("revoke worker expected 200, got %d body=%s", status, string(raw))
	}
	status, _, raw = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, hbPayload)
	if status != http.StatusUnauthorized {
		t.Fatalf("heartbeat after revoke expected 401, got %d body=%s", status, string(raw))
	}

	// B4: Delete worker
	delPath := fmt.Sprintf("/api/v1/workers/%d", enrolled.Data.WorkerID)
	status, _, raw = srv.DoJSON(t, http.MethodDelete, delPath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("delete worker expected 200, got %d body=%s", status, string(raw))
	}
	status, _, _ = srv.DoJSON(t, http.MethodGet, delPath, userToken, nil)
	if status != http.StatusNotFound {
		t.Fatalf("get deleted worker expected 404, got %d", status)
	}
	_ = []struct{ spec string }{{spec: "B1"}, {spec: "B2"}, {spec: "B3"}, {spec: "B4"}}
}

func TestSpec004_B5_B6_B7_E2_E3_CLIAgentCRUD(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	userToken := srv.SignToken(t, "admin")

	// Prepare a Skill (Spec 005) and an enrolled Worker (B1/B2)
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/skills", userToken, mustReadFixture(t, "create_skill.json"))
	if status != http.StatusCreated {
		t.Fatalf("create skill expected 201, got %d body=%s", status, string(raw))
	}
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", userToken, mustReadFixture(t, "create_enroll_token.json"))
	if status != http.StatusCreated {
		t.Fatalf("create enroll token expected 201, got %d body=%s", status, string(raw))
	}
	var etResp enrollTokenResp
	harness.MustDecodeJSON(t, raw, &etResp)

	enrollPayload, _ := json.Marshal(map[string]any{
		"enroll_token": etResp.Data.Token,
		"name":         "dev-mac",
		"labels":       []string{"mac"},
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/usr/local/bin/claude", "version": "1.0.0", "available": true},
			{"cli_type": "codex", "binary_path": "/usr/local/bin/codex", "version": "0.21.0", "available": true},
		},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollPayload)
	if status != http.StatusCreated {
		t.Fatalf("enroll worker expected 201, got %d body=%s", status, string(raw))
	}
	var enrolled enrollResp
	harness.MustDecodeJSON(t, raw, &enrolled)

	// B5: Create TWO distinct pinned CLI Agents from the SAME worker + claude CLI
	var secondAgent agentSingleResp
	for i, key := range []string{"mac-claude-coder", "mac-claude-tester"} {
		body, _ := json.Marshal(map[string]any{
			"key":             key,
			"name":            fmt.Sprintf("Mac Claude Role %d", i+1),
			"description":     "independent CLI agent",
			"binding_mode":    "pinned",
			"worker_id":       enrolled.Data.WorkerID,
			"cli_type":        "claude",
			"skill_keys":      []string{"go-skill"},
			"agents_md":       "# AGENTS\nFollow spec first.",
			"system_prompt":   "Be concise.",
			"permission_mode": "write_paths",
			"extra_args":      []string{"--model", "sonnet"},
		})
		status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, body)
		if status != http.StatusCreated {
			t.Fatalf("create pinned agent %s expected 201, got %d body=%s", key, status, string(raw))
		}
		if i == 1 {
			harness.MustDecodeJSON(t, raw, &secondAgent)
		}
	}

	// E2: Dynamic binding_mode is no longer allowed -> 400
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, mustReadFixture(t, "create_dynamic_agent.json"))
	if status != http.StatusBadRequest {
		t.Fatalf("dynamic binding_mode expected 400, got %d body=%s", status, string(raw))
	}

	// E2: Custom/undiscovered CLI type not reported by target worker -> 400
	customCLIBody, _ := json.Marshal(map[string]any{
		"name":      "Custom CLI Agent",
		"worker_id": enrolled.Data.WorkerID,
		"cli_type":  "my-custom-cli",
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, customCLIBody)
	if status != http.StatusBadRequest {
		t.Fatalf("undiscovered cli_type expected 400, got %d body=%s", status, string(raw))
	}

	// E3: Duplicate agent key returns 409
	dupBody, _ := json.Marshal(map[string]any{
		"key":       "mac-claude-coder",
		"name":      "Duplicate Key Agent",
		"worker_id": enrolled.Data.WorkerID,
		"cli_type":  "claude",
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, dupBody)
	if status != http.StatusConflict {
		t.Fatalf("duplicate key expected 409, got %d body=%s", status, string(raw))
	}

	// E2: Plaintext api_key rejected with 400
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, mustReadFixture(t, "create_invalid_plaintext.json"))
	if status != http.StatusBadRequest {
		t.Fatalf("plaintext api_key expected 400, got %d body=%s", status, string(raw))
	}

	// E2: Unknown skill_key rejected with 400
	badSkillBody, _ := json.Marshal(map[string]any{
		"key":        "agent-missing-skill",
		"name":       "Missing Skill Agent",
		"worker_id":  enrolled.Data.WorkerID,
		"cli_type":   "claude",
		"skill_keys": []string{"nonexistent-skill"},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, badSkillBody)
	if status != http.StatusBadRequest {
		t.Fatalf("unknown skill_key expected 400, got %d body=%s", status, string(raw))
	}

	// B6: List with filters
	listPath := fmt.Sprintf("/api/v1/agents?worker_id=%d&cli_type=claude", enrolled.Data.WorkerID)
	status, _, raw = srv.DoJSON(t, http.MethodGet, listPath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("list agents expected 200, got %d body=%s", status, string(raw))
	}
	var listResp agentListResp
	harness.MustDecodeJSON(t, raw, &listResp)
	if listResp.Data.Total != 2 || len(listResp.Data.Items) != 2 {
		t.Fatalf("expected 2 pinned claude agents, got %+v", listResp.Data)
	}

	// B7: Get, Update (to another discovered CLI on same worker), reject undiscovered CLI on update, Delete
	agentPath := fmt.Sprintf("/api/v1/agents/%d", secondAgent.Data.ID)
	status, _, raw = srv.DoJSON(t, http.MethodGet, agentPath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("get agent expected 200, got %d body=%s", status, string(raw))
	}

	badUpdBody, _ := json.Marshal(map[string]any{
		"name":      "Bad CLI Update",
		"worker_id": enrolled.Data.WorkerID,
		"cli_type":  "nonexistent-cli",
	})
	status, _, raw = srv.DoJSON(t, http.MethodPut, agentPath, userToken, badUpdBody)
	if status != http.StatusBadRequest {
		t.Fatalf("update with undiscovered cli_type expected 400, got %d body=%s", status, string(raw))
	}

	updBody, _ := json.Marshal(map[string]any{
		"name":            "Updated Pinned Codex",
		"description":     "updated",
		"worker_id":       enrolled.Data.WorkerID,
		"cli_type":        "codex",
		"skill_keys":      []string{"go-skill"},
		"agents_md":       "# Updated",
		"system_prompt":   "Updated prompt",
		"permission_mode": "full_auto",
		"extra_args":      []string{},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPut, agentPath, userToken, updBody)
	if status != http.StatusOK {
		t.Fatalf("update agent expected 200, got %d body=%s", status, string(raw))
	}
	var updated agentSingleResp
	harness.MustDecodeJSON(t, raw, &updated)
	if updated.Data.BindingMode != "pinned" || updated.Data.CLIType != "codex" || updated.Data.PermissionMode != "full_auto" {
		t.Fatalf("unexpected updated agent: %+v", updated.Data)
	}

	status, _, raw = srv.DoJSON(t, http.MethodDelete, agentPath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("delete agent expected 200, got %d body=%s", status, string(raw))
	}

	// E3: Non-existent agent returns 404
	status, _, _ = srv.DoJSON(t, http.MethodGet, agentPath, userToken, nil)
	if status != http.StatusNotFound {
		t.Fatalf("get deleted agent expected 404, got %d", status)
	}
	_ = []struct{ spec string }{{spec: "B5"}, {spec: "B6"}, {spec: "B7"}, {spec: "E2"}, {spec: "E3"}}
}

func TestSpec004_B5_AutoGenerateKeyWhenOmitted(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	userToken := srv.SignToken(t, "admin")

	// Enroll a worker with claude CLI
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", userToken, mustReadFixture(t, "create_enroll_token.json"))
	if status != http.StatusCreated {
		t.Fatalf("create enroll token expected 201, got %d body=%s", status, string(raw))
	}
	var etResp enrollTokenResp
	harness.MustDecodeJSON(t, raw, &etResp)
	enrollPayload, _ := json.Marshal(map[string]any{
		"enroll_token": etResp.Data.Token,
		"name":         "auto-key-worker",
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/usr/local/bin/claude", "version": "1.0.0", "available": true},
		},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollPayload)
	if status != http.StatusCreated {
		t.Fatalf("enroll worker expected 201, got %d body=%s", status, string(raw))
	}
	var enrolled enrollResp
	harness.MustDecodeJSON(t, raw, &enrolled)

	// Omitting key & binding_mode creates unique auto-generated pinned keys even with identical names
	body, _ := json.Marshal(map[string]any{
		"name":      "自动生成 Key 的 Agent",
		"worker_id": enrolled.Data.WorkerID,
		"cli_type":  "claude",
	})
	st1, _, raw1 := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, body)
	if st1 != http.StatusCreated {
		t.Fatalf("create agent without key #1 expected 201, got %d body=%s", st1, string(raw1))
	}
	var a1 agentSingleResp
	harness.MustDecodeJSON(t, raw1, &a1)

	st2, _, raw2 := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, body)
	if st2 != http.StatusCreated {
		t.Fatalf("create agent without key #2 expected 201, got %d body=%s", st2, string(raw2))
	}
	var a2 agentSingleResp
	harness.MustDecodeJSON(t, raw2, &a2)

	if a1.Data.Key == "" || a2.Data.Key == "" || a1.Data.Key == a2.Data.Key {
		t.Fatalf("expected two distinct auto-generated agent keys, got %q and %q", a1.Data.Key, a2.Data.Key)
	}
	if a1.Data.BindingMode != "pinned" || a2.Data.BindingMode != "pinned" {
		t.Fatalf("expected binding_mode=pinned, got %q and %q", a1.Data.BindingMode, a2.Data.BindingMode)
	}

	// F11: If worker heartbeat temporarily drops claude CLI, renaming existing agent with unchanged (worker_id, cli_type) MUST still succeed (200)
	hbEmpty, _ := json.Marshal(map[string]any{"runtimes": []map[string]any{}})
	stHB, _, rawHB := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/heartbeat", enrolled.Data.WorkerID), enrolled.Data.WorkerToken, hbEmpty)
	if stHB != http.StatusOK {
		t.Fatalf("heartbeat empty runtimes: %d %s", stHB, string(rawHB))
	}
	renameBody, _ := json.Marshal(map[string]any{
		"name":      "心跳抖动期间改名成功",
		"worker_id": enrolled.Data.WorkerID,
		"cli_type":  "claude",
	})
	stUpd, _, rawUpd := srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/agents/%d", a1.Data.ID), userToken, renameBody)
	if stUpd != http.StatusOK {
		t.Fatalf("[F11] renaming agent with unchanged binding during heartbeat jitter expected 200, got %d body=%s", stUpd, string(rawUpd))
	}

	// F11: Revoking worker MUST reject both creating new agents AND updating existing agents on that revoked worker (400)
	stRev, _, rawRev := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/revoke", enrolled.Data.WorkerID), userToken, []byte(`{}`))
	if stRev != http.StatusOK {
		t.Fatalf("revoke worker: %d %s", stRev, string(rawRev))
	}
	stCreateRev, _, rawCreateRev := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, body)
	if stCreateRev != http.StatusBadRequest {
		t.Fatalf("[F11] creating agent on revoked worker expected 400, got %d body=%s", stCreateRev, string(rawCreateRev))
	}
	stUpdRev, _, rawUpdRev := srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/agents/%d", a1.Data.ID), userToken, renameBody)
	if stUpdRev != http.StatusBadRequest {
		t.Fatalf("[F11] updating agent on revoked worker expected 400, got %d body=%s", stUpdRev, string(rawUpdRev))
	}
}
