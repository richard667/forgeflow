package ir

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestValidateDefinition_ValidThreeNodeWorkflow(t *testing.T) {
	raw := json.RawMessage(`{
		"schema_version": "v1",
		"params": {"test_target": "./service/run"},
		"steps": [
			{
				"key": "review_spec",
				"name": "Spec 评审",
				"type": "agent",
				"with": {
					"agent_ref": "reviewer",
					"permission_mode": "readonly",
					"input_files": ["${run.spec_path}"],
					"output_format": "json",
					"fail_on_reject": true,
					"prompt": "review ${run.spec_path}"
				},
				"outputs": {
					"approved": {"from": "json", "path": "$.approved"},
					"comments": {"from": "json", "path": "$.comments"}
				}
			},
			{
				"key": "write_dev_plan",
				"name": "开发方案",
				"type": "agent",
				"depends_on": ["review_spec"],
				"with": {
					"agent_ref": "reviewer",
					"permission_mode": "readonly",
					"output_file": "artifacts/dev_plan.md",
					"prompt": "dev plan"
				},
				"outputs": {"plan": {"from": "file", "path": "artifacts/dev_plan.md"}}
			},
			{
				"key": "write_test_plan",
				"name": "测试方案",
				"type": "agent",
				"depends_on": ["review_spec"],
				"with": {
					"agent_ref": "reviewer",
					"permission_mode": "readonly",
					"output_file": "artifacts/test_plan.md",
					"prompt": "test plan"
				},
				"outputs": {"plan": {"from": "file", "path": "artifacts/test_plan.md"}}
			},
			{
				"key": "approve_plans",
				"name": "方案审批",
				"type": "approval",
				"depends_on": ["write_dev_plan", "write_test_plan"],
				"with": {
					"message": "审批方案",
					"show_git_diff": true,
					"review_files": ["${steps.write_dev_plan.outputs.plan}"],
					"on_reject_retry": {"target_step_key": "write_dev_plan", "max_retries": 3}
				}
			},
			{
				"key": "implement_code",
				"name": "写代码",
				"type": "agent",
				"depends_on": ["approve_plans"],
				"with": {
					"agent_ref": "coder",
					"permission_mode": "write_paths",
					"write_paths": ["**/*.go", "!**/*_test.go"],
					"fallback_cli_types": ["codex"],
					"prompt": "implement ${run.spec_path} on ${run.branch}"
				},
				"outputs": {
					"changed_files": {"from": "builtin", "path": "changed_files"},
					"commit_sha": {"from": "builtin", "path": "commit_sha"}
				}
			},
			{
				"key": "verify",
				"name": "构建校验",
				"type": "command",
				"depends_on": ["implement_code"],
				"with": {"cmd": "go test ${params.test_target}"}
			}
		],
		"outputs": {
			"commit": "${steps.implement_code.outputs.commit_sha}"
		}
	}`)

	def, err := ValidateDefinition(raw)
	if err != nil {
		t.Fatalf("expected valid 3-node definition, got error: %v", err)
	}
	if !def.Ancestors["verify"]["review_spec"] || !def.Descendants["review_spec"]["verify"] {
		t.Fatalf("expected transitive DAG relation between review_spec and verify")
	}
	if !ReferencesRunSpecPath(def) {
		t.Fatalf("expected ReferencesRunSpecPath to detect ${run.spec_path}")
	}
	merged, err := ValidateAndMergeParams(def, map[string]any{})
	if err != nil || merged["test_target"] != "./service/run" {
		t.Fatalf("unexpected merged params: %+v err=%v", merged, err)
	}
}

func TestValidateDefinition_RejectsInvalidAndLegacyCases(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantSub string
	}{
		{"empty_steps", `{"steps":[]}`, "non-empty array"},
		{"cycle", `{"steps":[{"key":"a","name":"a","type":"command","depends_on":["b"],"with":{"cmd":"echo a"}},{"key":"b","name":"b","type":"command","depends_on":["a"],"with":{"cmd":"echo b"}}]}`, "cycle"},
		{"removed_models", `{"models":{"m":{"provider":"anthropic","model":"c"}},"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"}}]}`, "models"},
		{"removed_workspace", `{"workspace":"/tmp/x","steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"}}]}`, "workspace"},
		{"removed_chat", `{"steps":[{"key":"c","name":"c","type":"chat","with":{"output_file":"a.md"}}]}`, "unsupported step type"},
		{"removed_harness", `{"steps":[{"key":"h","name":"h","type":"harness","with":{"provider":"claude","prompt":"hi"}}]}`, "unsupported step type"},
		{"plaintext_api_key", `{"steps":[{"key":"a","name":"a","type":"agent","with":{"agent_ref":"r","prompt":"hi","api_key":"sk-secret"}}]}`, "plaintext api_key"},
		{"path_traversal", `{"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"},"outputs":{"f":{"from":"file","path":"../etc/passwd"}}}]}`, ".."},
		{"non_upstream_output_ref", `{"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"},"outputs":{"x":{"from":"file","path":"a.txt"}}},{"key":"b","name":"b","type":"command","depends_on":["a"],"with":{"cmd":"echo ok"}},{"key":"c","name":"c","type":"command","depends_on":["b"],"with":{"cmd":"echo ${steps.missing.outputs.x}"}}]}`, "non-upstream"},
		{"parallel_commands", `{"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo 1"}},{"key":"b","name":"b","type":"command","with":{"cmd":"echo 2"}}]}`, "cannot run concurrently"},
		{"parallel_readonly_dup_output", `{"steps":[{"key":"a","name":"a","type":"agent","with":{"agent_ref":"r","permission_mode":"readonly","output_file":"artifacts/plan.md","prompt":"1"}},{"key":"b","name":"b","type":"agent","with":{"agent_ref":"r","permission_mode":"readonly","output_file":"artifacts/PLAN.md","prompt":"2"}}]}`, "must not share output_file"},
		{"approval_retry_non_agent", `{"steps":[{"key":"c","name":"c","type":"command","with":{"cmd":"echo 1"}},{"key":"ap","name":"ap","type":"approval","depends_on":["c"],"with":{"on_reject_retry":{"target_step_key":"c"}}}]}`, "type agent"},
		{"fail_on_reject_not_json", `{"steps":[{"key":"r","name":"r","type":"agent","with":{"agent_ref":"rev","fail_on_reject":true,"prompt":"review"}}]}`, "output_format='json'"},
		{"unknown_run_var", `{"steps":[{"key":"c","name":"c","type":"command","with":{"cmd":"echo ${run.secret}"}}]}`, "unsupported run variable"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateDefinition(json.RawMessage(tc.raw))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, err.Error())
			}
		})
	}
}

