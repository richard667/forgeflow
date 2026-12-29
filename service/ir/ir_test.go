package ir

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestValidateDefinition_ValidAIWorkflow(t *testing.T) {
	raw := json.RawMessage(`{
		"schema_version": "v1",
		"params": {"service_name": "demo", "deploy_env": "staging"},
		"models": {
			"analyst_llm": {"provider": "anthropic", "model": "claude-sonnet-4-20250514", "api_key_env": "ANTHROPIC_API_KEY"},
			"hf_coder": {"provider": "huggingface", "model": "Qwen/Qwen2.5-Coder-32B-Instruct", "base_url": "https://router.huggingface.co/v1", "api_key_env": "HF_TOKEN"}
		},
		"steps": [
			{
				"key": "clarify_spec",
				"name": "需求对话",
				"type": "chat",
				"with": {"model_ref": "analyst_llm", "system_prompt": "analyst", "initial_prompt": "for ${params.service_name}", "output_file": "artifacts/spec.md"},
				"outputs": {"spec_path": {"from": "file", "path": "artifacts/spec.md"}}
			},
			{
				"key": "review_spec",
				"name": "Spec 评审",
				"type": "agent",
				"depends_on": ["clarify_spec"],
				"with": {
					"model_ref": "analyst_llm",
					"system_prompt": "reviewer",
					"input_files": ["${steps.clarify_spec.outputs.spec_path}"],
					"output_format": "json",
					"on_reject": {"target_step_key": "clarify_spec", "max_revisions": 3}
				},
				"outputs": {
					"approved": {"from": "json", "path": "$.approved"},
					"comments": {"from": "json", "path": "$.comments"}
				}
			},
			{
				"key": "implement_code",
				"name": "写代码",
				"type": "harness",
				"depends_on": ["review_spec"],
				"with": {"provider": "claude", "fallback": [{"provider": "codex"}], "model_ref": "hf_coder", "write_paths": ["cmd/", "service/"], "prompt": "code"},
				"outputs": {"changed_files": {"from": "builtin", "path": "changed_files"}}
			},
			{
				"key": "implement_tests",
				"name": "写测试",
				"type": "harness",
				"depends_on": ["review_spec"],
				"with": {"provider": "claude", "model_ref": "hf_coder", "write_paths": ["conformance/", "tests/"], "prompt": "test"},
				"outputs": {"test_files": {"from": "builtin", "path": "changed_files"}}
			},
			{
				"key": "deploy_and_test",
				"name": "部署测试",
				"type": "command",
				"depends_on": ["implement_code", "implement_tests"],
				"with": {"env": {"DEPLOY_ENV": "${params.deploy_env}"}, "cmd": "echo ok"},
				"outputs": {"report_path": {"from": "file", "path": "artifacts/test_report.json"}}
			}
		],
		"outputs": {
			"spec": "${steps.clarify_spec.outputs.spec_path}",
			"test_report": "${steps.deploy_and_test.outputs.report_path}"
		}
	}`)

	def, err := ValidateDefinition(raw)
	if err != nil {
		t.Fatalf("expected valid definition, got error: %v", err)
	}
	if !def.Ancestors["deploy_and_test"]["clarify_spec"] {
		t.Fatalf("expected clarify_spec to be transitive ancestor of deploy_and_test")
	}
	if !def.Descendants["clarify_spec"]["deploy_and_test"] {
		t.Fatalf("expected deploy_and_test to be transitive descendant of clarify_spec")
	}
	merged, err := ValidateAndMergeParams(def, map[string]any{"deploy_env": "prod"})
	if err != nil {
		t.Fatalf("expected valid params, got %v", err)
	}
	if merged["deploy_env"] != "prod" || merged["service_name"] != "demo" {
		t.Fatalf("unexpected merged params: %+v", merged)
	}
}

