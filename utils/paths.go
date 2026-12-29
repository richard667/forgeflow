package utils

import (
	"fmt"
	"path"
	"strings"
)

// ValidateCanonicalNonRootPOSIXDir 校验规范的非根 POSIX 绝对目录路径（Spec 004 I3 / RFC 001 G1）。
// 严禁空字符串、~、相对路径、包含 . 或 .. 段、NUL 字节或根路径 /。
func ValidateCanonicalNonRootPOSIXDir(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("directory path is required")
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("directory path must not contain NUL byte")
	}
	if strings.HasPrefix(p, "~") {
		return "", fmt.Errorf("directory path %q must not use '~' expansion", raw)
	}
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("directory path %q must be an absolute POSIX path starting with '/'", raw)
	}
	if strings.Contains(p, "\\") {
		return "", fmt.Errorf("directory path %q must use POSIX '/' separators", raw)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("directory path %q must not contain '.' or '..' segments", raw)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "/" || cleaned == "." || cleaned == "" {
		return "", fmt.Errorf("directory path %q must not be filesystem root '/'", raw)
	}
	return cleaned, nil
}

// PathsOverlap 判断两个规范非根绝对目录路径是否相同或互相包含。
func PathsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// IsPathWithinRoot 判断规范绝对路径 target 是否等于 root 或严格位于其子树内。
func IsPathWithinRoot(target, root string) bool {
	if target == "" || root == "" {
		return false
	}
	return target == root || strings.HasPrefix(target, root+"/")
}

// IsPathWithinAnyRoot 判断规范绝对路径 target 是否位于任意已配置根目录下。
func IsPathWithinAnyRoot(target string, roots []string) bool {
	for _, r := range roots {
		cleaned, err := ValidateCanonicalNonRootPOSIXDir(r)
		if err != nil {
			continue
		}
		if IsPathWithinRoot(target, cleaned) {
			return true
		}
	}
	return false
}

// ValidateAllowedRoots 整体校验 Worker allowed_roots（禁非法项、禁重复、禁与 workRoot 相同或互相包含）。
func ValidateAllowedRoots(roots []string, workRoot string) ([]string, error) {
	cleanedWorkRoot := ""
	if strings.TrimSpace(workRoot) != "" {
		var err error
		cleanedWorkRoot, err = ValidateCanonicalNonRootPOSIXDir(workRoot)
		if err != nil {
			return nil, fmt.Errorf("invalid work_root: %w", err)
		}
	}

	out := make([]string, 0, len(roots))
	seen := make(map[string]bool, len(roots))
	for _, raw := range roots {
		cleaned, err := ValidateCanonicalNonRootPOSIXDir(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid allowed_roots entry: %w", err)
		}
		if seen[cleaned] {
			return nil, fmt.Errorf("duplicate allowed_roots entry: %q", cleaned)
		}
		if cleanedWorkRoot != "" && PathsOverlap(cleaned, cleanedWorkRoot) {
			return nil, fmt.Errorf("work_root %q must not equal or overlap allowed_roots entry %q", cleanedWorkRoot, cleaned)
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out, nil
}

// ValidateSafeRelativeDir 校验相对目录路径（如 Project.spec_dir，禁绝对路径、.. 与空值）。
func ValidateSafeRelativeDir(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("relative directory is required")
	}
	if strings.ContainsRune(p, 0) || strings.Contains(p, "\\") {
		return "", fmt.Errorf("relative directory %q contains illegal characters", raw)
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") {
		return "", fmt.Errorf("relative directory %q must be relative", raw)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("relative directory %q must not contain '.' or '..'", raw)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "..") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid relative directory %q", raw)
	}
	return cleaned, nil
}

// ValidateSafeMarkdownRelPath 校验相对 Markdown 文件路径（禁绝对路径、..、非 .md 扩展名）。
func ValidateSafeMarkdownRelPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("spec path is required")
	}
	if strings.ContainsRune(p, 0) || strings.Contains(p, "\\") {
		return "", fmt.Errorf("spec path %q contains illegal characters", raw)
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") {
		return "", fmt.Errorf("spec path %q must be relative", raw)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("spec path %q must not contain empty, '.' or '..' segments", raw)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "..") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid spec path %q", raw)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".md") {
		return "", fmt.Errorf("spec path %q must have .md extension", raw)
	}
	return cleaned, nil
}

// IsRelDirWithin 判断相对目录 sub 是否等于 base 或严格位于 base 之内。
func IsRelDirWithin(sub, base string) bool {
	return sub == base || strings.HasPrefix(sub, base+"/")
}

// ValidateGitRefName 校验 Git 分支/引用名称，拦截以 '-' 开头注入及非法字符（Spec 007 B1/E1）。
func ValidateGitRefName(raw string) error {
	ref := strings.TrimSpace(raw)
	if ref == "" {
		return nil
	}
	if len(ref) > 200 {
		return fmt.Errorf("git ref name too long")
	}
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, ".lock") {
		return fmt.Errorf("invalid git ref name %q", raw)
	}
	if strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.Contains(ref, "@{") || ref == "@" {
		return fmt.Errorf("invalid git ref name %q", raw)
	}
	for _, r := range ref {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) {
			return fmt.Errorf("invalid character in git ref name %q", raw)
		}
	}
	return nil
}
