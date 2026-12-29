package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/service/ir"
	skillsvc "github.com/richard667/forgeflow/service/skill"
	"github.com/richard667/forgeflow/utils"
)

const pgUniqueViolCode = "23505"

var (
	assistantKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)
	envNamePattern      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// SkillSummary 表示小助手绑定的 Skill 内容摘要。
type SkillSummary struct {
	ID          int64
	Key         string
	Name        string
	Description string
	Content     string
}

// Assistant 表示对外暴露的脱敏 AI 小助手领域模型（永不含明文 api_key，Spec 006）。
type Assistant struct {
	ID            int64
	Key           string
	Name          string
	Description   string
	Provider      string
	Model         string
	BaseURL       string
	HasAPIKey     bool
	APIKeyMasked  string
	APIKeyEnv     string
	Temperature   *float64
	MaxTokens     *int32
	SystemPrompt  string
	WorkspacePath string
	SpecDir       string
	SkillKeys     []string
	Skills        []SkillSummary
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// SpecFileInfo 表示绑定仓库 Spec 目录下的单个 Markdown 文件元信息（Spec 006 B6）。
type SpecFileInfo struct {
	Name         string
	RelativePath string
	Size         int64
	UpdatedAt    time.Time
}

// ListSpecsResult 表示列出小助手绑定仓库已有 Spec 文件的返回结果。
type ListSpecsResult struct {
	WorkspacePath string
	SpecDir       string
	Items         []SpecFileInfo
}

// ListSpecsInput 定义列出仓库已有 Spec 文件的入参（优先使用会话或显式覆盖目录，回退至小助手默认目录）。
type ListSpecsInput struct {
	AssistantID   int64
	SessionID     *int64
	WorkerID      *int64
	WorkspacePath string
	SpecDir       string
}

// WriteSpecInput 定义向绑定仓库写入 Spec 文件的入参。
type WriteSpecInput struct {
	AssistantID   int64
	SessionID     *int64
	WorkerID      *int64
	WorkspacePath string
	SpecDir       string
	Filename      string
	Content       string
}

// WriteSpecResult 定义成功写入 Spec 文件的返回结果。
type WriteSpecResult struct {
	RelativePath string
	AbsolutePath string
	BytesWritten int
}

// RuntimeConfig 供服务端内存期调用 LLM（如工作流 assistant_ref），严禁序列化到响应/快照/日志。
type RuntimeConfig struct {
	Assistant    Assistant
	APIKeyPlain  string
	SystemPrompt string // 已合并绑定 Skills 的完整系统提示词
}

// Session 表示 AI 小助手的独立多轮对话会话（支持按会话绑定节点与仓库目录）。
type Session struct {
	ID            int64
	AssistantID   int64
	Title         string
	WorkerID      *int64
	WorkspacePath string
	SpecDir       string
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// CreateSessionInput 定义创建独立聊天会话的入参。
type CreateSessionInput struct {
	AssistantID   int64
	Title         string
	WorkerID      *int64
	WorkspacePath string
	SpecDir       string
	CreatedBy     string
}

// UpdateSessionInput 定义更新独立聊天会话绑定节点/目录或标题的入参（R25：未传字段保持原值不覆盖）。
type UpdateSessionInput struct {
	AssistantID      int64
	SessionID        int64
	Title            *string
	HasWorkerID      bool
	WorkerID         *int64
	HasWorkspacePath bool
	WorkspacePath    string
	HasSpecDir       bool
	SpecDir          string
}

// Message 表示独立会话中的单条对话消息（含持久化思考过程与工具调用轨迹）。
type Message struct {
	ID        int64
	SessionID int64
	Role      string
	Content   string
	Thinking  string
	ToolCalls []llm.ToolCall
	CreatedAt time.Time
}

// CreateInput 定义创建 AI 小助手请求参数。
type CreateInput struct {
	Key           string
	Name          string
	Description   string
	Provider      string
	Model         string
	BaseURL       string
	APIKey        string
	APIKeyEnv     string
	Temperature   *float64
	MaxTokens     *int32
	SystemPrompt  string
	WorkspacePath string
	SpecDir       string
	SkillKeys     []string
	CreatedBy     string
}

// UpdateInput 定义更新 AI 小助手请求参数。
type UpdateInput struct {
	ID            int64
	Name          string
	Description   string
	Provider      string
	Model         string
	BaseURL       string
	APIKey        string
	ClearAPIKey   bool
	APIKeyEnv     string
	Temperature   *float64
	MaxTokens     *int32
	SystemPrompt  string
	WorkspacePath string
	SpecDir       string
	SkillKeys     []string
}

// ListFilter 定义小助手列表过滤条件。
type ListFilter struct {
	Keyword string
}

// ListResult 定义全量返回小助手列表结果。
type ListResult struct {
	Items []Assistant
	Total int
}

// SendMessageInput 定义发送独立聊天消息的入参。
type SendMessageInput struct {
	AssistantID int64
	SessionID   int64
	Content     string
}

// SendMessageResult 定义发送消息后的持久化结果。
type SendMessageResult struct {
	UserMessage      Message
	AssistantMessage Message
	Session          Session
}

// AssistantService 定义独立 AI 小助手领域服务接口。
type AssistantService interface {
	Create(ctx context.Context, in CreateInput) (Assistant, error)
	GetByID(ctx context.Context, id int64) (Assistant, error)
	GetByKey(ctx context.Context, key string) (Assistant, error)
	ResolveRuntimeConfig(ctx context.Context, key string) (RuntimeConfig, error)
	List(ctx context.Context, filter ListFilter) (ListResult, error)
	Update(ctx context.Context, in UpdateInput) (Assistant, error)
	Delete(ctx context.Context, id int64) error

	CreateSession(ctx context.Context, in CreateSessionInput) (Session, error)
	UpdateSession(ctx context.Context, in UpdateSessionInput) (Session, error)
	ListSessions(ctx context.Context, assistantID int64) ([]Session, error)
	ListMessages(ctx context.Context, assistantID, sessionID int64) ([]Message, error)
	DeleteSession(ctx context.Context, assistantID, sessionID int64) error
	SendMessage(ctx context.Context, in SendMessageInput, onEvent func(llm.StreamEvent)) (SendMessageResult, error)

	ListSpecs(ctx context.Context, in ListSpecsInput) (ListSpecsResult, error)
	WriteSpec(ctx context.Context, in WriteSpecInput) (WriteSpecResult, error)
}

type assistantService struct {
	sessionMu    sync.Mutex
	inFlightSess map[int64]struct{}
}

// NewAssistantService 构造 AI 小助手领域服务。
func NewAssistantService() AssistantService {
	return &assistantService{
		inFlightSess: make(map[int64]struct{}),
	}
}

func (s *assistantService) acquireSessionLock(sessionID int64) (func(), bool) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if s.inFlightSess == nil {
		s.inFlightSess = make(map[int64]struct{})
	}
	if _, busy := s.inFlightSess[sessionID]; busy {
		return nil, false
	}
	s.inFlightSess[sessionID] = struct{}{}
	return func() {
		s.sessionMu.Lock()
		delete(s.inFlightSess, sessionID)
		s.sessionMu.Unlock()
	}, true
}

// Create 创建 AI 小助手并对 api_key 执行 AES-256-GCM 加密存库（Spec 006 B1）。
// key 留空时自动生成随机唯一 key；未显式传入 skill_keys 时默认绑定平台内置 grill-me Skill。
func (s *assistantService) Create(ctx context.Context, in CreateInput) (Assistant, error) {
	key := strings.TrimSpace(in.Key)
	if key == "" {
		key = utils.GenerateRandomKey("assistant")
	}
	if !assistantKeyPattern.MatchString(key) {
		return Assistant{}, errcode.InvalidParam("key must be 2-64 chars of letters, digits, '-' or '_'")
	}
	rawSkillKeys := in.SkillKeys
	if rawSkillKeys == nil {
		rawSkillKeys = []string{skillsvc.BuiltinGrillMeKey}
	}
	v, err := validateFields(in.Name, in.Provider, in.Model, in.BaseURL, in.APIKeyEnv, in.MaxTokens, rawSkillKeys, in.WorkspacePath, in.SpecDir)
	if err != nil {
		return Assistant{}, errcode.InvalidParam(err.Error())
	}

	skillRows, err := resolveSkillKeys(ctx, v.skillKeys)
	if err != nil {
		return Assistant{}, err
	}

	encKey, maskedKey, err := encryptAPIKey(strings.TrimSpace(in.APIKey))
	if err != nil {
		return Assistant{}, fmt.Errorf("encrypt assistant api_key: %w", err)
	}

	var created gen.Assistant
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		row, cErr := q.CreateAssistant(ctx, gen.CreateAssistantParams{
			Key:             key,
			Name:            v.name,
			Description:     strings.TrimSpace(in.Description),
			Provider:        v.provider,
			Model:           v.model,
			BaseUrl:         strings.TrimSpace(in.BaseURL),
			ApiKeyEncrypted: encKey,
			ApiKeyMasked:    maskedKey,
			ApiKeyEnv:       v.apiKeyEnv,
			Temperature:     in.Temperature,
			MaxTokens:       in.MaxTokens,
			SystemPrompt:    in.SystemPrompt,
			CreatedBy:       in.CreatedBy,
			WorkspacePath:   v.workspacePath,
			SpecDir:         v.specDir,
		})
		if cErr != nil {
			return cErr
		}
		for i, sk := range skillRows {
			if iErr := q.InsertAssistantSkill(ctx, gen.InsertAssistantSkillParams{
				AssistantID: row.ID,
				SkillID:     sk.ID,
				Position:    int32(i),
			}); iErr != nil {
				return iErr
			}
		}
		created = row
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Assistant{}, errcode.Conflict("assistant key already exists")
		}
		return Assistant{}, fmt.Errorf("create assistant: %w", err)
	}
	return s.hydrate(ctx, created)
}

