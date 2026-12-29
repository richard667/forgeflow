package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/pkg/llm"
)

func TestValidateFields_F17_R57_ChineseRuneLength(t *testing.T) {
	cn60 := strings.Repeat("助", 60)   // 180 UTF-8 bytes, 60 runes -> MUST pass
	cn128 := strings.Repeat("手", 128) // 384 UTF-8 bytes, 128 runes -> MUST pass
	cn129 := strings.Repeat("手", 129) // 129 runes -> MUST fail

	if _, err := validateFields(cn60, "openai_compatible", "gpt-4o", "", "", nil, nil, "", ""); err != nil {
		t.Fatalf("[F17/R57] expected 60-char Chinese assistant name accepted, got %v", err)
	}
	if _, err := validateFields(cn128, "openai_compatible", "gpt-4o", "", "", nil, nil, "", ""); err != nil {
		t.Fatalf("[F17/R57] expected 128-char Chinese assistant name accepted, got %v", err)
	}
	if _, err := validateFields(cn129, "openai_compatible", "gpt-4o", "", "", nil, nil, "", ""); err == nil {
		t.Fatalf("[F17/R57] expected 129-char Chinese assistant name rejected")
	}
}

func TestValidateFields_ProtectedEnvAndSSRFRejected(t *testing.T) {
	if _, err := validateFields("Bot", "openai_compatible", "gpt-4o", "", "FORGEFLOW_JWT_SECRET", nil, nil, "", ""); err == nil {
		t.Fatalf("expected FORGEFLOW_JWT_SECRET api_key_env rejected")
	}
	if _, err := validateFields("Bot", "openai_compatible", "gpt-4o", "http://169.254.169.254/latest/meta-data/", "", nil, nil, "", ""); err == nil {
		t.Fatalf("expected IMDS base_url rejected")
	}
	if _, err := validateFields("Bot", "openai_compatible", "gpt-4o", "file:///etc/passwd", "", nil, nil, "", ""); err == nil {
		t.Fatalf("expected file:// base_url rejected")
	}

	reset := config.SetForTest(&config.Config{Env: "prod"})
	defer reset()
	if _, err := validateFields("Bot", "openai_compatible", "gpt-4o", "http://127.0.0.1:8080/v1", "", nil, nil, "", ""); err == nil {
		t.Fatalf("expected loopback base_url rejected in prod env")
	}
}

func TestClassifyLLMError_DoesNotExposeRawUpstreamBody(t *testing.T) {
	rawErr := &llm.UpstreamError{
		StatusCode: 500,
		Transient:  true,
		Message:    "model upstream returned HTTP 500: internal account_id=acct_99881 trace_id=tr_secret",
	}
	classified := classifyLLMError(rawErr, "sk-top-secret")
	biz := errcode.FromError(classified)
	if strings.Contains(biz.Message, "acct_99881") || strings.Contains(biz.Message, "tr_secret") {
		t.Fatalf("client-facing error message leaked raw upstream body: %q", biz.Message)
	}
	if !strings.Contains(biz.Message, "HTTP 500") {
		t.Fatalf("expected clean status summary, got %q", biz.Message)
	}
}

func TestAssistantSessionMutex_RejectsConcurrentSameSession(t *testing.T) {
	svc := &assistantService{inFlightSess: make(map[int64]struct{})}
	rel1, ok1 := svc.acquireSessionLock(42)
	if !ok1 {
		t.Fatalf("first lock on session 42 must succeed")
	}
	if _, ok2 := svc.acquireSessionLock(42); ok2 {
		t.Fatalf("concurrent lock on same session 42 must be rejected")
	}
	relOther, okOther := svc.acquireSessionLock(43)
	if !okOther {
		t.Fatalf("concurrent lock on different session 43 must succeed")
	}
	relOther()
	rel1()
	rel3, ok3 := svc.acquireSessionLock(42)
	if !ok3 {
		t.Fatalf("lock on session 42 after release must succeed")
	}
	rel3()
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
