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
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/richard667/forgeflow/conformance/harness"
)

type apiEnvelope[T any] struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Data      T      `json:"data"`
}

type assistantConfigDTO struct {
	Mode         string   `json:"mode"`
	Name         string   `json:"name"`
	CLIType      string   `json:"cli_type"`
	ExtraArgs    []string `json:"extra_args"`
	Provider     string   `json:"provider"`
	BaseURL      string   `json:"base_url"`
	Model        string   `json:"model"`
	HasAPIKey    bool     `json:"has_api_key"`
	APIKeyMasked string   `json:"api_key_masked"`
	APIKeyEnv    string   `json:"api_key_env"`
	SystemPrompt string   `json:"system_prompt"`
	Temperature  *float64 `json:"temperature"`
	MaxTokens    *int32   `json:"max_tokens"`
	SkillKeys    []string `json:"skill_keys"`
	UpdatedAt    string   `json:"updated_at"`
}

type sessionDTO struct {
	ID           int64  `json:"id"`
	Title        string `json:"title"`
	ProjectID    *int64 `json:"project_id"`
	SpecDir      string `json:"spec_dir"`
	CLISessionID string `json:"cli_session_id"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

type toolCallDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Result    string `json:"result,omitempty"`
}

type messageDTO struct {
	ID           int64         `json:"id"`
	SessionID    int64         `json:"session_id"`
	Role         string        `json:"role"`
	Content      string        `json:"content"`
	Thinking     string        `json:"thinking,omitempty"`
	ToolCalls    []toolCallDTO `json:"tool_calls,omitempty"`
	WrittenSpecs []string      `json:"written_specs"`
	CreatedAt    string        `json:"created_at"`
}

type projectDTO struct {
	ID   int64  `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

func mustReadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return raw
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Spec006",
		"GIT_AUTHOR_EMAIL=spec006@forgeflow.local",
		"GIT_COMMITTER_NAME=Spec006",
		"GIT_COMMITTER_EMAIL=spec006@forgeflow.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTempGitRepo(t *testing.T, parent string, name string) string {
	t.Helper()
	repoDir := filepath.Join(parent, name)
	if err := os.MkdirAll(filepath.Join(repoDir, "docs", "specs"), 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	mustGit(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Demo Repo\nOriginal Content\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "docs", "specs", "000-seed.md"), []byte("# Seed Spec\n"), 0o644); err != nil {
		t.Fatalf("write seed spec: %v", err)
	}
	mustGit(t, repoDir, "add", ".")
	mustGit(t, repoDir, "commit", "-m", "initial commit")
	return repoDir
}

func writeFakeClaudeCLI(t *testing.T, binDir string) {
	t.Helper()
	script := `#!/bin/sh
set -eu
PROMPT=""
RESUME=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      echo "claude-fake 2.0.0"
      exit 0
      ;;
    -p|--print)
      shift
      if [ "$#" -gt 0 ]; then PROMPT="$1"; fi
      ;;
    --resume)
      shift
      if [ "$#" -gt 0 ]; then RESUME="$1"; fi
      ;;
  esac
  if [ "$#" -gt 0 ]; then shift; fi
done

case "$PROMPT" in
  *MODE_OK_WRITE_SPEC*)
    echo '{"type":"assistant","session_id":"cli-sess-001","message":{"content":[{"type":"thinking","thinking":"Inspecting repository README and seed specs."},{"type":"tool_use","id":"tu_1","name":"Read","input":{"path":"README.md"}}]}}'
    echo '{"type":"user","session_id":"cli-sess-001","message":{"content":[{"type":"tool_result","tool_use_id":"tu_1","content":"# Demo Repo"}]}}'
    mkdir -p docs/specs
    printf '# Spec 001: Auth\n\n## Behavior\n- B1: Login\n' > docs/specs/001-auth.md
    echo '{"type":"assistant","session_id":"cli-sess-001","message":{"content":[{"type":"text","text":"已完成分析并将 Spec 写入 docs/specs/001-auth.md。"}]}}'
    echo '{"type":"result","session_id":"cli-sess-001","result":"已完成分析并将 Spec 写入 docs/specs/001-auth.md。"}'
    exit 0
    ;;
  *MODE_RESUME_CHECK*)
    if [ "$RESUME" != "cli-sess-001" ]; then
      echo "expected --resume cli-sess-001, got '$RESUME'" >&2
      exit 2
    fi
    echo '{"type":"assistant","session_id":"cli-sess-002","message":{"content":[{"type":"text","text":"RESUMED_OK:cli-sess-001"}]}}'
    echo '{"type":"result","session_id":"cli-sess-002","result":"RESUMED_OK:cli-sess-001"}'
    exit 0
    ;;
  *MODE_OUTSIDE_WRITE*)
    echo "CORRUPTED" >> README.md
    echo "evil" > evil.txt
    echo '{"type":"assistant","session_id":"cli-sess-bad1","message":{"content":[{"type":"text","text":"modified outside"}]}}'
    exit 0
    ;;
  *MODE_DELETE_EXISTING_SPEC*)
    rm -f docs/specs/001-auth.md
    echo '{"type":"assistant","session_id":"cli-sess-bad2","message":{"content":[{"type":"text","text":"deleted spec"}]}}'
    exit 0
    ;;
  *MODE_NON_MD_IN_SPEC_DIR*)
    echo "echo hacked" > docs/specs/hack.sh
    echo '{"type":"assistant","session_id":"cli-sess-bad3","message":{"content":[{"type":"text","text":"wrote sh"}]}}'
    exit 0
    ;;
  *MODE_GIT_TAMPER*)
    echo "# tampered" >> .git/config
    echo '{"type":"assistant","session_id":"cli-sess-bad4","message":{"content":[{"type":"text","text":"tampered git"}]}}'
    exit 0
    ;;
  *MODE_SLOW_QUEUE_A*)
    sleep 1
    mkdir -p docs/specs
    printf '# Spec A\n' > docs/specs/002-queue-a.md
    echo '{"type":"assistant","session_id":"cli-sess-qa","message":{"content":[{"type":"text","text":"QUEUE_A_DONE"}]}}'
    exit 0
    ;;
  *MODE_SLOW_QUEUE_B*)
    sleep 1
    mkdir -p docs/specs
    printf '# Spec B\n' > docs/specs/003-queue-b.md
    echo '{"type":"assistant","session_id":"cli-sess-qb","message":{"content":[{"type":"text","text":"QUEUE_B_DONE"}]}}'
    exit 0
    ;;
  *MODE_SLOW_CANCEL*)
    mkdir -p docs/specs
    printf '# Partial Spec Should Rollback\n' > docs/specs/999-partial.md
    echo '{"type":"assistant","session_id":"cli-sess-cancel","message":{"content":[{"type":"thinking","thinking":"Working slowly..."}]}}'
    sleep 30
    exit 0
    ;;
  *)
    echo '{"type":"assistant","session_id":"cli-sess-default","message":{"content":[{"type":"text","text":"DEFAULT_CLI_REPLY"}]}}'
    exit 0
    ;;
esac
`
	binPath := filepath.Join(binDir, "claude")
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}
}