// GetByID 查询单个脱敏小助手（Spec 006 B3）。
func (s *assistantService) GetByID(ctx context.Context, id int64) (Assistant, error) {
	if id <= 0 {
		return Assistant{}, errcode.InvalidParam("invalid assistant id")
	}
	row, err := dal.Get().GetAssistantByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Assistant{}, errcode.NotFound("assistant not found")
		}
		return Assistant{}, fmt.Errorf("get assistant %d: %w", id, err)
	}
	return s.hydrate(ctx, row)
}

// GetByKey 按唯一 key 查询脱敏小助手。
func (s *assistantService) GetByKey(ctx context.Context, key string) (Assistant, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return Assistant{}, errcode.InvalidParam("assistant key is required")
	}
	row, err := dal.Get().GetAssistantByKey(ctx, k)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Assistant{}, errcode.NotFound(fmt.Sprintf("assistant %q not found", k))
		}
		return Assistant{}, fmt.Errorf("get assistant %q: %w", k, err)
	}
	return s.hydrate(ctx, row)
}

// ResolveRuntimeConfig 在服务端内存中解密密钥并拼装完整系统提示词（含 Skills），供工作流或对话使用。
func (s *assistantService) ResolveRuntimeConfig(ctx context.Context, key string) (RuntimeConfig, error) {
	row, err := dal.Get().GetAssistantByKey(ctx, strings.TrimSpace(key))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RuntimeConfig{}, errcode.NotFound(fmt.Sprintf("assistant %q not found", key))
		}
		return RuntimeConfig{}, fmt.Errorf("resolve assistant %q: %w", key, err)
	}
	return s.buildRuntimeConfig(ctx, row)
}

