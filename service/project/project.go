package project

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
	workersvc "github.com/richard667/forgeflow/service/worker"
	"github.com/richard667/forgeflow/utils"
)

const (
	pgUniqueViolCode  = "23505"
	defaultSpecDir    = "docs/specs"
	defaultWSMode     = "git_worktree"
	maxSpecWriteBytes = 2 << 20
)

var projectKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)

// Project 表示绑定在特定 Worker 宿主机目录上的代码仓库资产领域模型（Spec 007）。
type Project struct {
	ID                 int64
	Key                string
	Name               string
	Description        string
	WorkerID           int64
	WorkerName         string
	WorkerStatus       string
	RepoPath           string
	NormalizedRepoPath string
	DefaultBranch      string
	SpecDir            string
	WorkspaceMode      string
	InBounds           bool
	CreatedBy          string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// CreateInput 定义创建 Project 的请求参数。
type CreateInput struct {
	Key           string
	Name          string
	Description   string
	WorkerID      int64
	RepoPath      string
	DefaultBranch string
	SpecDir       string
	WorkspaceMode string
	CreatedBy     string
}

// UpdateInput 定义更新 Project 的请求参数。
type UpdateInput struct {
	ID            int64
	Name          string
	Description   string
	WorkerID      int64
	RepoPath      string
	DefaultBranch string
	SpecDir       string
	WorkspaceMode string
}

// ListFilter 定义查询 Project 列表的可选过滤条件。
type ListFilter struct {
	WorkerID *int64
	Keyword  string
}

// ListResult 定义全量 Project 列表结果。
type ListResult struct {
	Items []Project
	Total int
}

// SpecFileItem 描述仓库 Spec 目录中的单个 Markdown 文件条目。
type SpecFileItem struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	UpdatedAt string `json:"updated_at"`
}

// SpecListResult 描述列举 Spec 文档结果。
type SpecListResult struct {
	SpecDir string         `json:"spec_dir"`
	Items   []SpecFileItem `json:"items"`
}

// SpecFileContent 描述读取的 Spec 文档内容。
type SpecFileContent struct {
	Content string
	Bytes   int
}

// WriteSpecInput 定义经 Worker 原子写入 Spec 文档的入参。
type WriteSpecInput struct {
	Path    string
	Content string
	SpecDir string
}

// WriteSpecResult 描述写入 Spec 文档的结果。
type WriteSpecResult struct {
	RelativePath string `json:"relative_path"`
	BytesWritten int    `json:"bytes_written"`
}

// GitInfoResult 描述经 Worker 探测的项目 Git 状态（Spec 007 B7）。
type GitInfoResult struct {
	IsGitRepo     bool     `json:"is_git_repo"`
	Detached      bool     `json:"detached"`
	CurrentBranch string   `json:"current_branch"`
	Branches      []string `json:"branches"`
	IsClean       bool     `json:"is_clean"`
	HeadCommit    string   `json:"head_commit"`
}

// ProjectService 定义 Project 代码仓库管理与 Worker 代理访问领域服务接口。
type ProjectService interface {
	Create(ctx context.Context, in CreateInput) (Project, error)
	GetByID(ctx context.Context, id int64) (Project, error)
	List(ctx context.Context, filter ListFilter) (ListResult, error)
	Update(ctx context.Context, in UpdateInput) (Project, error)
	Delete(ctx context.Context, id int64) error

	ListSpecs(ctx context.Context, projectID int64, specDirOverride string) (SpecListResult, error)
	ReadSpec(ctx context.Context, projectID int64, relPath, specDirOverride string) (SpecFileContent, error)
	WriteSpec(ctx context.Context, projectID int64, in WriteSpecInput) (WriteSpecResult, error)
	GitInfo(ctx context.Context, projectID int64) (GitInfoResult, error)
}

type projectService struct {
	workerSvc workersvc.WorkerService
}

// NewProjectService 构造 Project 领域服务（通过注入 WorkerService 经 control 通道访问本地/远程代码仓库）。
func NewProjectService(workerSvc workersvc.WorkerService) ProjectService {
	return &projectService{workerSvc: workerSvc}
}

