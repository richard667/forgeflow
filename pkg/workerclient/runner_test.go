package workerclient

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
