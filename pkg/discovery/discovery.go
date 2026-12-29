package discovery

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// RuntimeInfo 描述在 Worker 节点本机发现的标准 Coding Agent CLI 运行时信息（Spec 004 B2）。
type RuntimeInfo struct {
	CLIType    string `json:"cli_type"`
	BinaryPath string `json:"binary_path"`
	Version    string `json:"version"`
	Available  bool   `json:"available"`
}

type builtinProbe struct {
	cliType    string
	candidates []string
}

var defaultProbes = []builtinProbe{
	{cliType: "claude", candidates: []string{"claude"}},
	{cliType: "codex", candidates: []string{"codex"}},
	{cliType: "opencode", candidates: []string{"opencode"}},
	{cliType: "gemini", candidates: []string{"gemini"}},
}

// HostInfo 采集当前宿主机的基础环境信息。
func HostInfo() map[string]any {
	hostname, _ := os.Hostname()
	return map[string]any{
		"os":       runtime.GOOS,
		"arch":     runtime.GOARCH,
		"hostname": hostname,
	}
}

// Discover 扫描本机支持的 4 种标准 CLI 工具（claude / codex / opencode / gemini）。
func Discover(ctx context.Context) []RuntimeInfo {
	return discoverWithProbes(ctx, defaultProbes)
}

func discoverWithProbes(ctx context.Context, probes []builtinProbe) []RuntimeInfo {
	extraDirs := commonExtraDirs()
	results := make([]RuntimeInfo, 0, len(probes))

	for _, probe := range probes {
		binPath := locateBinary(probe.candidates, extraDirs)
		if binPath == "" {
			continue
		}
		ver := probeVersion(ctx, binPath)
		results = append(results, RuntimeInfo{
			CLIType:    probe.cliType,
			BinaryPath: binPath,
			Version:    ver,
			Available:  true,
		})
	}
	return results
}

func commonExtraDirs() []string {
	home, _ := os.UserHomeDir()
	dirs := []string{
		"/opt/homebrew/bin",
		"/usr/local/bin",
	}
	if home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".npm-global", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".cargo", "bin"),
		)
	}
	return dirs
}

func locateBinary(names []string, extraDirs []string) string {
	for _, name := range names {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
		for _, dir := range extraDirs {
			candidate := filepath.Join(dir, name)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() && (st.Mode()&0o111) != 0 {
				return candidate
			}
		}
	}
	return ""
}

func probeVersion(ctx context.Context, binPath string) string {
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(pCtx, binPath, "--version")
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if text != "" {
		lines := strings.Split(text, "\n")
		first := strings.TrimSpace(lines[0])
		if len(first) > 120 {
			first = first[:120]
		}
		return first
	}
	if err != nil {
		return "unknown"
	}
	return "installed"
}