func TestResolveWorkflowBindings_MonotonicPermissionsAndWorkerCheck(t *testing.T) {
	lookup := func(key string) (*MaterializedAgentProfile, error) {
		switch key {
		case "ro":
			return &MaterializedAgentProfile{Key: "ro", CLIType: "claude", PermissionMode: "readonly"}, nil
		case "wp":
			return &MaterializedAgentProfile{Key: "wp", CLIType: "claude", PermissionMode: "write_paths"}, nil
		default:
			return nil, os.ErrNotExist
		}
	}

	// Widening readonly -> write_paths rejected
	widenRaw := json.RawMessage(`{"steps":[{"key":"s","name":"S","type":"agent","with":{"agent_ref":"ro","permission_mode":"write_paths","write_paths":["**/*.go"],"prompt":"code"}}]}`)
	if _, _, err := ResolveWorkflowBindings(widenRaw, nil, lookup); err == nil || !strings.Contains(err.Error(), "cannot widen") {
		t.Fatalf("expected permission widening rejected, got %v", err)
	}

	// Empty write_paths when inheriting write_paths agent rejected
	emptyWP := json.RawMessage(`{"steps":[{"key":"s","name":"S","type":"agent","with":{"agent_ref":"wp","prompt":"code"}}]}`)
	if _, _, err := ResolveWorkflowBindings(emptyWP, nil, lookup); err == nil || !strings.Contains(err.Error(), "write_paths") {
		t.Fatalf("expected empty write_paths rejected, got %v", err)
	}

	// Tightening write_paths -> readonly allowed in parallel with another readonly
	tightRaw := json.RawMessage(`{"steps":[{"key":"a","name":"A","type":"agent","with":{"agent_ref":"wp","permission_mode":"readonly","prompt":"1"}},{"key":"b","name":"B","type":"agent","with":{"agent_ref":"ro","prompt":"2"}}]}`)
	if _, _, err := ResolveWorkflowBindings(tightRaw, nil, lookup); err != nil {
		t.Fatalf("expected tightened parallel readonly steps allowed, got %v", err)
	}

	// Trigger-time worker check fails when worker lacks required cli_type
	if _, _, err := ResolveWorkflowBindings(tightRaw, &BoundWorkerMeta{ID: 1, Name: "w1", Runtimes: []string{"codex"}}, lookup); err == nil {
		t.Fatalf("expected incompatible worker runtime rejected")
	}
}

func TestRenderTemplateWithRunVarsAndStepCap(t *testing.T) {
	out, err := RenderTemplate(
		"spec=${run.spec_path} br=${run.branch} env=${params.env} file=${steps.a.outputs.out}",
		RunVars{SpecPath: "docs/specs/001.md", Branch: "forgeflow/run-9"},
		map[string]any{"env": "prod"},
		map[string]map[string]any{"a": {"out": "artifacts/plan.md"}},
	)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	want := "spec=docs/specs/001.md br=forgeflow/run-9 env=prod file=artifacts/plan.md"
	if out != want {
		t.Fatalf("got %q want %q", out, want)
	}

	steps := make([]map[string]any, 0, MaxWorkflowSteps+1)
	for i := 0; i <= MaxWorkflowSteps; i++ {
		steps = append(steps, map[string]any{
			"key":  fmt.Sprintf("step_%d", i),
			"name": fmt.Sprintf("Step %d", i),
			"type": "command",
			"with": map[string]any{"cmd": "echo ok"},
		})
	}
	tooMany, _ := json.Marshal(map[string]any{"steps": steps})
	if _, err := ValidateDefinition(tooMany); err == nil {
		t.Fatalf("expected >%d steps rejected", MaxWorkflowSteps)
	}
}

func TestResolveWorkspacePath_RejectsSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	secretFile := outside + "/secret.txt"
	_ = os.WriteFile(secretFile, []byte("top-secret"), 0o600)
	_ = os.MkdirAll(ws+"/docs", 0o750)
	_ = os.Symlink(secretFile, ws+"/docs/leak.txt")
	_ = os.Symlink(outside, ws+"/out")
	_ = os.Symlink(outside+"/new-outside.txt", ws+"/dangling.txt")

	for _, bad := range []string{"docs/leak.txt", "out/secret.txt", "out/nonexistent.txt", "dangling.txt"} {
		if _, _, err := ResolveWorkspacePath(ws, bad); err == nil {
			t.Fatalf("expected ResolveWorkspacePath(%q) rejected", bad)
		}
	}
}
