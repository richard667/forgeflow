package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
)

// ServerOptions 定义启动独立 forgeflow 黑盒测试进程的可选配置。
type ServerOptions struct {
	DBDSN                     string
	Env                       []string
	WorkDir                   string
	RequestTimeoutSec         int
	WriteTimeoutSec           int
	LoginRateLimitRPS         float64
	LoginRateLimitBurst       int
	DisableBuiltinWorker      bool
	WorkerAllowedRoots        []string
	WorkerWorkRoot            string
	WorkerHeartbeatTimeoutSec int
	WorkerLeaseTTLSec         int
	WorkerControlTimeoutSec   int
	WorkerLeaseReapIntervalMS int
}

// ServerInstance 表示一次黑盒契约测试拉起的独立 forgeflow 进程。
type ServerInstance struct {
	BaseURL   string
	JWTSecret string
	Client    *http.Client
	WorkDir   string

	cmd      *exec.Cmd
	cancel   context.CancelFunc
	logs     *bytes.Buffer
	stopOnce sync.Once
	exited   chan struct{}
}

var (
	buildOnce sync.Once
	builtBin  string
	buildErr  error

	heldLocksMu sync.Mutex
	heldLocks   = map[*testing.T]bool{}
)

// acquireDBLock 为当前测试用例获取跨进程测试库互斥锁（同测试内可重入，t.Cleanup 自动释放）。
func acquireDBLock(t *testing.T) {
	t.Helper()
	heldLocksMu.Lock()
	if heldLocks[t] {
		heldLocksMu.Unlock()
		return
	}
	heldLocks[t] = true
	heldLocksMu.Unlock()

	lockPath := filepath.Join(os.TempDir(), "forgeflow-conformance-db.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open conformance db lock file: %v", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		_ = lockFile.Close()
		t.Fatalf("acquire conformance db lock: %v", err)
	}
	t.Cleanup(func() {
		heldLocksMu.Lock()
		delete(heldLocks, t)
		heldLocksMu.Unlock()
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) // 释放跨进程测试库锁
		_ = lockFile.Close()                                   // 关闭锁文件句柄
	})
}

func ensureServerBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		rootDir := findRepoRoot(t)
		dir, err := os.MkdirTemp("", "forgeflow-conformance-bin-*")
		if err != nil {
			buildErr = err
			return
		}
		binPath := filepath.Join(dir, "forgeflow-server")
		buildCtx, buildCancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer buildCancel()

		buildCmd := exec.CommandContext(buildCtx, "go", "build", "-o", binPath, "./cmd/server")
		buildCmd.Dir = rootDir
		if out, err := buildCmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("build forgeflow-server failed: %w\n%s", err, string(out))
			return
		}
		builtBin = binPath
	})
	if buildErr != nil {
		t.Fatalf("%v", buildErr)
	}
	return builtBin
}

// ResetDB 获取跨进程文件锁并清空测试数据库中的业务表数据，保证多包并发跑 conformance 时互不污染。
// 为防止误连本地开发库导致用户数据被清空，强制要求目标数据库名必须包含 "test"（如 forgeflow_test）。
func ResetDB(t *testing.T, dbDSN string) {
	t.Helper()
	if dbDSN == "" {
		dbDSN = os.Getenv("TEST_DATABASE_URL")
	}
	if dbDSN == "" {
		t.Fatalf("TEST_DATABASE_URL is required for conformance tests (never silently skip)")
	}
	assertSafeTestDatabase(t, dbDSN)

	acquireDBLock(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, dbDSN)
	if err != nil {
		t.Fatalf("connect test database for reset: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }() // 测试清理连接

	tables := []string{
		"workflow_chat_messages",
		"workflow_step_events",
		"workflow_step_attempts",
		"workflow_step_runs",
		"worker_tasks",
		"worker_control_tasks",
		"workflow_runs",
		"workflows",
		"assistant_messages",
		"assistant_sessions",
		"assistant_config_skills",
		"assistant_config",
		"assistant_skills",
		"assistants",
		"agent_skills",
		"agents",
		"projects",
		"worker_enroll_tokens",
		"workers",
		"skills",
		"users",
	}
	for _, tbl := range tables {
		var exists bool
		if err := conn.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)",
			tbl,
		).Scan(&exists); err != nil {
			t.Fatalf("check table %s existence: %v", tbl, err)
		}
		if exists {
			if _, err := conn.Exec(ctx, "TRUNCATE TABLE "+tbl+" RESTART IDENTITY CASCADE"); err != nil {
				t.Fatalf("truncate table %s: %v", tbl, err)
			}
		}
	}
}