// Create 创建 Project 资产：经目标 Worker fs_resolve_repo 校验目录真实存在且位于 allowed_roots 内（Spec 007 B1/E1/E3/E4）。
func (s *projectService) Create(ctx context.Context, in CreateInput) (Project, error) {
	key := strings.TrimSpace(in.Key)
	if key == "" {
		key = utils.GenerateRandomKey("proj")
	}
	if !projectKeyPattern.MatchString(key) {
		return Project{}, errcode.InvalidParam("key must be 2-64 chars of letters, digits, '-' or '_'")
	}
	vf, err := validateProjectFields(in.Name, in.WorkerID, in.RepoPath, in.DefaultBranch, in.SpecDir, in.WorkspaceMode)
	if err != nil {
		return Project{}, errcode.InvalidParam(err.Error())
	}

	normalizedRepoPath, err := s.resolveRepoOnWorker(ctx, vf.workerID, vf.repoPath, nil)
	if err != nil {
		return Project{}, err
	}

	row, err := dal.Get().CreateProject(ctx, gen.CreateProjectParams{
		Key:                key,
		Name:               vf.name,
		Description:        strings.TrimSpace(in.Description),
		WorkerID:           vf.workerID,
		RepoPath:           vf.repoPath,
		NormalizedRepoPath: normalizedRepoPath,
		DefaultBranch:      vf.defaultBranch,
		SpecDir:            vf.specDir,
		WorkspaceMode:      vf.workspaceMode,
		CreatedBy:          in.CreatedBy,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Project{}, errcode.Conflict("project key or (worker_id, normalized_repo_path) already exists")
		}
		return Project{}, fmt.Errorf("create project: %w", err)
	}
	return s.hydrateProject(ctx, row)
}

// GetByID 按 ID 查询单个 Project 完整信息（Spec 007 B2）。
func (s *projectService) GetByID(ctx context.Context, id int64) (Project, error) {
	if id <= 0 {
		return Project{}, errcode.InvalidParam("invalid project id")
	}
	row, err := dal.Get().GetProjectByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, errcode.NotFound("project not found")
		}
		return Project{}, fmt.Errorf("get project %d: %w", id, err)
	}
	return s.hydrateProject(ctx, row)
}

// List 按 (created_at DESC, id DESC) 查询全部匹配 Project 并实时计算 in_bounds（Spec 007 B2）。
func (s *projectService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	qb := psql.Select(
		"id", "key", "name", "description", "worker_id", "repo_path", "normalized_repo_path",
		"default_branch", "spec_dir", "workspace_mode", "created_by", "created_at", "updated_at",
	).From("projects")

	if filter.WorkerID != nil {
		qb = qb.Where(sq.Eq{"worker_id": *filter.WorkerID})
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		pattern := "%" + kw + "%"
		qb = qb.Where(sq.Or{
			sq.ILike{"key": pattern},
			sq.ILike{"name": pattern},
			sq.ILike{"description": pattern},
			sq.ILike{"repo_path": pattern},
		})
	}
	qb = qb.OrderBy("created_at DESC", "id DESC")

	querySQL, args, err := qb.ToSql()
	if err != nil {
		return ListResult{}, fmt.Errorf("build list projects sql: %w", err)
	}
	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("query projects: %w", err)
	}
	defer rows.Close()

	rawRows := make([]gen.Project, 0)
	workerIDSet := make(map[int64]struct{})
	for rows.Next() {
		var r gen.Project
		if err := rows.Scan(
			&r.ID, &r.Key, &r.Name, &r.Description, &r.WorkerID, &r.RepoPath, &r.NormalizedRepoPath,
			&r.DefaultBranch, &r.SpecDir, &r.WorkspaceMode, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan project row: %w", err)
		}
		rawRows = append(rawRows, r)
		workerIDSet[r.WorkerID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate project rows: %w", err)
	}
	if len(rawRows) == 0 {
		return ListResult{Items: []Project{}, Total: 0}, nil
	}

	// 批量查询关联 Worker，消除 N+1
	workersByID := make(map[int64]workersvc.Worker, len(workerIDSet))
	wRes, wErr := s.workerSvc.List(ctx, workersvc.ListFilter{})
	if wErr == nil {
		for _, w := range wRes.Items {
			workersByID[w.ID] = w
		}
	}

	items := make([]Project, 0, len(rawRows))
	for _, r := range rawRows {
		items = append(items, toDomainProject(r, workersByID[r.WorkerID]))
	}
	return ListResult{Items: items, Total: len(items)}, nil
}

