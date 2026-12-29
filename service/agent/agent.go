package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/pkg/discovery"
	skillsvc "github.com/richard667/forgeflow/service/skill"
	"github.com/richard667/forgeflow/utils"
)

const pgUniqueViolCode = "23505"

var (
	agentKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)
	cliTypePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// SkillRef 表示 Agent 绑定的精简 Skill 摘要。
type SkillRef struct {
	ID          int64
	Key         string
	Name        string
	Description string
	Content     string
	FilesJSON   []byte
}

// Agent 表示基于本地/远程 Worker CLI Runtime 的独立 CLI Agent 领域模型（Spec 004）。
type Agent struct {
	ID             int64
	Key            string
	Name           string
	Description    string
	BindingMode    string // pinned | dynamic
	WorkerID       *int64
	WorkerName     string
	CLIType        string // claude | codex | opencode | gemini | custom
	NodeLabels     []string
	SkillKeys      []string
	Skills         []SkillRef
	AgentsMD       string
	SystemPrompt   string
	PermissionMode string // readonly | write_paths | full_auto
	ExtraArgs      []string
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// CreateInput 定义创建独立 CLI Agent 的输入参数。
type CreateInput struct {
	Key            string
	Name           string
	Description    string
	BindingMode    string
	WorkerID       *int64
	CLIType        string
	NodeLabels     []string
	SkillKeys      []string
	AgentsMD       string
	SystemPrompt   string
	PermissionMode string
	ExtraArgs      []string
	CreatedBy      string
}

// UpdateInput 定义更新独立 CLI Agent 的输入参数。
type UpdateInput struct {
	ID             int64
	Name           string
	Description    string
	BindingMode    string
	WorkerID       *int64
	CLIType        string
	NodeLabels     []string
	SkillKeys      []string
	AgentsMD       string
	SystemPrompt   string
	PermissionMode string
	ExtraArgs      []string
}

// ListFilter 定义全量查询 CLI Agent 的过滤条件。
type ListFilter struct {
	Keyword     string
	CLIType     string
	BindingMode string
	WorkerID    *int64
}

// ListResult 定义全量返回 CLI Agent 列表的结果。
type ListResult struct {
	Items []Agent
	Total int
}

// AgentService 定义独立 CLI Agent 管理领域服务接口。
type AgentService interface {
	Create(ctx context.Context, in CreateInput) (Agent, error)
	GetByID(ctx context.Context, id int64) (Agent, error)
	GetByKey(ctx context.Context, key string) (Agent, error)
	List(ctx context.Context, filter ListFilter) (ListResult, error)
	Update(ctx context.Context, in UpdateInput) (Agent, error)
	Delete(ctx context.Context, id int64) error
}

type agentService struct{}

// NewAgentService 构造独立 CLI Agent 管理领域服务。
func NewAgentService() AgentService {
	return &agentService{}
}

// Create 创建独立 CLI Agent（Spec 004 B5）。key 留空时由服务端自动生成全局唯一随机 key。
func (s *agentService) Create(ctx context.Context, in CreateInput) (Agent, error) {
	key := strings.TrimSpace(in.Key)
	if key == "" {
		key = utils.GenerateRandomKey("agent")
	}
	if !agentKeyPattern.MatchString(key) {
		return Agent{}, errcode.InvalidParam("key must be 2-64 chars of letters, digits, '-' or '_'")
	}
	v, err := validateFields(
		in.Name, in.BindingMode, in.WorkerID, in.CLIType,
		in.SkillKeys, in.PermissionMode, in.ExtraArgs,
	)
	if err != nil {
		return Agent{}, errcode.InvalidParam(err.Error())
	}

	if err := ensureWorkerHasCLI(ctx, *v.workerID, v.cliType, true); err != nil {
		return Agent{}, err
	}

	skillRows, err := resolveSkillKeys(ctx, v.skillKeys)
	if err != nil {
		return Agent{}, err
	}

	var created gen.Agent
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		row, cErr := q.CreateAgent(ctx, gen.CreateAgentParams{
			Key:            key,
			Name:           v.name,
			Description:    strings.TrimSpace(in.Description),
			BindingMode:    v.bindingMode,
			WorkerID:       v.workerID,
			CliType:        v.cliType,
			NodeLabels:     v.nodeLabelsJSON,
			AgentsMd:       in.AgentsMD,
			SystemPrompt:   in.SystemPrompt,
			PermissionMode: v.permissionMode,
			ExtraArgs:      v.extraArgsJSON,
			CreatedBy:      in.CreatedBy,
		})
		if cErr != nil {
			return cErr
		}
		for i, sk := range skillRows {
			if iErr := q.InsertAgentSkill(ctx, gen.InsertAgentSkillParams{
				AgentID:  row.ID,
				SkillID:  sk.ID,
				Position: int32(i),
			}); iErr != nil {
				return iErr
			}
		}
		created = row
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Agent{}, errcode.Conflict("agent key already exists")
		}
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	return s.hydrateAgent(ctx, created)
}

