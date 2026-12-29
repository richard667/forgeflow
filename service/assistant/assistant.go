package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/pkg/workerclient"
	projectsvc "github.com/richard667/forgeflow/service/project"
	skillsvc "github.com/richard667/forgeflow/service/skill"
	workersvc "github.com/richard667/forgeflow/service/worker"
	"github.com/richard667/forgeflow/utils"
)

// Spec 需求小助手运行模式与默认配置常量（Spec 006 B1/B2）。
const (
	ModeCLI    = "cli"
	ModeLLMAPI = "llm_api"

	defaultAssistantName = "forgeflow 需求小助手"
	defaultSystemPrompt  = "你是 forgeflow 研发需求与 Spec 架构助手。请先主动阅读目标代码库现状，再通过 grill-me 结构化追问澄清需求与边界，定稿后将 Spec 写入目标 spec_dir。"
	assistantTurnTimeout = 300 * time.Second
)

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// SkillSummary 表示小助手绑定的 Skill 内容摘要。
type SkillSummary struct {
	ID          int64
	Key         string
	Name        string
	Description string
	Content     string
}

// Config 表示平台全局单实例 Spec 需求小助手配置（严禁包含明文 api_key，Spec 006 B1/B2）。
type Config struct {
	Mode         string
	Name         string
	CLIType      string
	ExtraArgs    []string
	Provider     string
	BaseURL      string
	Model        string
	HasAPIKey    bool
	APIKeyMasked string
	APIKeyEnv    string
	SystemPrompt string
	Temperature  *float64
	MaxTokens    *int32
	SkillKeys    []string
	Skills       []SkillSummary
	UpdatedAt    time.Time
}

// UpdateConfigInput 定义管理员更新全局单实例小助手配置的请求参数（Spec 006 B2）。
type UpdateConfigInput struct {
	Mode         string
	Name         string
	CLIType      string
	ExtraArgs    []string
	Provider     string
	BaseURL      string
	Model        string
	APIKey       string
	ClearAPIKey  bool
	APIKeyEnv    string
	SystemPrompt string
	Temperature  *float64
	MaxTokens    *int32
	SkillKeys    []string
}

