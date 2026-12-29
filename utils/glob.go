package utils

import (
	"fmt"
	"path"
	"regexp"
	"runtime"
	"strings"
)

var gitRemotePattern = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]{0,127}$`)

// IsCaseInsensitiveFS 判断当前宿主机文件系统是否默认大小写不敏感（macOS / Windows）。
func IsCaseInsensitiveFS() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

// PermissionModeRank 返回权限模式的单调等级（readonly < write_paths < full_auto），非法返回 0。
func PermissionModeRank(mode string) int {
	switch strings.TrimSpace(mode) {
	case "readonly":
		return 1
	case "write_paths":
		return 2
	case "full_auto":
		return 3
	default:
		return 0
	}
}

// ValidateGitRemoteName 校验 Git remote 名称（禁止 '-' 开头及非法字符，Spec 002 B15 / E1）。
func ValidateGitRemoteName(remote string) error {
	r := strings.TrimSpace(remote)
	if r == "" {
		return fmt.Errorf("git remote is required")
	}
	if strings.HasPrefix(r, "-") || !gitRemotePattern.MatchString(r) {
		return fmt.Errorf("invalid git remote name %q", remote)
	}
	return nil
}

// ValidateWritePathPattern 校验单条 POSIX 路径段 Glob 规则（Spec 003 B1 / RFC 003）。
// 返回值：(是否否定规则, 规范化模式段列表, 错误)。
func ValidateWritePathPattern(raw string) (negated bool, segs []string, err error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false, nil, fmt.Errorf("write_paths pattern must not be empty")
	}
	if strings.ContainsRune(p, 0) {
		return false, nil, fmt.Errorf("write_paths pattern %q must not contain NUL byte", raw)
	}
	if strings.ContainsRune(p, '\\') {
		return false, nil, fmt.Errorf("write_paths pattern %q must use '/' separators", raw)
	}
	if strings.HasPrefix(p, "!") {
		negated = true
		p = strings.TrimPrefix(p, "!")
		if p == "" || strings.HasPrefix(p, "!") {
			return false, nil, fmt.Errorf("invalid negated write_paths pattern %q", raw)
		}
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false, nil, fmt.Errorf("write_paths pattern %q must be relative without leading or trailing '/'", raw)
	}
	parts := strings.Split(p, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false, nil, fmt.Errorf("write_paths pattern %q contains illegal segment %q", raw, seg)
		}
		if strings.Contains(seg, "**") && seg != "**" {
			return false, nil, fmt.Errorf("write_paths pattern %q: '**' must occupy an entire path segment", raw)
		}
	}
	return negated, parts, nil
}

// ValidateWritePaths 整体校验 write_paths 列表：非空、每条合法，且至少包含一条正向规则（Spec 003 B1）。
func ValidateWritePaths(patterns []string) error {
	if len(patterns) == 0 {
		return fmt.Errorf("write_paths must be non-empty when effective permission_mode is 'write_paths'")
	}
	positiveCount := 0
	for i, pat := range patterns {
		neg, _, err := ValidateWritePathPattern(pat)
		if err != nil {
			return fmt.Errorf("write_paths[%d]: %w", i, err)
		}
		if !neg {
			positiveCount++
		}
	}
	if positiveCount == 0 {
		return fmt.Errorf("write_paths must contain at least one positive pattern")
	}
	return nil
}

// MatchWritePaths 使用确定性 POSIX 路径段 Glob 引擎判定规范相对文件路径是否命中 write_paths（Spec 003 B1）。
// 规则：
// - 全路径锚定、无通配符路径仅精确匹配该文件；
// - '*' / '?' 仅匹配单段内字符，不跨 '/'；'**' 作为完整段匹配 0 个或多个目录；
// - '!' 否定规则永远优先于正向规则；
// - caseInsensitive 为 true 时按小写折叠统一比对。
func MatchWritePaths(relPath string, patterns []string, caseInsensitive bool) bool {
	if len(patterns) == 0 {
		return false
	}
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.ContainsRune(trimmed, '\\') || strings.ContainsRune(trimmed, 0) {
		return false
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return false
	}
	if caseInsensitive {
		cleaned = strings.ToLower(cleaned)
	}
	pathSegs := strings.Split(cleaned, "/")

	matchedPositive := false
	for _, raw := range patterns {
		neg, patSegs, err := ValidateWritePathPattern(raw)
		if err != nil {
			continue
		}
		if caseInsensitive {
			folded := make([]string, len(patSegs))
			for i, s := range patSegs {
				folded[i] = strings.ToLower(s)
			}
			patSegs = folded
		}
		if matchGlobSegments(patSegs, pathSegs) {
			if neg {
				return false
			}
			matchedPositive = true
		}
	}
	return matchedPositive
}

// matchGlobSegments 使用动态规划精确匹配路径段（支持完整段 '**' 与单段内 '*' / '?'）。
func matchGlobSegments(patSegs, pathSegs []string) bool {
	pn, sn := len(patSegs), len(pathSegs)
	dp := make([][]bool, pn+1)
	for i := range dp {
		dp[i] = make([]bool, sn+1)
	}
	dp[0][0] = true
	for i := 1; i <= pn; i++ {
		if patSegs[i-1] == "**" {
			dp[i][0] = dp[i-1][0]
		}
	}
	for i := 1; i <= pn; i++ {
		for j := 1; j <= sn; j++ {
			if patSegs[i-1] == "**" {
				// '**' matches 0 segments (dp[i-1][j]) or 1+ segments (dp[i][j-1])
				dp[i][j] = dp[i-1][j] || dp[i][j-1]
			} else if dp[i-1][j-1] && matchSingleSegment(patSegs[i-1], pathSegs[j-1]) {
				dp[i][j] = true
			}
		}
	}
	return dp[pn][sn]
}

// matchSingleSegment 在单路径段内匹配 '*'（0 或多字符）与 '?'（任意单字符），不跨 '/'。
func matchSingleSegment(pat, str string) bool {
	pr := []rune(pat)
	sr := []rune(str)
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(sr) {
		if pi < len(pr) && (pr[pi] == '?' || pr[pi] == sr[si]) {
			pi++
			si++
		} else if pi < len(pr) && pr[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pr) && pr[pi] == '*' {
		pi++
	}
	return pi == len(pr)
}
