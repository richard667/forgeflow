package discovery

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverCustomCLIAndHostInfo(t *testing.T) {
	info := HostInfo()
	if info["os"] == "" || info["arch"] == "" {
		t.Fatalf("expected non-empty os/arch in HostInfo: %+v", info)
	}

	tmpDir := t.TempDir()
	fakeCLI := filepath.Join(tmpDir, "my-custom-cli")
	script := "#!/bin/sh\necho 'my-custom-cli v2.3.4'\n"
	if err := os.WriteFile(fakeCLI, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake cli: %v", err)
	}

	// 使用可控空内置探测列表，确保常规单测不依赖宿主机已安装 CLI 工具（消除 --version 探测抖动）。
	runtimes := discoverWithProbes(context.Background(), nil, []CustomSpec{
		{
			CLIType:    "custom-agent",
			BinaryPath: fakeCLI,
		},
	})
	found := false
	for _, rt := range runtimes {
		if rt.CLIType == "custom-agent" {
			found = true
			if !rt.Available || rt.Version != "my-custom-cli v2.3.4" || rt.BinaryPath != fakeCLI {
				t.Fatalf("unexpected custom runtime: %+v", rt)
			}
		}
	}
	if !found {
		t.Fatalf("expected custom-agent runtime in discovery result: %+v", runtimes)
	}
}