// Session 表示按团队成员（owner_user_id）强隔离的多轮需求对话会话（Spec 006 B3）。
type Session struct {
	ID           int64
	OwnerUserID  int64
	ProjectID    *int64
	SpecDir      string
	Title        string
	CLISessionID string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// CreateSessionInput 定义创建个人需求对话会话的入参。
type CreateSessionInput struct {
	OwnerUserID int64
	Title       string
	ProjectID   *int64
	SpecDir     string
}

// UpdateSessionInput 定义局部更新个人会话（标题 / 绑定项目 / spec_dir）的入参（Spec 006 B3）。
type UpdateSessionInput struct {
	OwnerUserID  int64
	SessionID    int64
	Title        *string
	HasProjectID bool
	ProjectID    *int64
	HasSpecDir   bool
	SpecDir      string
}

// Message 表示会话中的单条对话消息（含持久化思考、工具调用与写入的 Spec 路径列表）。
type Message struct {
	ID           int64
	SessionID    int64
	Role         string
	Content      string
	Thinking     string
	ToolCalls    []llm.ToolCall
	WrittenSpecs []string
	CreatedAt    time.Time
}

// StreamEvent 表示统一流式对话过程中的增量事件（支持 CLI 模式与 llm_api 模式）。
type StreamEvent struct {
	Type     string        // thinking | tool_call | tool_result | delta
	Content  string        // thinking / delta 文本增量
	ToolCall *llm.ToolCall // tool_call / tool_result 载体
}

// SendMessageInput 定义发送对话消息的入参。
type SendMessageInput struct {
	OwnerUserID int64
	SessionID   int64
	Content     string
}

// SendMessageResult 定义成功完成一轮对话后的持久化结果。
type SendMessageResult struct {
	UserMessage      Message
	AssistantMessage Message
	Session          Session
	WrittenSpecs     []string
}

// AssistantService 定义全局单实例 Spec 需求小助手领域服务接口（RFC 002 / Spec 006）。
type AssistantService interface {
	EnsureDefaultConfig(ctx context.Context) error
	GetConfig(ctx context.Context) (Config, error)
	UpdateConfig(ctx context.Context, in UpdateConfigInput) (Config, error)

	CreateSession(ctx context.Context, in CreateSessionInput) (Session, error)
	ListSessions(ctx context.Context, ownerUserID int64) ([]Session, error)
	UpdateSession(ctx context.Context, in UpdateSessionInput) (Session, error)
	ListMessages(ctx context.Context, ownerUserID, sessionID int64) ([]Message, error)
	DeleteSession(ctx context.Context, ownerUserID, sessionID int64) error
	SendMessage(ctx context.Context, in SendMessageInput, onEvent func(StreamEvent)) (SendMessageResult, error)
}

type assistantService struct {
	workerSvc    workersvc.WorkerService
	projectSvc   projectsvc.ProjectService
	sessionMu    sync.Mutex
	inFlightSess map[int64]struct{}
}

// NewAssistantService 构造单实例 Spec 需求小助手领域服务。
func NewAssistantService(workerSvc workersvc.WorkerService, projectSvc projectsvc.ProjectService) AssistantService {
	return &assistantService{
		workerSvc:    workerSvc,
		projectSvc:   projectSvc,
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

// EnsureDefaultConfig 幂等初始化全局单实例小助手默认配置（mode=cli, cli_type=claude, 绑定内置 grill-me Skill，Spec 006 B1）。
func (s *assistantService) EnsureDefaultConfig(ctx context.Context) error {
	if dal.Get() == nil {
		return errcode.ServiceUnavailable("database not initialized", nil)
	}
	_, err := dal.Get().GetAssistantConfig(ctx)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("check assistant config: %w", err)
	}

	grillSkill, sErr := skillsvc.EnsureBuiltinGrillMe(ctx)
	if sErr != nil {
		return fmt.Errorf("ensure built-in grill-me skill: %w", sErr)
	}

	return dal.WithTx(ctx, func(q gen.Querier) error {
		if iErr := q.InsertDefaultAssistantConfigIfMissing(ctx, gen.InsertDefaultAssistantConfigIfMissingParams{
			Name:         defaultAssistantName,
			SystemPrompt: defaultSystemPrompt,
		}); iErr != nil {
			return iErr
		}
		existingSkills, lErr := q.ListAssistantConfigSkills(ctx)
		if lErr != nil {
			return lErr
		}
		if len(existingSkills) == 0 && grillSkill.ID > 0 {
			if bErr := q.InsertAssistantConfigSkill(ctx, gen.InsertAssistantConfigSkillParams{
				SkillID:  grillSkill.ID,
				Position: 0,
			}); bErr != nil {
				return bErr
			}
		}
		return nil
	})
}

// GetConfig 返回全局唯一的脱敏小助手配置（首次访问自动确保默认行存在，Spec 006 B1）。
func (s *assistantService) GetConfig(ctx context.Context) (Config, error) {
	if err := s.EnsureDefaultConfig(ctx); err != nil {
		return Config{}, err
	}
	row, err := dal.Get().GetAssistantConfig(ctx)
	if err != nil {
		return Config{}, fmt.Errorf("get assistant config: %w", err)
	}
	return s.hydrateConfig(ctx, row)
}

// UpdateConfig 校验并更新全局单实例小助手配置（支持 cli 护栏模式与精简 llm_api 模式，Spec 006 B2/E2）。
func (s *assistantService) UpdateConfig(ctx context.Context, in UpdateConfigInput) (Config, error) {
	if err := s.EnsureDefaultConfig(ctx); err != nil {
		return Config{}, err
	}
	existing, err := dal.Get().GetAssistantConfig(ctx)
	if err != nil {
		return Config{}, fmt.Errorf("get existing assistant config: %w", err)
	}

	mode := strings.TrimSpace(in.Mode)
	if mode != ModeCLI && mode != ModeLLMAPI {
		return Config{}, errcode.InvalidParam(fmt.Sprintf("unsupported mode: %q (must be 'cli' or 'llm_api')", mode))
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 128 {
		return Config{}, errcode.InvalidParam("name is required and must be <= 128 chars")
	}

	rawSkillKeys := in.SkillKeys
	if rawSkillKeys == nil {
		// 显式省略 skill_keys 时保持现有技能绑定不误清空
		curSkills, lErr := dal.Get().ListAssistantConfigSkills(ctx)
		if lErr != nil {
			return Config{}, fmt.Errorf("list existing assistant skills: %w", lErr)
		}
		rawSkillKeys = make([]string, 0, len(curSkills))
		for _, sk := range curSkills {
			rawSkillKeys = append(rawSkillKeys, sk.Key)
		}
	}
	cleanSkillKeys := normalizeUniqueStrings(rawSkillKeys)
	skillRows, err := resolveSkillKeys(ctx, cleanSkillKeys)
	if err != nil {
		return Config{}, err
	}

	cliType := existing.CliType
	if cliType == "" {
		cliType = "claude"
	}
	var extraArgs []string
	_ = json.Unmarshal(existing.ExtraArgs, &extraArgs)
	if extraArgs == nil {
		extraArgs = make([]string, 0)
	}

	provider := existing.Provider
	if provider == "" {
		provider = "openai_compatible"
	}
	baseURL := existing.BaseUrl
	model := existing.Model
	apiKeyEnv := existing.ApiKeyEnv
	encKey := existing.ApiKeyEncrypted
	maskedKey := existing.ApiKeyMasked
	temperature := existing.Temperature
	maxTokens := existing.MaxTokens

	if mode == ModeCLI {
		ct := strings.TrimSpace(in.CLIType)
		if !utils.IsSupportedCLIType(ct) {
			return Config{}, errcode.InvalidParam(fmt.Sprintf("unsupported cli_type: %q (must be claude, codex, opencode, or gemini)", ct))
		}
		cliType = ct
		if in.ExtraArgs != nil {
			cleanArgs, aErr := utils.ValidateExtraArgs(in.ExtraArgs)
			if aErr != nil {
				return Config{}, errcode.InvalidParam(aErr.Error())
			}
			extraArgs = cleanArgs
		}
		// 若同时传入 clear_api_key 允许顺便清空历史密钥
		if in.ClearAPIKey {
			encKey = ""
			maskedKey = ""
		}
	} else {
		p := strings.TrimSpace(in.Provider)
		if p != "openai_compatible" && p != "anthropic" {
			return Config{}, errcode.InvalidParam(fmt.Sprintf("unsupported provider: %q (only 'openai_compatible' and 'anthropic' are supported)", p))
		}
		m := strings.TrimSpace(in.Model)
		if m == "" {
			return Config{}, errcode.InvalidParam("model is required in llm_api mode")
		}
		allowPrivate := true
		var allowedEnvs []string
		if cfg := config.Get(); cfg != nil {
			allowPrivate = cfg.LLM.IsPrivateEndpointsAllowed(cfg.Env)
			allowedEnvs = cfg.LLM.AllowedAPIKeyEnvs
		}
		if err := utils.ValidateLLMBaseURL(in.BaseURL, allowPrivate); err != nil {
			return Config{}, errcode.InvalidParam(err.Error())
		}
		envName := strings.TrimSpace(in.APIKeyEnv)
		if envName != "" {
			if !envNamePattern.MatchString(envName) {
				return Config{}, errcode.InvalidParam(fmt.Sprintf("invalid api_key_env: %q", envName))
			}
			if err := utils.ValidateAllowedAPIKeyEnv(envName, allowedEnvs); err != nil {
				return Config{}, errcode.InvalidParam(err.Error())
			}
		}
		if in.MaxTokens != nil && *in.MaxTokens <= 0 {
			return Config{}, errcode.InvalidParam("max_tokens must be positive")
		}

		provider = p
		model = m
		baseURL = strings.TrimSpace(in.BaseURL)
		apiKeyEnv = envName
		temperature = in.Temperature
		maxTokens = in.MaxTokens

		if in.ClearAPIKey {
			encKey = ""
			maskedKey = ""
		} else if plain := strings.TrimSpace(in.APIKey); plain != "" {
			encKey, maskedKey, err = encryptAPIKey(plain)
			if err != nil {
				return Config{}, err
			}
		}
	}

	extraArgsJSON, _ := json.Marshal(extraArgs)

	var updated gen.AssistantConfig
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		row, uErr := q.UpdateAssistantConfig(ctx, gen.UpdateAssistantConfigParams{
			Mode:            mode,
			Name:            name,
			CliType:         cliType,
			ExtraArgs:       extraArgsJSON,
			Provider:        provider,
			BaseUrl:         baseURL,
			Model:           model,
			ApiKeyEncrypted: encKey,
			ApiKeyMasked:    maskedKey,
			ApiKeyEnv:       apiKeyEnv,
			SystemPrompt:    in.SystemPrompt,
			Temperature:     temperature,
			MaxTokens:       maxTokens,
		})
		if uErr != nil {
			return uErr
		}
		if dErr := q.DeleteAssistantConfigSkills(ctx); dErr != nil {
			return dErr
		}
		for i, sk := range skillRows {
			if iErr := q.InsertAssistantConfigSkill(ctx, gen.InsertAssistantConfigSkillParams{
				SkillID:  sk.ID,
				Position: int32(i),
			}); iErr != nil {
				return iErr
			}
		}
		updated = row
		return nil
	})
	if err != nil {
		return Config{}, fmt.Errorf("update assistant config: %w", err)
	}
	return s.hydrateConfig(ctx, updated)
}

// CreateSession 为当前登录成员创建隔离的需求对话会话（严格校验 project_id 与 spec_dir 子集关系，Spec 006 B3/E2）。
func (s *assistantService) CreateSession(ctx context.Context, in CreateSessionInput) (Session, error) {
	if in.OwnerUserID <= 0 {
		return Session{}, errcode.Unauthorized("unauthorized")
	}
	if err := s.EnsureDefaultConfig(ctx); err != nil {
		return Session{}, err
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "新对话"
	}
	if utf8.RuneCountInString(title) > 128 {
		title = truncateRunes(title, 128)
	}

	rawSD := strings.TrimSpace(in.SpecDir)
	cleanSD := ""
	if in.ProjectID == nil {
		if rawSD != "" {
			return Session{}, errcode.InvalidParam("spec_dir cannot be set when project_id is empty")
		}
	} else {
		if *in.ProjectID <= 0 {
			return Session{}, errcode.InvalidParam("invalid project_id")
		}
		proj, err := s.lookupProjectForSession(ctx, *in.ProjectID)
		if err != nil {
			return Session{}, err
		}
		if rawSD != "" {
			sd, err := validateSessionSpecDirWithinProject(rawSD, proj.SpecDir)
			if err != nil {
				return Session{}, errcode.InvalidParam(err.Error())
			}
			cleanSD = sd
		}
	}

	row, err := dal.Get().CreateAssistantSession(ctx, gen.CreateAssistantSessionParams{
		OwnerUserID: in.OwnerUserID,
		ProjectID:   in.ProjectID,
		SpecDir:     cleanSD,
		Title:       title,
	})
	if err != nil {
		return Session{}, fmt.Errorf("create assistant session: %w", err)
	}
	return toSessionDomain(row), nil
}

// ListSessions 按 (updated_at DESC, id DESC) 返回当前登录成员的全部个人会话（Spec 006 B3）。
func (s *assistantService) ListSessions(ctx context.Context, ownerUserID int64) ([]Session, error) {
	if ownerUserID <= 0 {
		return nil, errcode.Unauthorized("unauthorized")
	}
	rows, err := dal.Get().ListAssistantSessionsByOwner(ctx, ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("list assistant sessions: %w", err)
	}
	out := make([]Session, 0, len(rows))
	for _, r := range rows {
		out = append(out, toSessionDomain(r))
	}
	return out, nil
}

// UpdateSession 局部更新当前成员名下会话的 title / project_id / spec_dir；跨用户或不存在统一返回 404（Spec 006 I2/B3/E3）。
func (s *assistantService) UpdateSession(ctx context.Context, in UpdateSessionInput) (Session, error) {
	if in.OwnerUserID <= 0 {
		return Session{}, errcode.Unauthorized("unauthorized")
	}
	if in.SessionID <= 0 {
		return Session{}, errcode.InvalidParam("invalid session id")
	}

	var updated gen.AssistantSession
	err := dal.WithTx(ctx, func(q gen.Querier) error {
		existing, gErr := q.GetAssistantSessionByIDAndOwnerForUpdate(ctx, gen.GetAssistantSessionByIDAndOwnerForUpdateParams{
			ID:          in.SessionID,
			OwnerUserID: in.OwnerUserID,
		})
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcode.NotFound("session not found")
			}
			return fmt.Errorf("lock assistant session %d: %w", in.SessionID, gErr)
		}

		nextTitle := existing.Title
		if in.Title != nil {
			t := strings.TrimSpace(*in.Title)
			if t != "" {
				nextTitle = truncateRunes(t, 128)
			}
		}

		nextProjectID := existing.ProjectID
		projectChanged := false
		if in.HasProjectID {
			if !equalInt64Ptr(existing.ProjectID, in.ProjectID) {
				projectChanged = true
			}
			nextProjectID = in.ProjectID
		}

		nextSpecDir := existing.SpecDir
		specDirChanged := false
		if in.HasSpecDir {
			raw := strings.TrimSpace(in.SpecDir)
			if raw != existing.SpecDir {
				specDirChanged = true
			}
			nextSpecDir = raw
		}

		// 若解绑项目（nextProjectID == nil）：不允许显式设置非空 spec_dir，否则自动清空 spec_dir。
		if nextProjectID == nil {
			if in.HasSpecDir && strings.TrimSpace(in.SpecDir) != "" {
				return errcode.InvalidParam("spec_dir cannot be set when project_id is cleared")
			}
			if nextSpecDir != "" {
				specDirChanged = true
				nextSpecDir = ""
			}
		} else {
			if *nextProjectID <= 0 {
				return errcode.InvalidParam("invalid project_id")
			}
			projRow, pErr := q.GetProjectByID(ctx, *nextProjectID)
			if pErr != nil {
				if errors.Is(pErr, pgx.ErrNoRows) {
					return errcode.InvalidParam(fmt.Sprintf("project_id %d not found", *nextProjectID))
				}
				return fmt.Errorf("lookup project %d: %w", *nextProjectID, pErr)
			}
			if nextSpecDir != "" {
				sd, vErr := validateSessionSpecDirWithinProject(nextSpecDir, projRow.SpecDir)
				if vErr != nil {
					// 若仅切换了项目而未显式传 spec_dir，允许将不再匹配的旧 spec_dir 拒绝，要求显式清空/调整。
					return errcode.InvalidParam(vErr.Error())
				}
				nextSpecDir = sd
			}
		}

		nextCLISessID := existing.CliSessionID
		if projectChanged || specDirChanged {
			nextCLISessID = ""
		}

		row, uErr := q.UpdateAssistantSessionByOwner(ctx, gen.UpdateAssistantSessionByOwnerParams{
			ID:           in.SessionID,
			OwnerUserID:  in.OwnerUserID,
			Title:        nextTitle,
			ProjectID:    nextProjectID,
			SpecDir:      nextSpecDir,
			CliSessionID: nextCLISessID,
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

// ListMessages 按正序返回当前成员指定会话的历史消息；跨用户或不存在统一返回 404（Spec 006 I2/B3/E3）。
func (s *assistantService) ListMessages(ctx context.Context, ownerUserID, sessionID int64) ([]Message, error) {
	if ownerUserID <= 0 {
		return nil, errcode.Unauthorized("unauthorized")
	}
	if sessionID <= 0 {
		return nil, errcode.InvalidParam("invalid session id")
	}
	if _, err := dal.Get().GetAssistantSessionByIDAndOwner(ctx, gen.GetAssistantSessionByIDAndOwnerParams{
		ID:          sessionID,
		OwnerUserID: ownerUserID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errcode.NotFound("session not found")
		}
		return nil, fmt.Errorf("lookup session %d: %w", sessionID, err)
	}
	rows, err := dal.Get().ListAssistantMessages(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list assistant messages: %w", err)
	}
	out := make([]Message, 0, len(rows))
	for _, r := range rows {
		out = append(out, toMessageDomain(r))
	}
	return out, nil
}

// DeleteSession 取消在途回合后删除当前成员指定会话；跨用户或不存在统一返回 404（Spec 006 I2/B3/E3）。
func (s *assistantService) DeleteSession(ctx context.Context, ownerUserID, sessionID int64) error {
	if ownerUserID <= 0 {
		return errcode.Unauthorized("unauthorized")
	}
	if sessionID <= 0 {
		return errcode.InvalidParam("invalid session id")
	}
	return dal.WithTx(ctx, func(q gen.Querier) error {
		if _, err := q.GetAssistantSessionByIDAndOwnerForUpdate(ctx, gen.GetAssistantSessionByIDAndOwnerForUpdateParams{
			ID:          sessionID,
			OwnerUserID: ownerUserID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcode.NotFound("session not found")
			}
			return fmt.Errorf("lock session %d for delete: %w", sessionID, err)
		}
		if cErr := q.CancelControlTasksBySessionID(ctx, strconv.FormatInt(sessionID, 10)); cErr != nil {
			return fmt.Errorf("cancel active assistant turn for session %d: %w", sessionID, cErr)
		}
		affected, dErr := q.DeleteAssistantSessionByOwner(ctx, gen.DeleteAssistantSessionByOwnerParams{
			ID:          sessionID,
			OwnerUserID: ownerUserID,
		})
		if dErr != nil {
			return fmt.Errorf("delete session %d: %w", sessionID, dErr)
		}
		if affected == 0 {
			return errcode.NotFound("session not found")
		}
		return nil
	})
}

// SendMessage 在当前成员名下会话发送消息（支持 cli 护栏模式与 llm_api 模式及实时流式事件回调，Spec 006 B4/I1-I4）。
func (s *assistantService) SendMessage(ctx context.Context, in SendMessageInput, onEvent func(StreamEvent)) (SendMessageResult, error) {
	if in.OwnerUserID <= 0 {
		return SendMessageResult{}, errcode.Unauthorized("unauthorized")
	}
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return SendMessageResult{}, errcode.InvalidParam("message content is required")
	}

	sessRow, err := dal.Get().GetAssistantSessionByIDAndOwner(ctx, gen.GetAssistantSessionByIDAndOwnerParams{
		ID:          in.SessionID,
		OwnerUserID: in.OwnerUserID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SendMessageResult{}, errcode.NotFound("session not found")
		}
		return SendMessageResult{}, fmt.Errorf("lookup session %d: %w", in.SessionID, err)
	}

	// I3: 同一会话任意时刻至多处理一条在途消息（并发返回 409）。
	releaseSession, acquired := s.acquireSessionLock(sessRow.ID)
	if !acquired {
		return SendMessageResult{}, errcode.Conflict("session is already processing a message")
	}
	defer releaseSession()

	if err := s.EnsureDefaultConfig(ctx); err != nil {
		return SendMessageResult{}, err
	}
	cfgRow, err := dal.Get().GetAssistantConfig(ctx)
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("get assistant config: %w", err)
	}
	cfg, err := s.hydrateConfig(ctx, cfgRow)
	if err != nil {
		return SendMessageResult{}, err
	}

	historyRows, err := dal.Get().ListAssistantMessages(ctx, sessRow.ID)
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("load session history: %w", err)
	}

	if cfg.Mode == ModeCLI {
		return s.sendMessageCLI(ctx, cfg, sessRow, historyRows, content, onEvent)
	}
	return s.sendMessageLLMAPI(ctx, cfgRow, cfg, sessRow, historyRows, content, onEvent)
}

func (s *assistantService) sendMessageCLI(
	ctx context.Context,
	cfg Config,
	sessRow gen.AssistantSession,
	historyRows []gen.AssistantMessage,
	content string,
	onEvent func(StreamEvent),
) (SendMessageResult, error) {
	if sessRow.ProjectID == nil || *sessRow.ProjectID <= 0 {
		return SendMessageResult{}, errcode.InvalidParam("cli mode requires binding a project_id to the session first")
	}
	if s.projectSvc == nil || s.workerSvc == nil {
		return SendMessageResult{}, errcode.ServiceUnavailable("worker/project services not initialized", nil)
	}

	proj, err := s.projectSvc.GetByID(ctx, *sessRow.ProjectID)
	if err != nil {
		if errcode.FromError(err).Code == errcode.CodeNotFound {
			return SendMessageResult{}, errcode.InvalidParam("bound project no longer exists")
		}
		return SendMessageResult{}, err
	}
	if !proj.InBounds {
		return SendMessageResult{}, errcode.InvalidParam(fmt.Sprintf("project %q repo_path is outside target worker allowed_roots", proj.Name))
	}

	// Spec 006 B3: 若 Project.spec_dir 后续收窄导致既有会话 spec_dir 越界，发消息时返回 400 要求先调整/清空。
	effectiveSpecDir := proj.SpecDir
	if strings.TrimSpace(effectiveSpecDir) == "" {
		effectiveSpecDir = "docs/specs"
	}
	if strings.TrimSpace(sessRow.SpecDir) != "" {
		validSD, vErr := validateSessionSpecDirWithinProject(sessRow.SpecDir, effectiveSpecDir)
		if vErr != nil {
			return SendMessageResult{}, errcode.InvalidParam("session spec_dir is outside current project spec_dir; please update or clear session spec_dir")
		}
		effectiveSpecDir = validSD
	}

	w, err := s.workerSvc.GetByID(ctx, proj.WorkerID)
	if err != nil {
		return SendMessageResult{}, err
	}
	if w.Revoked {
		return SendMessageResult{}, errcode.InvalidParam(fmt.Sprintf("project worker %q is revoked", w.Name))
	}
	if w.Status != "online" {
		return SendMessageResult{}, errcode.ServiceUnavailable(fmt.Sprintf("project worker %q is offline", w.Name), nil)
	}
	hasCLI := false
	for _, rt := range w.Runtimes {
		if rt.Available && rt.CLIType == cfg.CLIType {
			hasCLI = true
			break
		}
	}
	if !hasCLI {
		return SendMessageResult{}, errcode.ServiceUnavailable(
			fmt.Sprintf("worker %q does not have available CLI %q installed", w.Name, cfg.CLIType), nil,
		)
	}

	// 物化绑定的 Skills（含完整附加文件），传给 Worker 做临时 overlay 注入
	skillRows, err := dal.Get().ListAssistantConfigSkills(ctx)
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("list assistant skills: %w", err)
	}
	matSkills := make([]workerclient.MaterializedSkill, 0, len(skillRows))
	for _, sk := range skillRows {
		var extraFiles []workerclient.SkillFile
		if len(sk.Files) > 0 {
			_ = json.Unmarshal(sk.Files, &extraFiles)
		}
		matSkills = append(matSkills, workerclient.MaterializedSkill{
			Key:         sk.Key,
			Name:        sk.Name,
			Description: sk.Description,
			Content:     sk.Content,
			Files:       extraFiles,
		})
	}

	history := make([]workerclient.AssistantTurnHistory, 0, len(historyRows))
	for _, m := range historyRows {
		history = append(history, workerclient.AssistantTurnHistory{
			Role:    m.Role,
			Content: m.Content,
		})
	}

	payload := workerclient.AssistantTurnPayload{
		SessionID:          sessRow.ID,
		OwnerUserID:        sessRow.OwnerUserID,
		ProjectID:          proj.ID,
		NormalizedRepoPath: proj.NormalizedRepoPath,
		SpecDir:            effectiveSpecDir,
		CLIType:            cfg.CLIType,
		ExtraArgs:          cfg.ExtraArgs,
		SystemPrompt:       cfg.SystemPrompt,
		Skills:             matSkills,
		CLISessionID:       sessRow.CliSessionID,
		UserMessage:        content,
		History:            history,
	}

	var eventBridge func(workersvc.ControlTaskEvent)
	if onEvent != nil {
		eventBridge = func(ev workersvc.ControlTaskEvent) {
			var obj map[string]any
			_ = json.Unmarshal(ev.Payload, &obj)
			switch ev.EventType {
			case "thinking", "delta":
				if txt, ok := obj["content"].(string); ok && txt != "" {
					onEvent(StreamEvent{Type: ev.EventType, Content: txt})
				}
			case "tool_call":
				tc := llm.ToolCall{
					ID:        stringFromMap(obj, "id"),
					Name:      stringFromMap(obj, "name"),
					Arguments: stringFromMap(obj, "arguments"),
				}
				onEvent(StreamEvent{Type: "tool_call", ToolCall: &tc})
			case "tool_result":
				tc := llm.ToolCall{
					ID:     stringFromMap(obj, "id"),
					Name:   stringFromMap(obj, "name"),
					Result: stringFromMap(obj, "result"),
				}
				onEvent(StreamEvent{Type: "tool_result", ToolCall: &tc})
			}
		}
	}

	projID := proj.ID
	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  proj.WorkerID,
		ProjectID: &projID,
		Kind:      workersvc.ControlKindAssistantTurn,
		Payload:   payload,
		Timeout:   assistantTurnTimeout,
		BeforeEnqueueCheck: func(q gen.Querier) error {
			// Spec 006 I1 / RFC 002 G2: 与同 (worker_id, normalized_repo_path) 非终态 in_place Run 双向互斥！
			cnt, cErr := q.CountActiveInPlaceRuns(ctx, gen.CountActiveInPlaceRunsParams{
				WorkerID:           &proj.WorkerID,
				NormalizedRepoPath: proj.NormalizedRepoPath,
			})
			if cErr != nil {
				return fmt.Errorf("check active in_place runs: %w", cErr)
			}
			if cnt > 0 {
				return errcode.Conflict("target project currently has an active in_place workflow run; wait for it to finish or cancel it before chatting in CLI mode")
			}
			return nil
		},
		OnEvent: eventBridge,
	})
	if err != nil {
		// I3: 断连取消、超时或基础设施故障绝不持久化半截消息
		if errors.Is(err, context.Canceled) {
			return SendMessageResult{}, errcode.ServiceUnavailable("assistant turn cancelled", err)
		}
		return SendMessageResult{}, err
	}

	if comp.Status != "succeeded" {
		return SendMessageResult{}, mapAssistantTurnError(comp)
	}

	var turnRes workerclient.AssistantTurnResult
	if err := json.Unmarshal(comp.Result, &turnRes); err != nil {
		return SendMessageResult{}, errcode.ServiceUnavailable("invalid assistant turn result from worker", err)
	}

	toolCalls := make([]llm.ToolCall, 0, len(turnRes.ToolCalls))
	for _, tc := range turnRes.ToolCalls {
		toolCalls = append(toolCalls, llm.ToolCall{
			ID:        tc.ID,
			Name:      tc.Name,
			Arguments: tc.Arguments,
			Result:    tc.Result,
		})
	}
	writtenSpecs := turnRes.WrittenSpecs
	if writtenSpecs == nil {
		writtenSpecs = make([]string, 0)
	}

	return s.persistTurnMessages(ctx, sessRow, historyRows, content, turnRes.Reply, turnRes.Thinking, toolCalls, writtenSpecs, turnRes.CLISessionID)
}