// List 查询全部小助手（脱敏，Spec 006 B2）。
func (s *assistantService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	qb := psql.Select(
		"id", "key", "name", "description", "provider", "model", "base_url",
		"api_key_encrypted", "api_key_masked", "api_key_env", "temperature", "max_tokens",
		"system_prompt", "created_by", "created_at", "updated_at", "workspace_path", "spec_dir",
	).From("assistants")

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
		return ListResult{}, fmt.Errorf("build list assistants sql: %w", err)
	}
	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("query assistants: %w", err)
	}
	defer rows.Close()

	rawRows := make([]gen.Assistant, 0)
	for rows.Next() {
		var r gen.Assistant
		if err := rows.Scan(
			&r.ID, &r.Key, &r.Name, &r.Description, &r.Provider, &r.Model, &r.BaseUrl,
			&r.ApiKeyEncrypted, &r.ApiKeyMasked, &r.ApiKeyEnv, &r.Temperature, &r.MaxTokens,
			&r.SystemPrompt, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt, &r.WorkspacePath, &r.SpecDir,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan assistant row: %w", err)
		}
		rawRows = append(rawRows, r)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate assistant rows: %w", err)
	}

	if len(rawRows) == 0 {
		return ListResult{Items: []Assistant{}, Total: 0}, nil
	}

	// F15: 批量查询所有小助手绑定的 Skills，消除 N+1 查询。
	asstIDs := make([]int64, 0, len(rawRows))
	for _, r := range rawRows {
		asstIDs = append(asstIDs, r.ID)
	}
	skillRows, err := dal.Get().ListSkillsByAssistantIDs(ctx, asstIDs)
	if err != nil {
		return ListResult{}, fmt.Errorf("batch list skills for assistants: %w", err)
	}
	skillKeysByAsst := make(map[int64][]string, len(rawRows))
	skillsByAsst := make(map[int64][]SkillSummary, len(rawRows))
	for _, sr := range skillRows {
		skillKeysByAsst[sr.AssistantID] = append(skillKeysByAsst[sr.AssistantID], sr.Key)
		skillsByAsst[sr.AssistantID] = append(skillsByAsst[sr.AssistantID], SkillSummary{
			ID:          sr.ID,
			Key:         sr.Key,
			Name:        sr.Name,
			Description: sr.Description,
			Content:     sr.Content,
		})
	}

	items := make([]Assistant, 0, len(rawRows))
	for _, r := range rawRows {
		skKeys := skillKeysByAsst[r.ID]
		if skKeys == nil {
			skKeys = make([]string, 0)
		}
		skList := skillsByAsst[r.ID]
		if skList == nil {
			skList = make([]SkillSummary, 0)
		}
		items = append(items, Assistant{
			ID:            r.ID,
			Key:           r.Key,
			Name:          r.Name,
			Description:   r.Description,
			Provider:      r.Provider,
			Model:         r.Model,
			BaseURL:       r.BaseUrl,
			HasAPIKey:     r.ApiKeyEncrypted != "",
			APIKeyMasked:  r.ApiKeyMasked,
			APIKeyEnv:     r.ApiKeyEnv,
			Temperature:   r.Temperature,
			MaxTokens:     r.MaxTokens,
			SystemPrompt:  r.SystemPrompt,
			WorkspacePath: r.WorkspacePath,
			SpecDir:       r.SpecDir,
			SkillKeys:     skKeys,
			Skills:        skList,
			CreatedBy:     r.CreatedBy,
			CreatedAt:     r.CreatedAt,
			UpdatedAt:     r.UpdatedAt,
		})
	}
	return ListResult{Items: items, Total: len(items)}, nil
}

// Update 更新小助手配置（支持保留原加密密钥、轮换新密钥或显式清空，Spec 006 B3）。
func (s *assistantService) Update(ctx context.Context, in UpdateInput) (Assistant, error) {
	if in.ID <= 0 {
		return Assistant{}, errcode.InvalidParam("invalid assistant id")
	}
	existing, err := dal.Get().GetAssistantByID(ctx, in.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Assistant{}, errcode.NotFound("assistant not found")
		}
		return Assistant{}, fmt.Errorf("get existing assistant %d: %w", in.ID, err)
	}

	v, err := validateFields(in.Name, in.Provider, in.Model, in.BaseURL, in.APIKeyEnv, in.MaxTokens, in.SkillKeys, in.WorkspacePath, in.SpecDir)
	if err != nil {
		return Assistant{}, errcode.InvalidParam(err.Error())
	}
	skillRows, err := resolveSkillKeys(ctx, v.skillKeys)
	if err != nil {
		return Assistant{}, err
	}

	encKey := existing.ApiKeyEncrypted
	maskedKey := existing.ApiKeyMasked
	if in.ClearAPIKey {
		encKey = ""
		maskedKey = ""
	} else if plain := strings.TrimSpace(in.APIKey); plain != "" {
		encKey, maskedKey, err = encryptAPIKey(plain)
		if err != nil {
			return Assistant{}, fmt.Errorf("encrypt updated api_key: %w", err)
		}
	}

	var updated gen.Assistant
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		row, uErr := q.UpdateAssistant(ctx, gen.UpdateAssistantParams{
			ID:              in.ID,
			Name:            v.name,
			Description:     strings.TrimSpace(in.Description),
			Provider:        v.provider,
			Model:           v.model,
			BaseUrl:         strings.TrimSpace(in.BaseURL),
			ApiKeyEncrypted: encKey,
			ApiKeyMasked:    maskedKey,
			ApiKeyEnv:       v.apiKeyEnv,
			Temperature:     in.Temperature,
			MaxTokens:       in.MaxTokens,
			SystemPrompt:    in.SystemPrompt,
			WorkspacePath:   v.workspacePath,
			SpecDir:         v.specDir,
		})
		if uErr != nil {
			return uErr
		}
		if dErr := q.DeleteAssistantSkills(ctx, row.ID); dErr != nil {
			return dErr
		}
		for i, sk := range skillRows {
			if iErr := q.InsertAssistantSkill(ctx, gen.InsertAssistantSkillParams{
				AssistantID: row.ID,
				SkillID:     sk.ID,
				Position:    int32(i),
			}); iErr != nil {
				return iErr
			}
		}
		updated = row
		return nil
	})
	if err != nil {
		return Assistant{}, fmt.Errorf("update assistant %d: %w", in.ID, err)
	}
	return s.hydrate(ctx, updated)
}

