package workerclient

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInjectAgentOverlayAndCleanup(t *testing.T) {
	workDir := t.TempDir()
	origAgentsPath := filepath.Join(workDir, "AGENTS.md")
	const origContent = "# Original Repo Rules\n"
	if err := os.WriteFile(origAgentsPath, []byte(origContent), 0o600); err != nil {
		t.Fatalf("write original AGENTS.md: %v", err)
	}

	prof := &AgentProfile{
		Key:      "coder",
		CLIType:  "claude",
		AgentsMD: "# Extra Agent Rules\nRun tests.",
		Skills: []MaterializedSkill{
			{
				Key:     "go-review",
				Name:    "Go Review",
				Content: "# Go Review Skill",
				Files: []SkillFile{
					{Path: "references/check.md", Content: "- race check"},
				},
			},
		},
	}

	overlay, err := InjectAgentOverlay(workDir, prof)
	if err != nil {
		t.Fatalf("InjectAgentOverlay failed: %v", err)
	}

	// Verify both .claude/skills and .agents/skills were materialized
	for _, rel := range []string{
		".claude/skills/go-review/SKILL.md",
		".claude/skills/go-review/references/check.md",
		".agents/skills/go-review/SKILL.md",
		".agents/skills/go-review/references/check.md",
	} {
		if _, err := os.Stat(filepath.Join(workDir, rel)); err != nil {
			t.Fatalf("expected injected file %s: %v", rel, err)
		}
	}

	merged, err := os.ReadFile(origAgentsPath)
	if err != nil {
		t.Fatalf("read merged AGENTS.md: %v", err)
	}
	if !strings.Contains(string(merged), origContent) || !strings.Contains(string(merged), "Extra Agent Rules") {
		t.Fatalf("unexpected merged AGENTS.md: %q", string(merged))
	}

	// Cleanup must remove injected skills and restore original AGENTS.md byte-for-byte
	overlay.Cleanup()

	if _, err := os.Stat(filepath.Join(workDir, ".claude/skills/go-review")); !os.IsNotExist(err) {
		t.Fatalf("expected .claude/skills/go-review removed after cleanup")
	}
	if _, err := os.Stat(filepath.Join(workDir, ".agents/skills/go-review")); !os.IsNotExist(err) {
		t.Fatalf("expected .agents/skills/go-review removed after cleanup")
	}
	restored, err := os.ReadFile(origAgentsPath)
	if err != nil {
		t.Fatalf("read restored AGENTS.md: %v", err)
	}
	if string(restored) != origContent {
		t.Fatalf("expected original AGENTS.md restored, got %q", string(restored))
	}
}