func (s *assistantService) sendMessageLLMAPI(
	ctx context.Context,
	cfgRow gen.AssistantConfig,
	cfg Config,
	sessRow gen.AssistantSession,
	historyRows []gen.AssistantMessage,
	content string,
	onEvent func(StreamEvent),
) (SendMessageResult, error) {
	plainKey := ""
	if cfgRow.ApiKeyEncrypted != "" {
		masterKey, kErr := masterKeyFromConfig()
		if kErr != nil {
			return SendMessageResult{}, errcode.ServiceUnavailable("assistant master key is not configured", kErr)
		}
		var decErr error
		plainKey, decErr = utils.DecryptSecret(masterKey, cfgRow.ApiKeyEncrypted)
		if decErr != nil {
			return SendMessageResult{}, errcode.ServiceUnavailable("failed to decrypt assistant credentials", nil)
		}
	}
	// Spec 006 B4/E4: 严禁匿名直连上游，缺少有效加密密钥与环境变量时返回 503。
	if strings.TrimSpace(plainKey) == "" {
		envName := strings.TrimSpace(cfgRow.ApiKeyEnv)
		if envName == "" {
			return SendMessageResult{}, errcode.ServiceUnavailable("assistant API key is not configured", nil)
		}
		if _, kErr := llm.ResolveAPIKey(envName); kErr != nil {
			return SendMessageResult{}, errcode.ServiceUnavailable("assistant API key is not configured or forbidden", kErr)
		}
	}

	llmMsgs := make([]llm.Message, 0, len(historyRows)+1)
	for _, m := range historyRows {
		llmMsgs = append(llmMsgs, llm.Message{Role: m.Role, Content: m.Content})
	}
	llmMsgs = append(llmMsgs, llm.Message{Role: "user", Content: content})

	var maxTok *int
	if cfgRow.MaxTokens != nil {
		v := int(*cfgRow.MaxTokens)
		maxTok = &v
	}

	llmReq := llm.Request{
		Provider:    cfgRow.Provider,
		Model:       cfgRow.Model,
		BaseURL:     cfgRow.BaseUrl,
		APIKey:      plainKey,
		APIKeyEnv:   cfgRow.ApiKeyEnv,
		System:      ComposeSystemPrompt(cfg.SystemPrompt, cfg.Skills),
		Messages:    llmMsgs,
		Temperature: cfgRow.Temperature,
		MaxTokens:   maxTok,
	}

	var resp llm.Response
	var err error
	if onEvent != nil {
		resp, err = llm.Get().ChatStream(ctx, llmReq, func(ev llm.StreamEvent) {
			onEvent(StreamEvent{
				Type:     ev.Type,
				Content:  ev.Content,
				ToolCall: ev.ToolCall,
			})
		})
	} else {
		resp, err = llm.Get().Chat(ctx, llmReq)
	}
	if err != nil {
		return SendMessageResult{}, classifyLLMError(err, plainKey)
	}

	return s.persistTurnMessages(ctx, sessRow, historyRows, content, resp.Content, resp.Thinking, resp.ToolCalls, []string{}, sessRow.CliSessionID)
}

