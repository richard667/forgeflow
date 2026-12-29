package worker

import "testing"

func TestSanitizeRequestHost(t *testing.T) {
	good := []string{"127.0.0.1:8080", "forgeflow.example.com", "forgeflow.example.com:443", "[::1]:8080"}
	for _, h := range good {
		if got := sanitizeRequestHost(h); got != h {
			t.Fatalf("expected valid host %q preserved, got %q", h, got)
		}
	}

	bad := []string{
		"",
		"evil.com; rm -rf /",
		"evil.com$(id)",
		"evil.com/path",
		"user@evil.com",
		"evil.com\nHost: x",
		"evil.com`id`",
		":8080",
	}
	for _, h := range bad {
		if got := sanitizeRequestHost(h); got != "" {
			t.Fatalf("expected malicious/invalid host %q rejected, got %q", h, got)
		}
	}
}
