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

// RuntimeInfo 描述在 Worker 节点本机发现的 Coding Agent CLI 运行时信息。
type RuntimeInfo struct {
	CLIType       string `json:"cli_type"`
	BinaryPath    string `json:"binary_path"`
	Version       string `json:"version"`
	Available     bool   `json:"available"`
	CustomCommand string `json:"custom_command,omitempty"`
}

// CustomSpec 定义用户通过 Worker 配置声明的自定义 CLI 适配器。
type CustomSpec struct {
	CLIType       string
	BinaryPath    string
	CustomCommand string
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

// Discover 扫描本机内置支持的 CLI 工具（claude / codex / opencode / gemini）与自定义 CLI 配置。
func Discover(ctx context.Context, custom []CustomSpec) []RuntimeInfo {
	return discoverWithProbes(ctx, defaultProbes, custom)
}

func discoverWithProbes(ctx context.Context, probes []builtinProbe, custom []CustomSpec) []RuntimeInfo {
	extraDirs := commonExtraDirs()
	results := make([]RuntimeInfo, 0, len(probes)+len(custom))
	seen := make(map[string]bool)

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
		seen[probe.cliType] = true
	}

	for _, c := range custom {
		ct := strings.TrimSpace(c.CLIType)
		if ct == "" {
			continue
		}
		binPath := strings.TrimSpace(c.BinaryPath)
		available := false
		version := ""
		if binPath != "" {
			if resolved, err := exec.LookPath(binPath); err == nil {
				binPath = resolved
				available = true
				version = probeVersion(ctx, binPath)
			} else if st, err := os.Stat(binPath); err == nil && !st.IsDir() {
				available = true
				version = probeVersion(ctx, binPath)
			}
		} else if strings.TrimSpace(c.CustomCommand) != "" {
			available = true
			version = "custom"
		}
		if seen[ct] {
			// 自定义配置覆盖同名内置探测
			for i := range results {
				if results[i].CLIType == ct {
					results[i] = RuntimeInfo{
						CLIType:       ct,
						BinaryPath:    binPath,
						Version:       version,
						Available:     available,
						CustomCommand: strings.TrimSpace(c.CustomCommand),
					}
					break
				}
			}
			continue
		}
		results = append(results, RuntimeInfo{
			CLIType:       ct,
			BinaryPath:    binPath,
			Version:       version,
			Available:     available,
			CustomCommand: strings.TrimSpace(c.CustomCommand),
		})
		seen[ct] = true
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