func (s *assistantService) persistTurnMessages(
	ctx context.Context,
	sessRow gen.AssistantSession,
	historyRows []gen.AssistantMessage,
	userContent, reply, thinking string,
	toolCalls []llm.ToolCall,
	writtenSpecs []string,
	nextCLISessionID string,
) (SendMessageResult, error) {
	toolCallsJSON := []byte(`[]`)
	if len(toolCalls) > 0 {
		if b, err := json.Marshal(toolCalls); err == nil {
			toolCallsJSON = b
		}
	}
	writtenSpecsJSON := []byte(`[]`)
	if len(writtenSpecs) > 0 {
		if b, err := json.Marshal(writtenSpecs); err == nil {
			writtenSpecsJSON = b
		}
	}

	newTitle := ""
	if len(historyRows) == 0 && (sessRow.Title == "" || sessRow.Title == "新对话") {
		newTitle = truncateRunes(userContent, 28)
	}

	// 若客户端恰好在 complete 提交前夕断连导致 ctx 已取消，使用独立短超时保护已成功完成的落库事务（RFC 002）。
	dbCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var userMsgRow, aiMsgRow gen.AssistantMessage
	var touchedSess gen.AssistantSession
	err := dal.WithTx(dbCtx, func(q gen.Querier) error {
		var txErr error
		userMsgRow, txErr = q.CreateAssistantMessage(dbCtx, gen.CreateAssistantMessageParams{
			SessionID:    sessRow.ID,
			Role:         "user",
			Content:      userContent,
			Thinking:     "",
			ToolCalls:    []byte(`[]`),
			WrittenSpecs: []byte(`[]`),
		})
		if txErr != nil {
			return txErr
		}
		aiMsgRow, txErr = q.CreateAssistantMessage(dbCtx, gen.CreateAssistantMessageParams{
			SessionID:    sessRow.ID,
			Role:         "assistant",
			Content:      reply,
			Thinking:     thinking,
			ToolCalls:    toolCallsJSON,
			WrittenSpecs: writtenSpecsJSON,
		})
		if txErr != nil {
			return txErr
		}
		touchedSess, txErr = q.TouchAssistantSessionAfterTurn(dbCtx, gen.TouchAssistantSessionAfterTurnParams{
			ID:           sessRow.ID,
			Column2:      newTitle,
			CliSessionID: nextCLISessionID,
		})
		return txErr
	})
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("persist assistant messages: %w", err)
	}

	if writtenSpecs == nil {
		writtenSpecs = make([]string, 0)
	}
	return SendMessageResult{
		UserMessage:      toMessageDomain(userMsgRow),
		AssistantMessage: toMessageDomain(aiMsgRow),
		Session:          toSessionDomain(touchedSess),
		WrittenSpecs:     writtenSpecs,
	}, nil
}

