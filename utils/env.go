package utils

import "strings"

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
