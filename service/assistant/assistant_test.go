package assistant

import (
	"strings"
	"testing"

	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/pkg/llm"
	workersvc "github.com/richard667/forgeflow/service/worker"
)

func TestValidateSessionSpecDirWithinProject(t *testing.T) {
	if got, err := validateSessionSpecDirWithinProject("docs/specs", "docs/specs"); err != nil || got != "docs/specs" {
		t.Fatalf("equal spec_dir should pass: got=%q err=%v", got, err)
	}
	if got, err := validateSessionSpecDirWithinProject("docs/specs/auth", "docs/specs"); err != nil || got != "docs/specs/auth" {
		t.Fatalf("sub spec_dir should pass: got=%q err=%v", got, err)
	}
	for _, bad := range []string{".", "..", "docs", "docs/rfcs", "docs/specs2", "docs/specs/../rfcs", "/etc"} {
		if _, err := validateSessionSpecDirWithinProject(bad, "docs/specs"); err == nil {
			t.Fatalf("expected invalid spec_dir %q rejected", bad)
		}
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

func TestMapAssistantTurnError(t *testing.T) {
	err := mapAssistantTurnError(workersvc.ControlTaskCompletion{
		Status: "failed",
		Result: []byte(`{"error_code":"spec_only_violation","message":"modified README.md"}`),
	})
	biz := errcode.FromError(err)
	if biz.HTTPStatus != 409 || biz.Code != errcode.CodeConflict {
		t.Fatalf("expected 409/100409 for spec_only_violation, got %+v", biz)
	}
}