// Update 更新 Project 配置；当变更 worker_id 或 repo_path 时重新经目标 Worker fs_resolve_repo 校验（Spec 007 B3）。
func (s *projectService) Update(ctx context.Context, in UpdateInput) (Project, error) {
	if in.ID <= 0 {
		return Project{}, errcode.InvalidParam("invalid project id")
	}
	vf, err := validateProjectFields(in.Name, in.WorkerID, in.RepoPath, in.DefaultBranch, in.SpecDir, in.WorkspaceMode)
	if err != nil {
		return Project{}, errcode.InvalidParam(err.Error())
	}

	existing, err := dal.Get().GetProjectByID(ctx, in.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, errcode.NotFound("project not found")
		}
		return Project{}, fmt.Errorf("get existing project %d: %w", in.ID, err)
	}

	normalizedRepoPath := existing.NormalizedRepoPath
	if existing.WorkerID != vf.workerID || existing.RepoPath != vf.repoPath {
		resolved, rErr := s.resolveRepoOnWorker(ctx, vf.workerID, vf.repoPath, &in.ID)
		if rErr != nil {
			return Project{}, rErr
		}
		normalizedRepoPath = resolved
	}

	row, err := dal.Get().UpdateProject(ctx, gen.UpdateProjectParams{
		ID:                 in.ID,
		Name:               vf.name,
		Description:        strings.TrimSpace(in.Description),
		WorkerID:           vf.workerID,
		RepoPath:           vf.repoPath,
		NormalizedRepoPath: normalizedRepoPath,
		DefaultBranch:      vf.defaultBranch,
		SpecDir:            vf.specDir,
		WorkspaceMode:      vf.workspaceMode,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, errcode.NotFound("project not found")
		}
		if isUniqueViolation(err) {
			return Project{}, errcode.Conflict("another project already binds this (worker_id, normalized_repo_path)")
		}
		return Project{}, fmt.Errorf("update project %d: %w", in.ID, err)
	}
	return s.hydrateProject(ctx, row)
}

// Delete 删除 Project；若存在活跃 Run、活跃 assistant_turn 或项目在途控制任务返回 409，否则同步解绑关联小助手会话（Spec 007 I4/B3/E3）。
func (s *projectService) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return errcode.InvalidParam("invalid project id")
	}
	return dal.WithTx(ctx, func(q gen.Querier) error {
		if _, err := q.GetProjectByIDForUpdate(ctx, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcode.NotFound("project not found")
			}
			return fmt.Errorf("lock project %d: %w", id, err)
		}
		activeRuns, err := q.CountActiveProjectRuns(ctx, &id)
		if err != nil {
			return fmt.Errorf("count active project runs: %w", err)
		}
		if activeRuns > 0 {
			return errcode.Conflict("project has active workflow runs; wait for completion or cancel them before deleting")
		}
		activeCtrl, err := q.CountActiveProjectControlTasks(ctx, &id)
		if err != nil {
			return fmt.Errorf("count active project control tasks: %w", err)
		}
		if activeCtrl > 0 {
			return errcode.Conflict("project has active assistant turns or control tasks in progress")
		}
		if err := q.ClearAssistantSessionsByProjectID(ctx, &id); err != nil {
			return fmt.Errorf("clear assistant sessions for project %d: %w", id, err)
		}
		affected, err := q.DeleteProject(ctx, id)
		if err != nil {
			return fmt.Errorf("delete project %d: %w", id, err)
		}
		if affected == 0 {
			return errcode.NotFound("project not found")
		}
		return nil
	})
}

