package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
)

const pgUniqueViolCode = "23505"

var (
	agentKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)
	envNamePattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Agent 表示独立管理的自定义 AI Agent 领域模型（Spec 004）。
type Agent struct {
	ID                  int64
	Key                 string
	Name                string
	Description         string
	RoleType            string
	Provider            string
	Model               string
	BaseURL             string
	APIKeyEnv           string
	Temperature         *float64
	MaxTokens           *int32
	SystemPrompt        string
	DefaultOutputFormat string
	CreatedBy           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// CreateInput 定义创建自定义 Agent 的输入参数。
type CreateInput struct {
	Key                 string
	Name                string
	Description         string
	RoleType            string
	Provider            string
	Model               string
	BaseURL             string
	APIKeyEnv           string
	Temperature         *float64
	MaxTokens           *int32
	SystemPrompt        string
	DefaultOutputFormat string
	CreatedBy           string
}

// UpdateInput 定义更新自定义 Agent 的输入参数。
type UpdateInput struct {
	ID                  int64
	Name                string
	Description         string
	RoleType            string
	Provider            string
	Model               string
	BaseURL             string
	APIKeyEnv           string
	Temperature         *float64
	MaxTokens           *int32
	SystemPrompt        string
	DefaultOutputFormat string
}

// ListFilter 定义全量查询自定义 Agent 的过滤条件。
type ListFilter struct {
	Keyword  string
	RoleType string
}

// ListResult 定义全量返回自定义 Agent 列表的结果。
type ListResult struct {
	Items []Agent
	Total int
}

// AgentService 定义独立 Agent 管理领域服务接口。
type AgentService interface {
	Create(ctx context.Context, in CreateInput) (Agent, error)
	GetByID(ctx context.Context, id int64) (Agent, error)
	GetByKey(ctx context.Context, key string) (Agent, error)
	List(ctx context.Context, filter ListFilter) (ListResult, error)
	Update(ctx context.Context, in UpdateInput) (Agent, error)
	Delete(ctx context.Context, id int64) error
}

type agentService struct{}

// NewAgentService 构造独立 Agent 管理领域服务。
func NewAgentService() AgentService {
	return &agentService{}
}

// Create 创建自定义 Agent（Spec 004 B1）。
func (s *agentService) Create(ctx context.Context, in CreateInput) (Agent, error) {
	key := strings.TrimSpace(in.Key)
	if !agentKeyPattern.MatchString(key) {
		return Agent{}, errcode.InvalidParam("key must be 2-64 chars of letters, digits, '-' or '_'")
	}
	normalized, err := normalizeAndValidateFields(
		in.Name, in.RoleType, in.Provider, in.Model, in.APIKeyEnv,
		in.MaxTokens, in.SystemPrompt, in.DefaultOutputFormat,
	)
	if err != nil {
		return Agent{}, errcode.InvalidParam(err.Error())
	}

	row, err := dal.Get().CreateAgent(ctx, gen.CreateAgentParams{
		Key:                 key,
		Name:                normalized.name,
		Description:         strings.TrimSpace(in.Description),
		RoleType:            normalized.roleType,
		Provider:            normalized.provider,
		Model:               normalized.model,
		BaseUrl:             strings.TrimSpace(in.BaseURL),
		ApiKeyEnv:           normalized.apiKeyEnv,
		Temperature:         in.Temperature,
		MaxTokens:           in.MaxTokens,
		SystemPrompt:        normalized.systemPrompt,
		DefaultOutputFormat: normalized.outputFormat,
		CreatedBy:           in.CreatedBy,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Agent{}, errcode.Conflict("agent key already exists")
		}
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	return toDomain(row), nil
}

// GetByID 按主键 ID 查询自定义 Agent（Spec 004 B3）。
func (s *agentService) GetByID(ctx context.Context, id int64) (Agent, error) {
	if id <= 0 {
		return Agent{}, errcode.InvalidParam("invalid agent id")
	}
	row, err := dal.Get().GetAgentByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Agent{}, errcode.NotFound("agent not found")
		}
		return Agent{}, fmt.Errorf("get agent %d: %w", id, err)
	}
	return toDomain(row), nil
}

// GetByKey 按唯一 key 查询自定义 Agent（供工作流 agent_ref 解析）。
func (s *agentService) GetByKey(ctx context.Context, key string) (Agent, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return Agent{}, errcode.InvalidParam("agent key is required")
	}
	row, err := dal.Get().GetAgentByKey(ctx, k)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Agent{}, errcode.NotFound(fmt.Sprintf("agent %q not found", k))
		}
		return Agent{}, fmt.Errorf("get agent by key %q: %w", k, err)
	}
	return toDomain(row), nil
}

// List 按 (created_at DESC, id DESC) 一次性返回全部匹配自定义 Agent（Spec 004 B2）。
func (s *agentService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	qb := psql.Select(
		"id", "key", "name", "description", "role_type", "provider", "model",
		"base_url", "api_key_env", "temperature", "max_tokens", "system_prompt",
		"default_output_format", "created_by", "created_at", "updated_at",
	).From("agents")

	if rt := strings.TrimSpace(filter.RoleType); rt != "" {
		switch rt {
		case "agent":
			qb = qb.Where(sq.Eq{"role_type": []string{"agent", "both"}})
		case "chat":
			qb = qb.Where(sq.Eq{"role_type": []string{"chat", "both"}})
		case "both":
			qb = qb.Where(sq.Eq{"role_type": "both"})
		default:
			return ListResult{}, errcode.InvalidParam(fmt.Sprintf("invalid role_type: %q", rt))
		}
	}

	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		pattern := "%" + kw + "%"
		qb = qb.Where(sq.Or{
			sq.ILike{"key": pattern},
			sq.ILike{"name": pattern},
			sq.ILike{"description": pattern},
		})
	}

	qb = qb.OrderBy("created_at DESC", "id DESC")

	querySQL, args, err := qb.ToSql()
	if err != nil {
		return ListResult{}, fmt.Errorf("build list agents sql: %w", err)
	}

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("query agents: %w", err)
	}
	defer rows.Close()

	items := make([]Agent, 0)
	for rows.Next() {
		var r gen.Agent
		if err := rows.Scan(
			&r.ID, &r.Key, &r.Name, &r.Description, &r.RoleType, &r.Provider, &r.Model,
			&r.BaseUrl, &r.ApiKeyEnv, &r.Temperature, &r.MaxTokens, &r.SystemPrompt,
			&r.DefaultOutputFormat, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan agent row: %w", err)
		}
		items = append(items, toDomain(r))
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate agent rows: %w", err)
	}

	return ListResult{Items: items, Total: len(items)}, nil
}