func TestValidateDefinition_RejectsInvalidCases(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantSub string
	}{
		{
			name:    "empty_steps",
			raw:     `{"steps":[]}`,
			wantSub: "non-empty array",
		},
		{
			name:    "cycle",
			raw:     `{"steps":[{"key":"a","name":"a","type":"command","depends_on":["b"],"with":{"cmd":"echo a"}},{"key":"b","name":"b","type":"command","depends_on":["a"],"with":{"cmd":"echo b"}}]}`,
			wantSub: "cycle",
		},
		{
			name:    "unknown_dep",
			raw:     `{"steps":[{"key":"a","name":"a","type":"command","depends_on":["missing"],"with":{"cmd":"echo a"}}]}`,
			wantSub: "unknown step",
		},
		{
			name:    "plaintext_api_key",
			raw:     `{"models":{"m":{"provider":"anthropic","model":"c","api_key":"sk-secret"}},"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"}}]}`,
			wantSub: "plaintext api_key",
		},
		{
			name:    "path_traversal",
			raw:     `{"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"},"outputs":{"f":{"from":"file","path":"../etc/passwd"}}}]}`,
			wantSub: "..",
		},
		{
			name:    "absolute_path",
			raw:     `{"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"},"outputs":{"f":{"from":"file","path":"/tmp/x"}}}]}`,
			wantSub: "absolute path",
		},
		{
			name:    "non_upstream_output_ref",
			raw:     `{"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"},"outputs":{"x":{"from":"file","path":"a.txt"}}},{"key":"b","name":"b","type":"command","with":{"cmd":"cat ${steps.a.outputs.x}"}}]}`,
			wantSub: "non-upstream",
		},
		{
			name:    "top_level_output_undeclared_key",
			raw:     `{"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"}}],"outputs":{"bad":"${steps.a.outputs.missing}"}}`,
			wantSub: "undeclared output",
		},
		{
			name:    "on_reject_non_chat",
			raw:     `{"models":{"m":{"provider":"anthropic","model":"c"}},"steps":[{"key":"a","name":"a","type":"command","with":{"cmd":"echo"}},{"key":"r","name":"r","type":"agent","depends_on":["a"],"with":{"model_ref":"m","system_prompt":"r","on_reject":{"target_step_key":"a"}}}]}`,
			wantSub: "type chat",
		},
		{
			name:    "parallel_harness_overlapping_write_paths",
			raw:     `{"steps":[{"key":"h1","name":"h1","type":"harness","with":{"provider":"claude","prompt":"p","write_paths":["cmd/"]}},{"key":"h2","name":"h2","type":"harness","with":{"provider":"codex","prompt":"p","write_paths":["cmd/server/"]}}]}`,
			wantSub: "overlapping write_paths",
		},
		{
			name:    "parallel_harness_missing_write_paths",
			raw:     `{"steps":[{"key":"h1","name":"h1","type":"harness","with":{"provider":"claude","prompt":"p","write_paths":["cmd/"]}},{"key":"h2","name":"h2","type":"harness","with":{"provider":"codex","prompt":"p"}}]}`,
			wantSub: "non-overlapping write_paths",
		},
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

func TestRenderTemplateAndExtractJSONPath(t *testing.T) {
	out, err := RenderTemplate(
		"env=${params.env}, file=${steps.clarify.outputs.spec}",
		map[string]any{"env": "prod"},
		map[string]map[string]any{"clarify": {"spec": "artifacts/spec.md"}},
	)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	if out != "env=prod, file=artifacts/spec.md" {
		t.Fatalf("unexpected rendered string: %q", out)
	}

	var parsed any
	_ = json.Unmarshal([]byte(`{"approved":true,"nested":{"comments":"looks good"}}`), &parsed)
	val, ok := ExtractJSONPath(parsed, "$.nested.comments")
	if !ok || val != "looks good" {
		t.Fatalf("unexpected jsonpath value: ok=%v val=%v", ok, val)
	}
}

func TestResolveWorkflowBindings_R02LegacyAgentRefFallbackToAssistant(t *testing.T) {
	raw := []byte(`{
		"schema_version": "v1",
		"steps": [
			{
				"key": "clarify",
				"name": "Clarify",
				"type": "chat",
				"with": {
					"agent_ref": "legacy-analyst",
					"output_file": "artifacts/spec.md"
				}
			}
		]
	}`)

	resolvedRaw, def, err := ResolveWorkflowBindings(
		raw,
		nil,
		func(key string) (*MaterializedAgentProfile, error) {
			return nil, os.ErrNotExist
		},
		func(key string) (*ResolvedAssistantMeta, error) {
			if key == "legacy-analyst" {
				return &ResolvedAssistantMeta{
					Key:          "legacy-analyst",
					Name:         "Legacy Analyst",
					SystemPrompt: "Legacy system prompt",
				}, nil
			}
			return nil, os.ErrNotExist
		},
	)
	if err != nil {
		t.Fatalf("expected legacy agent_ref fallback to assistant, got err: %v", err)
	}
	if len(def.Steps) != 1 || def.Steps[0].ChatWith == nil {
		t.Fatalf("unexpected resolved def: %+v", def)
	}
	if def.Steps[0].ChatWith.AssistantRef != "legacy-analyst" || def.Steps[0].ChatWith.AgentRef != "" {
		t.Fatalf("expected agent_ref rewritten to assistant_ref, got %+v raw=%s", def.Steps[0].ChatWith, string(resolvedRaw))
	}
	if def.Steps[0].ChatWith.SystemPrompt != "" {
		t.Fatalf("expected with.system_prompt not duplicated when assistant frozen, got %q", def.Steps[0].ChatWith.SystemPrompt)
	}
	if def.Assistants["legacy-analyst"].SystemPrompt != "Legacy system prompt" {
		t.Fatalf("expected legacy system prompt frozen in def.Assistants, got %+v", def.Assistants["legacy-analyst"])
	}

	// R02: 严格模式（新模板发布上线）禁止不存在的 CLI agent_ref 静默回退到同名助手。
	if _, _, strictErr := ResolveWorkflowBindingsStrict(
		raw,
		nil,
		func(key string) (*MaterializedAgentProfile, error) {
			return nil, os.ErrNotExist
		},
		func(key string) (*ResolvedAssistantMeta, error) {
			return &ResolvedAssistantMeta{Key: key, Name: "Same Name Assistant"}, nil
		},
	); strictErr == nil {
		t.Fatalf("[R02] expected ResolveWorkflowBindingsStrict to reject missing CLI agent_ref even when assistant shares key")
	}
}

func TestValidateDefinition_R30_R31_StepKeyAndOutputPathRefValidation(t *testing.T) {
	// R30: Slash or space in step key must be rejected
	for _, badKey := range []string{"step/1", " leading", "trailing ", "a b"} {
		raw := []byte(`{"schema_version":"v1","steps":[{"key":"` + badKey + `","name":"Bad","type":"command","with":{"cmd":"echo hi"}}]}`)
		if _, err := ValidateDefinition(raw); err == nil {
			t.Fatalf("[R30] expected invalid step key %q rejected", badKey)
		}
	}

	// R31: Reference to unknown step inside outputs[k].path must be rejected at validation time
	rawBadRef := []byte(`{
		"schema_version": "v1",
		"steps": [
			{
				"key": "s1",
				"name": "Step 1",
				"type": "command",
				"with": {"cmd": "echo hi"},
				"outputs": {
					"report": {"from": "file", "path": "${steps.ghost.outputs.file}"}
				}
			}
		]
	}`)
	if _, err := ValidateDefinition(rawBadRef); err == nil {
		t.Fatalf("[R31] expected unknown step ref in outputs.path rejected")
	}
}

func TestResolveWorkspacePath_F02RejectsSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	secretFile := outside + "/secret.txt"
	if err := os.WriteFile(secretFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.MkdirAll(ws+"/docs", 0o750); err != nil {
		t.Fatalf("mkdir docs: %v", err)
	}
	// Symlink to external file
	if err := os.Symlink(secretFile, ws+"/docs/leak.txt"); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	// Symlink to external directory
	if err := os.Symlink(outside, ws+"/out"); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	// Dangling symlink to non-existent external file
	if err := os.Symlink(outside+"/new-outside.txt", ws+"/dangling.txt"); err != nil {
		t.Fatalf("symlink dangling: %v", err)
	}

	for _, bad := range []string{"docs/leak.txt", "out/secret.txt", "out/nonexistent.txt", "dangling.txt"} {
		if _, _, err := ResolveWorkspacePath(ws, bad); err == nil {
			t.Fatalf("[F02] expected ResolveWorkspacePath(%q) to reject symlink escape, got nil", bad)
		}
	}

	// Normal non-existent nested file inside workspace must still succeed
	if _, rel, err := ResolveWorkspacePath(ws, "docs/new/spec.md"); err != nil || rel != "docs/new/spec.md" {
		t.Fatalf("[F02] expected normal nested path allowed, got rel=%q err=%v", rel, err)
	}

	// Internal symlink allowed for read, rejected for write
	if err := os.WriteFile(ws+"/inside.txt", []byte("ok"), 0o600); err != nil {
		t.Fatalf("write inside: %v", err)
	}
	if err := os.Symlink(ws+"/inside.txt", ws+"/inside_link.txt"); err != nil {
		t.Fatalf("symlink internal: %v", err)
	}
	if _, _, err := ResolveWorkspacePath(ws, "inside_link.txt"); err != nil {
		t.Fatalf("[F02] expected internal symlink readable, got err=%v", err)
	}
	if _, _, err := ResolveWorkspaceWritePath(ws, "inside_link.txt"); err == nil {
		t.Fatalf("[F02] expected ResolveWorkspaceWritePath to reject writing through symlink")
	}
}

func TestParseDefinitionSnapshot_R47AllowsLegacyKeysWhileStrictRejects(t *testing.T) {
	legacyRaw := json.RawMessage(`{
		"schema_version": "v1",
		"models": {"m1": {"provider": "openai_compatible", "model": "gpt-4o-mini", "api_key_env": "KEY"}},
		"steps": [
			{
				"key": "_ask",
				"name": "Legacy Underscore Step",
				"type": "chat",
				"with": {"model_ref": "m1", "system_prompt": "hi", "output_file": "artifacts/spec.md"},
				"outputs": {"_spec": {"from": "file", "path": "artifacts/spec.md"}}
			}
		]
	}`)
	if _, err := ValidateDefinition(legacyRaw); err == nil {
		t.Fatalf("[R30] strict ValidateDefinition must reject leading underscore key '_ask'")
	}
	def, err := ParseDefinitionSnapshot(legacyRaw)
	if err != nil {
		t.Fatalf("[R47] ParseDefinitionSnapshot must accept historical '_ask' key, got err: %v", err)
	}
	if def.StepMap["_ask"] == nil {
		t.Fatalf("[R47] expected _ask in parsed StepMap")
	}

	// Ensure normal keys containing 't', 'r', 'n' (like prep / turn / review_spec) also parse cleanly
	normalRaw := json.RawMessage(`{"schema_version":"v1","steps":[{"key":"prep_turn","name":"Prep","type":"command","with":{"cmd":"echo ok"}}]}`)
	if _, err := ParseDefinitionSnapshot(normalRaw); err != nil {
		t.Fatalf("[R47] ParseDefinitionSnapshot must accept keys with t/r/n, got err: %v", err)
	}
}

func TestValidateDefinition_SecurityEnvSSRFAndStepCap(t *testing.T) {
	badEnv := json.RawMessage(`{
		"schema_version": "v1",
		"models": {"m1": {"provider": "openai_compatible", "model": "gpt-4o", "api_key_env": "FORGEFLOW_JWT_SECRET"}},
		"steps": [{"key": "s1", "name": "S1", "type": "command", "with": {"cmd": "echo hi"}}]
	}`)
	if _, err := ValidateDefinition(badEnv); err == nil {
		t.Fatalf("expected protected FORGEFLOW_JWT_SECRET api_key_env rejected")
	}

	badSSRF := json.RawMessage(`{
		"schema_version": "v1",
		"models": {"m1": {"provider": "openai_compatible", "model": "gpt-4o", "base_url": "http://169.254.169.254/latest/meta-data/"}},
		"steps": [{"key": "s1", "name": "S1", "type": "command", "with": {"cmd": "echo hi"}}]
	}`)
	if _, err := ValidateDefinition(badSSRF); err == nil {
		t.Fatalf("expected IMDS base_url rejected")
	}

	// Exceeding MaxWorkflowSteps (101 steps) must be rejected
	steps := make([]map[string]any, 0, MaxWorkflowSteps+1)
	for i := 0; i <= MaxWorkflowSteps; i++ {
		steps = append(steps, map[string]any{
			"key":  fmt.Sprintf("step_%d", i),
			"name": fmt.Sprintf("Step %d", i),
			"type": "command",
			"with": map[string]any{"cmd": "echo ok"},
		})
	}
	tooMany, _ := json.Marshal(map[string]any{
		"schema_version": "v1",
		"steps":          steps,
	})
	if _, err := ValidateDefinition(tooMany); err == nil {
		t.Fatalf("expected workflow with %d steps rejected", MaxWorkflowSteps+1)
	}
}