// Delete 删除小助手及其全部独立会话（Spec 006 B3）。
func (s *assistantService) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return errcode.InvalidParam("invalid assistant id")
	}
	affected, err := dal.Get().DeleteAssistant(ctx, id)
	if err != nil {
		return fmt.Errorf("delete assistant %d: %w", id, err)
	}
	if affected == 0 {
		return errcode.NotFound("assistant not found")
	}
	return nil
}

// CreateSession 创建独立聊天会话（Spec 006 B4），支持同时绑定节点与仓库目录。
func (s *assistantService) CreateSession(ctx context.Context, in CreateSessionInput) (Session, error) {
	if _, err := s.GetByID(ctx, in.AssistantID); err != nil {
		return Session{}, err
	}
	t := strings.TrimSpace(in.Title)
	if t == "" {
		t = "新对话"
	}
	// R25: 创建会话时未显式指定 spec_dir 则保留空串，使读写 Spec 时能正确继承小助手自定义的 spec_dir。
	sd := ""
	if strings.TrimSpace(in.SpecDir) != "" {
		var err error
		sd, err = sanitizeSpecDir(in.SpecDir)
		if err != nil {
			return Session{}, errcode.InvalidParam(err.Error())
		}
	}
	// F17: 若指定 worker_id，先校验节点存在，避免底层 PG 外键错误暴露为 500。
	if in.WorkerID != nil {
		if *in.WorkerID <= 0 {
			return Session{}, errcode.InvalidParam("invalid worker_id")
		}
		if _, wErr := dal.Get().GetWorkerByID(ctx, *in.WorkerID); wErr != nil {
			if errors.Is(wErr, pgx.ErrNoRows) {
				return Session{}, errcode.InvalidParam(fmt.Sprintf("worker_id %d not found", *in.WorkerID))
			}
			return Session{}, fmt.Errorf("lookup worker %d: %w", *in.WorkerID, wErr)
		}
	}
	row, err := dal.Get().CreateAssistantSession(ctx, gen.CreateAssistantSessionParams{
		AssistantID:   in.AssistantID,
		Title:         t,
		CreatedBy:     in.CreatedBy,
		WorkerID:      in.WorkerID,
		WorkspacePath: strings.TrimSpace(in.WorkspacePath),
		SpecDir:       sd,
	})
	if err != nil {
		return Session{}, fmt.Errorf("create assistant session: %w", err)
	}
	return toSessionDomain(row), nil
}

// UpdateSession 更新独立聊天会话的绑定节点、仓库目录或标题（R25：事务内加行锁局部更新，避免并发改名与改目录互相覆盖）。
func (s *assistantService) UpdateSession(ctx context.Context, in UpdateSessionInput) (Session, error) {
	if in.HasWorkerID && in.WorkerID != nil {
		if *in.WorkerID <= 0 {
			return Session{}, errcode.InvalidParam("invalid worker_id")
		}
		if _, wErr := dal.Get().GetWorkerByID(ctx, *in.WorkerID); wErr != nil {
			if errors.Is(wErr, pgx.ErrNoRows) {
				return Session{}, errcode.InvalidParam(fmt.Sprintf("worker_id %d not found", *in.WorkerID))
			}
			return Session{}, fmt.Errorf("lookup worker %d: %w", *in.WorkerID, wErr)
		}
	}

	var updated gen.AssistantSession
	err := dal.WithTx(ctx, func(q gen.Querier) error {
		existing, gErr := q.GetAssistantSessionByIDForUpdate(ctx, gen.GetAssistantSessionByIDForUpdateParams{
			ID:          in.SessionID,
			AssistantID: in.AssistantID,
		})
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcode.NotFound("session not found")
			}
			return fmt.Errorf("lock assistant session %d: %w", in.SessionID, gErr)
		}

		nextTitle := ""
		if in.Title != nil {
			nextTitle = strings.TrimSpace(*in.Title)
		}
		nextWorkerID := existing.WorkerID
		if in.HasWorkerID {
			nextWorkerID = in.WorkerID
		}
		nextWorkspace := existing.WorkspacePath
		if in.HasWorkspacePath {
			nextWorkspace = strings.TrimSpace(in.WorkspacePath)
		}
		nextSpecDir := existing.SpecDir
		if in.HasSpecDir {
			if strings.TrimSpace(in.SpecDir) == "" {
				nextSpecDir = ""
			} else {
				sd, sErr := sanitizeSpecDir(in.SpecDir)
				if sErr != nil {
					return errcode.InvalidParam(sErr.Error())
				}
				nextSpecDir = sd
			}
		}

		row, uErr := q.UpdateAssistantSession(ctx, gen.UpdateAssistantSessionParams{
			ID:            in.SessionID,
			AssistantID:   in.AssistantID,
			Column3:       nextTitle,
			WorkerID:      nextWorkerID,
			WorkspacePath: nextWorkspace,
			SpecDir:       nextSpecDir,
		})
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return errcode.NotFound("session not found")
			}
			return fmt.Errorf("update assistant session %d: %w", in.SessionID, uErr)
		}
		updated = row
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return toSessionDomain(updated), nil
}

