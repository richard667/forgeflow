package utils

import (
	"net/netip"
	"testing"
)

func TestValidateAllowedAPIKeyEnv(t *testing.T) {
	forbidden := []string{
		"FORGEFLOW_JWT_SECRET",
		"FORGEFLOW_MASTER_KEY",
		"FORGEFLOW_DB_DSN",
		"FORGEFLOW_ADMIN_PASSWORD",
		"FORGEFLOW_ANYTHING",
		"DATABASE_URL",
		"TEST_DATABASE_URL",
		"PGPASSWORD",
		"POSTGRES_PASSWORD",
		"AWS_SECRET_ACCESS_KEY",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"PATH",
		"HOME",
	}
	for _, k := range forbidden {
		if err := ValidateAllowedAPIKeyEnv(k, nil); err == nil {
			t.Fatalf("expected forbidden api_key_env %q to be rejected", k)
		}
	}

	allowed := []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "HF_TOKEN", "TEST_ANTHROPIC_KEY", "TEST_HF_TOKEN", ""}
	for _, k := range allowed {
		if err := ValidateAllowedAPIKeyEnv(k, nil); err != nil {
			t.Fatalf("expected allowed api_key_env %q to pass, got %v", k, err)
		}
	}

	// Explicit allowlist
	if err := ValidateAllowedAPIKeyEnv("OPENAI_API_KEY", []string{"OPENAI_API_KEY", "HF_TOKEN"}); err != nil {
		t.Fatalf("expected whitelisted key allowed, got %v", err)
	}
	if err := ValidateAllowedAPIKeyEnv("ANTHROPIC_API_KEY", []string{"OPENAI_API_KEY", "HF_TOKEN"}); err == nil {
		t.Fatalf("expected non-whitelisted key rejected")
	}
	// Even if misconfigured in allowlist, protected platform vars stay forbidden
	if err := ValidateAllowedAPIKeyEnv("FORGEFLOW_JWT_SECRET", []string{"FORGEFLOW_JWT_SECRET"}); err == nil {
		t.Fatalf("expected protected FORGEFLOW_JWT_SECRET rejected even if listed")
	}
}

func TestValidateLLMBaseURL_SSRFProtection(t *testing.T) {
	alwaysBad := []string{
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379/_INFO",
		"ftp://example.com/model",
		"https://user:pass@api.openai.com/v1",
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.170.2/v2/credentials",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[fe80::1]/v1",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://0.0.0.0:8080/v1",
		"http://[::]/v1",
	}
	for _, u := range alwaysBad {
		if err := ValidateLLMBaseURL(u, true); err == nil {
			t.Fatalf("expected %q rejected even with allowPrivate=true", u)
		}
		if err := ValidateLLMBaseURL(u, false); err == nil {
			t.Fatalf("expected %q rejected with allowPrivate=false", u)
		}
	}

	privateOnly := []string{
		"http://127.0.0.1:18089/v1",
		"http://localhost:11434/v1",
		"http://[::1]:8080/v1",
		"http://10.0.0.5:8000/v1",
		"http://172.16.1.10:8000/v1",
		"http://192.168.1.20:8000/v1",
		"http://100.64.0.1:8000/v1",
	}
	for _, u := range privateOnly {
		if err := ValidateLLMBaseURL(u, false); err == nil {
			t.Fatalf("expected private/loopback URL %q rejected when allowPrivate=false", u)
		}
		if err := ValidateLLMBaseURL(u, true); err != nil {
			t.Fatalf("expected private/loopback URL %q allowed when allowPrivate=true, got %v", u, err)
		}
	}

	publicOK := []string{
		"",
		"https://api.openai.com/v1",
		"https://api.anthropic.com",
		"https://router.huggingface.co/v1",
	}
	for _, u := range publicOK {
		if err := ValidateLLMBaseURL(u, false); err != nil {
			t.Fatalf("expected public URL %q allowed, got %v", u, err)
		}
	}

	// IPv4-mapped IPv6 metadata address must be caught via Unmap()
	if err := ValidateTargetAddr(netip.MustParseAddr("::ffff:169.254.169.254"), true); err == nil {
		t.Fatalf("expected IPv4-mapped IPv6 IMDS address rejected")
	}
}