// GetByID 按主键 ID 查询 CLI Agent（Spec 004 B7）。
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
	return s.hydrateAgent(ctx, row)
}

// GetByKey 按唯一 key 查询 CLI Agent（供工作流 agent_ref 解析）。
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
	return s.hydrateAgent(ctx, row)
}

// List 按 (created_at DESC, id DESC) 一次性返回全部匹配 CLI Agent（Spec 004 B6）。
func (s *agentService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	qb := psql.Select(
		"id", "key", "name", "description", "binding_mode", "worker_id", "cli_type",
		"node_labels", "agents_md", "system_prompt", "permission_mode", "extra_args",
		"created_by", "created_at", "updated_at",
	).From("agents")

	if bm := strings.TrimSpace(filter.BindingMode); bm != "" {
		if bm != "pinned" {
			return ListResult{}, errcode.InvalidParam(fmt.Sprintf("invalid binding_mode: %q (only 'pinned' is supported)", bm))
		}
		qb = qb.Where(sq.Eq{"binding_mode": bm})
	}
	if ct := strings.TrimSpace(filter.CLIType); ct != "" {
		qb = qb.Where(sq.Eq{"cli_type": ct})
	}
	if filter.WorkerID != nil {
		qb = qb.Where(sq.Eq{"worker_id": *filter.WorkerID})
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

	rawRows := make([]gen.Agent, 0)
	for rows.Next() {
		var r gen.Agent
		if err := rows.Scan(
			&r.ID, &r.Key, &r.Name, &r.Description, &r.BindingMode, &r.WorkerID, &r.CliType,
			&r.NodeLabels, &r.AgentsMd, &r.SystemPrompt, &r.PermissionMode, &r.ExtraArgs,
			&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan agent row: %w", err)
		}
		rawRows = append(rawRows, r)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate agent rows: %w", err)
	}

	if len(rawRows) == 0 {
		return ListResult{Items: []Agent{}, Total: 0}, nil
	}

	// F15: 批量拉取所有 Agent 关联的 Skills 与 Worker 名称，消除 2N+1 查询。
	agentIDs := make([]int64, 0, len(rawRows))
	workerIDSet := make(map[int64]struct{})
	for _, r := range rawRows {
		agentIDs = append(agentIDs, r.ID)
		if r.WorkerID != nil {
			workerIDSet[*r.WorkerID] = struct{}{}
		}
	}

	skillsByAgent := make(map[int64][]SkillRef, len(rawRows))
	skillKeysByAgent := make(map[int64][]string, len(rawRows))
	skillRows, err := dal.Get().ListSkillsByAgentIDs(ctx, agentIDs)
	if err != nil {
		return ListResult{}, fmt.Errorf("batch list skills for agents: %w", err)
	}
	for _, sr := range skillRows {
		skillKeysByAgent[sr.AgentID] = append(skillKeysByAgent[sr.AgentID], sr.Key)
		skillsByAgent[sr.AgentID] = append(skillsByAgent[sr.AgentID], SkillRef{
			ID:          sr.ID,
			Key:         sr.Key,
			Name:        sr.Name,
			Description: sr.Description,
			Content:     sr.Content,
			FilesJSON:   sr.Files,
		})
	}

	workerNames := make(map[int64]string, len(workerIDSet))
	if len(workerIDSet) > 0 {
		wIDs := make([]int64, 0, len(workerIDSet))
		for wid := range workerIDSet {
			wIDs = append(wIDs, wid)
		}
		if wRows, wErr := dal.Get().ListWorkersByIDs(ctx, wIDs); wErr == nil {
			for _, w := range wRows {
				workerNames[w.ID] = w.Name
			}
		}
	}

	items := make([]Agent, 0, len(rawRows))
	for _, r := range rawRows {
		nodeLabels := make([]string, 0)
		if len(r.NodeLabels) > 0 {
			_ = json.Unmarshal(r.NodeLabels, &nodeLabels)
		}
		extraArgs := make([]string, 0)
		if len(r.ExtraArgs) > 0 {
			_ = json.Unmarshal(r.ExtraArgs, &extraArgs)
		}
		skKeys := skillKeysByAgent[r.ID]
		if skKeys == nil {
			skKeys = make([]string, 0)
		}
		skList := skillsByAgent[r.ID]
		if skList == nil {
			skList = make([]SkillRef, 0)
		}
		workerName := ""
		if r.WorkerID != nil {
			workerName = workerNames[*r.WorkerID]
		}
		items = append(items, Agent{
			ID:             r.ID,
			Key:            r.Key,
			Name:           r.Name,
			Description:    r.Description,
			BindingMode:    r.BindingMode,
			WorkerID:       r.WorkerID,
			WorkerName:     workerName,
			CLIType:        r.CliType,
			NodeLabels:     nodeLabels,
			SkillKeys:      skKeys,
			Skills:         skList,
			AgentsMD:       r.AgentsMd,
			SystemPrompt:   r.SystemPrompt,
			PermissionMode: r.PermissionMode,
			ExtraArgs:      extraArgs,
			CreatedBy:      r.CreatedBy,
			CreatedAt:      r.CreatedAt,
			UpdatedAt:      r.UpdatedAt,
		})
	}
	return ListResult{Items: items, Total: len(items)}, nil
}

// Update 更新独立 CLI Agent 配置（Spec 004 B7）。
func (s *agentService) Update(ctx context.Context, in UpdateInput) (Agent, error) {
	if in.ID <= 0 {
		return Agent{}, errcode.InvalidParam("invalid agent id")
	}
	v, err := validateFields(
		in.Name, in.BindingMode, in.WorkerID, in.CLIType,
		in.SkillKeys, in.PermissionMode, in.ExtraArgs,
	)
	if err != nil {
		return Agent{}, errcode.InvalidParam(err.Error())
	}

	existing, err := dal.Get().GetAgentByID(ctx, in.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Agent{}, errcode.NotFound("agent not found")
		}
		return Agent{}, fmt.Errorf("get existing agent %d: %w", in.ID, err)
	}

	// F11: 若 worker_id 与 cli_type 与原记录完全一致，仅校验节点未吊销，不因心跳短暂抖动阻塞改名或改提示词。
	sameBinding := existing.WorkerID != nil && *existing.WorkerID == *v.workerID && existing.CliType == v.cliType
	if err := ensureWorkerHasCLI(ctx, *v.workerID, v.cliType, !sameBinding); err != nil {
		return Agent{}, err
	}

	skillRows, err := resolveSkillKeys(ctx, v.skillKeys)
	if err != nil {
		return Agent{}, err
	}

	var updated gen.Agent
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		row, uErr := q.UpdateAgent(ctx, gen.UpdateAgentParams{
			ID:             in.ID,
			Name:           v.name,
			Description:    strings.TrimSpace(in.Description),
			BindingMode:    v.bindingMode,
			WorkerID:       v.workerID,
			CliType:        v.cliType,
			NodeLabels:     v.nodeLabelsJSON,
			AgentsMd:       in.AgentsMD,
			SystemPrompt:   in.SystemPrompt,
			PermissionMode: v.permissionMode,
			ExtraArgs:      v.extraArgsJSON,
		})
		if uErr != nil {
			return uErr
		}
		if dErr := q.DeleteAgentSkills(ctx, row.ID); dErr != nil {
			return dErr
		}
		for i, sk := range skillRows {
			if iErr := q.InsertAgentSkill(ctx, gen.InsertAgentSkillParams{
				AgentID:  row.ID,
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
		if errors.Is(err, pgx.ErrNoRows) {
			return Agent{}, errcode.NotFound("agent not found")
		}
		return Agent{}, fmt.Errorf("update agent %d: %w", in.ID, err)
	}
	return s.hydrateAgent(ctx, updated)
}

// Delete 删除指定独立 CLI Agent（Spec 004 B7）。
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

func (s *agentService) hydrateAgent(ctx context.Context, r gen.Agent) (Agent, error) {
	nodeLabels := make([]string, 0)
	if len(r.NodeLabels) > 0 {
		_ = json.Unmarshal(r.NodeLabels, &nodeLabels)
	}
	extraArgs := make([]string, 0)
	if len(r.ExtraArgs) > 0 {
		_ = json.Unmarshal(r.ExtraArgs, &extraArgs)
	}

	skillRows, err := dal.Get().ListAgentSkills(ctx, r.ID)
	if err != nil {
		return Agent{}, fmt.Errorf("list skills for agent %d: %w", r.ID, err)
	}
	skillKeys := make([]string, 0, len(skillRows))
	skills := make([]SkillRef, 0, len(skillRows))
	for _, sr := range skillRows {
		skillKeys = append(skillKeys, sr.Key)
		skills = append(skills, SkillRef{
			ID:          sr.ID,
			Key:         sr.Key,
			Name:        sr.Name,
			Description: sr.Description,
			Content:     sr.Content,
			FilesJSON:   sr.Files,
		})
	}

	workerName := ""
	if r.WorkerID != nil {
		if w, wErr := dal.Get().GetWorkerByID(ctx, *r.WorkerID); wErr == nil {
			workerName = w.Name
		}
	}

	return Agent{
		ID:             r.ID,
		Key:            r.Key,
		Name:           r.Name,
		Description:    r.Description,
		BindingMode:    r.BindingMode,
		WorkerID:       r.WorkerID,
		WorkerName:     workerName,
		CLIType:        r.CliType,
		NodeLabels:     nodeLabels,
		SkillKeys:      skillKeys,
		Skills:         skills,
		AgentsMD:       r.AgentsMd,
		SystemPrompt:   r.SystemPrompt,
		PermissionMode: r.PermissionMode,
		ExtraArgs:      extraArgs,
		CreatedBy:      r.CreatedBy,
		CreatedAt:      r.CreatedAt,
		UpdatedAt:      r.UpdatedAt,
	}, nil
}

type validatedFields struct {
	name           string
	bindingMode    string
	workerID       *int64
	cliType        string
	nodeLabelsJSON []byte
	skillKeys      []string
	permissionMode string
	extraArgsJSON  []byte
}

func validateFields(
	name, bindingMode string,
	workerID *int64,
	cliType string,
	skillKeys []string,
	permissionMode string,
	extraArgs []string,
) (validatedFields, error) {
	n := strings.TrimSpace(name)
	if n == "" || utf8.RuneCountInString(n) > 128 {
		return validatedFields{}, errors.New("name is required and must be <= 128 chars")
	}

	bm := strings.TrimSpace(bindingMode)
	if bm == "" {
		bm = "pinned"
	}
	if bm != "pinned" {
		return validatedFields{}, fmt.Errorf("only 'pinned' binding_mode is supported, got %q", bm)
	}
	if workerID == nil || *workerID <= 0 {
		return validatedFields{}, errors.New("worker_id is required")
	}

	ct := strings.TrimSpace(cliType)
	if !cliTypePattern.MatchString(ct) {
		return validatedFields{}, fmt.Errorf("invalid cli_type: %q", ct)
	}

	pm := strings.TrimSpace(permissionMode)
	if pm == "" {
		pm = "write_paths"
	}
	switch pm {
	case "readonly", "write_paths", "full_auto":
	default:
		return validatedFields{}, fmt.Errorf("permission_mode must be 'readonly', 'write_paths', or 'full_auto', got %q", pm)
	}

	labelsJSON := []byte("[]")
	cleanArgs := make([]string, 0, len(extraArgs))
	for _, a := range extraArgs {
		if trimmed := strings.TrimSpace(a); trimmed != "" {
			cleanArgs = append(cleanArgs, trimmed)
		}
	}
	argsJSON, _ := json.Marshal(cleanArgs)

	return validatedFields{
		name:           n,
		bindingMode:    bm,
		workerID:       workerID,
		cliType:        ct,
		nodeLabelsJSON: labelsJSON,
		skillKeys:      normalizeUniqueStrings(skillKeys),
		permissionMode: pm,
		extraArgsJSON:  argsJSON,
	}, nil
}

func ensureWorkerHasCLI(ctx context.Context, workerID int64, cliType string, requireLiveCLI bool) error {
	w, err := dal.Get().GetWorkerByID(ctx, workerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcode.InvalidParam(fmt.Sprintf("worker_id %d not found", workerID))
		}
		return fmt.Errorf("lookup worker %d: %w", workerID, err)
	}
	if w.Revoked {
		return errcode.InvalidParam(fmt.Sprintf("worker %q (id=%d) is revoked", w.Name, w.ID))
	}
	if !requireLiveCLI {
		return nil
	}
	var runtimes []discovery.RuntimeInfo
	if len(w.Runtimes) > 0 {
		_ = json.Unmarshal(w.Runtimes, &runtimes)
	}
	for _, rt := range runtimes {
		if strings.TrimSpace(rt.CLIType) == cliType && rt.Available {
			return nil
		}
	}
	return errcode.InvalidParam(fmt.Sprintf("cli_type %q is not available on worker %q (id=%d)", cliType, w.Name, w.ID))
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

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}