func mapAssistantTurnError(comp workersvc.ControlTaskCompletion) error {
	var errRes struct {
		ErrorCode string `json:"error_code"`
		Message   string `json:"message"`
	}
	_ = json.Unmarshal(comp.Result, &errRes)
	msg := strings.TrimSpace(errRes.Message)
	if msg == "" {
		msg = strings.TrimSpace(comp.ErrorMessage)
	}
	if msg == "" {
		msg = "assistant CLI turn failed"
	}
	switch errRes.ErrorCode {
	case "spec_only_violation":
		return errcode.Conflict(msg)
	case "invalid_param":
		return errcode.InvalidParam(msg)
	case "timeout":
		return errcode.GatewayTimeout(msg, nil)
	case "worker_cli_missing", "cli_failed":
		return errcode.ServiceUnavailable(msg, nil)
	default:
		if comp.Status == "cancelled" {
			return errcode.ServiceUnavailable(msg, nil)
		}
		return errcode.ServiceUnavailable(msg, nil)
	}
}

func (s *assistantService) lookupProjectForSession(ctx context.Context, projectID int64) (gen.Project, error) {
	row, err := dal.Get().GetProjectByID(ctx, projectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return gen.Project{}, errcode.InvalidParam(fmt.Sprintf("project_id %d not found", projectID))
		}
		return gen.Project{}, fmt.Errorf("lookup project %d: %w", projectID, err)
	}
	return row, nil
}

