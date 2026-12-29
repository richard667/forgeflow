package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Config 定义 forgeflow 全局配置结构（固定使用 YAML + 环境变量覆盖敏感项）。
type Config struct {
	Env      string         `yaml:"env"`
	Server   ServerConfig   `yaml:"server"`
	Database DatabaseConfig `yaml:"database"`
	Auth     AuthConfig     `yaml:"auth"`
	Worker   WorkerConfig   `yaml:"worker"`
	Crypto   CryptoConfig   `yaml:"crypto"`
	LLM      LLMConfig      `yaml:"llm"`
	Storage  StorageConfig  `yaml:"storage"`
}

// LLMConfig 定义模型接入与安全防 SSRF/环境变量白名单策略。
type LLMConfig struct {
	AllowedAPIKeyEnvs     []string `yaml:"allowed_api_key_envs"`
	AllowPrivateEndpoints *bool    `yaml:"allow_private_endpoints"`
}

// IsPrivateEndpointsAllowed 返回是否允许 LLM/代理访问回环或私网地址（prod 默认禁止防 SSRF，非 prod 默认允许便于本地模型与测试）。
func (l LLMConfig) IsPrivateEndpointsAllowed(env string) bool {
	if l.AllowPrivateEndpoints != nil {
		return *l.AllowPrivateEndpoints
	}
	return env != "prod"
}

// StorageConfig 定义服务端持久化文件目录配置（如非 in_place Worker Run 产物归档）。
type StorageConfig struct {
	ArtifactsDir string `yaml:"artifacts_dir"`
}

// WorkerConfig 定义内置本地 Worker 与远程 Worker 心跳/接入参数。
type WorkerConfig struct {
	BuiltinLocal        *bool             `yaml:"builtin_local"`
	HeartbeatTimeoutSec int               `yaml:"heartbeat_timeout_sec"`
	PublicURL           string            `yaml:"public_url"`
	WorkRoot            string            `yaml:"work_root"`
	CustomCLIs          []CustomCLIConfig `yaml:"custom_clis"`
}

// CustomCLIConfig 定义 Worker 上声明的自定义 CLI 适配器。
type CustomCLIConfig struct {
	CLIType       string `yaml:"cli_type"`
	BinaryPath    string `yaml:"binary_path"`
	CustomCommand string `yaml:"custom_command"`
}

// CryptoConfig 定义平台敏感数据（如 AI 小助手 API Key）加密主密钥配置。
type CryptoConfig struct {
	MasterKey        string `yaml:"master_key"`
	MasterKeyDerived bool   `yaml:"-"` // 标记非 prod 下是否通过域分离 KDF 自动派生（供启动期告警）
}

