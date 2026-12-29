package utils

import (
	"fmt"
	"strings"
)

// SupportedCLITypes 定义平台唯一支持的 4 种标准 Coding Agent CLI 类型（Spec 004 B2/B5）。
var SupportedCLITypes = []string{"claude", "codex", "opencode", "gemini"}

// IsSupportedCLIType 判断给定 cli_type 是否为受支持的 4 种标准 CLI 之一。
func IsSupportedCLIType(cliType string) bool {
	switch strings.TrimSpace(cliType) {
	case "claude", "codex", "opencode", "gemini":
		return true
	default:
		return false
	}
}

// forbiddenExtraArgFlags 封闭危险 CLI 参数黑名单（Spec 004 B5 / RFC 001 / RFC 002）。
var forbiddenExtraArgFlags = map[string]bool{
	"--dangerously-skip-permissions":             true,
	"--dangerously-bypass-approvals-and-sandbox": true,
	"--permission-mode":                          true,
	"--approval-mode":                            true,
	"--yolo":                                     true,
	"-y":                                         true,
	"--add-dir":                                  true,
	"--allowed-dirs":                             true,
	"--sandbox":                                  true,
	"--full-auto":                                true,
}

// ValidateExtraArgs 校验并规范化 CLI extra_args，按 --flag=value 与短参解析拦截封闭安全黑名单。
func ValidateExtraArgs(args []string) ([]string, error) {
	cleaned := make([]string, 0, len(args))
	for _, raw := range args {
		arg := strings.TrimSpace(raw)
		if arg == "" {
			continue
		}
		if strings.ContainsRune(arg, 0) {
			return nil, fmt.Errorf("extra_args must not contain NUL byte")
		}
		if isForbiddenExtraArg(arg) {
			return nil, fmt.Errorf("extra_args contains forbidden security bypass flag %q", arg)
		}
		cleaned = append(cleaned, arg)
	}
	return cleaned, nil
}

func isForbiddenExtraArg(arg string) bool {
	lower := strings.ToLower(arg)
	flagPart := lower
	if idx := strings.IndexByte(lower, '='); idx >= 0 {
		flagPart = lower[:idx]
	}
	if forbiddenExtraArgFlags[flagPart] {
		return true
	}
	// 短参数合并形式解析（例如 -qy 或 -yq 中的 -y）
	if strings.HasPrefix(flagPart, "-") && !strings.HasPrefix(flagPart, "--") && len(flagPart) > 2 {
		if strings.ContainsRune(flagPart[1:], 'y') {
			return true
		}
	}
	return false
}