// validateSessionSpecDirWithinProject 严格校验会话 spec_dir 必须等于或位于 Project.spec_dir 子目录内（严禁放宽至 "." 或外部代码目录，Spec 006 B3）。
func validateSessionSpecDirWithinProject(sessionSpecDir, projectSpecDir string) (string, error) {
	cleanSession, err := utils.ValidateSafeRelativeDir(sessionSpecDir)
	if err != nil {
		return "", fmt.Errorf("invalid spec_dir: %w", err)
	}
	projSD := strings.TrimSpace(projectSpecDir)
	if projSD == "" {
		projSD = "docs/specs"
	}
	cleanProj, err := utils.ValidateSafeRelativeDir(projSD)
	if err != nil {
		return "", fmt.Errorf("invalid project spec_dir: %w", err)
	}
	if cleanSession != cleanProj && !strings.HasPrefix(cleanSession, cleanProj+"/") {
		return "", fmt.Errorf("spec_dir %q must be equal to or inside project spec_dir %q", cleanSession, cleanProj)
	}
	return cleanSession, nil
}

func (s *assistantService) hydrateConfig(ctx context.Context, r gen.AssistantConfig) (Config, error) {
	skillRows, err := dal.Get().ListAssistantConfigSkills(ctx)
	if err != nil {
		return Config{}, fmt.Errorf("list assistant config skills: %w", err)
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
	extraArgs := make([]string, 0)
	if len(r.ExtraArgs) > 0 {
		_ = json.Unmarshal(r.ExtraArgs, &extraArgs)
	}
	if extraArgs == nil {
		extraArgs = make([]string, 0)
	}
	return Config{
		Mode:         r.Mode,
		Name:         r.Name,
		CLIType:      r.CliType,
		ExtraArgs:    extraArgs,
		Provider:     r.Provider,
		BaseURL:      r.BaseUrl,
		Model:        r.Model,
		HasAPIKey:    r.ApiKeyEncrypted != "",
		APIKeyMasked: r.ApiKeyMasked,
		APIKeyEnv:    r.ApiKeyEnv,
		SystemPrompt: r.SystemPrompt,
		Temperature:  r.Temperature,
		MaxTokens:    r.MaxTokens,
		SkillKeys:    skillKeys,
		Skills:       skills,
		UpdatedAt:    r.UpdatedAt,
	}, nil
}

// ComposeSystemPrompt 将基础系统提示词与绑定的 Skills 正文拼接为完整系统上下文（供 llm_api 模式使用）。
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

func equalInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func stringFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func toSessionDomain(r gen.AssistantSession) Session {
	return Session{
		ID:           r.ID,
		OwnerUserID:  r.OwnerUserID,
		ProjectID:    r.ProjectID,
		SpecDir:      r.SpecDir,
		Title:        r.Title,
		CLISessionID: r.CliSessionID,
		CreatedAt:    r.CreatedAt,
		UpdatedAt:    r.UpdatedAt,
	}
}

func toMessageDomain(r gen.AssistantMessage) Message {
	tcs := make([]llm.ToolCall, 0)
	if len(r.ToolCalls) > 0 {
		_ = json.Unmarshal(r.ToolCalls, &tcs)
	}
	if tcs == nil {
		tcs = make([]llm.ToolCall, 0)
	}
	ws := make([]string, 0)
	if len(r.WrittenSpecs) > 0 {
		_ = json.Unmarshal(r.WrittenSpecs, &ws)
	}
	if ws == nil {
		ws = make([]string, 0)
	}
	return Message{
		ID:           r.ID,
		SessionID:    r.SessionID,
		Role:         r.Role,
		Content:      r.Content,
		Thinking:     r.Thinking,
		ToolCalls:    tcs,
		WrittenSpecs: ws,
		CreatedAt:    r.CreatedAt,
	}
}