// ListSpecs 经目标 Project 所属 Worker 的 control 通道递归列举 .md Spec 文件（Spec 007 B4）。
func (s *projectService) ListSpecs(ctx context.Context, projectID int64, specDirOverride string) (SpecListResult, error) {
	proj, err := s.loadAndVerifyInBounds(ctx, projectID)
	if err != nil {
		return SpecListResult{}, err
	}
	specDir, err := resolveEffectiveSpecDir(proj.SpecDir, specDirOverride)
	if err != nil {
		return SpecListResult{}, err
	}

	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  proj.WorkerID,
		ProjectID: &proj.ID,
		Kind:      workersvc.ControlKindFSListSpecs,
		Payload: map[string]any{
			"normalized_repo_path": proj.NormalizedRepoPath,
			"spec_dir":             specDir,
		},
	})
	if err != nil {
		return SpecListResult{}, err
	}
	if comp.Status != "succeeded" {
		return SpecListResult{}, mapControlTaskFailure(comp)
	}
	var parsed struct {
		Items []SpecFileItem `json:"items"`
	}
	if len(comp.Result) > 0 {
		if err := json.Unmarshal(comp.Result, &parsed); err != nil {
			return SpecListResult{}, fmt.Errorf("decode fs_list_specs result: %w", err)
		}
	}
	if parsed.Items == nil {
		parsed.Items = make([]SpecFileItem, 0)
	}
	return SpecListResult{
		SpecDir: specDir,
		Items:   parsed.Items,
	}, nil
}

// ReadSpec 经目标 Project 所属 Worker 安全读取单个 Spec Markdown 文件（Spec 007 B5）。
func (s *projectService) ReadSpec(ctx context.Context, projectID int64, relPath, specDirOverride string) (SpecFileContent, error) {
	proj, err := s.loadAndVerifyInBounds(ctx, projectID)
	if err != nil {
		return SpecFileContent{}, err
	}
	specDir, err := resolveEffectiveSpecDir(proj.SpecDir, specDirOverride)
	if err != nil {
		return SpecFileContent{}, err
	}
	cleanPath, err := utils.ValidateSafeMarkdownRelPath(relPath)
	if err != nil {
		return SpecFileContent{}, errcode.InvalidParam(err.Error())
	}

	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  proj.WorkerID,
		ProjectID: &proj.ID,
		Kind:      workersvc.ControlKindFSReadSpec,
		Payload: map[string]any{
			"normalized_repo_path": proj.NormalizedRepoPath,
			"spec_dir":             specDir,
			"path":                 cleanPath,
		},
	})
	if err != nil {
		return SpecFileContent{}, err
	}
	if comp.Status != "succeeded" {
		return SpecFileContent{}, mapControlTaskFailure(comp)
	}
	var parsed struct {
		Content string `json:"content"`
		Bytes   int    `json:"bytes"`
	}
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return SpecFileContent{}, fmt.Errorf("decode fs_read_spec result: %w", err)
	}
	return SpecFileContent{Content: parsed.Content, Bytes: parsed.Bytes}, nil
}

// WriteSpec 经目标 Project 所属 Worker 原子覆盖写入 Spec Markdown 文件（Spec 007 B6）。
func (s *projectService) WriteSpec(ctx context.Context, projectID int64, in WriteSpecInput) (WriteSpecResult, error) {
	if len(in.Content) > maxSpecWriteBytes {
		return WriteSpecResult{}, errcode.PayloadTooLarge("spec content exceeds 2 MiB limit")
	}
	proj, err := s.loadAndVerifyInBounds(ctx, projectID)
	if err != nil {
		return WriteSpecResult{}, err
	}
	specDir, err := resolveEffectiveSpecDir(proj.SpecDir, in.SpecDir)
	if err != nil {
		return WriteSpecResult{}, err
	}
	cleanPath, err := utils.ValidateSafeMarkdownRelPath(in.Path)
	if err != nil {
		return WriteSpecResult{}, errcode.InvalidParam(err.Error())
	}

	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  proj.WorkerID,
		ProjectID: &proj.ID,
		Kind:      workersvc.ControlKindFSWriteSpec,
		Payload: map[string]any{
			"normalized_repo_path": proj.NormalizedRepoPath,
			"spec_dir":             specDir,
			"path":                 cleanPath,
			"content":              in.Content,
		},
	})
	if err != nil {
		return WriteSpecResult{}, err
	}
	if comp.Status != "succeeded" {
		return WriteSpecResult{}, mapControlTaskFailure(comp)
	}
	var parsed WriteSpecResult
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return WriteSpecResult{}, fmt.Errorf("decode fs_write_spec result: %w", err)
	}
	return parsed, nil
}