// ListSessions 列出指定小助手的全部会话（Spec 006 B4）。
func (s *assistantService) ListSessions(ctx context.Context, assistantID int64) ([]Session, error) {
	if _, err := s.GetByID(ctx, assistantID); err != nil {
		return nil, err
	}
	rows, err := dal.Get().ListAssistantSessions(ctx, assistantID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	out := make([]Session, 0, len(rows))
	for _, r := range rows {
		out = append(out, toSessionDomain(r))
	}
	return out, nil
}

// ListMessages 按正序返回会话历史消息（Spec 006 B4）。
func (s *assistantService) ListMessages(ctx context.Context, assistantID, sessionID int64) ([]Message, error) {
	if _, err := dal.Get().GetAssistantSessionByID(ctx, gen.GetAssistantSessionByIDParams{
		ID:          sessionID,
		AssistantID: assistantID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errcode.NotFound("session not found")
		}
		return nil, fmt.Errorf("get session %d: %w", sessionID, err)
	}
	rows, err := dal.Get().ListAssistantMessages(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list session messages: %w", err)
	}
	out := make([]Message, 0, len(rows))
	for _, r := range rows {
		out = append(out, toMessageDomain(r))
	}
	return out, nil
}

// DeleteSession 删除指定会话及消息（Spec 006 B4）。
func (s *assistantService) DeleteSession(ctx context.Context, assistantID, sessionID int64) error {
	affected, err := dal.Get().DeleteAssistantSession(ctx, gen.DeleteAssistantSessionParams{
		ID:          sessionID,
		AssistantID: assistantID,
	})
	if err != nil {
		return fmt.Errorf("delete session %d: %w", sessionID, err)
	}
	if affected == 0 {
		return errcode.NotFound("session not found")
	}
	return nil
}

// SendMessage 向独立会话发送消息并调用 LLM，支持端到端真流式回调（thinking/tool_call/delta）与严格脱敏错误处理（Spec 006 B5/E4）。
func (s *assistantService) SendMessage(ctx context.Context, in SendMessageInput, onEvent func(llm.StreamEvent)) (SendMessageResult, error) {
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return SendMessageResult{}, errcode.InvalidParam("message content is required")
	}

	row, err := dal.Get().GetAssistantByID(ctx, in.AssistantID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SendMessageResult{}, errcode.NotFound("assistant not found")
		}
		return SendMessageResult{}, fmt.Errorf("get assistant %d: %w", in.AssistantID, err)
	}

	sessRow, err := dal.Get().GetAssistantSessionByID(ctx, gen.GetAssistantSessionByIDParams{
		ID:          in.SessionID,
		AssistantID: in.AssistantID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SendMessageResult{}, errcode.NotFound("session not found")
		}
		return SendMessageResult{}, fmt.Errorf("get session %d: %w", in.SessionID, err)
	}

	// 会话级互斥：同一会话正在推理时拒绝并发发送，防止历史消息顺序交错。
	releaseSession, acquired := s.acquireSessionLock(in.SessionID)
	if !acquired {
		return SendMessageResult{}, errcode.Conflict("session is already processing a message")
	}
	defer releaseSession()

	rtCfg, err := s.buildRuntimeConfig(ctx, row)
	if err != nil {
		return SendMessageResult{}, err
	}
	// R24 / Spec 006 E4: 未配置加密 api_key 且 api_key_env 未解析出有效合法密钥时返回 503，不发送匿名请求。
	if strings.TrimSpace(rtCfg.APIKeyPlain) == "" {
		envName := strings.TrimSpace(row.ApiKeyEnv)
		if envName == "" {
			return SendMessageResult{}, errcode.ServiceUnavailable("assistant API key is not configured", nil)
		}
		if _, kErr := llm.ResolveAPIKey(envName); kErr != nil {
			return SendMessageResult{}, errcode.ServiceUnavailable("assistant API key is not configured or forbidden", kErr)
		}
	}

	historyRows, err := dal.Get().ListAssistantMessages(ctx, sessRow.ID)
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("load session history: %w", err)
	}

	llmMsgs := make([]llm.Message, 0, len(historyRows)+1)
	for _, m := range historyRows {
		llmMsgs = append(llmMsgs, llm.Message{Role: m.Role, Content: m.Content})
	}
	llmMsgs = append(llmMsgs, llm.Message{Role: "user", Content: content})

	var maxTok *int
	if row.MaxTokens != nil {
		v := int(*row.MaxTokens)
		maxTok = &v
	}

	llmReq := llm.Request{
		Provider:    row.Provider,
		Model:       row.Model,
		BaseURL:     row.BaseUrl,
		APIKey:      rtCfg.APIKeyPlain,
		APIKeyEnv:   row.ApiKeyEnv,
		System:      rtCfg.SystemPrompt,
		Messages:    llmMsgs,
		Temperature: row.Temperature,
		MaxTokens:   maxTok,
	}

	var resp llm.Response
	if onEvent != nil {
		resp, err = llm.Get().ChatStream(ctx, llmReq, onEvent)
	} else {
		resp, err = llm.Get().Chat(ctx, llmReq)
	}
	if err != nil {
		return SendMessageResult{}, classifyLLMError(err, rtCfg.APIKeyPlain)
	}

	reply := resp.Content
	toolCallsJSON := []byte(`[]`)
	if len(resp.ToolCalls) > 0 {
		if b, mErr := json.Marshal(resp.ToolCalls); mErr == nil {
			toolCallsJSON = b
		}
	}

	// 自动使用首条用户消息前 28 个字符命名默认标题
	newTitle := ""
	if len(historyRows) == 0 && (sessRow.Title == "" || sessRow.Title == "新对话") {
		newTitle = truncateRunes(content, 28)
	}

	var userMsgRow, aiMsgRow gen.AssistantMessage
	var touchedSess gen.AssistantSession
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		var txErr error
		userMsgRow, txErr = q.CreateAssistantMessage(ctx, gen.CreateAssistantMessageParams{
			SessionID: sessRow.ID,
			Role:      "user",
			Content:   content,
			Thinking:  "",
			ToolCalls: []byte(`[]`),
		})
		if txErr != nil {
			return txErr
		}
		aiMsgRow, txErr = q.CreateAssistantMessage(ctx, gen.CreateAssistantMessageParams{
			SessionID: sessRow.ID,
			Role:      "assistant",
			Content:   reply,
			Thinking:  resp.Thinking,
			ToolCalls: toolCallsJSON,
		})
		if txErr != nil {
			return txErr
		}
		touchedSess, txErr = q.TouchAssistantSession(ctx, gen.TouchAssistantSessionParams{
			ID:      sessRow.ID,
			Column2: newTitle,
		})
		return txErr
	})
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("persist assistant chat messages: %w", err)
	}

	return SendMessageResult{
		UserMessage:      toMessageDomain(userMsgRow),
		AssistantMessage: toMessageDomain(aiMsgRow),
		Session:          toSessionDomain(touchedSess),
	}, nil
}

