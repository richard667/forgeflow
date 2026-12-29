package spec003_ai_dev_workflow_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

type workflowDTO struct {
	ID int64 `json:"id"`
}

type projectDTO struct {
	ID int64 `json:"id"`
}

type stepRunDTO struct {
	StepKey      string         `json:"step_key"`
	Type         string         `json:"type"`
	Status       string         `json:"status"`
	Revision     int32          `json:"revision"`
	Attempt      int32          `json:"attempt"`
	BaseCommit   string         `json:"base_commit"`
	CommitSHA    string         `json:"commit_sha"`
	ExitCode     *int32         `json:"exit_code"`
	Outputs      map[string]any `json:"outputs"`
	ErrorMessage *string        `json:"error_message"`
}

type runDTO struct {
	ID             int64          `json:"id"`
	Status         string         `json:"status"`
	BranchName     string         `json:"branch_name"`
	HeadCommit     string         `json:"head_commit"`
	DeliveryStatus string         `json:"delivery_status"`
	Outputs        map[string]any `json:"outputs"`
	ErrorMessage   *string        `json:"error_message"`
	Steps          []stepRunDTO   `json:"steps"`
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initGitRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "docs", "specs"), 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	mustGit(t, dir, "init", "-b", "main")
	mustGit(t, dir, "config", "user.name", "Spec003 Test")
	mustGit(t, dir, "config", "user.email", "spec003@forgeflow.local")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module demo\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs", "specs", "001-feature.md"), []byte("# Spec 001 Feature\n\nBuild feature cleanly.\n"), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	mustGit(t, dir, "add", "-A")
	mustGit(t, dir, "commit", "-m", "initial commit")
	return mustGit(t, dir, "rev-parse", "HEAD")
}