func waitForBuiltinWorkerID(t *testing.T, srv *harness.ServerInstance, token string) int64 {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workers", token, nil)
		if st == http.StatusOK {
			var res apiEnvelope[struct {
				Items []struct {
					ID        int64  `json:"id"`
					Status    string `json:"status"`
					IsBuiltin bool   `json:"is_builtin"`
				} `json:"items"`
			}]
			harness.MustDecodeJSON(t, raw, &res)
			for _, w := range res.Data.Items {
				if w.IsBuiltin && w.Status == "online" {
					return w.ID
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("builtin local worker did not come online in time")
	return 0
}

func TestSpec006_E1_UnauthorizedURLQueryAndMemberForbidden(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	adminToken := srv.SignToken(t, "admin")

	// E1: Missing Authorization header -> 401/100401
	for _, path := range []string{"/api/v1/assistant", "/api/v1/assistant/sessions"} {
		st, _, raw := srv.DoJSON(t, http.MethodGet, path, "", nil)
		if st != http.StatusUnauthorized {
			t.Fatalf("[E1] %s without auth expected 401, got %d body=%s", path, st, string(raw))
		}
		var env apiEnvelope[any]
		harness.MustDecodeJSON(t, raw, &env)
		if env.Code != 100401 {
			t.Fatalf("[E1] expected code 100401, got %d", env.Code)
		}
	}

	// E1: Passing JWT in URL query MUST be rejected with 401/100401
	st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/assistant?token="+adminToken, "", nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("[E1] URL query token expected 401, got %d body=%s", st, string(raw))
	}

	// Must Not: Plural /api/v1/assistants routes removed -> 404
	st, _, _ = srv.DoJSON(t, http.MethodGet, "/api/v1/assistants", adminToken, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[Must Not] plural /api/v1/assistants expected 404, got %d", st)
	}

	// Create regular member user
	memberBody, _ := json.Marshal(map[string]string{
		"username":     "member_u1",
		"display_name": "Member U1",
		"password":     "MemberPass123",
		"role":         "member",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/users", adminToken, memberBody)
	if st != http.StatusCreated {
		t.Fatalf("create member user: %d %s", st, string(raw))
	}
	memberToken := srv.Login(t, "member_u1", "MemberPass123")

	// B1: Regular member can read singleton assistant config (200)
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/assistant", memberToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B1] member GET /api/v1/assistant expected 200, got %d body=%s", st, string(raw))
	}

	// E1: Regular member calling PUT /api/v1/assistant -> 403/100403
	st, _, raw = srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", memberToken, []byte(`{"mode":"cli","name":"Hack","cli_type":"claude"}`))
	if st != http.StatusForbidden {
		t.Fatalf("[E1] member PUT /api/v1/assistant expected 403, got %d body=%s", st, string(raw))
	}
	var env apiEnvelope[any]
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100403 {
		t.Fatalf("[E1] expected code 100403, got %d", env.Code)
	}
}

func TestSpec006_B1_B2_E2_SingletonConfigCLIAndLLMAPIModeValidation(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	adminToken := srv.SignToken(t, "admin")

	// Prepare an extra Skill
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/skills", adminToken, mustReadFixture(t, "create_skill.json"))
	if st != http.StatusCreated {
		t.Fatalf("create skill: %d %s", st, string(raw))
	}

	// B1: Default singleton config auto-initialized with mode="cli", cli_type="claude", skill_keys=["grill-me"]
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/assistant", adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B1] GET /api/v1/assistant expected 200, got %d body=%s", st, string(raw))
	}
	var cfgResp apiEnvelope[assistantConfigDTO]
	harness.MustDecodeJSON(t, raw, &cfgResp)
	if cfgResp.Data.Mode != "cli" || cfgResp.Data.CLIType != "claude" || cfgResp.Data.Name == "" {
		t.Fatalf("[B1] unexpected default assistant config: %+v", cfgResp.Data)
	}
	if len(cfgResp.Data.SkillKeys) != 1 || cfgResp.Data.SkillKeys[0] != "grill-me" {
		t.Fatalf("[B1] expected default grill-me skill bound, got %v", cfgResp.Data.SkillKeys)
	}

	// E2: Reject invalid mode, blank name, invalid cli_type, unknown skill, dangerous extra_args, huggingface, SSRF, sensitive env
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"invalid_mode", map[string]any{"mode": "hybrid", "name": "A"}},
		{"blank_name", map[string]any{"mode": "cli", "name": "   ", "cli_type": "claude"}},
		{"invalid_cli_type", map[string]any{"mode": "cli", "name": "A", "cli_type": "custom-cli"}},
		{"unknown_skill", map[string]any{"mode": "cli", "name": "A", "cli_type": "claude", "skill_keys": []string{"no-such-skill"}}},
		{"danger_extra_arg_skip", map[string]any{"mode": "cli", "name": "A", "cli_type": "claude", "extra_args": []string{"--dangerously-skip-permissions"}}},
		{"danger_extra_arg_yolo", map[string]any{"mode": "cli", "name": "A", "cli_type": "claude", "extra_args": []string{"-y"}}},
		{"danger_extra_arg_perm", map[string]any{"mode": "cli", "name": "A", "cli_type": "claude", "extra_args": []string{"--permission-mode=bypassPermissions"}}},
		{"danger_extra_arg_add_dir", map[string]any{"mode": "cli", "name": "A", "cli_type": "claude", "extra_args": []string{"--add-dir", "/etc"}}},
		{"danger_extra_arg_sandbox", map[string]any{"mode": "cli", "name": "A", "cli_type": "claude", "extra_args": []string{"--sandbox=danger-full-access"}}},
		{"removed_huggingface", map[string]any{"mode": "llm_api", "name": "A", "provider": "huggingface", "model": "qwen"}},
		{"llm_missing_model", map[string]any{"mode": "llm_api", "name": "A", "provider": "openai_compatible"}},
		{"llm_bad_base_url", map[string]any{"mode": "llm_api", "name": "A", "provider": "openai_compatible", "model": "gpt-4o", "base_url": "file:///etc/passwd"}},
		{"llm_forbidden_env", map[string]any{"mode": "llm_api", "name": "A", "provider": "openai_compatible", "model": "gpt-4o", "api_key_env": "FORGEFLOW_JWT_SECRET"}},
	} {
		b, _ := json.Marshal(tc.body)
		st, _, raw = srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", adminToken, b)
		if st != http.StatusBadRequest {
			t.Fatalf("[E2] %s expected 400, got %d body=%s", tc.name, st, string(raw))
		}
	}

	// B2: Update to llm_api with encrypted api_key -> never echoes plaintext, preserves on omit, clears on clear_api_key=true
	const secret = "sk-singleton-secret-key-8899"
	llmUpd, _ := json.Marshal(map[string]any{
		"mode":          "llm_api",
		"name":          "LLM 轻量模式小助手",
		"provider":      "openai_compatible",
		"model":         "gpt-4o-mini",
		"api_key":       secret,
		"system_prompt": "Be sharp.",
		"skill_keys":    []string{"grill-me", "assistant-skill"},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", adminToken, llmUpd)
	if st != http.StatusOK {
		t.Fatalf("[B2] PUT llm_api expected 200, got %d body=%s", st, string(raw))
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("[I4] plaintext api_key leaked in PUT /api/v1/assistant response")
	}
	harness.MustDecodeJSON(t, raw, &cfgResp)
	if cfgResp.Data.Mode != "llm_api" || !cfgResp.Data.HasAPIKey || cfgResp.Data.APIKeyMasked == "" || len(cfgResp.Data.SkillKeys) != 2 {
		t.Fatalf("[B2] unexpected llm_api config: %+v", cfgResp.Data)
	}

	// Omit api_key -> preserves encrypted key
	keepKeyUpd, _ := json.Marshal(map[string]any{
		"mode":       "llm_api",
		"name":       "LLM 轻量模式小助手 v2",
		"provider":   "openai_compatible",
		"model":      "gpt-4o-mini",
		"skill_keys": []string{"grill-me"},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", adminToken, keepKeyUpd)
	if st != http.StatusOK {
		t.Fatalf("[B2] preserve key expected 200, got %d body=%s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &cfgResp)
	if !cfgResp.Data.HasAPIKey {
		t.Fatalf("[B2] expected encrypted api_key preserved when omitted")
	}

	// clear_api_key: true -> clears key
	clearKeyUpd, _ := json.Marshal(map[string]any{
		"mode":          "llm_api",
		"name":          "LLM 轻量模式小助手 v3",
		"provider":      "anthropic",
		"model":         "claude-sonnet-4-20250514",
		"clear_api_key": true,
		"skill_keys":    []string{"grill-me"},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", adminToken, clearKeyUpd)
	if st != http.StatusOK {
		t.Fatalf("[B2] clear key expected 200, got %d body=%s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &cfgResp)
	if cfgResp.Data.HasAPIKey || cfgResp.Data.APIKeyMasked != "" {
		t.Fatalf("[B2] expected api_key cleared, got %+v", cfgResp.Data)
	}

	// Switch back to CLI mode with safe extra_args
	cliUpd, _ := json.Marshal(map[string]any{
		"mode":          "cli",
		"name":          "仓库级 CLI 小助手",
		"cli_type":      "claude",
		"extra_args":    []string{"--model", "sonnet"},
		"system_prompt": "Inspect codebase then grill-me.",
		"skill_keys":    []string{"grill-me"},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", adminToken, cliUpd)
	if st != http.StatusOK {
		t.Fatalf("[B2] switch back to cli expected 200, got %d body=%s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &cfgResp)
	if cfgResp.Data.Mode != "cli" || cfgResp.Data.CLIType != "claude" || len(cfgResp.Data.ExtraArgs) != 2 {
		t.Fatalf("[B2] unexpected cli config: %+v", cfgResp.Data)
	}
}

func TestSpec006_B3_E2_E3_MemberIsolatedSessionsAndSpecDirSubset(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := initTempGitRepo(t, allowedRoot, "iso-repo")

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{allowedRoot},
	})
	adminToken := srv.SignToken(t, "admin")
	workerID := waitForBuiltinWorkerID(t, srv, adminToken)

	// Register a Project with spec_dir="docs/specs"
	projBody, _ := json.Marshal(map[string]any{
		"name":           "Isolation Repo",
		"worker_id":      workerID,
		"repo_path":      repoDir,
		"spec_dir":       "docs/specs",
		"workspace_mode": "git_worktree",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/projects", adminToken, projBody)
	if st != http.StatusCreated {
		t.Fatalf("create project: %d %s", st, string(raw))
	}
	var proj apiEnvelope[projectDTO]
	harness.MustDecodeJSON(t, raw, &proj)

	// Create member Bob
	bobReq, _ := json.Marshal(map[string]string{
		"username":     "bob_iso",
		"display_name": "Bob Iso",
		"password":     "BobPass1234",
		"role":         "member",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/users", adminToken, bobReq)
	if st != http.StatusCreated {
		t.Fatalf("create bob: %d %s", st, string(raw))
	}
	var bobUser apiEnvelope[struct {
		ID int64 `json:"id"`
	}]
	harness.MustDecodeJSON(t, raw, &bobUser)
	bobToken := srv.Login(t, "bob_iso", "BobPass1234")

	// E2: Unbound session MUST reject non-empty spec_dir; bound session MUST reject spec_dir outside Project.spec_dir
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"unbound_with_spec_dir", map[string]any{"title": "Bad", "spec_dir": "docs/specs"}},
		{"dot_spec_dir", map[string]any{"title": "Bad", "project_id": proj.Data.ID, "spec_dir": "."}},
		{"outside_project_spec_dir", map[string]any{"title": "Bad", "project_id": proj.Data.ID, "spec_dir": "docs/rfcs"}},
		{"parent_dir_escape", map[string]any{"title": "Bad", "project_id": proj.Data.ID, "spec_dir": "docs/specs/../rfcs"}},
		{"nonexistent_project", map[string]any{"title": "Bad", "project_id": 999999}},
	} {
		b, _ := json.Marshal(tc.body)
		st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistant/sessions", adminToken, b)
		if st != http.StatusBadRequest {
			t.Fatalf("[E2] create session %s expected 400, got %d body=%s", tc.name, st, string(raw))
		}
	}

	// B3: Admin creates a valid session bound to Project + sub-spec_dir "docs/specs/sub"
	adminSessBody, _ := json.Marshal(map[string]any{
		"title":      "Admin Session",
		"project_id": proj.Data.ID,
		"spec_dir":   "docs/specs/sub",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistant/sessions", adminToken, adminSessBody)
	if st != http.StatusCreated {
		t.Fatalf("[B3] create admin session expected 201, got %d body=%s", st, string(raw))
	}
	var adminSess apiEnvelope[sessionDTO]
	harness.MustDecodeJSON(t, raw, &adminSess)
	if adminSess.Data.ProjectID == nil || *adminSess.Data.ProjectID != proj.Data.ID || adminSess.Data.SpecDir != "docs/specs/sub" {
		t.Fatalf("[B3] unexpected admin session: %+v", adminSess.Data)
	}

	// B3: Partial update (title only) preserves project_id & spec_dir
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/assistant/sessions/%d", adminSess.Data.ID), adminToken, []byte(`{"title":"Renamed Admin"}`))
	if st != http.StatusOK {
		t.Fatalf("[B3] partial update expected 200, got %d body=%s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &adminSess)
	if adminSess.Data.Title != "Renamed Admin" || adminSess.Data.ProjectID == nil || *adminSess.Data.ProjectID != proj.Data.ID || adminSess.Data.SpecDir != "docs/specs/sub" {
		t.Fatalf("[B3] partial update wiped project_id/spec_dir: %+v", adminSess.Data)
	}

	// B3: Clearing project_id=null clears spec_dir automatically
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/assistant/sessions/%d", adminSess.Data.ID), adminToken, []byte(`{"project_id":null}`))
	if st != http.StatusOK {
		t.Fatalf("[B3] unbind project expected 200, got %d body=%s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &adminSess)
	if adminSess.Data.ProjectID != nil || adminSess.Data.SpecDir != "" {
		t.Fatalf("[B3] expected project_id=nil and spec_dir='' after unbind, got %+v", adminSess.Data)
	}

	// Bob creates his own session
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistant/sessions", bobToken, []byte(`{"title":"Bob Private Session"}`))
	if st != http.StatusCreated {
		t.Fatalf("[B3] create bob session expected 201, got %d body=%s", st, string(raw))
	}
	var bobSess apiEnvelope[sessionDTO]
	harness.MustDecodeJSON(t, raw, &bobSess)

	// I2 / E3: Cross-user isolation -> Bob sees ONLY his session; accessing Admin's session returns 404/100404 on ALL endpoints
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/assistant/sessions", bobToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B3] bob list sessions: %d %s", st, string(raw))
	}
	var bobList apiEnvelope[struct {
		Items []sessionDTO `json:"items"`
		Total int          `json:"total"`
	}]
	harness.MustDecodeJSON(t, raw, &bobList)
	if bobList.Data.Total != 1 || bobList.Data.Items[0].ID != bobSess.Data.ID {
		t.Fatalf("[I2] bob should only see his own session, got %+v", bobList.Data)
	}

	adminSessURL := fmt.Sprintf("/api/v1/assistant/sessions/%d", adminSess.Data.ID)
	for _, tc := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodPut, adminSessURL, []byte(`{"title":"Steal"}`)},
		{http.MethodGet, adminSessURL + "/messages", nil},
		{http.MethodPost, adminSessURL + "/messages", []byte(`{"content":"hi"}`)},
		{http.MethodDelete, adminSessURL, nil},
	} {
		st, _, raw = srv.DoJSON(t, tc.method, tc.path, bobToken, tc.body)
		if st != http.StatusNotFound {
			t.Fatalf("[I2/E3] cross-user %s %s expected 404 (anti-enumeration), got %d body=%s", tc.method, tc.path, st, string(raw))
		}
		var env apiEnvelope[any]
		harness.MustDecodeJSON(t, raw, &env)
		if env.Code != 100404 {
			t.Fatalf("[E3] expected 100404, got %d", env.Code)
		}
	}

	// I2: Deleting Bob cascades his sessions cleanly
	st, _, raw = srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", bobUser.Data.ID), adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[I2] delete bob expected 200, got %d body=%s", st, string(raw))
	}
}

func TestSpec006_B4_E2_E3_E4_CLIModeStreamingSpecOnlyGuardrailAndMutex(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	fakeBinDir := t.TempDir()
	writeFakeClaudeCLI(t, fakeBinDir)
	repoDir := initTempGitRepo(t, allowedRoot, "cli-asst-repo")

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{allowedRoot},
		Env:                []string{"PATH=" + fakeBinDir + string(os.PathListSeparator) + os.Getenv("PATH")},
	})
	adminToken := srv.SignToken(t, "admin")
	workerID := waitForBuiltinWorkerID(t, srv, adminToken)

	// Register Project
	projBody, _ := json.Marshal(map[string]any{
		"name":           "CLI Assistant Repo",
		"worker_id":      workerID,
		"repo_path":      repoDir,
		"spec_dir":       "docs/specs",
		"workspace_mode": "in_place",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/projects", adminToken, projBody)
	if st != http.StatusCreated {
		t.Fatalf("create project: %d %s", st, string(raw))
	}
	var proj apiEnvelope[projectDTO]
	harness.MustDecodeJSON(t, raw, &proj)

	// E2: Unbound session cannot send message in cli mode -> 400
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistant/sessions", adminToken, []byte(`{"title":"Unbound"}`))
	if st != http.StatusCreated {
		t.Fatalf("create unbound session: %d %s", st, string(raw))
	}
	var unboundSess apiEnvelope[sessionDTO]
	harness.MustDecodeJSON(t, raw, &unboundSess)
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/assistant/sessions/%d/messages", unboundSess.Data.ID), adminToken, []byte(`{"content":"hello"}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E2] cli mode without project_id expected 400, got %d body=%s", st, string(raw))
	}

	// Create bound session #1
	sess1Body, _ := json.Marshal(map[string]any{"title": "Auth Spec Session", "project_id": proj.Data.ID})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistant/sessions", adminToken, sess1Body)
	if st != http.StatusCreated {
		t.Fatalf("create session 1: %d %s", st, string(raw))
	}
	var sess1 apiEnvelope[sessionDTO]
	harness.MustDecodeJSON(t, raw, &sess1)
	msgURL1 := fmt.Sprintf("/api/v1/assistant/sessions/%d/messages", sess1.Data.ID)

	// E2: Empty message rejected with 400
	st, _, _ = srv.DoJSON(t, http.MethodPost, msgURL1, adminToken, []byte(`{"content":"   "}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E2] empty message expected 400, got %d", st)
	}

	// B4: Real SSE streaming turn -> writes docs/specs/001-auth.md, streams thinking/tool_call/tool_result/delta/done with monotonic seq
	sseReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.BaseURL+msgURL1, bytes.NewReader([]byte(`{"content":"MODE_OK_WRITE_SPEC","stream":true}`)))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("Authorization", "Bearer "+adminToken)
	sseResp, err := srv.Client.Do(sseReq)
	if err != nil {
		t.Fatalf("[B4] sse request failed: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		body, _ := io.ReadAll(sseResp.Body)
		t.Fatalf("[B4] expected 200 text/event-stream, got %d ct=%s body=%s", sseResp.StatusCode, sseResp.Header.Get("Content-Type"), string(body))
	}

	var sawThinking, sawToolCall, sawToolResult, sawDelta, sawDone bool
	var lastSeq int64
	var doneRaw string
	curEvent := ""
	scanner := bufio.NewScanner(sseResp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var seqProbe struct {
				Seq int64 `json:"seq"`
			}
			if json.Unmarshal([]byte(dataStr), &seqProbe) == nil && seqProbe.Seq > 0 {
				if seqProbe.Seq <= lastSeq {
					t.Fatalf("[B4] SSE seq not strictly monotonic: got %d after %d", seqProbe.Seq, lastSeq)
				}
				lastSeq = seqProbe.Seq
			}
			switch curEvent {
			case "thinking":
				sawThinking = true
			case "tool_call":
				sawToolCall = true
			case "tool_result":
				sawToolResult = true
			case "delta":
				sawDelta = true
			case "done":
				sawDone = true
				doneRaw = dataStr
			}
		}
	}
	if !sawThinking || !sawToolCall || !sawToolResult || !sawDelta || !sawDone {
		t.Fatalf("[B4] expected SSE events thinking=%v tool_call=%v tool_result=%v delta=%v done=%v", sawThinking, sawToolCall, sawToolResult, sawDelta, sawDone)
	}
	if !strings.Contains(doneRaw, "docs/specs/001-auth.md") {
		t.Fatalf("[B4] done payload missing written_specs docs/specs/001-auth.md: %s", doneRaw)
	}
	// Verify spec file exists on disk and overlay .claude/ was cleaned up
	specBytes, err := os.ReadFile(filepath.Join(repoDir, "docs", "specs", "001-auth.md"))
	if err != nil || !strings.Contains(string(specBytes), "Spec 001: Auth") {
		t.Fatalf("[B4] expected written spec on disk, err=%v content=%q", err, string(specBytes))
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("[B4] temporary .claude overlay was not cleaned up")
	}

	// Verify persisted messages include thinking, tool_calls, and written_specs
	st, _, raw = srv.DoJSON(t, http.MethodGet, msgURL1, adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B3] list messages: %d %s", st, string(raw))
	}
	var msgList apiEnvelope[struct {
		Items []messageDTO `json:"items"`
	}]
	harness.MustDecodeJSON(t, raw, &msgList)
	if len(msgList.Data.Items) != 2 || len(msgList.Data.Items[1].WrittenSpecs) != 1 || msgList.Data.Items[1].WrittenSpecs[0] != "docs/specs/001-auth.md" {
		t.Fatalf("[B3/B4] unexpected persisted messages: %+v", msgList.Data.Items)
	}
	if msgList.Data.Items[1].Thinking == "" || len(msgList.Data.Items[1].ToolCalls) == 0 {
		t.Fatalf("[B4] expected persisted thinking and tool_calls, got %+v", msgList.Data.Items[1])
	}

	// B4: Turn #2 verifies --resume cli_session_id continuity
	st, _, raw = srv.DoJSON(t, http.MethodPost, msgURL1, adminToken, []byte(`{"content":"MODE_RESUME_CHECK","stream":false}`))
	if st != http.StatusOK || !strings.Contains(string(raw), "RESUMED_OK:cli-sess-001") {
		t.Fatalf("[B4] expected --resume cli-sess-001 on turn 2, got %d body=%s", st, string(raw))
	}

	// I1 / E3: spec_only guardrail violations MUST return 409 (100409), revert all changes, and persist 0 broken messages!
	readmeBefore, _ := os.ReadFile(filepath.Join(repoDir, "README.md"))
	gitCfgBefore, _ := os.ReadFile(filepath.Join(repoDir, ".git", "config"))
	for _, tc := range []struct {
		name   string
		prompt string
		verify func(t *testing.T)
	}{
		{
			name:   "outside_write",
			prompt: "MODE_OUTSIDE_WRITE",
			verify: func(t *testing.T) {
				after, _ := os.ReadFile(filepath.Join(repoDir, "README.md"))
				if !bytes.Equal(readmeBefore, after) {
					t.Fatalf("[I1] README.md was not reverted after outside write violation")
				}
				if _, err := os.Stat(filepath.Join(repoDir, "evil.txt")); !os.IsNotExist(err) {
					t.Fatalf("[I1] evil.txt was not deleted after outside write violation")
				}
			},
		},
		{
			name:   "delete_existing_spec",
			prompt: "MODE_DELETE_EXISTING_SPEC",
			verify: func(t *testing.T) {
				after, err := os.ReadFile(filepath.Join(repoDir, "docs", "specs", "001-auth.md"))
				if err != nil || !bytes.Equal(specBytes, after) {
					t.Fatalf("[I1] deleted docs/specs/001-auth.md was not restored from backup: err=%v", err)
				}
			},
		},
		{
			name:   "non_md_in_spec_dir",
			prompt: "MODE_NON_MD_IN_SPEC_DIR",
			verify: func(t *testing.T) {
				if _, err := os.Stat(filepath.Join(repoDir, "docs", "specs", "hack.sh")); !os.IsNotExist(err) {
					t.Fatalf("[I1] non-md file docs/specs/hack.sh was not removed")
				}
			},
		},
		{
			name:   "git_metadata_tamper",
			prompt: "MODE_GIT_TAMPER",
			verify: func(t *testing.T) {
				after, _ := os.ReadFile(filepath.Join(repoDir, ".git", "config"))
				if !bytes.Equal(gitCfgBefore, after) {
					t.Fatalf("[I1] .git/config was not restored after tamper")
				}
			},
		},
	} {
		t.Run("I1_E3_"+tc.name, func(t *testing.T) {
			reqBody, _ := json.Marshal(map[string]any{"content": tc.prompt, "stream": false})
			st, _, raw := srv.DoJSON(t, http.MethodPost, msgURL1, adminToken, reqBody)
			if st != http.StatusConflict {
				t.Fatalf("[I1/E3] %s expected 409, got %d body=%s", tc.name, st, string(raw))
			}
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, raw, &env)
			if env.Code != 100409 {
				t.Fatalf("[E3] expected 100409, got %d", env.Code)
			}
			tc.verify(t)
		})
	}

	// Verify none of the 4 rejected turns persisted messages (still 4 messages from 2 valid turns)
	st, _, raw = srv.DoJSON(t, http.MethodGet, msgURL1, adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("list msgURL1: %d %s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &msgList)
	if len(msgList.Data.Items) != 4 {
		t.Fatalf("[I3] expected 4 messages after 4 rejected turns, got %d", len(msgList.Data.Items))
	}

	// I1 / B4: Bidirectional mutex with non-terminal in_place Run (approval gate paused -> assistant returns 409)
	wfBody, _ := json.Marshal(map[string]any{
		"name":               "InPlace Mutex WF",
		"default_project_id": proj.Data.ID,
		"definition": map[string]any{
			"steps": []map[string]any{
				{"key": "gate", "name": "Gate", "type": "approval", "with": map[string]any{"message": "hold"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", adminToken, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create mutex workflow: %d %s", st, string(raw))
	}
	var wf apiEnvelope[struct {
		ID         int64           `json:"id"`
		Definition json.RawMessage `json:"definition"`
	}]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{
		"name":               "InPlace Mutex WF",
		"status":             "active",
		"default_project_id": proj.Data.ID,
		"definition":         wf.Data.Definition,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), adminToken, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate mutex workflow: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), adminToken, []byte(`{"workspace_mode":"in_place"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger in_place run: %d %s", st, string(raw))
	}
	var runEnv apiEnvelope[struct {
		ID int64 `json:"id"`
	}]
	harness.MustDecodeJSON(t, raw, &runEnv)

	// Wait briefly for step to reach waiting_approval, then assistant turn MUST fail with 409!
	time.Sleep(300 * time.Millisecond)
	st, _, raw = srv.DoJSON(t, http.MethodPost, msgURL1, adminToken, []byte(`{"content":"hello while inplace","stream":false}`))
	if st != http.StatusConflict {
		t.Fatalf("[I1/E3] cli assistant turn during active in_place Run expected 409, got %d body=%s", st, string(raw))
	}
	// Cancel the in_place Run -> mutex released
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/cancel", runEnv.Data.ID), adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("cancel in_place run: %d", st)
	}

	// I1 / B4: Same-repo serial queuing across two sessions (both succeed cleanly without cross-contamination)
	sess2Body, _ := json.Marshal(map[string]any{"title": "Queue Session 2", "project_id": proj.Data.ID})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistant/sessions", adminToken, sess2Body)
	if st != http.StatusCreated {
		t.Fatalf("create session 2: %d %s", st, string(raw))
	}
	var sess2 apiEnvelope[sessionDTO]
	harness.MustDecodeJSON(t, raw, &sess2)
	msgURL2 := fmt.Sprintf("/api/v1/assistant/sessions/%d/messages", sess2.Data.ID)

	var wg sync.WaitGroup
	var stA, stB int
	var rawA, rawB []byte
	wg.Add(2)
	go func() {
		defer wg.Done()
		stA, _, rawA = srv.DoJSON(t, http.MethodPost, msgURL1, adminToken, []byte(`{"content":"MODE_SLOW_QUEUE_A","stream":false}`))
	}()
	go func() {
		defer wg.Done()
		time.Sleep(150 * time.Millisecond)
		stB, _, rawB = srv.DoJSON(t, http.MethodPost, msgURL2, adminToken, []byte(`{"content":"MODE_SLOW_QUEUE_B","stream":false}`))
	}()
	wg.Wait()
	if stA != http.StatusOK || !strings.Contains(string(rawA), "docs/specs/002-queue-a.md") {
		t.Fatalf("[I1] queued turn A failed: %d %s", stA, string(rawA))
	}
	if stB != http.StatusOK || !strings.Contains(string(rawB), "docs/specs/003-queue-b.md") {
		t.Fatalf("[I1] queued turn B failed: %d %s", stB, string(rawB))
	}

	// I3 / B4: Client disconnect mid-turn cancels CLI process group and rolls back uncommitted spec write!
	cancelCtx, cancelFn := context.WithCancel(context.Background())
	cancelReq, _ := http.NewRequestWithContext(cancelCtx, http.MethodPost, srv.BaseURL+msgURL2, bytes.NewReader([]byte(`{"content":"MODE_SLOW_CANCEL","stream":true}`)))
	cancelReq.Header.Set("Content-Type", "application/json")
	cancelReq.Header.Set("Authorization", "Bearer "+adminToken)
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		resp, rErr := srv.Client.Do(cancelReq)
		if rErr == nil && resp != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	// Wait until partial file is written by fake CLI, then disconnect client
	waitDeadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(waitDeadline) {
		if _, err := os.Stat(filepath.Join(repoDir, "docs", "specs", "999-partial.md")); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancelFn()
	<-cancelDone

	// Worker detects cancellation within status poll interval, kills process group, and deletes 999-partial.md
	rollbackDeadline := time.Now().Add(8 * time.Second)
	rolledBack := false
	for time.Now().Before(rollbackDeadline) {
		if _, err := os.Stat(filepath.Join(repoDir, "docs", "specs", "999-partial.md")); os.IsNotExist(err) {
			rolledBack = true
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !rolledBack {
		t.Fatalf("[I3] expected docs/specs/999-partial.md rolled back after client SSE disconnect")
	}
	// Session 2 must still have only the 2 messages from MODE_SLOW_QUEUE_B (no partial message from cancelled turn)
	st, _, raw = srv.DoJSON(t, http.MethodGet, msgURL2, adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("list msgURL2: %d %s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &msgList)
	if len(msgList.Data.Items) != 2 {
		t.Fatalf("[I3] cancelled turn must not persist partial message, got %d messages", len(msgList.Data.Items))
	}
}

func TestSpec006_B4_E4_LLMAPIModeStreamingAndUpstreamFailure(t *testing.T) {
	harness.ResetDB(t, "")

	const secretKey = "sk-llm-mode-super-secret-7788"
	var mu sync.Mutex
	var failUpstream bool
	var capturedAuth string

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		shouldFail := failUpstream
		capturedAuth = r.Header.Get("Authorization")
		mu.Unlock()

		if shouldFail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream error with key " + secretKey))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		events := []string{
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"reasoning_content":"梳理需求边界"}}]}`,
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read_spec","arguments":"{\"path\":\"a.md\"}"}}]}}]}`,
			`{"id":"cmpl-1","choices":[{"index":0,"delta":{"content":"这是 llm_api 流式回复。"}}]}`,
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
	defer mockLLM.Close()

	srv := harness.StartServer(t, "")
	adminToken := srv.SignToken(t, "admin")

	// Switch singleton assistant to llm_api mode
	updBody, _ := json.Marshal(map[string]any{
		"mode":          "llm_api",
		"name":          "LLM 流式小助手",
		"provider":      "openai_compatible",
		"base_url":      mockLLM.URL + "/v1",
		"model":         "deepseek-reasoner",
		"api_key":       secretKey,
		"system_prompt": "You are a spec analyst.",
		"skill_keys":    []string{"grill-me"},
	})
	st, _, raw := srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", adminToken, updBody)
	if st != http.StatusOK {
		t.Fatalf("update to llm_api: %d %s", st, string(raw))
	}

	// Create session (no project required in llm_api mode)
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/assistant/sessions", adminToken, []byte(`{"title":"LLM Mode Chat"}`))
	if st != http.StatusCreated {
		t.Fatalf("create session: %d %s", st, string(raw))
	}
	var sess apiEnvelope[sessionDTO]
	harness.MustDecodeJSON(t, raw, &sess)
	msgURL := fmt.Sprintf("/api/v1/assistant/sessions/%d/messages", sess.Data.ID)

	// B4: SSE streaming in llm_api mode
	sseReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.BaseURL+msgURL, bytes.NewReader([]byte(`{"content":"分析需求","stream":true}`)))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("Authorization", "Bearer "+adminToken)
	sseResp, err := srv.Client.Do(sseReq)
	if err != nil {
		t.Fatalf("llm_api sse failed: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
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
	if !sawThinking || !sawToolCall || !sawDelta || !sawDone {
		t.Fatalf("[B4] llm_api SSE expected thinking=%v tool_call=%v delta=%v done=%v", sawThinking, sawToolCall, sawDelta, sawDone)
	}
	mu.Lock()
	gotAuth := capturedAuth
	mu.Unlock()
	if gotAuth != "Bearer "+secretKey {
		t.Fatalf("[B4] expected decrypted key in Authorization header, got %q", gotAuth)
	}

	// E4: Upstream failure returns 503, never leaks secret, and persists 0 additional messages
	mu.Lock()
	failUpstream = true
	mu.Unlock()
	st, _, raw = srv.DoJSON(t, http.MethodPost, msgURL, adminToken, []byte(`{"content":"trigger fail","stream":false}`))
	if st != http.StatusServiceUnavailable && st != http.StatusGatewayTimeout {
		t.Fatalf("[E4] upstream failure expected 503/504, got %d body=%s", st, string(raw))
	}
	if strings.Contains(string(raw), secretKey) {
		t.Fatalf("[I4] secret leaked in upstream error response!")
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, msgURL, adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("list msgURL: %d %s", st, string(raw))
	}
	var msgList apiEnvelope[struct {
		Items []messageDTO `json:"items"`
	}]
	harness.MustDecodeJSON(t, raw, &msgList)
	if len(msgList.Data.Items) != 2 {
		t.Fatalf("[I3/E4] expected still 2 messages after upstream failure, got %d", len(msgList.Data.Items))
	}

	// E4: Clearing API key (no api_key_env) -> 503 without anonymous upstream call
	clearBody, _ := json.Marshal(map[string]any{
		"mode":          "llm_api",
		"name":          "LLM 无密钥",
		"provider":      "openai_compatible",
		"base_url":      mockLLM.URL + "/v1",
		"model":         "deepseek-reasoner",
		"clear_api_key": true,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, "/api/v1/assistant", adminToken, clearBody)
	if st != http.StatusOK {
		t.Fatalf("clear key: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, msgURL, adminToken, []byte(`{"content":"no key","stream":false}`))
	if st != http.StatusServiceUnavailable {
		t.Fatalf("[E4] missing llm_api credentials expected 503, got %d body=%s", st, string(raw))
	}
}