// GitInfo 经目标 Project 所属 Worker 查询仓库 Git 状态与分支列表（Spec 007 B7）。
func (s *projectService) GitInfo(ctx context.Context, projectID int64) (GitInfoResult, error) {
	proj, err := s.loadAndVerifyInBounds(ctx, projectID)
	if err != nil {
		return GitInfoResult{}, err
	}
	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  proj.WorkerID,
		ProjectID: &proj.ID,
		Kind:      workersvc.ControlKindGitInfo,
		Payload: map[string]any{
			"normalized_repo_path": proj.NormalizedRepoPath,
		},
	})
	if err != nil {
		return GitInfoResult{}, err
	}
	if comp.Status != "succeeded" {
		return GitInfoResult{}, mapControlTaskFailure(comp)
	}
	var parsed GitInfoResult
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return GitInfoResult{}, fmt.Errorf("decode git_info result: %w", err)
	}
	if parsed.Branches == nil {
		parsed.Branches = make([]string, 0)
	}
	return parsed, nil
}

func (s *projectService) resolveRepoOnWorker(ctx context.Context, workerID int64, repoPath string, projectID *int64) (string, error) {
	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  workerID,
		ProjectID: projectID,
		Kind:      workersvc.ControlKindFSResolveRepo,
		Payload: map[string]any{
			"repo_path": repoPath,
		},
	})
	if err != nil {
		return "", err
	}
	if comp.Status != "succeeded" {
		return "", mapControlTaskFailure(comp)
	}
	var parsed struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		InAllowedRoots     bool   `json:"in_allowed_roots"`
		ExistsDir          bool   `json:"exists_dir"`
	}
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return "", fmt.Errorf("decode fs_resolve_repo result: %w", err)
	}
	if !parsed.ExistsDir {
		return "", errcode.InvalidParam(fmt.Sprintf("repo_path %q does not exist or is not a directory on target worker", repoPath))
	}
	if !parsed.InAllowedRoots {
		return "", errcode.InvalidParam(fmt.Sprintf("repo_path %q is outside target worker allowed_roots", repoPath))
	}
	normPath, err := utils.ValidateCanonicalNonRootPOSIXDir(parsed.NormalizedRepoPath)
	if err != nil {
		return "", errcode.InvalidParam("worker returned invalid normalized_repo_path: " + err.Error())
	}
	return normPath, nil
}

func (s *projectService) loadAndVerifyInBounds(ctx context.Context, projectID int64) (Project, error) {
	proj, err := s.GetByID(ctx, projectID)
	if err != nil {
		return Project{}, err
	}
	w, err := s.workerSvc.GetByID(ctx, proj.WorkerID)
	if err != nil {
		return Project{}, err
	}
	if w.Revoked {
		return Project{}, errcode.InvalidParam(fmt.Sprintf("project worker %q is revoked", w.Name))
	}
	if !utils.IsPathWithinAnyRoot(proj.NormalizedRepoPath, w.AllowedRoots) {
		return Project{}, errcode.InvalidParam(fmt.Sprintf("project repo_path %q is outside worker %q allowed_roots", proj.NormalizedRepoPath, w.Name))
	}
	if w.Status == "offline" {
		return Project{}, errcode.ServiceUnavailable(fmt.Sprintf("project worker %q is offline", w.Name), nil)
	}
	return proj, nil
}

func (s *projectService) hydrateProject(ctx context.Context, row gen.Project) (Project, error) {
	w, err := s.workerSvc.GetByID(ctx, row.WorkerID)
	if err != nil {
		return toDomainProject(row, workersvc.Worker{}), nil
	}
	return toDomainProject(row, w), nil
}