// StartServer 编译并启动独立 forgeflow 服务进程；缺少 TEST_DATABASE_URL 时显式失败（不静默跳过）。
func StartServer(t *testing.T, dbDSN string) *ServerInstance {
	t.Helper()
	return StartServerWithOptions(t, ServerOptions{DBDSN: dbDSN})
}

// StartServerWithOptions 使用扩展选项启动独立 forgeflow 服务进程。
func StartServerWithOptions(t *testing.T, opts ServerOptions) *ServerInstance {
	t.Helper()

	dbDSN := opts.DBDSN
	if dbDSN == "" {
		dbDSN = os.Getenv("TEST_DATABASE_URL")
	}
	if dbDSN == "" {
		t.Fatalf("TEST_DATABASE_URL is required for conformance tests (never silently skip)")
	}
	if opts.DBDSN == "" {
		acquireDBLock(t)
	}

	binPath := ensureServerBinary(t)

	workDir := opts.WorkDir
	if workDir == "" {
		workDir = t.TempDir()
	}

	reqTimeout := opts.RequestTimeoutSec
	if reqTimeout <= 0 {
		reqTimeout = 20
	}
	writeTimeout := opts.WriteTimeoutSec
	if writeTimeout <= 0 {
		writeTimeout = 30
	}

	loginRPS := opts.LoginRateLimitRPS
	if loginRPS <= 0 {
		loginRPS = 500
	}
	loginBurst := opts.LoginRateLimitBurst
	if loginBurst <= 0 {
		loginBurst = 500
	}

	addr := pickFreeAddr(t)
	jwtSecret := "conformance-test-secret"
	artifactsDir := filepath.Join(workDir, "artifacts")
	workerWorkRoot := opts.WorkerWorkRoot
	if workerWorkRoot == "" {
		workerWorkRoot = filepath.Join(workDir, "worker-workspaces")
	}
	var allowedRootsYAML strings.Builder
	if len(opts.WorkerAllowedRoots) == 0 {
		allowedRootsYAML.WriteString("[]")
	} else {
		allowedRootsYAML.WriteString("\n")
		for _, r := range opts.WorkerAllowedRoots {
			fmt.Fprintf(&allowedRootsYAML, "    - %q\n", r)
		}
	}
	builtinLocal := !opts.DisableBuiltinWorker
	hbTimeout := opts.WorkerHeartbeatTimeoutSec
	if hbTimeout <= 0 {
		hbTimeout = 45
	}
	cfgPath := filepath.Join(workDir, fmt.Sprintf("config-%d.yaml", time.Now().UnixNano()))
	cfgContent := fmt.Sprintf(`env: dev
server:
  addr: %q
  read_timeout_sec: 15
  write_timeout_sec: %d
  request_timeout_sec: %d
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
  login_rate_limit_rps: %v
  login_rate_limit_burst: %d
worker:
  builtin_local: %t
  heartbeat_timeout_sec: %d
  work_root: %q
  allowed_roots: %s
storage:
  artifacts_dir: %q
`, addr, writeTimeout, reqTimeout, dbDSN, jwtSecret, loginRPS, loginBurst, builtinLocal, hbTimeout, workerWorkRoot, strings.TrimRight(allowedRootsYAML.String(), "\n"), artifactsDir)
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(runCtx, binPath, "-config", cfgPath)
	cmd.Dir = workDir
	// R39: 剥离父进程中的 DB DSN 环境变量，防止覆盖临时 config.yaml 中指定的隔离测试库。
	baseEnv := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "FORGEFLOW_DB_DSN=") || strings.HasPrefix(upper, "FORGEFLOW_DATABASE_DSN=") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}
	if opts.WorkerLeaseTTLSec > 0 {
		baseEnv = append(baseEnv, fmt.Sprintf("FORGEFLOW_WORKER_LEASE_TTL_SEC=%d", opts.WorkerLeaseTTLSec))
	}
	if opts.WorkerControlTimeoutSec > 0 {
		baseEnv = append(baseEnv, fmt.Sprintf("FORGEFLOW_CONTROL_TIMEOUT_SEC=%d", opts.WorkerControlTimeoutSec))
	}
	if opts.WorkerLeaseReapIntervalMS > 0 {
		baseEnv = append(baseEnv, fmt.Sprintf("FORGEFLOW_WORKER_LEASE_REAP_INTERVAL_MS=%d", opts.WorkerLeaseReapIntervalMS))
	}
	cmd.Env = append(baseEnv, opts.Env...)
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		runCancel()
		t.Fatalf("start forgeflow-server: %v", err)
	}

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait() // 等待进程退出
		close(exited)
	}()

	clientTimeout := time.Duration(writeTimeout) * time.Second
	if clientTimeout < 15*time.Second {
		clientTimeout = 15 * time.Second
	}
	inst := &ServerInstance{
		BaseURL:   "http://" + addr,
		JWTSecret: jwtSecret,
		Client:    &http.Client{Timeout: clientTimeout},
		WorkDir:   workDir,
		cmd:       cmd,
		cancel:    runCancel,
		logs:      &logs,
		exited:    exited,
	}

	t.Cleanup(func() {
		inst.Stop()
		if t.Failed() {
			t.Logf("server logs:\n%s", inst.logs.String())
		}
	})

	waitHealthy(t, inst.BaseURL)
	return inst
}