func (s *assistantService) resolveEffectiveWorkspace(ctx context.Context, a Assistant, sessionID, explicitWorkerID *int64, overrideWS, overrideSD string) (string, string, error) {
	ws := strings.TrimSpace(overrideWS)
	sd := strings.TrimSpace(overrideSD)

	validateBuiltinWorker := func(wid int64, source string) error {
		w, wErr := dal.Get().GetWorkerByID(ctx, wid)
		if wErr != nil {
			if errors.Is(wErr, pgx.ErrNoRows) {
				return errcode.InvalidParam(fmt.Sprintf("%s worker_id %d not found", source, wid))
			}
			return fmt.Errorf("lookup %s worker %d: %w", source, wid, wErr)
		}
		if !w.IsBuiltin {
			return errcode.InvalidParam(fmt.Sprintf("writing specs to remote worker %q is not supported; please select the local builtin node", w.Name))
		}
		return nil
	}

	// R26: 即使未创建会话，显式传入了 worker_id 也必须严格校验必须为本机内置节点。
	if explicitWorkerID != nil && *explicitWorkerID > 0 {
		if err := validateBuiltinWorker(*explicitWorkerID, "target"); err != nil {
			return "", "", err
		}
	}

	if sessionID != nil && *sessionID > 0 {
		sess, err := dal.Get().GetAssistantSessionByID(ctx, gen.GetAssistantSessionByIDParams{
			ID:          *sessionID,
			AssistantID: a.ID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", "", errcode.NotFound("session not found")
			}
			return "", "", fmt.Errorf("get session %d: %w", *sessionID, err)
		}
		if sess.WorkerID != nil && *sess.WorkerID > 0 {
			if err := validateBuiltinWorker(*sess.WorkerID, "session"); err != nil {
				return "", "", err
			}
		}
		if ws == "" {
			ws = strings.TrimSpace(sess.WorkspacePath)
		}
		if sd == "" {
			sd = strings.TrimSpace(sess.SpecDir)
		}
	}

	if ws == "" {
		ws = strings.TrimSpace(a.WorkspacePath)
	}
	if sd == "" {
		sd = strings.TrimSpace(a.SpecDir)
	}
	if sd == "" {
		sd = "docs/specs"
	}
	return ws, sd, nil
}

// ListSpecs 列出绑定仓库 Spec 目录下已有的 Markdown 文件清单（Spec 006 B6）。
func (s *assistantService) ListSpecs(ctx context.Context, in ListSpecsInput) (ListSpecsResult, error) {
	a, err := s.GetByID(ctx, in.AssistantID)
	if err != nil {
		return ListSpecsResult{}, err
	}
	ws, sd, err := s.resolveEffectiveWorkspace(ctx, a, in.SessionID, in.WorkerID, in.WorkspacePath, in.SpecDir)
	if err != nil {
		return ListSpecsResult{}, err
	}
	res := ListSpecsResult{
		WorkspacePath: ws,
		SpecDir:       sd,
		Items:         make([]SpecFileInfo, 0),
	}
	if ws == "" {
		return res, nil
	}
	absWs, absDir, err := resolveSafeSpecDir(ws, sd)
	if err != nil {
		return ListSpecsResult{}, errcode.InvalidParam(err.Error())
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return ListSpecsResult{}, fmt.Errorf("read spec dir: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			continue
		}
		fullPath := filepath.Join(absDir, entry.Name())
		rel, rErr := filepath.Rel(absWs, fullPath)
		if rErr != nil {
			continue
		}
		// F02: 校验符号链接未逃逸出绑定工作区。
		if _, _, sErr := ir.ResolveWorkspacePath(absWs, filepath.ToSlash(rel)); sErr != nil {
			continue
		}
		info, iErr := entry.Info()
		if iErr != nil {
			continue
		}
		res.Items = append(res.Items, SpecFileInfo{
			Name:         entry.Name(),
			RelativePath: filepath.ToSlash(rel),
			Size:         info.Size(),
			UpdatedAt:    info.ModTime().UTC(),
		})
	}
	sort.Slice(res.Items, func(i, j int) bool {
		return res.Items[i].Name < res.Items[j].Name
	})
	return res, nil
}

