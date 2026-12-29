package utils

import (
	"fmt"
	"strings"
)

// SanitizePlatformEnv 剥离平台服务端敏感环境变量及命中敏感明文值的项，防止泄露给工作流命令、Harness 或 Worker CLI 子进程（F01）。
func SanitizePlatformEnv(env []string, extraSecrets ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := strings.ToUpper(kv[:idx])
		v := kv[idx+1:]
		if isForbiddenPlatformEnvKey(k) {
			continue
		}
		if containsAnySecret(v, extraSecrets) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// ValidateAllowedAPIKeyEnv 校验 LLM/小助手声明的 api_key_env 环境变量名是否安全允许读取（防止借 api_key_env 外泄平台或宿主机敏感凭据）。
func ValidateAllowedAPIKeyEnv(envName string, allowlist []string) error {
	trimmed := strings.TrimSpace(envName)
	if trimmed == "" {
		return nil
	}
	upper := strings.ToUpper(trimmed)
	if IsForbiddenAPIKeyEnvKey(upper) {
		return fmt.Errorf("api_key_env %q refers to a protected platform or system environment variable", trimmed)
	}
	if len(allowlist) > 0 {
		allowed := false
		for _, item := range allowlist {
			if strings.TrimSpace(item) == trimmed {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("api_key_env %q is not in allowed_api_key_envs whitelist", trimmed)
		}
	}
	return nil
}

// IsForbiddenAPIKeyEnvKey 判断环境变量名是否属于禁止通过 api_key_env 读取的平台或宿主机敏感变量。
func IsForbiddenAPIKeyEnvKey(upperKey string) bool {
	if isForbiddenPlatformEnvKey(upperKey) || strings.HasPrefix(upperKey, "FORGEFLOW_") {
		return true
	}
	forbiddenPrefixes := []string{
		"PG",
		"POSTGRES_",
		"MYSQL_",
		"REDIS_",
		"MONGO_",
		"AWS_",
		"GCP_",
		"GOOGLE_CLOUD_",
		"AZURE_",
		"KUBERNETES_",
		"KUBE_",
		"DOCKER_",
		"SSH_",
		"SSL_",
		"LD_",
		"DYLD_",
	}
	for _, p := range forbiddenPrefixes {
		if strings.HasPrefix(upperKey, p) {
			return true
		}
	}
	switch upperKey {
	case "DATABASE_URL", "TEST_DATABASE_URL", "DB_DSN", "DSN",
		"JWT_SECRET", "MASTER_KEY", "ADMIN_PASSWORD",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"GITHUB_TOKEN", "GITLAB_TOKEN", "NPM_TOKEN", "GOPRIVATE",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"PATH", "HOME", "USER", "USERNAME", "LOGNAME", "SHELL",
		"PWD", "OLDPWD", "TMPDIR", "TERM", "LANG", "LC_ALL":
		return true
	}
	return false
}

func isForbiddenPlatformEnvKey(upperKey string) bool {
	return strings.HasPrefix(upperKey, "FORGEFLOW_DB") ||
		strings.HasPrefix(upperKey, "FORGEFLOW_DATABASE") ||
		strings.HasPrefix(upperKey, "FORGEFLOW_JWT") ||
		strings.HasPrefix(upperKey, "FORGEFLOW_MASTER_KEY") ||
		strings.HasPrefix(upperKey, "FORGEFLOW_ASSISTANT_MASTER") ||
		strings.HasPrefix(upperKey, "FORGEFLOW_ADMIN") ||
		upperKey == "TEST_DATABASE_URL"
}

func containsAnySecret(val string, secrets []string) bool {
	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		if len(sec) >= 4 {
			if strings.Contains(val, sec) {
				return true
			}
		} else if val == sec {
			return true
		}
	}
	return false
}