// Update 更新自定义 Agent 配置（Spec 004 B3）。
func (s *agentService) Update(ctx context.Context, in UpdateInput) (Agent, error) {
	if in.ID <= 0 {
		return Agent{}, errcode.InvalidParam("invalid agent id")
	}
	normalized, err := normalizeAndValidateFields(
		in.Name, in.RoleType, in.Provider, in.Model, in.APIKeyEnv,
		in.MaxTokens, in.SystemPrompt, in.DefaultOutputFormat,
	)
	if err != nil {
		return Agent{}, errcode.InvalidParam(err.Error())
	}

	row, err := dal.Get().UpdateAgent(ctx, gen.UpdateAgentParams{
		ID:                  in.ID,
		Name:                normalized.name,
		Description:         strings.TrimSpace(in.Description),
		RoleType:            normalized.roleType,
		Provider:            normalized.provider,
		Model:               normalized.model,
		BaseUrl:             strings.TrimSpace(in.BaseURL),
		ApiKeyEnv:           normalized.apiKeyEnv,
		Temperature:         in.Temperature,
		MaxTokens:           in.MaxTokens,
		SystemPrompt:        normalized.systemPrompt,
		DefaultOutputFormat: normalized.outputFormat,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Agent{}, errcode.NotFound("agent not found")
		}
		return Agent{}, fmt.Errorf("update agent %d: %w", in.ID, err)
	}
	return toDomain(row), nil
}

// Delete 删除指定自定义 Agent（Spec 004 B3）。
func (s *agentService) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return errcode.InvalidParam("invalid agent id")
	}
	affected, err := dal.Get().DeleteAgent(ctx, id)
	if err != nil {
		return fmt.Errorf("delete agent %d: %w", id, err)
	}
	if affected == 0 {
		return errcode.NotFound("agent not found")
	}
	return nil
}

type validatedAgentFields struct {
	name         string
	roleType     string
	provider     string
	model        string
	apiKeyEnv    string
	systemPrompt string
	outputFormat string
}

func normalizeAndValidateFields(
	name, roleType, provider, model, apiKeyEnv string,
	maxTokens *int32,
	systemPrompt, outputFormat string,
) (validatedAgentFields, error) {
	n := strings.TrimSpace(name)
	if n == "" || len(n) > 128 {
		return validatedAgentFields{}, errors.New("name is required and must be <= 128 chars")
	}
	rt := strings.TrimSpace(roleType)
	if rt == "" {
		rt = "agent"
	}
	switch rt {
	case "agent", "chat", "both":
	default:
		return validatedAgentFields{}, fmt.Errorf("invalid role_type: %q", rt)
	}

	p := strings.TrimSpace(provider)
	switch p {
	case "openai_compatible", "anthropic", "huggingface":
	default:
		return validatedAgentFields{}, fmt.Errorf("unsupported provider: %q", p)
	}

	m := strings.TrimSpace(model)
	if m == "" {
		return validatedAgentFields{}, errors.New("model is required")
	}

	env := strings.TrimSpace(apiKeyEnv)
	if env != "" && !envNamePattern.MatchString(env) {
		return validatedAgentFields{}, fmt.Errorf("invalid api_key_env: %q", env)
	}

	if maxTokens != nil && *maxTokens <= 0 {
		return validatedAgentFields{}, errors.New("max_tokens must be positive")
	}

	sp := strings.TrimSpace(systemPrompt)
	if sp == "" {
		return validatedAgentFields{}, errors.New("system_prompt is required")
	}

	of := strings.TrimSpace(outputFormat)
	if of == "" {
		of = "text"
	}
	if of != "text" && of != "json" {
		return validatedAgentFields{}, fmt.Errorf("default_output_format must be 'text' or 'json', got %q", of)
	}

	return validatedAgentFields{
		name:         n,
		roleType:     rt,
		provider:     p,
		model:        m,
		apiKeyEnv:    env,
		systemPrompt: sp,
		outputFormat: of,
	}, nil
}

func toDomain(r gen.Agent) Agent {
	return Agent{
		ID:                  r.ID,
		Key:                 r.Key,
		Name:                r.Name,
		Description:         r.Description,
		RoleType:            r.RoleType,
		Provider:            r.Provider,
		Model:               r.Model,
		BaseURL:             r.BaseUrl,
		APIKeyEnv:           r.ApiKeyEnv,
		Temperature:         r.Temperature,
		MaxTokens:           r.MaxTokens,
		SystemPrompt:        r.SystemPrompt,
		DefaultOutputFormat: r.DefaultOutputFormat,
		CreatedBy:           r.CreatedBy,
		CreatedAt:           r.CreatedAt,
		UpdatedAt:           r.UpdatedAt,
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}
