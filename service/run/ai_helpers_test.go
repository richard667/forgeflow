package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/pkg/proxy"
	assistantsvc "github.com/richard667/forgeflow/service/assistant"
	"github.com/richard667/forgeflow/service/ir"
)

func TestParseChatReply(t *testing.T) {
	t.Run("plain_text", func(t *testing.T) {
		r := parseChatReply("请补充接口的分页参数要求。")
		if r.ReadyToComplete || r.DraftSpec != nil || r.AssistantMessage != "请补充接口的分页参数要求。" {
			t.Fatalf("unexpected plain parse: %+v", r)
		}
	})

	t.Run("json_with_fence", func(t *testing.T) {
		raw := "```json\n{\"assistant_message\":\"可以定稿了\",\"ready_to_complete\":true,\"draft_spec\":\"# Spec: Demo\"}\n```"
		r := parseChatReply(raw)
		if !r.ReadyToComplete || r.DraftSpec == nil || *r.DraftSpec != "# Spec: Demo" || r.AssistantMessage != "可以定稿了" {
			t.Fatalf("unexpected json parse: %+v", r)
		}
	})
}

func TestBuildIsolatedHarnessEnv_StripsRealSecret(t *testing.T) {
	const realSecret = "hf_super_secret_do_not_leak_42"
	t.Setenv("HF_TOKEN", realSecret)
	t.Setenv("CUSTOM_COPY", "prefix-"+realSecret)

	ps := &proxy.Server{
		BaseURL:     "http://127.0.0.1:18080",
		Placeholder: "ff-proxy-placeholder-token",
	}
	env := buildIsolatedHarnessEnv(
		"claude",
		ps,
		ir.ModelConfig{Provider: "huggingface", Model: "Qwen/Qwen2.5-Coder-32B-Instruct", APIKeyEnv: "HF_TOKEN"},
		true,
		map[string]ir.ModelConfig{
			"hf_coder": {Provider: "huggingface", Model: "Qwen/Qwen2.5-Coder-32B-Instruct", APIKeyEnv: "HF_TOKEN"},
		},
		realSecret,
		[]string{"artifacts/spec.md"},
		[]string{"cmd/"},
	)

	joined := strings.Join(env, "\n")
	if strings.Contains(joined, realSecret) {
		t.Fatalf("real secret leaked into harness child env!")
	}
	if !strings.Contains(joined, "ANTHROPIC_API_KEY=ff-proxy-placeholder-token") {
		t.Fatalf("expected placeholder token in ANTHROPIC_API_KEY")
	}
	if !strings.Contains(joined, "ANTHROPIC_BASE_URL=http://127.0.0.1:18080") {
		t.Fatalf("expected proxy base url in ANTHROPIC_BASE_URL")
	}
}

