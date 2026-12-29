package spec004_agent_management

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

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
	CLIType    string `json:"cli_type"`
	BinaryPath string `json:"binary_path"`
	Version    string `json:"version"`
	Available  bool   `json:"available"`
}

type workerDTO struct {
	ID              int64          `json:"id"`
	Name            string         `json:"name"`
	Status          string         `json:"status"`
	IsBuiltin       bool           `json:"is_builtin"`
	Labels          []string       `json:"labels"`
	HostInfo        map[string]any `json:"host_info"`
	WorkRoot        string         `json:"work_root"`
	AllowedRoots    []string       `json:"allowed_roots"`
	MaxConcurrency  int            `json:"max_concurrency"`
	ActiveTasks     int            `json:"active_tasks"`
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
	ID               int64    `json:"id"`
	Key              string   `json:"key"`
	Name             string   `json:"name"`
	Description      string   `json:"description"`
	PinnedWorkerID   *int64   `json:"pinned_worker_id"`
	PinnedWorkerName string   `json:"pinned_worker_name,omitempty"`
	CLIType          string   `json:"cli_type"`
	SkillKeys        []string `json:"skill_keys"`
	AgentsMD         string   `json:"agents_md"`
	SystemPrompt     string   `json:"system_prompt"`
	PermissionMode   string   `json:"permission_mode"`
	ExtraArgs        []string `json:"extra_args"`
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

func TestSpec004_E1_E4_UnauthorizedAndMemberForbidden(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	adminToken := srv.SignToken(t, "admin")

	// E1: Unauthenticated requests return 401/100401
	for _, path := range []string{"/api/v1/workers", "/api/v1/agents"} {
		status, _, raw := srv.DoJSON(t, http.MethodGet, path, "", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("[E1] %s expected 401, got %d body=%s", path, status, string(raw))
		}
		var env apiEnvelope
		harness.MustDecodeJSON(t, raw, &env)
		if env.Code != 100401 {
			t.Fatalf("[E1] %s expected code 100401, got %d", path, env.Code)
		}
	}

	// E4: Create a regular member user -> readable GET /workers is 200, admin write endpoints return 403/100403
	memberBody, _ := json.Marshal(map[string]string{
		"username":     "dev_member",
		"display_name": "Dev Member",
		"password":     "MemberPass123",
		"role":         "member",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/users", adminToken, memberBody)
	if st != http.StatusCreated {
		t.Fatalf("create member user expected 201, got %d body=%s", st, string(raw))
	}
	memberToken := srv.Login(t, "dev_member", "MemberPass123")

	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/workers", memberToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B4] member GET /api/v1/workers expected 200, got %d body=%s", st, string(raw))
	}

	for _, tc := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodPost, "/api/v1/workers/enroll-tokens", []byte(`{"note":"forbidden"}`)},
		{http.MethodPost, "/api/v1/workers/1/revoke", []byte(`{}`)},
		{http.MethodDelete, "/api/v1/workers/1", nil},
	} {
		st, _, raw = srv.DoJSON(t, tc.method, tc.path, memberToken, tc.body)
		if st != http.StatusForbidden {
			t.Fatalf("[E4] member %s %s expected 403, got %d body=%s", tc.method, tc.path, st, string(raw))
		}
		var env apiEnvelope
		harness.MustDecodeJSON(t, raw, &env)
		if env.Code != 100403 {
			t.Fatalf("[E4] member %s %s expected code 100403, got %d", tc.method, tc.path, env.Code)
		}
	}
}