func TestInjectAgentOverlay_PreservesExistingSkillDirsAndFiles(t *testing.T) {
	workDir := t.TempDir()

	// Pre-populate repo with same-named skills in both .agents and .claude plus sibling files
	preFiles := map[string]struct {
		content string
		mode    os.FileMode
	}{
		".agents/skills/demo/original.txt":    {content: "keep-agents-original", mode: 0o644},
		".agents/skills/demo/SKILL.md":        {content: "# Pre-existing Agents SKILL", mode: 0o644},
		".agents/skills/demo/scripts/lint.sh": {content: "#!/bin/sh\necho keep\n", mode: 0o755},
		".claude/skills/demo/original.txt":    {content: "keep-claude-original", mode: 0o644},
		".claude/skills/other/README.md":      {content: "unrelated skill", mode: 0o644},
	}
	for rel, spec := range preFiles {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(spec.content), spec.mode); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	prof := &AgentProfile{
		Key:     "coder",
		CLIType: "claude",
		Skills: []MaterializedSkill{
			{
				Key:     "demo",
				Name:    "Demo Skill",
				Content: "# Injected Overriding SKILL",
				Files: []SkillFile{
					{Path: "scripts/lint.sh", Content: "#!/bin/sh\necho injected\n"},
					{Path: "extra/new-helper.md", Content: "injected helper"},
				},
			},
		},
	}

	overlay, err := InjectAgentOverlay(workDir, prof)
	if err != nil {
		t.Fatalf("InjectAgentOverlay failed: %v", err)
	}

	// During execution, injected content is active while original.txt remains untouched
	gotSkill, _ := os.ReadFile(filepath.Join(workDir, ".agents/skills/demo/SKILL.md"))
	if string(gotSkill) != "# Injected Overriding SKILL" {
		t.Fatalf("expected injected SKILL.md active, got %q", string(gotSkill))
	}
	if _, err := os.Stat(filepath.Join(workDir, ".agents/skills/demo/extra/new-helper.md")); err != nil {
		t.Fatalf("expected injected new-helper.md: %v", err)
	}

	// Call Cleanup twice to verify idempotency
	overlay.Cleanup()
	overlay.Cleanup()

	// All pre-existing files & permissions must be intact byte-for-byte
	for rel, spec := range preFiles {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		got, rErr := os.ReadFile(full)
		if rErr != nil {
			t.Fatalf("pre-existing file %s disappeared after cleanup: %v", rel, rErr)
		}
		if string(got) != spec.content {
			t.Fatalf("pre-existing file %s content mismatch: got %q want %q", rel, string(got), spec.content)
		}
		info, sErr := os.Stat(full)
		if sErr != nil {
			t.Fatalf("stat %s: %v", rel, sErr)
		}
		if info.Mode().Perm() != spec.mode {
			t.Fatalf("pre-existing file %s mode mismatch: got %o want %o", rel, info.Mode().Perm(), spec.mode)
		}
	}

	// Newly injected files & directories must be gone
	for _, rel := range []string{
		".agents/skills/demo/extra/new-helper.md",
		".agents/skills/demo/extra",
		".claude/skills/demo/SKILL.md",
		".claude/skills/demo/scripts/lint.sh",
		".claude/skills/demo/extra/new-helper.md",
	} {
		if _, err := os.Stat(filepath.Join(workDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("expected injected path %s removed after cleanup", rel)
		}
	}
}

func TestInjectAgentOverlay_PartialFailureRollsBackCleanly(t *testing.T) {
	workDir := t.TempDir()
	// Create a directory where injected file "conflict" will try to write -> triggers mid-injection error
	conflictDir := filepath.Join(workDir, ".claude/skills/demo/conflict")
	if err := os.MkdirAll(conflictDir, 0o755); err != nil {
		t.Fatalf("mkdir conflict: %v", err)
	}
	keepPath := filepath.Join(conflictDir, "keep.txt")
	if err := os.WriteFile(keepPath, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write keep: %v", err)
	}

	prof := &AgentProfile{
		Key:     "coder",
		CLIType: "claude",
		Skills: []MaterializedSkill{
			{
				Key:     "demo",
				Name:    "Demo",
				Content: "# Demo",
				Files: []SkillFile{
					{Path: "conflict", Content: "cannot overwrite dir"},
				},
			},
		},
	}

	_, err := InjectAgentOverlay(workDir, prof)
	if err == nil {
		t.Fatalf("expected error when injected file collides with existing directory")
	}
	// Earlier written SKILL.md must be rolled back, while pre-existing keep.txt remains intact
	if _, sErr := os.Stat(filepath.Join(workDir, ".claude/skills/demo/SKILL.md")); !os.IsNotExist(sErr) {
		t.Fatalf("expected SKILL.md rolled back on partial injection failure")
	}
	got, rErr := os.ReadFile(keepPath)
	if rErr != nil || string(got) != "keep" {
		t.Fatalf("expected keep.txt intact after rollback, got %q err=%v", string(got), rErr)
	}
}

func TestRunCommandTask_R19TimeoutKillsProcessGroupPromptly(t *testing.T) {
	workDir := t.TempDir()
	r := &Runner{}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	start := time.Now()
	comp := r.runCommandTask(ctx, workDir, &TaskPayload{
		Cmd: "sleep 3 & wait",
	})
	elapsed := time.Since(start)
	if comp.Status != "failed" || !strings.Contains(comp.ErrorMessage, "timed out") {
		t.Fatalf("[R19] expected timed out failed completion, got %+v", comp)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("[R19] timeout took too long (%v); child process group was not killed promptly", elapsed)
	}
}

func TestWorkerHelpers_R20_R40_MissingInputDeletionsAndEnvSanitization(t *testing.T) {
	workDir := t.TempDir()
	if _, err := buildCLITaskPrompt(workDir, &TaskPayload{
		Prompt:     "do work",
		InputFiles: []string{"docs/specs/missing.md"},
	}); err == nil || !strings.Contains(err.Error(), "docs/specs/missing.md") {
		t.Fatalf("[R20] expected error naming missing input_file, got %v", err)
	}

	before := map[string]string{"a.txt": "h1", "deleted.txt": "h2"}
	after := map[string]string{"a.txt": "h1", "added.txt": "h3"}
	changed := diffSnapshots(before, after)
	if len(changed) != 2 || changed[0] != "added.txt" || changed[1] != "deleted.txt" {
		t.Fatalf("[R20] expected both added and deleted files in diff, got %v", changed)
	}

	sanitized := sanitizeChildEnv([]string{
		"PATH=/usr/bin",
		"FORGEFLOW_JWT_SECRET=super-jwt",
		"FORGEFLOW_DB_DSN=postgres://secret",
		"FORGEFLOW_ASSISTANT_MASTER_KEY=super-master",
		"ANTHROPIC_HOME=/home/dev",
	})
	joined := strings.Join(sanitized, "\n")
	if strings.Contains(joined, "super-jwt") || strings.Contains(joined, "postgres://secret") || strings.Contains(joined, "super-master") {
		t.Fatalf("[R40] platform secrets leaked into child env: %s", joined)
	}
	if !strings.Contains(joined, "ANTHROPIC_HOME=/home/dev") {
		t.Fatalf("[R40] expected non-platform CLI env preserved, got %s", joined)
	}
}

func TestF01_WorkerCommandAndCLIStripPlatformSecrets(t *testing.T) {
	t.Setenv("FORGEFLOW_MASTER_KEY", "master-key-worker-f01")
	t.Setenv("FORGEFLOW_DB_DSN", "postgres://worker-secret")
	t.Setenv("FORGEFLOW_JWT_SECRET", "jwt-worker-f01")
	t.Setenv("FORGEFLOW_ADMIN_USER", "rootadmin")
	t.Setenv("FORGEFLOW_ADMIN_PASSWORD", "admin-worker-f01")
	t.Setenv("TEST_DATABASE_URL", "postgres://test-worker-f01")
	t.Setenv("WORKER_NORMAL_VAR", "keep-worker-f01")

	workDir := t.TempDir()
	r := &Runner{}
	cmdComp := r.runCommandTask(context.Background(), workDir, &TaskPayload{Cmd: "env"})
	if cmdComp.Status != "succeeded" {
		t.Fatalf("[F01] worker command failed: %+v", cmdComp)
	}
	for _, forbidden := range []string{
		"FORGEFLOW_MASTER_KEY", "master-key-worker-f01",
		"FORGEFLOW_DB_DSN", "FORGEFLOW_JWT_SECRET",
		"FORGEFLOW_ADMIN_USER", "FORGEFLOW_ADMIN_PASSWORD", "admin-worker-f01",
		"TEST_DATABASE_URL",
	} {
		if strings.Contains(cmdComp.Stdout, forbidden) {
			t.Fatalf("[F01] worker command leaked %q", forbidden)
		}
	}
	if !strings.Contains(cmdComp.Stdout, "WORKER_NORMAL_VAR=keep-worker-f01") {
		t.Fatalf("[F01] worker command dropped normal env")
	}

	cliOut, _, code, _, err := invokeCLI(context.Background(), workDir, "", "env", &AgentProfile{CLIType: "claude"}, "", "hi", "")
	if err != nil || code != 0 {
		t.Fatalf("[F01] worker invokeCLI failed: code=%d err=%v", code, err)
	}
	for _, forbidden := range []string{
		"FORGEFLOW_MASTER_KEY", "master-key-worker-f01",
		"FORGEFLOW_ADMIN_PASSWORD", "admin-worker-f01",
	} {
		if strings.Contains(cliOut, forbidden) {
			t.Fatalf("[F01] worker invokeCLI leaked %q", forbidden)
		}
	}
}

func TestF02_WorkerSymlinkSafety(t *testing.T) {
	outside := t.TempDir()
	secretPath := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("outside-secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	// 1. copyDirClean must skip external symlinks & broken symlinks without failing or copying outside files
	src := t.TempDir()
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "safe.txt"), []byte("safe"), 0o600); err != nil {
		t.Fatalf("write safe: %v", err)
	}
	if err := os.Symlink(secretPath, filepath.Join(src, "ext_link.txt")); err != nil {
		t.Fatalf("symlink ext: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "does-not-exist.txt"), filepath.Join(src, "broken_link.txt")); err != nil {
		t.Fatalf("symlink broken: %v", err)
	}
	if err := copyDirClean(src, dst); err != nil {
		t.Fatalf("[F02] copyDirClean failed on repo with symlinks: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "ext_link.txt")); !os.IsNotExist(err) {
		t.Fatalf("[F02] copyDirClean copied external symlink target into workspace!")
	}
	if data, err := os.ReadFile(filepath.Join(dst, "safe.txt")); err != nil || string(data) != "safe" {
		t.Fatalf("[F02] safe file missing after copyDirClean: err=%v data=%q", err, string(data))
	}

	// 2. InjectAgentOverlay must reject external symlink at .agents/skills/demo
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".agents", "skills"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, ".agents", "skills", "demo")); err != nil {
		t.Fatalf("symlink demo: %v", err)
	}
	_, err := InjectAgentOverlay(ws, &AgentProfile{
		Key:     "coder",
		CLIType: "claude",
		Skills:  []MaterializedSkill{{Key: "demo", Content: "# pwn"}},
	})
	if err == nil {
		t.Fatalf("[F02] InjectAgentOverlay allowed writing through external symlink!")
	}
	if _, statErr := os.Stat(filepath.Join(outside, "SKILL.md")); !os.IsNotExist(statErr) {
		t.Fatalf("[F02] InjectAgentOverlay wrote SKILL.md outside workspace!")
	}
}
