package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ServerInstance 表示一次黑盒契约测试拉起的独立 forgeflow 进程。
type ServerInstance struct {
	BaseURL   string
	JWTSecret string
	Client    *http.Client
}

// StartServer 编译并启动独立 forgeflow 服务进程；缺少 TEST_DATABASE_URL 时显式失败（不静默跳过）。
func StartServer(t *testing.T, dbDSN string) *ServerInstance {
	t.Helper()

	if dbDSN == "" {
		dbDSN = os.Getenv("TEST_DATABASE_URL")
	}
	if dbDSN == "" {
		t.Fatalf("TEST_DATABASE_URL is required for conformance tests (never silently skip)")
	}

	rootDir := findRepoRoot(t)
	tmpDir := t.TempDir()
	binPath := filepath.Join(tmpDir, "forgeflow-server")

	buildCtx, buildCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer buildCancel()

	buildCmd := exec.CommandContext(buildCtx, "go", "build", "-o", binPath, "./cmd/server")
	buildCmd.Dir = rootDir
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build forgeflow-server failed: %v\n%s", err, string(out))
	}

	addr := pickFreeAddr(t)
	jwtSecret := "conformance-test-secret"
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := fmt.Sprintf(`env: dev
server:
  addr: %q
  read_timeout_sec: 10
  write_timeout_sec: 10
  request_timeout_sec: 10
  shutdown_timeout_sec: 5
  rate_limit_rps: 500
  rate_limit_burst: 500
database:
  dsn: %q
  max_conns: 5
auth:
  jwt_secret: %q
  jwt_issuer: "forgeflow"
  jwt_ttl_hours: 1
`, addr, dbDSN, jwtSecret)
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(runCtx, binPath, "-config", cfgPath)
	cmd.Dir = tmpDir
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		runCancel()
		t.Fatalf("start forgeflow-server: %v", err)
	}

	t.Cleanup(func() {
		runCancel()
		_ = cmd.Wait() // 清理子进程，退出码忽略
		if t.Failed() {
			t.Logf("server logs:\n%s", logs.String())
		}
	})

	inst := &ServerInstance{
		BaseURL:   "http://" + addr,
		JWTSecret: jwtSecret,
		Client:    &http.Client{Timeout: 5 * time.Second},
	}
	waitHealthy(t, inst.BaseURL)
	return inst
}

// SignToken 为黑盒测试签发有效 Bearer JWT。
func (s *ServerInstance) SignToken(t *testing.T, userID string) string {
	t.Helper()
	now := time.Now()
	claims := jwt.MapClaims{
		"uid": userID,
		"iss": "forgeflow",
		"sub": userID,
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString([]byte(s.JWTSecret))
	if err != nil {
		t.Fatalf("sign conformance jwt: %v", err)
	}
	return signed
}

// DoJSON 发送 HTTP 请求并解析响应体。
func (s *ServerInstance) DoJSON(t *testing.T, method, path, token string, body []byte) (int, http.Header, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, s.BaseURL+path, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		t.Fatalf("do request %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }() // 测试收尾关闭响应体
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, resp.Header, raw
}

// MustDecodeJSON 解析响应 JSON。
func MustDecodeJSON(t *testing.T, raw []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("decode json failed: %v\nbody=%s", err, string(raw))
	}
}

func waitHealthy(t *testing.T, baseURL string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close() // 探活关闭响应体
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server at %s did not become healthy within timeout", baseURL)
}

func pickFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // 立即释放端口供子进程绑定
	return addr
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod from working directory")
		}
		dir = parent
	}
}
