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

	if _, err := load(cfgPath); err == nil || !strings.Contains(err.Error(), "FORGEFLOW_MASTER_KEY") {
		t.Fatalf("[F11] expected prod config without master_key to fail, got %v", err)
	}

	t.Setenv("FORGEFLOW_MASTER_KEY", "independent-prod-master-key")
	c, err := load(cfgPath)
	if err != nil {
		t.Fatalf("[F11] expected prod config with FORGEFLOW_MASTER_KEY to succeed, got %v", err)
	}
	if c.Crypto.MasterKey != "independent-prod-master-key" {
		t.Fatalf("[F11] unexpected master key: %q", c.Crypto.MasterKey)
	}
}
