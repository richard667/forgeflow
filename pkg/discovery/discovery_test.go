package discovery

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverStandardCLIAndHostInfo(t *testing.T) {
	info := HostInfo()
	if info["os"] == "" || info["arch"] == "" {
		t.Fatalf("expected non-empty os/arch in HostInfo: %+v", info)
	}

	tmpDir := t.TempDir()
	fakeCLI := filepath.Join(tmpDir, "fake-claude")
	script := "#!/bin/sh\necho 'claude v1.2.3'\n"
	if err := os.WriteFile(fakeCLI, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake cli: %v", err)
	}

	runtimes := discoverWithProbes(context.Background(), []builtinProbe{
		{cliType: "claude", candidates: []string{fakeCLI}},
	})
	if len(runtimes) != 1 {
		t.Fatalf("expected 1 discovered runtime, got %+v", runtimes)
	}
	rt := runtimes[0]
	if rt.CLIType != "claude" || !rt.Available || rt.Version != "claude v1.2.3" || rt.BinaryPath != fakeCLI {
		t.Fatalf("unexpected runtime: %+v", rt)
	}
}