func toDomainProject(r gen.Project, w workersvc.Worker) Project {
	inBounds := false
	if w.ID > 0 && !w.Revoked {
		inBounds = utils.IsPathWithinAnyRoot(r.NormalizedRepoPath, w.AllowedRoots)
	}
	return Project{
		ID:                 r.ID,
		Key:                r.Key,
		Name:               r.Name,
		Description:        r.Description,
		WorkerID:           r.WorkerID,
		WorkerName:         w.Name,
		WorkerStatus:       w.Status,
		RepoPath:           r.RepoPath,
		NormalizedRepoPath: r.NormalizedRepoPath,
		DefaultBranch:      r.DefaultBranch,
		SpecDir:            r.SpecDir,
		WorkspaceMode:      r.WorkspaceMode,
		InBounds:           inBounds,
		CreatedBy:          r.CreatedBy,
		CreatedAt:          r.CreatedAt,
		UpdatedAt:          r.UpdatedAt,
	}
}

type validatedProjectFields struct {
	name          string
	workerID      int64
	repoPath      string
	defaultBranch string
	specDir       string
	workspaceMode string
}

func validateProjectFields(name string, workerID int64, repoPath, defaultBranch, specDir, workspaceMode string) (validatedProjectFields, error) {
	n := strings.TrimSpace(name)
	if n == "" || utf8.RuneCountInString(n) > 128 {
		return validatedProjectFields{}, errors.New("name is required and must be <= 128 chars")
	}
	if workerID <= 0 {
		return validatedProjectFields{}, errors.New("worker_id is required and must be positive")
	}
	cleanRepo, err := utils.ValidateCanonicalNonRootPOSIXDir(repoPath)
	if err != nil {
		return validatedProjectFields{}, fmt.Errorf("invalid repo_path: %w", err)
	}
	branch := strings.TrimSpace(defaultBranch)
	if err := utils.ValidateGitRefName(branch); err != nil {
		return validatedProjectFields{}, err
	}
	sd := strings.TrimSpace(specDir)
	if sd == "" {
		sd = defaultSpecDir
	}
	cleanSD, err := utils.ValidateSafeRelativeDir(sd)
	if err != nil {
		return validatedProjectFields{}, fmt.Errorf("invalid spec_dir: %w", err)
	}
	wm := strings.TrimSpace(workspaceMode)
	if wm == "" {
		wm = defaultWSMode
	}
	switch wm {
	case "git_worktree", "isolated_copy", "in_place":
	default:
		return validatedProjectFields{}, fmt.Errorf("workspace_mode must be 'git_worktree', 'isolated_copy', or 'in_place', got %q", wm)
	}
	return validatedProjectFields{
		name:          n,
		workerID:      workerID,
		repoPath:      cleanRepo,
		defaultBranch: branch,
		specDir:       cleanSD,
		workspaceMode: wm,
	}, nil
}

func resolveEffectiveSpecDir(projectSpecDir, override string) (string, error) {
	base, err := utils.ValidateSafeRelativeDir(projectSpecDir)
	if err != nil {
		return "", errcode.InvalidParam("invalid project spec_dir: " + err.Error())
	}
	if strings.TrimSpace(override) == "" {
		return base, nil
	}
	sub, err := utils.ValidateSafeRelativeDir(override)
	if err != nil {
		return "", errcode.InvalidParam("invalid spec_dir: " + err.Error())
	}
	if !utils.IsRelDirWithin(sub, base) {
		return "", errcode.InvalidParam(fmt.Sprintf("spec_dir %q must be within project spec_dir %q", sub, base))
	}
	return sub, nil
}

func mapControlTaskFailure(comp workersvc.ControlTaskCompletion) error {
	var parsed struct {
		ErrorCode string `json:"error_code"`
		Message   string `json:"message"`
	}
	if len(comp.Result) > 0 {
		_ = json.Unmarshal(comp.Result, &parsed)
	}
	msg := strings.TrimSpace(parsed.Message)
	if msg == "" {
		msg = strings.TrimSpace(comp.ErrorMessage)
	}
	if msg == "" {
		msg = "worker control operation failed"
	}
	switch parsed.ErrorCode {
	case "invalid_param":
		return errcode.InvalidParam(msg)
	case "not_found":
		return errcode.NotFound(msg)
	case "payload_too_large":
		return errcode.PayloadTooLarge(msg)
	case "conflict":
		return errcode.Conflict(msg)
	default:
		return fmt.Errorf("worker control task failed: %s", msg)
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}
