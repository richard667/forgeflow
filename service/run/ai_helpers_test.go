package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richard667/forgeflow/pkg/proxy"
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