func waitBuiltinWorkerOnline(t *testing.T, srv *harness.ServerInstance, token string) int64 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workers", token, nil)
		if st == http.StatusOK {
			var env apiEnvelope[struct {
				Items []struct {
					ID        int64  `json:"id"`
					IsBuiltin bool   `json:"is_builtin"`
					Status    string `json:"status"`
				} `json:"items"`
			}]
			harness.MustDecodeJSON(t, raw, &env)
			for _, w := range env.Data.Items {
				if w.IsBuiltin && w.Status == "online" {
					return w.ID
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("builtin local worker did not come online")
	return 0
}

func pollRunStatus(t *testing.T, srv *harness.ServerInstance, token string, runID int64, wantStatuses ...string) runDTO {
	t.Helper()
	want := make(map[string]bool, len(wantStatuses))
	for _, s := range wantStatuses {
		want[s] = true
	}
	deadline := time.Now().Add(25 * time.Second)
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

// TestSpec003_B1_B2_E1_StaticValidationPermissionTighteningAndGlobRules 验证 Spec 003 B1/B2/E1 静态校验：
// - 禁 chat/harness/models/api_key
// - permission_mode 单调收紧（严禁放宽）
// - write_paths 必填且至少含一条正向合法 Glob 规则（拒绝空列表、纯否定列表、非法段）
// - write_paths 下 output_file 必须命中规则
// - fail_on_reject 必须配 output_format="json"
// - 单 Run 可写步骤不得与任何步骤并发、并行 readonly 节点 output_file 不可重名
// - 触发 Run 时校验目标 Worker 满足 cli_type 与 pinned_worker_id
func TestSpec003_B1_B2_E1_StaticValidationPermissionTighteningAndGlobRules(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "repo")
	initGitRepo(t, repoDir)

	fakeBinDir := t.TempDir()
	// 只放 claude（故意不放 gemini，验证触发 Run 时校验 Worker cli_type）
	if err := os.WriteFile(filepath.Join(fakeBinDir, "claude"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{allowedRoot},
		Env:                []string{"PATH=" + fakeBinDir + ":/usr/bin:/bin"},
	})
	token := srv.SignToken(t, "architect")
	builtinID := waitBuiltinWorkerOnline(t, srv, token)

	// 创建 3 个不同默认权限的逻辑 CLI Agent
	for _, agentBody := range []string{
		`{"key":"ro-reviewer","name":"RO Reviewer","cli_type":"claude","permission_mode":"readonly"}`,
		`{"key":"wp-coder","name":"WP Coder","cli_type":"claude","permission_mode":"write_paths"}`,
		`{"key":"gemini-agent","name":"Gemini Agent","cli_type":"gemini","permission_mode":"readonly"}`,
	} {
		st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, []byte(agentBody))
		if st != http.StatusCreated {
			t.Fatalf("create agent: %d %s", st, string(raw))
		}
	}

	projBody, _ := json.Marshal(map[string]any{
		"key":            "s003-proj",
		"name":           "S003 Proj",
		"worker_id":      builtinID,
		"repo_path":      repoDir,
		"default_branch": "main",
		"workspace_mode": "git_worktree",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, projBody)
	if st != http.StatusCreated {
		t.Fatalf("create project: %d %s", st, string(raw))
	}
	var proj apiEnvelope[projectDTO]
	harness.MustDecodeJSON(t, raw, &proj)

	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(`{"name":"S003 Validation","definition":{}}`))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	invalidCases := []struct {
		name string
		spec string
		def  map[string]any
	}{
		{
			name: "plaintext_api_key",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "ro-reviewer", "prompt": "hi", "api_key": "sk-leak"}},
				},
			},
		},
		{
			name: "unknown_agent_ref",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "no-such-agent", "prompt": "hi"}},
				},
			},
		},
		{
			name: "widen_readonly_to_write_paths",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "ro-reviewer", "permission_mode": "write_paths", "write_paths": []string{"**/*.go"}, "prompt": "hi"}},
				},
			},
		},
		{
			name: "widen_write_paths_to_full_auto",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "wp-coder", "permission_mode": "full_auto", "prompt": "hi"}},
				},
			},
		},
		{
			name: "empty_write_paths_rejected",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "wp-coder", "prompt": "hi"}},
				},
			},
		},
		{
			name: "negation_only_write_paths_rejected",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "wp-coder", "write_paths": []string{"!**/*_test.go"}, "prompt": "hi"}},
				},
			},
		},
		{
			name: "invalid_glob_double_star_partial_segment",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "wp-coder", "write_paths": []string{"src/a**b.go"}, "prompt": "hi"}},
				},
			},
		},
		{
			name: "write_paths_output_file_not_matched",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "wp-coder", "write_paths": []string{"**/*.go"}, "output_file": "docs/summary.md", "prompt": "hi"}},
				},
			},
		},
		{
			name: "fail_on_reject_without_json",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "a", "name": "A", "type": "agent", "with": map[string]any{"agent_ref": "ro-reviewer", "fail_on_reject": true, "prompt": "review"}},
				},
			},
		},
		{
			name: "parallel_writable_and_readonly_rejected",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "ro", "name": "RO", "type": "agent", "with": map[string]any{"agent_ref": "ro-reviewer", "prompt": "analyze"}},
					{"key": "wr", "name": "WR", "type": "agent", "with": map[string]any{"agent_ref": "wp-coder", "write_paths": []string{"**/*.go"}, "prompt": "code"}},
				},
			},
		},
		{
			name: "parallel_readonly_duplicate_output_file",
			spec: "E1",
			def: map[string]any{
				"steps": []map[string]any{
					{"key": "p1", "name": "P1", "type": "agent", "with": map[string]any{"agent_ref": "ro-reviewer", "output_file": "artifacts/plan.md", "prompt": "plan 1"}},
					{"key": "p2", "name": "P2", "type": "agent", "with": map[string]any{"agent_ref": "ro-reviewer", "output_file": "artifacts/PLAN.md", "prompt": "plan 2"}},
				},
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"name": "S003 Validation", "status": "active", "definition": tc.def})
			st, _, raw := srv.DoJSON(t, http.MethodPut, wfPath, token, body)
			if st != http.StatusBadRequest {
				t.Fatalf("[%s] %s expected 400, got %d: %s", tc.spec, tc.name, st, string(raw))
			}
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, raw, &env)
			if env.Code != 100400 {
				t.Fatalf("[%s] %s expected 100400, got %d", tc.spec, tc.name, env.Code)
			}
		})
	}

	// B2 + E1: 发布使用 gemini-agent 的纯流程模板允许成功（模板与机器解耦），但在触发到只有 claude 的 Project Worker 时返回 400！
	geminiBody, _ := json.Marshal(map[string]any{
		"name":   "Gemini WF",
		"status": "active",
		"definition": map[string]any{
			"steps": []map[string]any{
				{"key": "g", "name": "G", "type": "agent", "with": map[string]any{"agent_ref": "gemini-agent", "prompt": "analyze"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, geminiBody)
	if st != http.StatusOK {
		t.Fatalf("[B2] publishing pure template with valid agent_ref expected 200, got %d: %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(fmt.Sprintf(`{"project_id":%d}`, proj.Data.ID)))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] triggering gemini agent on worker without gemini CLI expected 400, got %d: %s", st, string(raw))
	}
}

// TestSpec003_B3_B4_B5_B6_B7_E2_E3_E4_EndToEndCLIAgentPipelineAndGuardrails 端到端验证统一 CLI Agent 节点契约：
// - B3: 只读 JSON 评审门禁（fail_on_reject）+ 并行只读方案节点（独立 detached worktree + 归档 output_file）
// - B4: 线性可写 write_paths 编码与测试编写（POSIX Glob + ! 排除 + 精准 git add -- + commit_sha/changed_files）
// - B5/E4: 多 CLI 降级（claude -> codex）在剩余预算内成功；主 CLI 超时不叠加降级立即失败
// - B6: Skills / AGENTS.md 按次隔离注入与无损清理 + FORGEFLOW_* 敏感环境变量净化
// - B7: 结构化 step_events 上报 + approval retry 打回反馈注入
// - E2: 非法 JSON 按 retry 重试；明确 approved=false 立即失败不重试
// - E3: 缺失 input_files、readonly 修改仓库、write_paths 越界/排除文件、篡改 .git/config 均还原并失败
func TestSpec003_B3_B4_B5_B6_B7_E2_E3_E4_EndToEndCLIAgentPipelineAndGuardrails(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "ai-repo")
	initGitRepo(t, repoDir)

	fakeBinDir := t.TempDir()
	reviewCounter := filepath.Join(t.TempDir(), "review_calls.cnt")
	// fake claude 支持各种场景分发，并验证 Skills/AGENTS.md 注入与 FORGEFLOW_JWT_SECRET 被剥离
	fakeClaude := fmt.Sprintf(`#!/bin/sh
set -e
ARGS="$*"
# B6: 验证 FORGEFLOW_JWT_SECRET 绝不泄漏到 CLI 子进程环境
if [ -n "${FORGEFLOW_JWT_SECRET:-}" ]; then
  echo "LEAKED_ENV_DETECTED" >&2
  exit 99
fi

case "$ARGS" in
  *"MODE_REJECT_IMMEDIATE"*)
    n=$(cat %q 2>/dev/null || echo 0); n=$((n+1)); echo "$n" > %q
    echo '{"approved":false,"comments":"missing acceptance criteria"}'
    exit 0
    ;;
  *"MODE_BAD_JSON"*)
    echo 'not valid json at all'
    exit 0
    ;;
  *"MODE_REVIEW_OK"*)
    # 验证按次注入的 Skill 与 AGENTS.md 存在
    test -f .claude/skills/s003-skill/SKILL.md
    test -f AGENTS.md
    echo '{"approved":true,"comments":"spec looks great"}'
    exit 0
    ;;
  *"MODE_PLAN_DEV"*)
    test -f .claude/skills/s003-skill/SKILL.md
    if echo "$ARGS" | grep -q "RETRY_DEV_PLAN_MARKER"; then
      echo '# Dev Plan v2 (Revised with feedback)'
    else
      echo '# Dev Plan v1'
    fi
    exit 0
    ;;
  *"MODE_PLAN_TEST"*)
    test -f .claude/skills/s003-skill/SKILL.md
    echo '# Test Plan v1'
    exit 0
    ;;
  *"MODE_IMPL_CODE"*)
    mkdir -p pkg
    printf 'package pkg\nfunc Hello() string { return "hi" }\n' > pkg/hello.go
    echo '{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"writing pkg/hello.go"},{"type":"text","text":"implemented pkg/hello.go"}]}}'
    exit 0
    ;;
  *"MODE_IMPL_TESTS"*)
    mkdir -p pkg
    printf 'package pkg\nimport "testing"\nfunc TestHello(t *testing.T) {}\n' > pkg/hello_test.go
    echo 'implemented tests'
    exit 0
    ;;
  *"MODE_RO_MUTATE"*)
    echo "illegal" > illegal_ro.txt
    echo 'tried to mutate'
    exit 0
    ;;
  *"MODE_WP_VIOLATE"*)
    mkdir -p pkg
    printf 'package pkg\n' > pkg/excluded_test.go
    echo 'wrote excluded test file'
    exit 0
    ;;
  *"MODE_GIT_TAMPER"*)
    GITDIR=$(git rev-parse --git-common-dir)
    printf '\n# tampered\n' >> "$GITDIR/config"
    echo 'tampered git config'
    exit 0
    ;;
  *"MODE_FALLBACK_FAIL"*)
    echo "primary claude failed" >&2
    exit 1
    ;;
  *"MODE_TIMEOUT_NO_FALLBACK"*)
    sleep 10
    exit 0
    ;;
  *)
    echo "default ok"
    exit 0
    ;;
esac
`, reviewCounter, reviewCounter)

	// fake codex 作为 fallback CLI
	fakeCodex := `#!/bin/sh
set -e
ARGS="$*"
case "$ARGS" in
  *"MODE_FALLBACK_FAIL"*)
    mkdir -p pkg
    printf 'package pkg\n// from codex fallback\n' > pkg/fallback.go
    echo 'codex fallback succeeded'
    exit 0
    ;;
  *"MODE_TIMEOUT_NO_FALLBACK"*)
    echo "FALLBACK_SHOULD_NOT_RUN" > fallback_ran.txt
    echo 'codex should not run after timeout'
    exit 0
    ;;
  *)
    echo "codex ok"
    exit 0
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBinDir, "claude"), []byte(fakeClaude), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fakeBinDir, "codex"), []byte(fakeCodex), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{allowedRoot},
		Env:                []string{"PATH=" + fakeBinDir + ":" + os.Getenv("PATH")},
	})
	token := srv.SignToken(t, "dev")
	builtinID := waitBuiltinWorkerOnline(t, srv, token)

	// 1. 创建 Skill、Project 与跨节点 Agent
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/skills", token, []byte(`{
		"key":"s003-skill",
		"name":"Spec003 Skill",
		"content":"# S003 Skill\nFollow strict rules."
	}`))
	if st != http.StatusCreated {
		t.Fatalf("create skill: %d %s", st, string(raw))
	}
	for _, aBody := range []string{
		`{"key":"reviewer","name":"Reviewer","cli_type":"claude","skill_keys":["s003-skill"],"agents_md":"# Injected AGENTS","permission_mode":"readonly"}`,
		`{"key":"coder","name":"Coder","cli_type":"claude","skill_keys":["s003-skill"],"agents_md":"# Coder AGENTS","permission_mode":"write_paths"}`,
	} {
		st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, []byte(aBody))
		if st != http.StatusCreated {
			t.Fatalf("create agent: %d %s", st, string(raw))
		}
	}

	projBody, _ := json.Marshal(map[string]any{
		"key":            "ai-repo",
		"name":           "AI Repo",
		"worker_id":      builtinID,
		"repo_path":      repoDir,
		"default_branch": "main",
		"spec_dir":       "docs/specs",
		"workspace_mode": "git_worktree",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, projBody)
	if st != http.StatusCreated {
		t.Fatalf("create project: %d %s", st, string(raw))
	}
	var proj apiEnvelope[projectDTO]
	harness.MustDecodeJSON(t, raw, &proj)

	// 2. B3/B4/B6/B7 端到端主链路：review_spec -> (write_dev_plan || write_test_plan) -> approve_plans(retry!) -> implement_code(write_paths excl *_test.go) -> implement_tests(**/*_test.go)
	mainDef := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":  "review_spec",
				"name": "Spec Review Gate",
				"type": "agent",
				"with": map[string]any{
					"agent_ref":       "reviewer",
					"permission_mode": "readonly",
					"input_files":     []string{"${run.spec_path}"},
					"output_format":   "json",
					"fail_on_reject":  true,
					"prompt":          "MODE_REVIEW_OK review ${run.spec_path}",
				},
				"outputs": map[string]any{
					"approved": map[string]any{"from": "json", "path": "$.approved"},
					"comments": map[string]any{"from": "json", "path": "$.comments"},
				},
			},
			{
				"key":        "write_dev_plan",
				"name":       "Dev Plan (Parallel RO)",
				"type":       "agent",
				"depends_on": []string{"review_spec"},
				"with": map[string]any{
					"agent_ref":       "reviewer",
					"permission_mode": "readonly",
					"input_files":     []string{"${run.spec_path}"},
					"output_file":     "artifacts/dev_plan.md",
					"prompt":          "MODE_PLAN_DEV for ${run.spec_path}",
				},
				"outputs": map[string]any{
					"plan_path": map[string]any{"from": "file", "path": "artifacts/dev_plan.md"},
				},
			},
			{
				"key":        "write_test_plan",
				"name":       "Test Plan (Parallel RO)",
				"type":       "agent",
				"depends_on": []string{"review_spec"},
				"with": map[string]any{
					"agent_ref":       "reviewer",
					"permission_mode": "readonly",
					"input_files":     []string{"${run.spec_path}"},
					"output_file":     "artifacts/test_plan.md",
					"prompt":          "MODE_PLAN_TEST for ${run.spec_path}",
				},
				"outputs": map[string]any{
					"plan_path": map[string]any{"from": "file", "path": "artifacts/test_plan.md"},
				},
			},
			{
				"key":        "approve_plans",
				"name":       "Approve Plans",
				"type":       "approval",
				"depends_on": []string{"write_dev_plan", "write_test_plan"},
				"with": map[string]any{
					"message":       "请审阅方案",
					"show_git_diff": true,
					"review_files":  []string{"${steps.write_dev_plan.outputs.plan_path}", "${steps.write_test_plan.outputs.plan_path}"},
					"on_reject_retry": map[string]any{
						"target_step_key": "write_dev_plan",
						"max_retries":     2,
					},
				},
			},
			{
				"key":        "implement_code",
				"name":       "Implement Code",
				"type":       "agent",
				"depends_on": []string{"approve_plans"},
				"with": map[string]any{
					"agent_ref":       "coder",
					"permission_mode": "write_paths",
					"write_paths":     []string{"**/*.go", "!**/*_test.go"},
					"input_files":     []string{"${run.spec_path}", "${steps.write_dev_plan.outputs.plan_path}"},
					"prompt":          "MODE_IMPL_CODE",
				},
				"outputs": map[string]any{
					"changed_files": map[string]any{"from": "builtin", "path": "changed_files"},
					"commit_sha":    map[string]any{"from": "builtin", "path": "commit_sha"},
				},
			},
			{
				"key":        "implement_tests",
				"name":       "Implement Tests",
				"type":       "agent",
				"depends_on": []string{"implement_code"},
				"with": map[string]any{
					"agent_ref":       "coder",
					"permission_mode": "write_paths",
					"write_paths":     []string{"**/*_test.go"},
					"input_files":     []string{"${run.spec_path}", "${steps.write_test_plan.outputs.plan_path}"},
					"prompt":          "MODE_IMPL_TESTS",
				},
				"outputs": map[string]any{
					"test_files": map[string]any{"from": "builtin", "path": "changed_files"},
					"commit_sha": map[string]any{"from": "builtin", "path": "commit_sha"},
				},
			},
		},
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(fmt.Sprintf(`{"name":"AI Pipeline","default_project_id":%d,"definition":{}}`, proj.Data.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)
	actMain, _ := json.Marshal(map[string]any{"name": "AI Pipeline", "status": "active", "default_project_id": proj.Data.ID, "definition": mainDef})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actMain)
	if st != http.StatusOK {
		t.Fatalf("activate main wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"spec_path":"docs/specs/001-feature.md","base_branch":"main","workspace_mode":"git_worktree"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger main run: %d %s", st, string(raw))
	}
	var mainRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &mainRun)

	// 等待并行只读方案完成并进入 approve_plans
	pollRunStatus(t, srv, token, mainRun.Data.ID, "waiting_approval")

	// 验证并行 readonly 节点产物已归档可读且未污染 Git 分支
	st, _, devPlan1 := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/dev_plan.md", mainRun.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(devPlan1), "Dev Plan v1") {
		t.Fatalf("[B3] expected archived dev_plan.md v1, got %d %q", st, string(devPlan1))
	}
	st, _, testPlan1 := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/test_plan.md", mainRun.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(testPlan1), "Test Plan v1") {
		t.Fatalf("[B3] expected archived test_plan.md v1, got %d %q", st, string(testPlan1))
	}

	// B7: approval decision="retry" 打回 write_dev_plan 并注入评论 -> dev_plan.md 更新为 v2
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/approve_plans/approve", mainRun.Data.ID), token, []byte(`{"decision":"retry","comment":"请补充 RETRY_DEV_PLAN_MARKER 章节"}`))
	if st != http.StatusOK {
		t.Fatalf("[B7] retry approval expected 200, got %d: %s", st, string(raw))
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		r := pollRunStatus(t, srv, token, mainRun.Data.ID, "waiting_approval", "running")
		if r.Status == "waiting_approval" && findStep(t, r, "write_dev_plan").Revision == 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	st, _, devPlan2 := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/dev_plan.md", mainRun.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(devPlan2), "Dev Plan v2") {
		t.Fatalf("[B7] expected revised dev_plan.md v2 with retry feedback, got %d %q", st, string(devPlan2))
	}

	// 批准继续执行线性编码 + 写测试
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/approve_plans/approve", mainRun.Data.ID), token, []byte(`{"decision":"approve","comment":"LGTM"}`))
	if st != http.StatusOK {
		t.Fatalf("approve plans: %d %s", st, string(raw))
	}
	doneMain := pollRunStatus(t, srv, token, mainRun.Data.ID, "succeeded")
	implStep := findStep(t, doneMain, "implement_code")
	testStep := findStep(t, doneMain, "implement_tests")
	if fmt.Sprint(implStep.Outputs["changed_files"]) != "[pkg/hello.go]" || implStep.CommitSHA == "" {
		t.Fatalf("[B4] expected implement_code changed_files=[pkg/hello.go] with commit_sha, got %+v", implStep)
	}
	if fmt.Sprint(testStep.Outputs["test_files"]) != "[pkg/hello_test.go]" || testStep.CommitSHA == "" {
		t.Fatalf("[B4] expected implement_tests test_files=[pkg/hello_test.go] with commit_sha, got %+v", testStep)
	}
	// B6: 确认分支提交中绝不包含临时注入的 .claude/、.agents/ 或 AGENTS.md！
	committedFiles := mustGit(t, repoDir, "diff", "--name-only", "main.."+doneMain.BranchName)
	if strings.Contains(committedFiles, ".claude") || strings.Contains(committedFiles, ".agents") || strings.Contains(committedFiles, "AGENTS.md") {
		t.Fatalf("[B6] injected overlay leaked into git commit: %s", committedFiles)
	}
	// B7: 校验 implement_code 结构化事件已落库可读
	st, _, evRaw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/implement_code/events", mainRun.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(evRaw), `"thinking"`) {
		t.Fatalf("[B7] expected structured thinking event recorded for implement_code, got %d %s", st, string(evRaw))
	}

	// 3. E2: fail_on_reject 明确 approved=false 立即失败不重试（即使配置 retry.limit=2）+ 非法 JSON 按 retry 重试耗尽失败
	e2RejectDef := map[string]any{
		"steps": []map[string]any{
			{
				"key":   "gate",
				"name":  "Reject Gate",
				"type":  "agent",
				"retry": map[string]any{"limit": 2, "interval_sec": 0},
				"with": map[string]any{
					"agent_ref":      "reviewer",
					"output_format":  "json",
					"fail_on_reject": true,
					"prompt":         "MODE_REJECT_IMMEDIATE",
				},
			},
			{
				"key":        "after_gate",
				"name":       "Blocked",
				"type":       "command",
				"depends_on": []string{"gate"},
				"with":       map[string]any{"cmd": "echo never"},
			},
		},
	}
	actE2Reject, _ := json.Marshal(map[string]any{"name": "E2 Reject", "status": "active", "default_project_id": proj.Data.ID, "definition": e2RejectDef})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actE2Reject)
	if st != http.StatusOK {
		t.Fatalf("activate e2 reject: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"workspace_mode":"git_worktree"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger e2 reject: %d %s", st, string(raw))
	}
	var e2RejRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &e2RejRun)
	e2RejDone := pollRunStatus(t, srv, token, e2RejRun.Data.ID, "failed")
	if g := findStep(t, e2RejDone, "gate"); g.Status != "failed" || g.Attempt != 1 {
		t.Fatalf("[E2] approved=false must fail immediately on attempt 1 without retry, got %+v", g)
	}
	if findStep(t, e2RejDone, "after_gate").Status != "skipped" {
		t.Fatalf("[E2] downstream of rejected gate must be skipped, got %+v", e2RejDone.Steps)
	}

	e2BadJSONDef := map[string]any{
		"steps": []map[string]any{
			{
				"key":   "bad_json",
				"name":  "Bad JSON",
				"type":  "agent",
				"retry": map[string]any{"limit": 1, "interval_sec": 0},
				"with": map[string]any{
					"agent_ref":     "reviewer",
					"output_format": "json",
					"prompt":        "MODE_BAD_JSON",
				},
			},
		},
	}
	actE2JSON, _ := json.Marshal(map[string]any{"name": "E2 BadJSON", "status": "active", "default_project_id": proj.Data.ID, "definition": e2BadJSONDef})
	_, _, _ = srv.DoJSON(t, http.MethodPut, wfPath, token, actE2JSON)
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"workspace_mode":"git_worktree"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger E2 bad_json: %d %s", st, string(raw))
	}
	var e2JSONRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &e2JSONRun)
	e2JSONDone := pollRunStatus(t, srv, token, e2JSONRun.Data.ID, "failed")
	if bj := findStep(t, e2JSONDone, "bad_json"); bj.Status != "failed" || bj.Attempt != 2 {
		t.Fatalf("[E2] invalid JSON must retry per step.retry (attempt=2), got %+v", bj)
	}

	// 4. E3: 缺失 input_files / readonly 修改文件 / write_paths 越界排除文件 / 篡改 .git/config 均失败且不提交脏变更
	for _, tc := range []struct {
		name string
		step map[string]any
	}{
		{
			name: "missing_input_file",
			step: map[string]any{"key": "s", "name": "S", "type": "agent", "with": map[string]any{"agent_ref": "reviewer", "input_files": []string{"does/not/exist.md"}, "prompt": "hi"}},
		},
		{
			name: "readonly_mutation",
			step: map[string]any{"key": "s", "name": "S", "type": "agent", "with": map[string]any{"agent_ref": "reviewer", "prompt": "MODE_RO_MUTATE"}},
		},
		{
			name: "write_paths_negation_violation",
			step: map[string]any{"key": "s", "name": "S", "type": "agent", "with": map[string]any{"agent_ref": "coder", "write_paths": []string{"**/*.go", "!**/*_test.go"}, "prompt": "MODE_WP_VIOLATE"}},
		},
		{
			name: "git_metadata_tamper",
			step: map[string]any{"key": "s", "name": "S", "type": "agent", "with": map[string]any{"agent_ref": "coder", "write_paths": []string{"**/*.go"}, "prompt": "MODE_GIT_TAMPER"}},
		},
	} {
		t.Run("E3_"+tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"name": "E3 " + tc.name, "status": "active", "default_project_id": proj.Data.ID, "definition": map[string]any{"steps": []map[string]any{tc.step}}})
			st, _, raw := srv.DoJSON(t, http.MethodPut, wfPath, token, body)
			if st != http.StatusOK {
				t.Fatalf("activate %s: %d %s", tc.name, st, string(raw))
			}
			st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"workspace_mode":"git_worktree"}`))
			if st != http.StatusCreated {
				t.Fatalf("trigger %s: %d %s", tc.name, st, string(raw))
			}
			var r apiEnvelope[runDTO]
			harness.MustDecodeJSON(t, raw, &r)
			done := pollRunStatus(t, srv, token, r.Data.ID, "failed")
			if findStep(t, done, "s").CommitSHA != "" || done.DeliveryStatus != "none" {
				t.Fatalf("[E3] %s must revert & not commit any violation, got %+v", tc.name, done)
			}
		})
	}

	// 5. B5 / E4: fallback_cli_types 在主 CLI 非零退出时降级 codex 成功；主 CLI 超时时直接失败绝不叠加降级
	fbDef := map[string]any{
		"steps": []map[string]any{
			{
				"key":  "fb_step",
				"name": "Fallback Step",
				"type": "agent",
				"with": map[string]any{
					"agent_ref":          "coder",
					"write_paths":        []string{"pkg/**"},
					"fallback_cli_types": []string{"codex"},
					"prompt":             "MODE_FALLBACK_FAIL",
				},
			},
		},
	}
	actFB, _ := json.Marshal(map[string]any{"name": "B5 Fallback", "status": "active", "default_project_id": proj.Data.ID, "definition": fbDef})
	_, _, _ = srv.DoJSON(t, http.MethodPut, wfPath, token, actFB)
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"workspace_mode":"git_worktree"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger B5 fallback: %d %s", st, string(raw))
	}
	var fbRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &fbRun)
	fbDone := pollRunStatus(t, srv, token, fbRun.Data.ID, "succeeded")
	if findStep(t, fbDone, "fb_step").CommitSHA == "" {
		t.Fatalf("[B5] expected fallback codex commit to succeed, got %+v", fbDone)
	}

	toDef := map[string]any{
		"steps": []map[string]any{
			{
				"key":         "to_step",
				"name":        "Timeout No Fallback",
				"type":        "agent",
				"timeout_sec": 1,
				"with": map[string]any{
					"agent_ref":          "coder",
					"write_paths":        []string{"**"},
					"fallback_cli_types": []string{"codex"},
					"prompt":             "MODE_TIMEOUT_NO_FALLBACK",
				},
			},
		},
	}
	actTO, _ := json.Marshal(map[string]any{"name": "E4 Timeout", "status": "active", "default_project_id": proj.Data.ID, "definition": toDef})
	_, _, _ = srv.DoJSON(t, http.MethodPut, wfPath, token, actTO)
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"workspace_mode":"git_worktree"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger E4 timeout: %d %s", st, string(raw))
	}
	var toRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &toRun)
	toDone := pollRunStatus(t, srv, token, toRun.Data.ID, "failed")
	if findStep(t, toDone, "to_step").CommitSHA != "" {
		t.Fatalf("[B5/E4] timed out primary CLI must fail immediately without running fallback, got %+v", toDone)
	}
}