// Stop 优雅停止服务进程，便于测试进程重启与恢复契约。
func (s *ServerInstance) Stop() {
	s.stopOnce.Do(func() {
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Signal(syscall.SIGTERM) // 通知优雅关闭
		}
		select {
		case <-s.exited:
		case <-time.After(5 * time.Second):
			s.cancel()
			<-s.exited
		}
	})
}

// Kill 模拟进程异常崩溃（SIGKILL），不触发优雅关闭，用于验证启动恢复与孤儿任务清理（R04）。
func (s *ServerInstance) Kill() {
	s.stopOnce.Do(func() {
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		<-s.exited
	})
}

// Logs 返回当前测试进程采集的标准输出与错误日志。
func (s *ServerInstance) Logs() string {
	return s.logs.String()
}

// Login 通过真实登录接口换取有效 Bearer JWT（用于验证数据库用户与 token_version 鉴权）。
func (s *ServerInstance) Login(t *testing.T, username, password string) string {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{
		"username": username,
		"password": password,
	})
	st, _, raw := s.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", payload)
	if st != http.StatusOK {
		t.Fatalf("login as %q failed: status=%d body=%s", username, st, string(raw))
	}
	var env struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	MustDecodeJSON(t, raw, &env)
	if env.Data.Token == "" {
		t.Fatalf("login as %q returned empty token: %s", username, string(raw))
	}
	return env.Data.Token
}

// SignToken 为黑盒测试获取真实数据库用户的有效 Bearer JWT（非 admin 用户名自动经管理员创建并登录）。
func (s *ServerInstance) SignToken(t *testing.T, userID string) string {
	t.Helper()
	adminToken := s.Login(t, "admin", "admin123")
	u := strings.ToLower(strings.TrimSpace(userID))
	if u == "" || u == "admin" {
		return adminToken
	}
	const testPass = "TestPass123!"
	createBody, _ := json.Marshal(map[string]string{
		"username":     u,
		"display_name": userID,
		"password":     testPass,
		"role":         "admin",
	})
	st, _, raw := s.DoJSON(t, http.MethodPost, "/api/v1/users", adminToken, createBody)
	if st != http.StatusCreated && st != http.StatusConflict {
		t.Fatalf("ensure test user %q failed: status=%d body=%s", u, st, string(raw))
	}
	return s.Login(t, u, testPass)
}

// SignRawToken 直接按指定 claims 签发测试 JWT（用于验证伪造/缺 ver/非法 iss 等鉴权拒绝分支）。
func (s *ServerInstance) SignRawToken(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString([]byte(s.JWTSecret))
	if err != nil {
		t.Fatalf("sign raw conformance jwt: %v", err)
	}
	return signed
}

// DoJSON 发送 HTTP JSON 请求并读取原始响应体。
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

func assertSafeTestDatabase(t *testing.T, dsn string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("invalid TEST_DATABASE_URL: %v", err)
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	lower := strings.ToLower(dbName)
	if lower != "test" && !strings.HasSuffix(lower, "_test") && !strings.HasPrefix(lower, "test_") {
		t.Fatalf("REFUSING to ResetDB on non-test database %q: database name must be 'test', start with 'test_', or end with '_test' (e.g. forgeflow_test)", dbName)
	}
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
