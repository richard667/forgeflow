package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_F11ProdRequiresMasterKey(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	raw := `env: prod
database:
  dsn: "postgres://postgres:postgres@127.0.0.1:5433/forgeflow_test?sslmode=disable"
auth:
  jwt_secret: "prod-jwt-secret"
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	t.Setenv("FORGEFLOW_ENV", "")
	t.Setenv("FORGEFLOW_MASTER_KEY", "")
	t.Setenv("FORGEFLOW_JWT_SECRET", "")
	t.Setenv("FORGEFLOW_DB_DSN", "")
	t.Setenv("FORGEFLOW_ADMIN_PASSWORD", "")

	if _, err := load(cfgPath); err == nil || !strings.Contains(err.Error(), "FORGEFLOW_MASTER_KEY") {
		t.Fatalf("[F11] expected prod config without master_key to fail, got %v", err)
	}

	t.Setenv("FORGEFLOW_MASTER_KEY", "independent-prod-master-key")
	// RFC 004 G1 / Spec 001 B7: prod 环境缺少或弱 FORGEFLOW_ADMIN_PASSWORD 必须拒绝启动
	if _, err := load(cfgPath); err == nil || !strings.Contains(err.Error(), "FORGEFLOW_ADMIN_PASSWORD") {
		t.Fatalf("[RFC004] expected prod config without strong admin_password to fail, got %v", err)
	}
	t.Setenv("FORGEFLOW_ADMIN_PASSWORD", "short")
	if _, err := load(cfgPath); err == nil || !strings.Contains(err.Error(), "FORGEFLOW_ADMIN_PASSWORD") {
		t.Fatalf("[RFC004] expected prod config with short admin_password to fail, got %v", err)
	}
	t.Setenv("FORGEFLOW_ADMIN_PASSWORD", "ProdStrongPass123!")
	c, err := load(cfgPath)
	if err != nil {
		t.Fatalf("[F11] expected prod config with FORGEFLOW_MASTER_KEY to succeed, got %v", err)
	}
	if c.Crypto.MasterKey != "independent-prod-master-key" {
		t.Fatalf("[F11] unexpected master key: %q", c.Crypto.MasterKey)
	}
	if c.Crypto.MasterKeyDerived {
		t.Fatalf("explicit master key must not be marked derived")
	}
	if c.LLM.IsPrivateEndpointsAllowed(c.Env) {
		t.Fatalf("prod env must disallow private LLM endpoints by default")
	}

	t.Setenv("FORGEFLOW_ALLOW_PRIVATE_LLM", "true")
	t.Setenv("FORGEFLOW_ARTIFACTS_DIR", "/var/lib/forgeflow/artifacts")
	c2, err := load(cfgPath)
	if err != nil {
		t.Fatalf("load with overrides: %v", err)
	}
	if !c2.LLM.IsPrivateEndpointsAllowed(c2.Env) {
		t.Fatalf("FORGEFLOW_ALLOW_PRIVATE_LLM=true should allow private endpoints")
	}
	if c2.Storage.ArtifactsDir != "/var/lib/forgeflow/artifacts" {
		t.Fatalf("unexpected artifacts dir: %q", c2.Storage.ArtifactsDir)
	}
}

func TestLoad_DevMasterKeyDerivedDomainSeparated(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	raw := `env: dev
database:
  dsn: "postgres://postgres:postgres@127.0.0.1:5433/forgeflow_test?sslmode=disable"
auth:
  jwt_secret: "dev-jwt-secret"
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("FORGEFLOW_ENV", "")
	t.Setenv("FORGEFLOW_MASTER_KEY", "")
	t.Setenv("FORGEFLOW_JWT_SECRET", "")
	t.Setenv("FORGEFLOW_DB_DSN", "")

	c, err := load(cfgPath)
	if err != nil {
		t.Fatalf("load dev config: %v", err)
	}
	if !c.Crypto.MasterKeyDerived {
		t.Fatalf("expected MasterKeyDerived=true in dev without explicit master key")
	}
	if c.Crypto.MasterKey == "" || c.Crypto.MasterKey == c.Auth.JWTSecret {
		t.Fatalf("dev master key must be domain-separated from raw jwt_secret, got %q", c.Crypto.MasterKey)
	}
	if c.Crypto.MasterKey != DeriveDevMasterKey("dev-jwt-secret") {
		t.Fatalf("dev master key must be deterministic across restarts")
	}
}