func TestSnapshotAndSyncChangedFiles(t *testing.T) {
	mainWS := t.TempDir()
	sandboxWS := t.TempDir()

	if err := os.WriteFile(filepath.Join(mainWS, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatalf("write keep: %v", err)
	}
	if err := copyDirContents(mainWS, sandboxWS); err != nil {
		t.Fatalf("copy: %v", err)
	}
	before, err := snapshotWorkspace(sandboxWS)
	if err != nil {
		t.Fatalf("before snap: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(sandboxWS, "cmd"), 0o750); err != nil {
		t.Fatalf("mkdir cmd: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sandboxWS, "cmd", "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	after, err := snapshotWorkspace(sandboxWS)
	if err != nil {
		t.Fatalf("after snap: %v", err)
	}

	changed := diffSnapshots(before, after)
	if len(changed) != 1 || changed[0] != "cmd/main.go" {
		t.Fatalf("unexpected changed files: %v", changed)
	}
	if err := syncChangedFiles(sandboxWS, mainWS, changed, after); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(mainWS, "cmd", "main.go"))
	if err != nil || string(data) != "package main\n" {
		t.Fatalf("synced file mismatch: err=%v data=%q", err, string(data))
	}
}

func TestIsCLIAgentChat_R02LegacySnapshotCompatibility(t *testing.T) {
	// Legacy 37354f0 snapshot: agent_ref + materialized model_ref, no materialized_agent -> MUST use LLM branch
	legacy := &ir.ChatWith{
		AgentRef: "legacy-analyst",
		ModelRef: "__agent_legacy-analyst",
	}
	if isCLIAgentChat(legacy) {
		t.Fatalf("expected legacy 37354f0 chat snapshot to use LLM branch, not CLI worker")
	}

	// Modern CLI Agent snapshot with materialized_agent -> MUST use CLI worker branch
	modern := &ir.ChatWith{
		AgentRef:          "mac-claude",
		MaterializedAgent: &ir.MaterializedAgentProfile{Key: "mac-claude", CLIType: "claude"},
	}
	if !isCLIAgentChat(modern) {
		t.Fatalf("expected modern CLI agent snapshot to use CLI worker branch")
	}
}

func TestResolveLLMRequestForStep_F05NoDuplicateAssistantSystemPrompt(t *testing.T) {
	t.Setenv("TEST_ASST_KEY", "sk-f05-test")
	prevResolver := resolveAssistantRuntime
	defer func() { resolveAssistantRuntime = prevResolver }()

	resolveAssistantRuntime = func(_ context.Context, key string) (assistantsvc.RuntimeConfig, error) {
		return assistantsvc.RuntimeConfig{
			Assistant:   assistantsvc.Assistant{Key: key, APIKeyEnv: "TEST_ASST_KEY"},
			APIKeyPlain: "sk-decrypted-f05",
		}, nil
	}

	raw := json.RawMessage(`{
		"schema_version": "v1",
		"steps": [
			{
				"key": "clarify",
				"name": "Clarify",
				"type": "chat",
				"with": {
					"assistant_ref": "req-helper",
					"output_file": "artifacts/spec.md"
				}
			}
		]
	}`)
	composedSys := "You are the platform assistant.\n\n### Skill: Grill Me\nAsk deep questions."
	_, def, err := ir.ResolveWorkflowBindings(
		raw,
		nil,
		nil,
		func(key string) (*ir.ResolvedAssistantMeta, error) {
			return &ir.ResolvedAssistantMeta{
				Key:          key,
				Name:         "Helper",
				Provider:     "openai_compatible",
				Model:        "gpt-4o-mini",
				APIKeyEnv:    "TEST_ASST_KEY",
				SystemPrompt: composedSys,
			}, nil
		},
	)
	if err != nil {
		t.Fatalf("ResolveWorkflowBindings failed: %v", err)
	}

	cw := def.Steps[0].ChatWith
	if cw.SystemPrompt != "" {
		t.Fatalf("[F05] expected with.system_prompt to remain empty when frozen in def.Assistants, got %q", cw.SystemPrompt)
	}

	// 1. Fresh snapshot with chatFormatInstruction
	req, err := resolveLLMRequestForStep(context.Background(), def, cw.ModelRef, cw.AssistantRef, cw.SystemPrompt+chatFormatInstruction, []llm.Message{
		{Role: "user", Content: "hi"},
	}, false)
	if err != nil {
		t.Fatalf("resolveLLMRequestForStep failed: %v", err)
	}
	if cnt := strings.Count(req.System, "### Skill: Grill Me"); cnt != 1 {
		t.Fatalf("[F05] expected Skill content once in req.System, got %d times:\n%s", cnt, req.System)
	}
	if cnt := strings.Count(req.System, "You are the platform assistant."); cnt != 1 {
		t.Fatalf("[F05] expected base system prompt once in req.System, got %d times:\n%s", cnt, req.System)
	}
	if !strings.Contains(req.System, "assistant_message") {
		t.Fatalf("[F05] expected chatFormatInstruction preserved in req.System")
	}

	// 2. Legacy snapshot that already had composedSys copied into with.system_prompt
	legacyReq, err := resolveLLMRequestForStep(context.Background(), def, cw.ModelRef, cw.AssistantRef, composedSys+chatFormatInstruction, []llm.Message{
		{Role: "user", Content: "hi"},
	}, false)
	if err != nil {
		t.Fatalf("legacy resolveLLMRequestForStep failed: %v", err)
	}
	if cnt := strings.Count(legacyReq.System, "### Skill: Grill Me"); cnt != 1 {
		t.Fatalf("[F05] expected Skill content once on legacy snapshot, got %d times:\n%s", cnt, legacyReq.System)
	}

	// 3. Decryption / non-NotFound error must be propagated, never swallowed
	resolveAssistantRuntime = func(_ context.Context, _ string) (assistantsvc.RuntimeConfig, error) {
		return assistantsvc.RuntimeConfig{}, errcode.ServiceUnavailable("failed to decrypt assistant credentials", nil)
	}
	if _, err := resolveLLMRequestForStep(context.Background(), def, cw.ModelRef, cw.AssistantRef, "", nil, false); err == nil || !strings.Contains(err.Error(), "decrypt") {
		t.Fatalf("[F05] expected decrypt error propagated, got %v", err)
	}

	// 4. NotFound with valid frozen APIKeyEnv falls back cleanly
	resolveAssistantRuntime = func(_ context.Context, _ string) (assistantsvc.RuntimeConfig, error) {
		return assistantsvc.RuntimeConfig{}, errcode.NotFound("assistant deleted")
	}
	if fbReq, err := resolveLLMRequestForStep(context.Background(), def, cw.ModelRef, cw.AssistantRef, "", nil, false); err != nil || fbReq.APIKeyEnv != "TEST_ASST_KEY" {
		t.Fatalf("[F05] expected NotFound fallback to frozen APIKeyEnv, got req=%+v err=%v", fbReq, err)
	}

	// 5. Missing both encrypted key and env var must fail explicitly (no anonymous request)
	t.Setenv("TEST_ASST_KEY", "")
	if _, err := resolveLLMRequestForStep(context.Background(), def, cw.ModelRef, cw.AssistantRef, "", nil, false); err == nil {
		t.Fatalf("[F05/F11] expected error when assistant has no available credentials")
	}

	// 6. R56: Recreated assistant (different ID) or endpoint changed must reject credentials mismatch
	frozenMeta := def.Assistants["req-helper"]
	frozenMeta.AssistantID = 42
	frozenMeta.BaseURL = "http://127.0.0.1:9001/v1"
	def.Assistants["req-helper"] = frozenMeta

	resolveAssistantRuntime = func(_ context.Context, key string) (assistantsvc.RuntimeConfig, error) {
		return assistantsvc.RuntimeConfig{
			Assistant: assistantsvc.Assistant{
				ID:       99, // Recreated with same key but different immutable ID!
				Key:      key,
				Provider: "openai_compatible",
				BaseURL:  "http://127.0.0.1:9001/v1",
			},
			APIKeyPlain: "sk-new-assistant-secret",
		}, nil
	}
	if _, err := resolveLLMRequestForStep(context.Background(), def, cw.ModelRef, cw.AssistantRef, "", nil, false); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("[R56] expected credentials mismatch when assistant ID changed, got %v", err)
	}

	resolveAssistantRuntime = func(_ context.Context, key string) (assistantsvc.RuntimeConfig, error) {
		return assistantsvc.RuntimeConfig{
			Assistant: assistantsvc.Assistant{
				ID:       42,
				Key:      key,
				Provider: "openai_compatible",
				BaseURL:  "http://127.0.0.1:9999/v1", // Endpoint mutated!
			},
			APIKeyPlain: "sk-same-id-different-endpoint",
		}, nil
	}
	if _, err := resolveLLMRequestForStep(context.Background(), def, cw.ModelRef, cw.AssistantRef, "", nil, false); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("[R56] expected credentials mismatch when assistant BaseURL changed, got %v", err)
	}
}
