package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateFields_F17_R57_ChineseRuneLength(t *testing.T) {
	cn60 := strings.Repeat("助", 60)   // 180 UTF-8 bytes, 60 runes -> MUST pass
	cn128 := strings.Repeat("手", 128) // 384 UTF-8 bytes, 128 runes -> MUST pass
	cn129 := strings.Repeat("手", 129) // 129 runes -> MUST fail

	if _, err := validateFields(cn60, "openai_compatible", "gpt-4o", "", nil, nil, "", ""); err != nil {
		t.Fatalf("[F17/R57] expected 60-char Chinese assistant name accepted, got %v", err)
	}
	if _, err := validateFields(cn128, "openai_compatible", "gpt-4o", "", nil, nil, "", ""); err != nil {
		t.Fatalf("[F17/R57] expected 128-char Chinese assistant name accepted, got %v", err)
	}
	if _, err := validateFields(cn129, "openai_compatible", "gpt-4o", "", nil, nil, "", ""); err == nil {
		t.Fatalf("[F17/R57] expected 129-char Chinese assistant name rejected")
	}
}

func TestResolveSafeSpecDir_F02RejectsSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	// spec_dir pointing outside workspace
	if err := os.Symlink(outside, filepath.Join(ws, "docs")); err != nil {
		t.Fatalf("symlink docs: %v", err)
	}
	if _, _, err := resolveSafeSpecDir(ws, "docs/specs"); err == nil {
		t.Fatalf("[F02] expected resolveSafeSpecDir to reject symlinked spec_dir escaping workspace")
	}

	// Normal workspace with symlinked target .md file
	ws2 := t.TempDir()
	specDir := filepath.Join(ws2, "docs", "specs")
	if err := os.MkdirAll(specDir, 0o750); err != nil {
		t.Fatalf("mkdir specDir: %v", err)
	}
	extFile := filepath.Join(outside, "pwn.md")
	if err := os.Symlink(extFile, filepath.Join(specDir, "001-evil.md")); err != nil {
		t.Fatalf("symlink target md: %v", err)
	}
	if _, _, err := resolveSafeSpecTargetForWrite(ws2, "docs/specs", "001-evil.md"); err == nil {
		t.Fatalf("[F02] expected resolveSafeSpecTargetForWrite to reject symlinked target md file")
	}
}
