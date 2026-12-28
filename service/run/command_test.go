package run

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/service/ir"
)

func TestRunShellCommand_SuccessTimeoutAndCancel(t *testing.T) {
	ws := t.TempDir()

	t.Run("success", func(t *testing.T) {
		res := runShellCommand(context.Background(), ws, "echo hello && echo warn >&2", os.Environ(), nil)
		if res.Status != consts.StepStatusSucceeded || res.ExitCode == nil || *res.ExitCode != 0 {
			t.Fatalf("unexpected success result: %+v", res)
		}
		if res.Stdout != "hello\n" || res.Stderr != "warn\n" {
			t.Fatalf("unexpected stdout/stderr: stdout=%q stderr=%q", res.Stdout, res.Stderr)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		to := 1
		start := time.Now()
		res := runShellCommand(context.Background(), ws, "sleep 10", os.Environ(), &to)
		if res.Status != consts.StepStatusFailed {
			t.Fatalf("expected failed on timeout, got %+v", res)
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("timeout took too long: %v", time.Since(start))
		}
	})

	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(150 * time.Millisecond)
			cancel()
		}()
		res := runShellCommand(ctx, ws, "sleep 10", os.Environ(), nil)
		if res.Status != consts.StepStatusCancelled {
			t.Fatalf("expected cancelled, got %+v", res)
		}
	})
}

func TestExtractStepOutputs(t *testing.T) {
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

	outs, arts, err := extractStepOutputs(step, ws, map[string]any{}, map[string]map[string]any{}, `{"passed":true}`, map[string]any{"exit_code": int32(0)})
	if err != nil {
		t.Fatalf("extract outputs failed: %v", err)
	}
	if outs["report"] != "artifacts/report.json" || outs["passed"] != true || outs["code"] != int32(0) {
		t.Fatalf("unexpected outputs: %+v", outs)
	}
	if len(arts) != 1 || arts[0] != "artifacts/report.json" {
		t.Fatalf("unexpected artifacts: %+v", arts)
	}
}

func TestCommandAndHarnessEnv_F01StripsPlatformSecrets(t *testing.T) {
	t.Setenv("FORGEFLOW_MASTER_KEY", "master-secret-f01")
	t.Setenv("FORGEFLOW_DB_DSN", "postgres://user:pass@127.0.0.1:5432/prod")
	t.Setenv("FORGEFLOW_JWT_SECRET", "jwt-secret-f01")
	t.Setenv("FORGEFLOW_ADMIN_USER", "superadmin")
	t.Setenv("FORGEFLOW_ADMIN_PASSWORD", "admin-pass-f01")
	t.Setenv("TEST_DATABASE_URL", "postgres://test-db-f01")
	t.Setenv("SAFE_DEV_FLAG", "keep-me-f01")

	ws := t.TempDir()
	exec := &commandExecutor{}
	res := exec.Execute(context.Background(), &StepExecContext{
		RunID:        1,
		StepRunID:    1,
		WorkspaceDir: ws,
		Step: &ir.StepDef{
			Key:         "env_check",
			Type:        consts.StepTypeCommand,
			CommandWith: &ir.CommandWith{Cmd: "env"},
		},
		Params:      map[string]any{},
		StepOutputs: map[string]map[string]any{},
	})
	if res.Status != consts.StepStatusSucceeded {
		t.Fatalf("[F01] command failed: %+v", res)
	}
	for _, forbidden := range []string{
		"FORGEFLOW_MASTER_KEY",
		"master-secret-f01",
		"FORGEFLOW_DB_DSN",
		"FORGEFLOW_JWT_SECRET",
		"jwt-secret-f01",
		"FORGEFLOW_ADMIN_USER",
		"FORGEFLOW_ADMIN_PASSWORD",
		"admin-pass-f01",
		"TEST_DATABASE_URL",
	} {
		if strings.Contains(res.Stdout, forbidden) {
			t.Fatalf("[F01] local commandExecutor leaked %q into child env", forbidden)
		}
	}
	if !strings.Contains(res.Stdout, "SAFE_DEV_FLAG=keep-me-f01") {
		t.Fatalf("[F01] expected normal env SAFE_DEV_FLAG preserved")
	}

	harnessEnv := strings.Join(buildIsolatedHarnessEnv("claude", nil, ir.ModelConfig{}, false, nil, "", nil, nil), "\n")
	for _, forbidden := range []string{
		"FORGEFLOW_MASTER_KEY",
		"master-secret-f01",
		"FORGEFLOW_DB_DSN",
		"FORGEFLOW_JWT_SECRET",
		"FORGEFLOW_ADMIN_PASSWORD",
		"admin-pass-f01",
		"TEST_DATABASE_URL",
	} {
		if strings.Contains(harnessEnv, forbidden) {
			t.Fatalf("[F01] harnessExecutor leaked %q into child env", forbidden)
		}
	}
	if !strings.Contains(harnessEnv, "SAFE_DEV_FLAG=keep-me-f01") {
		t.Fatalf("[F01] expected normal env preserved in harness")
	}
}