// DeriveDevMasterKey 在非生产环境通过域分离 HMAC-SHA256 从 JWT Secret 派生独立主密钥，避免直接复用原始签名密钥。
func DeriveDevMasterKey(jwtSecret string) string {
	mac := hmac.New(sha256.New, []byte(jwtSecret))
	_, _ = mac.Write([]byte("forgeflow-dev-only-master-key-derivation-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// IsBuiltinLocalEnabled 返回是否启用内置本地 Worker（默认开启，除非显式设为 false）。
func (w WorkerConfig) IsBuiltinLocalEnabled() bool {
	if w.BuiltinLocal == nil {
		return true
	}
	return *w.BuiltinLocal
}

// HeartbeatTimeout 返回判定 Worker 离线的超时时长（默认 45 秒）。
func (w WorkerConfig) HeartbeatTimeout() time.Duration {
	if w.HeartbeatTimeoutSec <= 0 {
		return 45 * time.Second
	}
	return time.Duration(w.HeartbeatTimeoutSec) * time.Second
}

// ServerConfig 定义 HTTP 服务与单副本限流/超时参数。
type ServerConfig struct {
	Addr               string  `yaml:"addr"`
	ReadTimeoutSec     int     `yaml:"read_timeout_sec"`
	WriteTimeoutSec    int     `yaml:"write_timeout_sec"`
	RequestTimeoutSec  int     `yaml:"request_timeout_sec"`
	ShutdownTimeoutSec int     `yaml:"shutdown_timeout_sec"`
	RateLimitRPS       float64 `yaml:"rate_limit_rps"`
	RateLimitBurst     int     `yaml:"rate_limit_burst"`
}

// DatabaseConfig 定义 PostgreSQL 连接池配置。
type DatabaseConfig struct {
	DSN      string `yaml:"dsn"`
	MaxConns int32  `yaml:"max_conns"`
}

// AuthConfig 定义 JWT 鉴权、初始管理员种子账号与登录限流配置（RFC 004 / Spec 001）。
type AuthConfig struct {
	JWTSecret           string  `yaml:"jwt_secret"`
	JWTIssuer           string  `yaml:"jwt_issuer"`
	JWTTTLHours         int     `yaml:"jwt_ttl_hours"`
	AdminUsername       string  `yaml:"admin_username"`
	AdminPassword       string  `yaml:"admin_password"`
	LoginRateLimitRPS   float64 `yaml:"login_rate_limit_rps"`
	LoginRateLimitBurst int     `yaml:"login_rate_limit_burst"`
}

// ReadTimeout 返回 HTTP 读超时。
func (s ServerConfig) ReadTimeout() time.Duration {
	if s.ReadTimeoutSec <= 0 {
		return 15 * time.Second
	}
	return time.Duration(s.ReadTimeoutSec) * time.Second
}

// WriteTimeout 返回 HTTP 写超时。
func (s ServerConfig) WriteTimeout() time.Duration {
	if s.WriteTimeoutSec <= 0 {
		return 30 * time.Second
	}
	return time.Duration(s.WriteTimeoutSec) * time.Second
}

// RequestTimeout 返回单请求上下文超时。
func (s ServerConfig) RequestTimeout() time.Duration {
	if s.RequestTimeoutSec <= 0 {
		return 20 * time.Second
	}
	return time.Duration(s.RequestTimeoutSec) * time.Second
}

// ShutdownTimeout 返回优雅关闭超时。
func (s ServerConfig) ShutdownTimeout() time.Duration {
	if s.ShutdownTimeoutSec <= 0 {
		return 10 * time.Second
	}
	return time.Duration(s.ShutdownTimeoutSec) * time.Second
}

var (
	once sync.Once
	cfg  *Config
)

// Init 加载 YAML 配置文件并应用环境变量覆盖。启动期配置错误允许直接 panic。
func Init(path string) {
	once.Do(func() {
		loaded, err := load(path)
		if err != nil {
			panic(err)
		}
		cfg = loaded
	})
}

// Get 获取全局配置单例；未 Init 时返回 nil。
func Get() *Config { return cfg }

// SetForTest 仅用于单元测试替换全局配置，返回恢复函数（defer reset()）。
// 使用该函数的单测不要开启 t.Parallel()。
func SetForTest(mock *Config) (reset func()) {
	prev := cfg
	cfg = mock
	return func() { cfg = prev }
}

func load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file %s: %w", path, err)
	}
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("unmarshal config yaml: %w", err)
	}

	applyEnvOverrides(&c)
	applyDefaults(&c)

	if c.Database.DSN == "" {
		return nil, fmt.Errorf("database.dsn is required")
	}
	if c.Auth.JWTSecret == "" {
		return nil, fmt.Errorf("auth.jwt_secret (or FORGEFLOW_JWT_SECRET) is required")
	}
	if c.Env == "prod" && c.Crypto.MasterKey == "" {
		return nil, fmt.Errorf("crypto.master_key (or FORGEFLOW_MASTER_KEY) is required in prod env")
	}
	if c.Env == "prod" {
		if pwLen := len(c.Auth.AdminPassword); pwLen < 8 || pwLen > 72 {
			return nil, fmt.Errorf("auth.admin_password (or FORGEFLOW_ADMIN_PASSWORD) must be 8-72 UTF-8 bytes in prod env")
		}
	}
	return &c, nil
}

