package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/service/ir"
)

func TestExtractStepOutputs_InPlaceAndVersionedArchive(t *testing.T) {
	ws := t.TempDir()
	artDir := filepath.Join(ws, "artifacts")
	if err := os.MkdirAll(artDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(artDir, "report.json"), []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	step := &ir.StepDef{
		Key:  "build",
		Type: consts.StepTypeCommand,
		Outputs: map[string]ir.OutputSpec{
			"report": {From: "file", Path: "artifacts/report.json"},
			"passed": {From: "json", Path: "$.passed"},
			"code":   {From: "builtin", Path: "exit_code"},
		},
	}

	inPlaceRun := gen.WorkflowRun{
		ID:                 1,
		WorkspaceMode:      "in_place",
		NormalizedRepoPath: ws,
		ArtifactRefs:       []byte(`{}`),
	}
	outs, arts, err := extractStepOutputs(step, inPlaceRun, map[string]any{}, map[string]map[string]any{}, `{"passed":true}`, map[string]any{"exit_code": int32(0)})
	if err != nil {
		t.Fatalf("extract outputs failed: %v", err)
	}
	if outs["report"] != "artifacts/report.json" || outs["passed"] != true || outs["code"] != int32(0) {
		t.Fatalf("unexpected outputs: %+v", outs)
	}
	if len(arts) != 1 || arts[0] != "artifacts/report.json" {
		t.Fatalf("unexpected artifacts: %+v", arts)
	}

	// Non-in_place run MUST NOT fall back to source repo file when artifact_refs is empty
	isolatedRun := gen.WorkflowRun{
		ID:                 2,
		WorkspaceMode:      "isolated_copy",
		NormalizedRepoPath: ws,
		ArtifactRefs:       []byte(`{}`),
	}
	if _, _, err := extractStepOutputs(step, isolatedRun, map[string]any{}, map[string]map[string]any{}, `{"passed":true}`, map[string]any{"exit_code": int32(0)}); err == nil {
		t.Fatalf("expected isolated_copy run without artifact_refs to fail instead of falling back to source repo")
	}

	// Verify normalizeEventPayload truncates > 4 KiB into valid JSON
	huge := make([]byte, 5000)
	for i := range huge {
		huge[i] = 'a'
	}
	raw, _ := json.Marshal(map[string]string{"text": string(huge)})
	norm := normalizeEventPayload(raw)
	if len(norm) > maxStepEventPayloadBytes || !json.Valid(norm) {
		t.Fatalf("expected truncated valid JSON <= 4 KiB, got len=%d valid=%v", len(norm), json.Valid(norm))
	}
}