// WriteSpec 将 AI 小助手生成的 Spec 直接写入绑定的本地代码仓库目录（Spec 006 B6）。
func (s *assistantService) WriteSpec(ctx context.Context, in WriteSpecInput) (WriteSpecResult, error) {
	a, err := s.GetByID(ctx, in.AssistantID)
	if err != nil {
		return WriteSpecResult{}, err
	}
	ws, sd, err := s.resolveEffectiveWorkspace(ctx, a, in.SessionID, in.WorkerID, in.WorkspacePath, in.SpecDir)
	if err != nil {
		return WriteSpecResult{}, err
	}
	if strings.TrimSpace(ws) == "" {
		return WriteSpecResult{}, errcode.InvalidParam("workspace_path is required; please select a directory first")
	}
	rawName := strings.TrimSpace(in.Filename)
	if rawName == "" {
		return WriteSpecResult{}, errcode.InvalidParam("filename is required")
	}
	if strings.TrimSpace(in.Content) == "" {
		return WriteSpecResult{}, errcode.InvalidParam("spec content is required")
	}
	if filepath.IsAbs(rawName) || strings.HasPrefix(rawName, "/") || strings.HasPrefix(rawName, `\`) {
		return WriteSpecResult{}, errcode.InvalidParam("filename must be a relative path inside spec_dir")
	}
	if !strings.HasSuffix(strings.ToLower(rawName), ".md") {
		rawName += ".md"
	}

	absTarget, relToWs, err := resolveSafeSpecTargetForWrite(ws, sd, rawName)
	if err != nil {
		return WriteSpecResult{}, errcode.InvalidParam(err.Error())
	}

	if err := os.MkdirAll(filepath.Dir(absTarget), 0o755); err != nil {
		return WriteSpecResult{}, fmt.Errorf("create spec directory: %w", err)
	}
	data := []byte(in.Content)
	if err := os.WriteFile(absTarget, data, 0o644); err != nil {
		return WriteSpecResult{}, fmt.Errorf("write spec file: %w", err)
	}
	return WriteSpecResult{
		RelativePath: relToWs,
		AbsolutePath: absTarget,
		BytesWritten: len(data),
	}, nil
}

func resolveSafeSpecTargetForWrite(workspacePath, specDir, rawName string) (string, string, error) {
	absWs, _, err := resolveSafeSpecDir(workspacePath, specDir)
	if err != nil {
		return "", "", err
	}
	cleanName, err := ir.ValidateSafeRelPath(rawName)
	if err != nil {
		return "", "", fmt.Errorf("invalid filename: %w", err)
	}
	sd := strings.TrimSpace(specDir)
	if sd == "" {
		sd = "docs/specs"
	}
	cleanSD := filepath.ToSlash(filepath.Clean(sd))
	combined := cleanName
	if cleanSD != "" && cleanSD != "." {
		combined = cleanSD + "/" + cleanName
	}
	return ir.ResolveWorkspaceWritePath(absWs, combined)
}

func sanitizeSpecDir(specDir string) (string, error) {
	sd := strings.TrimSpace(specDir)
	if sd == "" {
		return "docs/specs", nil
	}
	if filepath.IsAbs(sd) || strings.HasPrefix(sd, "/") || strings.HasPrefix(sd, `\`) || strings.Contains(filepath.Clean(sd), "..") {
		return "", fmt.Errorf("invalid spec_dir: %q", sd)
	}
	return filepath.ToSlash(filepath.Clean(sd)), nil
}

func resolveSafeSpecDir(workspacePath, specDir string) (string, string, error) {
	ws := strings.TrimSpace(workspacePath)
	if ws == "" {
		return "", "", errors.New("workspace_path is empty")
	}
	realWs, err := ir.ResolveRealPath(ws)
	if err != nil {
		return "", "", fmt.Errorf("invalid workspace_path: %w", err)
	}
	sd := strings.TrimSpace(specDir)
	if sd == "" {
		sd = "docs/specs"
	}
	if filepath.IsAbs(sd) || strings.HasPrefix(sd, "/") || strings.HasPrefix(sd, `\`) {
		return "", "", errors.New("spec_dir must be a relative path")
	}
	cleanSD := filepath.ToSlash(filepath.Clean(sd))
	if cleanSD == "." {
		return realWs, realWs, nil
	}
	realDir, _, err := ir.ResolveWorkspacePath(realWs, cleanSD)
	if err != nil {
		return "", "", fmt.Errorf("spec_dir escapes workspace_path: %w", err)
	}
	return realWs, realDir, nil
}

func (s *assistantService) buildRuntimeConfig(ctx context.Context, row gen.Assistant) (RuntimeConfig, error) {
	a, err := s.hydrate(ctx, row)
	if err != nil {
		return RuntimeConfig{}, err
	}
	plainKey := ""
	if row.ApiKeyEncrypted != "" {
		masterKey, kErr := masterKeyFromConfig()
		if kErr != nil {
			return RuntimeConfig{}, errcode.ServiceUnavailable("assistant master key is not configured", kErr)
		}
		plainKey, err = utils.DecryptSecret(masterKey, row.ApiKeyEncrypted)
		if err != nil {
			return RuntimeConfig{}, errcode.ServiceUnavailable("failed to decrypt assistant credentials", nil)
		}
	}
	sysPrompt := ComposeSystemPrompt(a.SystemPrompt, a.Skills)
	return RuntimeConfig{
		Assistant:    a,
		APIKeyPlain:  plainKey,
		SystemPrompt: sysPrompt,
	}, nil
}

// ComposeSystemPrompt 将基础系统提示词与绑定的 Skills 正文拼接为完整系统上下文。
func ComposeSystemPrompt(basePrompt string, skills []SkillSummary) string {
	var b strings.Builder
	base := strings.TrimSpace(basePrompt)
	if base != "" {
		b.WriteString(base)
	}
	if len(skills) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("# Bound Skills\n")
		for _, sk := range skills {
			fmt.Fprintf(&b, "\n## Skill: %s (%s)\n", sk.Name, sk.Key)
			b.WriteString(strings.TrimSpace(sk.Content))
			b.WriteString("\n")
		}
	}
	return b.String()
}

func (s *assistantService) hydrate(ctx context.Context, r gen.Assistant) (Assistant, error) {
	skillRows, err := dal.Get().ListAssistantSkills(ctx, r.ID)
	if err != nil {
		return Assistant{}, fmt.Errorf("list skills for assistant %d: %w", r.ID, err)
	}
	skillKeys := make([]string, 0, len(skillRows))
	skills := make([]SkillSummary, 0, len(skillRows))
	for _, sr := range skillRows {
		skillKeys = append(skillKeys, sr.Key)
		skills = append(skills, SkillSummary{
			ID:          sr.ID,
			Key:         sr.Key,
			Name:        sr.Name,
			Description: sr.Description,
			Content:     sr.Content,
		})
	}
	return Assistant{
		ID:            r.ID,
		Key:           r.Key,
		Name:          r.Name,
		Description:   r.Description,
		Provider:      r.Provider,
		Model:         r.Model,
		BaseURL:       r.BaseUrl,
		HasAPIKey:     r.ApiKeyEncrypted != "",
		APIKeyMasked:  r.ApiKeyMasked,
		APIKeyEnv:     r.ApiKeyEnv,
		Temperature:   r.Temperature,
		MaxTokens:     r.MaxTokens,
		SystemPrompt:  r.SystemPrompt,
		WorkspacePath: r.WorkspacePath,
		SpecDir:       r.SpecDir,
		SkillKeys:     skillKeys,
		Skills:        skills,
		CreatedBy:     r.CreatedBy,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}, nil
}

type validatedAssistantFields struct {
	name          string
	provider      string
	model         string
	apiKeyEnv     string
	workspacePath string
	specDir       string
	skillKeys     []string
}

func validateFields(name, provider, model, baseURL, apiKeyEnv string, maxTokens *int32, skillKeys []string, workspacePath, specDir string) (validatedAssistantFields, error) {
	n := strings.TrimSpace(name)
	if n == "" || utf8.RuneCountInString(n) > 128 {
		return validatedAssistantFields{}, errors.New("name is required and must be <= 128 chars")
	}
	p := strings.TrimSpace(provider)
	switch p {
	case "openai_compatible", "anthropic", "huggingface":
	default:
		return validatedAssistantFields{}, fmt.Errorf("unsupported provider: %q", p)
	}
	m := strings.TrimSpace(model)
	if m == "" {
		return validatedAssistantFields{}, errors.New("model is required")
	}
	allowPrivate := true
	var allowedEnvs []string
	if cfg := config.Get(); cfg != nil {
		allowPrivate = cfg.LLM.IsPrivateEndpointsAllowed(cfg.Env)
		allowedEnvs = cfg.LLM.AllowedAPIKeyEnvs
	}
	if err := utils.ValidateLLMBaseURL(baseURL, allowPrivate); err != nil {
		return validatedAssistantFields{}, err
	}
	env := strings.TrimSpace(apiKeyEnv)
	if env != "" {
		if !envNamePattern.MatchString(env) {
			return validatedAssistantFields{}, fmt.Errorf("invalid api_key_env: %q", env)
		}
		if err := utils.ValidateAllowedAPIKeyEnv(env, allowedEnvs); err != nil {
			return validatedAssistantFields{}, err
		}
	}
	if maxTokens != nil && *maxTokens <= 0 {
		return validatedAssistantFields{}, errors.New("max_tokens must be positive")
	}
	ws := strings.TrimSpace(workspacePath)
	sd := strings.TrimSpace(specDir)
	if sd == "" {
		sd = "docs/specs"
	}
	if filepath.IsAbs(sd) || strings.HasPrefix(sd, "/") || strings.HasPrefix(sd, `\`) || strings.Contains(filepath.Clean(sd), "..") {
		return validatedAssistantFields{}, fmt.Errorf("invalid spec_dir: %q", sd)
	}
	sd = filepath.ToSlash(filepath.Clean(sd))
	return validatedAssistantFields{
		name:          n,
		provider:      p,
		model:         m,
		apiKeyEnv:     env,
		workspacePath: ws,
		specDir:       sd,
		skillKeys:     normalizeUniqueStrings(skillKeys),
	}, nil
}

func encryptAPIKey(plain string) (string, string, error) {
	if plain == "" {
		return "", "", nil
	}
	masterKey, err := masterKeyFromConfig()
	if err != nil {
		return "", "", errcode.ServiceUnavailable("assistant master key is not configured", err)
	}
	enc, err := utils.EncryptSecret(masterKey, plain)
	if err != nil {
		return "", "", err
	}
	return enc, utils.MaskSecret(plain), nil
}

func masterKeyFromConfig() (string, error) {
	cfg := config.Get()
	if cfg == nil {
		return "", errors.New("config not initialized: FORGEFLOW_MASTER_KEY is required")
	}
	if strings.TrimSpace(cfg.Crypto.MasterKey) != "" {
		return cfg.Crypto.MasterKey, nil
	}
	if cfg.Env != "prod" && strings.TrimSpace(cfg.Auth.JWTSecret) != "" {
		return config.DeriveDevMasterKey(cfg.Auth.JWTSecret), nil
	}
	return "", errors.New("crypto.master_key (or FORGEFLOW_MASTER_KEY) is required")
}

// classifyLLMError 对外仅返回脱敏分类摘要，避免把上游原始响应体/账户信息/内部 trace 透传给前端（详细脱敏错误留作 cause 写服务端日志）。
func classifyLLMError(err error, secret string) error {
	sanitizedErr := err
	if secret != "" && err != nil {
		sanitizedErr = errors.New(strings.ReplaceAll(err.Error(), secret, "[REDACTED]"))
	}
	var upErr *llm.UpstreamError
	if errors.As(err, &upErr) {
		if upErr.Timeout {
			return errcode.GatewayTimeout("assistant upstream request timed out", sanitizedErr)
		}
		if upErr.StatusCode == 429 {
			return errcode.ServiceUnavailable("assistant upstream rate limited (HTTP 429)", sanitizedErr)
		}
		if upErr.StatusCode > 0 {
			return errcode.ServiceUnavailable(fmt.Sprintf("assistant upstream returned HTTP %d", upErr.StatusCode), sanitizedErr)
		}
		return errcode.ServiceUnavailable("assistant upstream request failed", sanitizedErr)
	}
	var missingErr *llm.MissingAPIKeyError
	if errors.As(err, &missingErr) {
		return errcode.ServiceUnavailable("assistant credentials unavailable", sanitizedErr)
	}
	return errcode.ServiceUnavailable("assistant upstream error", sanitizedErr)
}

func resolveSkillKeys(ctx context.Context, keys []string) ([]gen.Skill, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	for _, k := range keys {
		if k == skillsvc.BuiltinGrillMeKey {
			if _, err := skillsvc.EnsureBuiltinGrillMe(ctx); err != nil {
				return nil, err
			}
			break
		}
	}
	rows, err := dal.Get().ListSkillsByKeys(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("lookup skills: %w", err)
	}
	byKey := make(map[string]gen.Skill, len(rows))
	for _, r := range rows {
		byKey[r.Key] = r
	}
	ordered := make([]gen.Skill, 0, len(keys))
	for _, k := range keys {
		sk, ok := byKey[k]
		if !ok {
			return nil, errcode.InvalidParam(fmt.Sprintf("skill %q not found", k))
		}
		ordered = append(ordered, sk)
	}
	return ordered, nil
}

func normalizeUniqueStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

func toSessionDomain(r gen.AssistantSession) Session {
	return Session{
		ID:            r.ID,
		AssistantID:   r.AssistantID,
		Title:         r.Title,
		WorkerID:      r.WorkerID,
		WorkspacePath: r.WorkspacePath,
		SpecDir:       r.SpecDir,
		CreatedBy:     r.CreatedBy,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}
}

func toMessageDomain(r gen.AssistantMessage) Message {
	var tcs []llm.ToolCall
	if len(r.ToolCalls) > 0 {
		_ = json.Unmarshal(r.ToolCalls, &tcs)
	}
	return Message{
		ID:        r.ID,
		SessionID: r.SessionID,
		Role:      r.Role,
		Content:   r.Content,
		Thinking:  r.Thinking,
		ToolCalls: tcs,
		CreatedAt: r.CreatedAt,
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}