func applyEnvOverrides(c *Config) {
	if v := os.Getenv("FORGEFLOW_ENV"); v != "" {
		c.Env = v
	}
	if v := os.Getenv("FORGEFLOW_SERVER_ADDR"); v != "" {
		c.Server.Addr = v
	}
	if v := os.Getenv("FORGEFLOW_DB_DSN"); v != "" {
		c.Database.DSN = v
	}
	if v := os.Getenv("FORGEFLOW_JWT_SECRET"); v != "" {
		c.Auth.JWTSecret = v
	}
	if u := strings.TrimSpace(os.Getenv("FORGEFLOW_ADMIN_USER")); u != "" {
		c.Auth.AdminUsername = strings.ToLower(u)
	}
	if p := os.Getenv("FORGEFLOW_ADMIN_PASSWORD"); p != "" {
		c.Auth.AdminPassword = p
	}
	if v := os.Getenv("FORGEFLOW_MASTER_KEY"); v != "" {
		c.Crypto.MasterKey = v
	}
	if v := os.Getenv("FORGEFLOW_PUBLIC_URL"); v != "" {
		c.Worker.PublicURL = v
	}
	if v := os.Getenv("FORGEFLOW_BUILTIN_WORKER"); v != "" {
		enabled := v == "true" || v == "1"
		c.Worker.BuiltinLocal = &enabled
	}
	if v := os.Getenv("FORGEFLOW_ALLOWED_API_KEY_ENVS"); v != "" {
		parts := strings.Split(v, ",")
		list := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				list = append(list, trimmed)
			}
		}
		c.LLM.AllowedAPIKeyEnvs = list
	}
	if v := os.Getenv("FORGEFLOW_ALLOW_PRIVATE_LLM"); v != "" {
		allowed := v == "true" || v == "1"
		c.LLM.AllowPrivateEndpoints = &allowed
	}
	if v := os.Getenv("FORGEFLOW_ARTIFACTS_DIR"); v != "" {
		c.Storage.ArtifactsDir = strings.TrimSpace(v)
	}
}

func applyDefaults(c *Config) {
	if c.Env == "" {
		c.Env = "dev"
	}
	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	if c.Server.RateLimitRPS <= 0 {
		c.Server.RateLimitRPS = 100
	}
	if c.Server.RateLimitBurst <= 0 {
		c.Server.RateLimitBurst = 200
	}
	if c.Auth.JWTIssuer == "" {
		c.Auth.JWTIssuer = "forgeflow"
	}
	if c.Auth.JWTTTLHours <= 0 {
		c.Auth.JWTTTLHours = 24
	}
	if c.Auth.AdminUsername == "" {
		c.Auth.AdminUsername = "admin"
	} else {
		c.Auth.AdminUsername = strings.ToLower(strings.TrimSpace(c.Auth.AdminUsername))
	}
	if c.Auth.AdminPassword == "" && c.Env != "prod" {
		c.Auth.AdminPassword = "admin123"
	}
	if c.Auth.LoginRateLimitRPS <= 0 {
		c.Auth.LoginRateLimitRPS = 5
	}
	if c.Auth.LoginRateLimitBurst <= 0 {
		c.Auth.LoginRateLimitBurst = 10
	}
	if c.Crypto.MasterKey == "" && c.Env != "prod" && c.Auth.JWTSecret != "" {
		// 非生产环境通过域分离 KDF 派生独立主密钥（不再直接复用原始 JWT Secret），并在启动期输出告警；生产环境强制要求独立配置 FORGEFLOW_MASTER_KEY。
		c.Crypto.MasterKey = DeriveDevMasterKey(c.Auth.JWTSecret)
		c.Crypto.MasterKeyDerived = true
	}
	if c.Worker.WorkRoot == "" {
		c.Worker.WorkRoot = "/tmp/forgeflow-workspaces"
	}
	if c.Storage.ArtifactsDir == "" {
		c.Storage.ArtifactsDir = "./data/artifacts"
	}
}