func TestSpec004_B1_B2_B3_B4_E2_E3_WorkerRootsConcurrencyAndRevoke(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	userToken := srv.SignToken(t, "admin")

	// B1: Generate one-time enrollment token
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", userToken, mustReadFixture(t, "create_enroll_token.json"))
	if status != http.StatusCreated {
		t.Fatalf("[B1] create enroll token expected 201, got %d body=%s", status, string(raw))
	}
	var etResp enrollTokenResp
	harness.MustDecodeJSON(t, raw, &etResp)
	if etResp.Data.Token == "" || etResp.Data.InstallCommand == "" {
		t.Fatalf("[B1] expected non-empty token and install_command, got %+v", etResp.Data)
	}

	// E2: Reject invalid work_root, invalid allowed_roots, overlap between work_root & allowed_roots, invalid max_concurrency, custom CLI
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"missing_work_root", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w"}},
		{"root_work_root", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/"}},
		{"tilde_work_root", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "~/work"}},
		{"dotdot_work_root", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/tmp/../work"}},
		{"root_allowed_roots", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/tmp/ff-w", "allowed_roots": []string{"/"}}},
		{"dup_allowed_roots", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/tmp/ff-w", "allowed_roots": []string{"/srv/code", "/srv/code"}}},
		{"overlap_equal", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/srv/code", "allowed_roots": []string{"/srv/code"}}},
		{"overlap_child", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/srv/code/work", "allowed_roots": []string{"/srv/code"}}},
		{"overlap_parent", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/srv", "allowed_roots": []string{"/srv/code"}}},
		{"bad_concurrency_high", map[string]any{"enroll_token": etResp.Data.Token, "name": "bad-w", "work_root": "/tmp/ff-w", "max_concurrency": 65}},
		{"unsupported_cli", map[string]any{
			"enroll_token": etResp.Data.Token,
			"name":         "bad-w",
			"work_root":    "/tmp/ff-w",
			"runtimes":     []map[string]any{{"cli_type": "my-custom-cli", "binary_path": "/bin/x", "available": true}},
		}},
	} {
		b, _ := json.Marshal(tc.payload)
		st, _, r := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", b)
		if st != http.StatusBadRequest {
			t.Fatalf("[E2] enroll %s expected 400, got %d body=%s", tc.name, st, string(r))
		}
	}

	// B2: Enroll worker with valid work_root, allowed_roots, max_concurrency, and standard CLIs
	enrollPayload, _ := json.Marshal(map[string]any{
		"enroll_token":    etResp.Data.Token,
		"name":            "mac-node-01",
		"labels":          []string{"mac", "arm64"},
		"host_info":       map[string]any{"os": "darwin", "arch": "arm64", "hostname": "mac-dev"},
		"work_root":       "/tmp/worker-runs",
		"allowed_roots":   []string{"/Users/dev/code"},
		"max_concurrency": 6,
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/opt/homebrew/bin/claude", "version": "1.0.40", "available": true},
			{"cli_type": "codex", "binary_path": "/opt/homebrew/bin/codex", "version": "0.21.0", "available": true},
		},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollPayload)
	if status != http.StatusCreated {
		t.Fatalf("[B2] worker enroll expected 201, got %d body=%s", status, string(raw))
	}
	var enrolled enrollResp
	harness.MustDecodeJSON(t, raw, &enrolled)
	if enrolled.Data.WorkerID <= 0 || enrolled.Data.WorkerToken == "" || len(enrolled.Data.Worker.Runtimes) != 2 {
		t.Fatalf("[B2] unexpected enroll response: %+v", enrolled.Data)
	}
	if len(enrolled.Data.Worker.AllowedRoots) != 1 || enrolled.Data.Worker.AllowedRoots[0] != "/Users/dev/code" || enrolled.Data.Worker.MaxConcurrency != 6 {
		t.Fatalf("[B2] expected allowed_roots=[/Users/dev/code] and max_concurrency=6, got %+v", enrolled.Data.Worker)
	}

	// E2: Reusing consumed one-time token must fail with 400
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollPayload)
	if status != http.StatusBadRequest {
		t.Fatalf("[E2] reusing enroll token expected 400, got %d body=%s", status, string(raw))
	}

	hbPath := fmt.Sprintf("/api/v1/workers/%d/heartbeat", enrolled.Data.WorkerID)

	// B3: Heartbeat OMITTING allowed_roots MUST preserve existing allowed_roots
	hbOmitRoots, _ := json.Marshal(map[string]any{
		"labels":    []string{"mac", "arm64", "gpu"},
		"host_info": map[string]any{"os": "darwin", "arch": "arm64"},
		"work_root": "/tmp/worker-runs",
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/opt/homebrew/bin/claude", "version": "1.0.41", "available": true},
		},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, hbOmitRoots)
	if status != http.StatusOK {
		t.Fatalf("[B3] heartbeat omitting allowed_roots expected 200, got %d body=%s", status, string(raw))
	}
	var hbResp struct {
		apiEnvelope
		Data workerDTO `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &hbResp)
	if len(hbResp.Data.AllowedRoots) != 1 || hbResp.Data.AllowedRoots[0] != "/Users/dev/code" {
		t.Fatalf("[B3] expected omitted allowed_roots preserved, got %+v", hbResp.Data.AllowedRoots)
	}

	// B3/E2: Partially invalid allowed_roots in heartbeat returns 400 without partial update
	hbBadRoots, _ := json.Marshal(map[string]any{
		"allowed_roots": []string{"/Users/dev/new-code", "/"},
		"runtimes":      []map[string]any{{"cli_type": "claude", "binary_path": "/opt/homebrew/bin/claude", "version": "1.0.41", "available": true}},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, hbBadRoots)
	if status != http.StatusBadRequest {
		t.Fatalf("[E2] invalid allowed_roots heartbeat expected 400, got %d body=%s", status, string(raw))
	}

	// B4: List & Get workers reflects preserved allowed_roots & updated runtime
	status, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/workers?status=online", userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("[B4] list workers expected 200, got %d body=%s", status, string(raw))
	}
	var wList workerListResp
	harness.MustDecodeJSON(t, raw, &wList)
	found := false
	for _, w := range wList.Data.Items {
		if w.ID == enrolled.Data.WorkerID && w.Status == "online" && len(w.Runtimes) == 1 && w.Runtimes[0].Version == "1.0.41" && len(w.AllowedRoots) == 1 && w.AllowedRoots[0] == "/Users/dev/code" {
			found = true
		}
	}
	if !found {
		t.Fatalf("[B4] expected updated online worker with preserved allowed_roots, got %+v", wList.Data.Items)
	}

	// B4: Revoke worker credential -> subsequent heartbeat must return 401 (E1)
	revokePath := fmt.Sprintf("/api/v1/workers/%d/revoke", enrolled.Data.WorkerID)
	status, _, raw = srv.DoJSON(t, http.MethodPost, revokePath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("[B4] revoke worker expected 200, got %d body=%s", status, string(raw))
	}
	status, _, raw = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, hbOmitRoots)
	if status != http.StatusUnauthorized {
		t.Fatalf("[E1] heartbeat after revoke expected 401, got %d body=%s", status, string(raw))
	}

	// B4: Delete worker -> 200, subsequent GET -> 404 (E3)
	delPath := fmt.Sprintf("/api/v1/workers/%d", enrolled.Data.WorkerID)
	status, _, raw = srv.DoJSON(t, http.MethodDelete, delPath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("[B4] delete worker expected 200, got %d body=%s", status, string(raw))
	}
	status, _, _ = srv.DoJSON(t, http.MethodGet, delPath, userToken, nil)
	if status != http.StatusNotFound {
		t.Fatalf("[E3] get deleted worker expected 404, got %d", status)
	}
}

func TestSpec004_B5_B6_B7_E2_E3_DecoupledCLIAgentCRUDAndSecurity(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	userToken := srv.SignToken(t, "admin")

	// Prepare a Skill (Spec 005) and an enrolled Worker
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
		"work_root":    "/tmp/dev-mac-work",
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

	// B5: Create a cross-Worker reusable CLI Agent (pinned_worker_id omitted / null)
	reusableBody, _ := json.Marshal(map[string]any{
		"key":             "go-coder",
		"name":            "Go 研发编码 Agent",
		"description":     "Cross-worker reusable Claude agent",
		"cli_type":        "claude",
		"skill_keys":      []string{"go-skill"},
		"agents_md":       "# AGENTS\nFollow spec first.",
		"system_prompt":   "Be concise.",
		"permission_mode": "write_paths",
		"extra_args":      []string{"--model", "sonnet"},
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, reusableBody)
	if status != http.StatusCreated {
		t.Fatalf("[B5] create cross-worker agent expected 201, got %d body=%s", status, string(raw))
	}
	var reusableAgent agentSingleResp
	harness.MustDecodeJSON(t, raw, &reusableAgent)
	if reusableAgent.Data.PinnedWorkerID != nil || reusableAgent.Data.CLIType != "claude" {
		t.Fatalf("[B5] expected pinned_worker_id=nil, got %+v", reusableAgent.Data)
	}

	// B5: Create an optionally pinned CLI Agent (auto-generated key)
	pinnedBody, _ := json.Marshal(map[string]any{
		"name":             "Mac Pinned Claude",
		"cli_type":         "claude",
		"pinned_worker_id": enrolled.Data.WorkerID,
		"skill_keys":       []string{"go-skill"},
		"permission_mode":  "readonly",
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, pinnedBody)
	if status != http.StatusCreated {
		t.Fatalf("[B5] create pinned agent expected 201, got %d body=%s", status, string(raw))
	}
	var pinnedAgent agentSingleResp
	harness.MustDecodeJSON(t, raw, &pinnedAgent)
	if pinnedAgent.Data.Key == "" || pinnedAgent.Data.PinnedWorkerID == nil || *pinnedAgent.Data.PinnedWorkerID != enrolled.Data.WorkerID {
		t.Fatalf("[B5] unexpected pinned agent: %+v", pinnedAgent.Data)
	}

	// E3/B4: Worker referenced by pinned agent cannot be deleted -> 409
	status, _, raw = srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/workers/%d", enrolled.Data.WorkerID), userToken, nil)
	if status != http.StatusConflict {
		t.Fatalf("[E3] delete worker referenced by pinned agent expected 409, got %d body=%s", status, string(raw))
	}

	// E2: Legacy fields binding_mode / worker_id are strictly rejected -> 400
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, mustReadFixture(t, "create_dynamic_agent.json"))
	if status != http.StatusBadRequest {
		t.Fatalf("[E2] legacy binding_mode expected 400, got %d body=%s", status, string(raw))
	}
	legacyWIDBody, _ := json.Marshal(map[string]any{
		"name":      "Legacy worker_id",
		"worker_id": enrolled.Data.WorkerID,
		"cli_type":  "claude",
	})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, legacyWIDBody)
	if status != http.StatusBadRequest {
		t.Fatalf("[E2] legacy worker_id field expected 400, got %d body=%s", status, string(raw))
	}

	// E2: Unsupported cli_type -> 400
	badCLIBody, _ := json.Marshal(map[string]any{"name": "Bad CLI", "cli_type": "my-custom-cli"})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, badCLIBody)
	if status != http.StatusBadRequest {
		t.Fatalf("[E2] unsupported cli_type expected 400, got %d body=%s", status, string(raw))
	}

	// E2: Closed extra_args denylist -> 400
	for _, badArgs := range [][]string{
		{"--dangerously-skip-permissions"},
		{"--dangerously-bypass-approvals-and-sandbox"},
		{"--permission-mode=bypassPermissions"},
		{"--permission-mode", "bypassPermissions"},
		{"--approval-mode=never"},
		{"--yolo"},
		{"-y"},
		{"--add-dir=/etc"},
		{"--allowed-dirs", "/"},
		{"--sandbox=danger-full-access"},
		{"--full-auto"},
	} {
		b, _ := json.Marshal(map[string]any{
			"name":       "Dangerous Args Agent",
			"cli_type":   "claude",
			"extra_args": badArgs,
		})
		st, _, r := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, b)
		if st != http.StatusBadRequest {
			t.Fatalf("[E2] forbidden extra_args %v expected 400, got %d body=%s", badArgs, st, string(r))
		}
	}

	// E3: Duplicate agent key returns 409
	dupBody, _ := json.Marshal(map[string]any{"key": "go-coder", "name": "Dup Key", "cli_type": "claude"})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, dupBody)
	if status != http.StatusConflict {
		t.Fatalf("[E3] duplicate key expected 409, got %d body=%s", status, string(raw))
	}

	// E2: Plaintext api_key rejected with 400
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, mustReadFixture(t, "create_invalid_plaintext.json"))
	if status != http.StatusBadRequest {
		t.Fatalf("[E2] plaintext api_key expected 400, got %d body=%s", status, string(raw))
	}

	// E2: Unknown skill_key rejected with 400
	badSkillBody, _ := json.Marshal(map[string]any{"name": "Missing Skill", "cli_type": "claude", "skill_keys": []string{"nonexistent-skill"}})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, badSkillBody)
	if status != http.StatusBadRequest {
		t.Fatalf("[E2] unknown skill_key expected 400, got %d body=%s", status, string(raw))
	}

	// E3: Request body > 2 MiB returns 413/100413
	hugePrompt := strings.Repeat("x", (2<<20)+128)
	hugeBody, _ := json.Marshal(map[string]any{"name": "Huge Agent", "cli_type": "claude", "system_prompt": hugePrompt})
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", userToken, hugeBody)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("[E3] >2MiB agent body expected 413, got %d body=%s", status, string(raw))
	}
	var env apiEnvelope
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100413 {
		t.Fatalf("[E3] expected code 100413, got %d", env.Code)
	}

	// B6: List with pinned_worker_id & cli_type filters
	listPath := fmt.Sprintf("/api/v1/agents?pinned_worker_id=%d&cli_type=claude", enrolled.Data.WorkerID)
	status, _, raw = srv.DoJSON(t, http.MethodGet, listPath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("[B6] list agents expected 200, got %d body=%s", status, string(raw))
	}
	var listResp agentListResp
	harness.MustDecodeJSON(t, raw, &listResp)
	if listResp.Data.Total != 1 || len(listResp.Data.Items) != 1 || listResp.Data.Items[0].ID != pinnedAgent.Data.ID {
		t.Fatalf("[B6] expected 1 pinned claude agent, got %+v", listResp.Data)
	}

	// B7: Heartbeat jitter preserves ability to rename unchanged (pinned_worker_id, cli_type)
	hbEmpty, _ := json.Marshal(map[string]any{"runtimes": []map[string]any{}})
	status, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/heartbeat", enrolled.Data.WorkerID), enrolled.Data.WorkerToken, hbEmpty)
	if status != http.StatusOK {
		t.Fatalf("heartbeat empty runtimes expected 200, got %d body=%s", status, string(raw))
	}
	agentPath := fmt.Sprintf("/api/v1/agents/%d", pinnedAgent.Data.ID)
	renameBody, _ := json.Marshal(map[string]any{
		"name":             "Jitter Safe Rename",
		"pinned_worker_id": enrolled.Data.WorkerID,
		"cli_type":         "claude",
	})
	status, _, raw = srv.DoJSON(t, http.MethodPut, agentPath, userToken, renameBody)
	if status != http.StatusOK {
		t.Fatalf("[B7] rename with unchanged binding during heartbeat jitter expected 200, got %d body=%s", status, string(raw))
	}

	// B7: Unpinning agent to cross-worker codex succeeds
	unpinBody, _ := json.Marshal(map[string]any{
		"name":             "Cross-Worker Codex",
		"pinned_worker_id": nil,
		"cli_type":         "codex",
		"permission_mode":  "full_auto",
	})
	status, _, raw = srv.DoJSON(t, http.MethodPut, agentPath, userToken, unpinBody)
	if status != http.StatusOK {
		t.Fatalf("[B7] unpin agent to codex expected 200, got %d body=%s", status, string(raw))
	}
	var unpinned agentSingleResp
	harness.MustDecodeJSON(t, raw, &unpinned)
	if unpinned.Data.PinnedWorkerID != nil || unpinned.Data.CLIType != "codex" || unpinned.Data.PermissionMode != "full_auto" {
		t.Fatalf("[B7] unexpected updated agent: %+v", unpinned.Data)
	}

	// B7: Delete agent -> 200, subsequent GET -> 404 (E3)
	status, _, raw = srv.DoJSON(t, http.MethodDelete, agentPath, userToken, nil)
	if status != http.StatusOK {
		t.Fatalf("[B7] delete agent expected 200, got %d body=%s", status, string(raw))
	}
	status, _, _ = srv.DoJSON(t, http.MethodGet, agentPath, userToken, nil)
	if status != http.StatusNotFound {
		t.Fatalf("[E3] get deleted agent expected 404, got %d", status)
	}
}

func TestSpec004_B2_B3_DualChannelConcurrencyLeasesAndReaper(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		DisableBuiltinWorker:      true,
		WorkerLeaseTTLSec:         2,
		WorkerLeaseReapIntervalMS: 400,
	})
	userToken := srv.SignToken(t, "admin")

	// Enroll a worker with max_concurrency=1
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", userToken, mustReadFixture(t, "create_enroll_token.json"))
	if st != http.StatusCreated {
		t.Fatalf("create enroll token expected 201, got %d body=%s", st, string(raw))
	}
	var etResp enrollTokenResp
	harness.MustDecodeJSON(t, raw, &etResp)

	enrollBody, _ := json.Marshal(map[string]any{
		"enroll_token":    etResp.Data.Token,
		"name":            "lease-worker",
		"work_root":       "/tmp/lease-work-1",
		"allowed_roots":   []string{"/tmp/lease-code"},
		"max_concurrency": 1,
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/usr/local/bin/claude", "version": "1.0.0", "available": true},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll worker expected 201, got %d body=%s", st, string(raw))
	}
	var enrolled enrollResp
	harness.MustDecodeJSON(t, raw, &enrolled)

	// Register a Project bound to this worker (answering control channel fs_resolve_repo once), then create & activate a 1-step command workflow with default_project_id and trigger TWO runs
	ctrlDone := make(chan error, 1)
	go func() {
		pollURL := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
		stCtrl, _, rCtrl := srv.DoJSON(t, http.MethodPost, pollURL, enrolled.Data.WorkerToken, []byte(`{"channel":"control","timeout_sec":10}`))
		if stCtrl != http.StatusOK {
			ctrlDone <- fmt.Errorf("poll control status=%d body=%s", stCtrl, string(rCtrl))
			return
		}
		var pr struct {
			Data struct {
				ControlTask *struct {
					ID      int64  `json:"id"`
					Kind    string `json:"kind"`
					LeaseID string `json:"lease_id"`
				} `json:"control_task"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rCtrl, &pr); err != nil || pr.Data.ControlTask == nil {
			ctrlDone <- fmt.Errorf("missing control_task: %s", string(rCtrl))
			return
		}
		compURL := fmt.Sprintf("/api/v1/workers/%d/control-tasks/%d/complete", enrolled.Data.WorkerID, pr.Data.ControlTask.ID)
		compBody, _ := json.Marshal(map[string]any{
			"status":   "succeeded",
			"lease_id": pr.Data.ControlTask.LeaseID,
			"result": map[string]any{
				"normalized_repo_path": "/tmp/lease-code/repo",
				"exists_dir":           true,
				"in_allowed_roots":     true,
			},
		})
		stComp, _, rComp := srv.DoJSON(t, http.MethodPost, compURL, enrolled.Data.WorkerToken, compBody)
		if stComp != http.StatusOK {
			ctrlDone <- fmt.Errorf("complete control status=%d body=%s", stComp, string(rComp))
			return
		}
		ctrlDone <- nil
	}()

	projBody, _ := json.Marshal(map[string]any{
		"name":           "Lease Test Repo",
		"worker_id":      enrolled.Data.WorkerID,
		"repo_path":      "/tmp/lease-code/repo",
		"workspace_mode": "isolated_copy",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", userToken, projBody)
	if err := <-ctrlDone; err != nil {
		t.Fatalf("mock worker control channel failed: %v", err)
	}
	if st != http.StatusCreated {
		t.Fatalf("create project expected 201, got %d body=%s", st, string(raw))
	}
	var projResp struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &projResp)

	wfBody, _ := json.Marshal(map[string]any{
		"key":                "lease-cmd-wf",
		"name":               "Lease Test Workflow",
		"default_project_id": projResp.Data.ID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{"key": "step1", "name": "Step 1", "type": "command", "with": map[string]any{"cmd": "echo hi"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", userToken, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create workflow expected 201, got %d body=%s", st, string(raw))
	}
	var wfResp struct {
		Data struct {
			ID         int64           `json:"id"`
			Definition json.RawMessage `json:"definition"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &wfResp)

	actBody, _ := json.Marshal(map[string]any{
		"name":               "Lease Test Workflow",
		"status":             "active",
		"default_project_id": projResp.Data.ID,
		"definition":         wfResp.Data.Definition,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wfResp.Data.ID), userToken, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate workflow expected 200, got %d body=%s", st, string(raw))
	}

	for i := 0; i < 2; i++ {
		st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wfResp.Data.ID), userToken, []byte(`{"trigger_type":"manual","params":{}}`))
		if st != http.StatusCreated {
			t.Fatalf("create run #%d expected 201, got %d body=%s", i+1, st, string(raw))
		}
	}

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	hbPath := fmt.Sprintf("/api/v1/workers/%d/heartbeat", enrolled.Data.WorkerID)

	type polledStep struct {
		ID      int64  `json:"id"`
		RunID   int64  `json:"run_id"`
		LeaseID string `json:"lease_id"`
	}
	pollStep := func(timeoutSec int) *polledStep {
		reqBody, _ := json.Marshal(map[string]any{"channel": "step", "timeout_sec": timeoutSec})
		st, _, r := srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, reqBody)
		if st != http.StatusOK {
			t.Fatalf("poll step expected 200, got %d body=%s", st, string(r))
		}
		var pr struct {
			Data struct {
				Task *polledStep `json:"task"`
			} `json:"data"`
		}
		harness.MustDecodeJSON(t, r, &pr)
		return pr.Data.Task
	}

	// Poll #1 claims task #1 with non-empty lease_id
	t1 := pollStep(5)
	if t1 == nil || t1.LeaseID == "" {
		t.Fatalf("expected task #1 with non-empty lease_id, got %+v", t1)
	}

	// Verify active_tasks == 1 on worker GET
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/workers/%d", enrolled.Data.WorkerID), userToken, nil)
	if st != http.StatusOK {
		t.Fatalf("get worker expected 200, got %d body=%s", st, string(raw))
	}
	var wGet struct {
		Data workerDTO `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &wGet)
	if wGet.Data.ActiveTasks != 1 {
		t.Fatalf("[B3/B4] expected active_tasks=1 while lease active, got %d", wGet.Data.ActiveTasks)
	}

	// B3/E3: Changing work_root while an active lease is held MUST return 409!
	changeWorkRootHB, _ := json.Marshal(map[string]any{
		"work_root": "/tmp/lease-work-2",
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/usr/local/bin/claude", "version": "1.0.0", "available": true},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, changeWorkRootHB)
	if st != http.StatusConflict {
		t.Fatalf("[B3/E3] changing work_root with active lease expected 409, got %d body=%s", st, string(raw))
	}

	// Server-enforced max_concurrency=1: Poll #2 MUST return nil while task #1 lease is active!
	if t2 := pollStep(1); t2 != nil {
		t.Fatalf("expected nil on poll #2 while max_concurrency=1 slot is occupied, got %+v", t2)
	}

	// Completing task #1 with WRONG lease_id MUST return 409!
	comp1Path := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, t1.ID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, comp1Path, enrolled.Data.WorkerToken, []byte(`{"status":"succeeded","lease_id":"wrong-lease","exit_code":0}`))
	if st != http.StatusConflict {
		t.Fatalf("complete with wrong lease_id expected 409, got %d body=%s", st, string(raw))
	}

	// Completing task #1 with valid lease_id returns 200 and frees slot for task #2!
	validComp, _ := json.Marshal(map[string]any{"status": "succeeded", "lease_id": t1.LeaseID, "exit_code": 0, "stdout": "ok"})
	st, _, raw = srv.DoJSON(t, http.MethodPost, comp1Path, enrolled.Data.WorkerToken, validComp)
	if st != http.StatusOK {
		t.Fatalf("complete with valid lease_id expected 200, got %d body=%s", st, string(raw))
	}

	// Now Poll #2 claims task #2!
	t2 := pollStep(5)
	if t2 == nil || t2.LeaseID == "" || t2.ID == t1.ID {
		t.Fatalf("expected task #2 claimed after task #1 released slot, got %+v", t2)
	}

	// Do NOT renew or complete task #2 -> wait for lease (2s) + reaper (400ms) to mark task #2 & its Run as failed!
	deadline := time.Now().Add(8 * time.Second)
	reaped := false
	for time.Now().Before(deadline) {
		stRun, _, rawRun := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", t2.RunID), userToken, nil)
		if stRun == http.StatusOK {
			var runDetail struct {
				Data struct {
					Status string `json:"status"`
				} `json:"data"`
			}
			harness.MustDecodeJSON(t, rawRun, &runDetail)
			if runDetail.Data.Status == "failed" {
				reaped = true
				break
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !reaped {
		t.Fatalf("expected expired lease for task %d (run %d) to be reaped to failed state", t2.ID, t2.RunID)
	}
}
