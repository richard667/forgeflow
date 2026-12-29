package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/service/ir"
	workersvc "github.com/richard667/forgeflow/service/worker"
	wfsvc "github.com/richard667/forgeflow/service/workflow"
	"github.com/richard667/forgeflow/utils"
	"go.uber.org/zap"
)

// CreateRunInput 定义触发工作流执行实例的输入参数（Spec 002 B4）。
type CreateRunInput struct {
	WorkflowID        int64
	ProjectID         *int64
	SpecPath          string
	BaseBranch        string
	WorkspaceMode     string
	TriggerType       consts.TriggerType
	TriggeredBy       string
	TriggeredByUserID *int64
	Params            map[string]any
	ExpectedVersion   *int32
}

// StepRunDetail 表示单个步骤实例的领域模型（Spec 002 B7）。
type StepRunDetail struct {
	StepKey          string         `json:"step_key"`
	Type             string         `json:"type"`
	Status           string         `json:"status"`
	Revision         int32          `json:"revision"`
	Attempt          int32          `json:"attempt"`
	BaseCommit       string         `json:"base_commit,omitempty"`
	CommitSHA        string         `json:"commit_sha,omitempty"`
	ExitCode         *int32         `json:"exit_code,omitempty"`
	Outputs          map[string]any `json:"outputs"`
	ErrorMessage     *string        `json:"error_message,omitempty"`
	ShowGitDiff      bool           `json:"show_git_diff"`
	ReviewFiles      []string       `json:"review_files"`
	ApprovedByUserID *int64         `json:"approved_by_user_id,omitempty"`
	ApprovedBy       string         `json:"approved_by,omitempty"`
	ApprovalComment  string         `json:"approval_comment,omitempty"`
	StartedAt        *time.Time     `json:"started_at,omitempty"`
	FinishedAt       *time.Time     `json:"finished_at,omitempty"`
}

// RunDetail 表示执行实例完整详情的领域模型（Spec 002 B7）。
type RunDetail struct {
	ID                 int64           `json:"id"`
	WorkflowID         int64           `json:"workflow_id"`
	WorkflowVersion    int32           `json:"workflow_version"`
	Status             string          `json:"status"`
	ProjectID          *int64          `json:"project_id,omitempty"`
	ProjectKey         string          `json:"project_key"`
	ProjectName        string          `json:"project_name"`
	SpecPath           string          `json:"spec_path,omitempty"`
	WorkspaceMode      string          `json:"workspace_mode"`
	BranchName         string          `json:"branch_name,omitempty"`
	BaseBranch         string          `json:"base_branch,omitempty"`
	BaseCommit         string          `json:"base_commit,omitempty"`
	HeadCommit         string          `json:"head_commit,omitempty"`
	DeliveryStatus     string          `json:"delivery_status"`
	MergedTargetBranch string          `json:"merged_target_branch,omitempty"`
	MergeCommitSHA     string          `json:"merge_commit_sha,omitempty"`
	MergedAt           *time.Time      `json:"merged_at,omitempty"`
	MergedBy           string          `json:"merged_by,omitempty"`
	DiffStat           string          `json:"diff_stat,omitempty"`
	TriggerType        string          `json:"trigger_type"`
	TriggeredByUserID  *int64          `json:"triggered_by_user_id,omitempty"`
	TriggeredBy        string          `json:"triggered_by"`
	Params             map[string]any  `json:"params"`
	Outputs            map[string]any  `json:"outputs"`
	DefinitionSnapshot json.RawMessage `json:"definition_snapshot,omitempty"`
	ErrorMessage       *string         `json:"error_message,omitempty"`
	StartedAt          *time.Time      `json:"started_at,omitempty"`
	FinishedAt         *time.Time      `json:"finished_at,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	Steps              []StepRunDetail `json:"steps"`
}

// StepLogsDetail 表示步骤执行日志与产物清单（Spec 002 B8）。
type StepLogsDetail struct {
	RunID        int64          `json:"run_id"`
	StepKey      string         `json:"step_key"`
	Revision     int32          `json:"revision"`
	Attempt      int32          `json:"attempt"`
	Status       string         `json:"status"`
	Stdout       string         `json:"stdout"`
	Stderr       string         `json:"stderr"`
	ExitCode     *int32         `json:"exit_code,omitempty"`
	Artifacts    []string       `json:"artifacts"`
	Outputs      map[string]any `json:"outputs"`
	ErrorMessage *string        `json:"error_message,omitempty"`
	StartedAt    *time.Time     `json:"started_at,omitempty"`
	FinishedAt   *time.Time     `json:"finished_at,omitempty"`
}

// StepEventDetail 表示单条结构化步骤观测事件（Spec 002 B8）。
type StepEventDetail struct {
	Seq       int64           `json:"seq"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// StepEventsResult 表示步骤结构化事件增量查询结果（Spec 002 B8）。
type StepEventsResult struct {
	RunID    int64             `json:"run_id"`
	StepKey  string            `json:"step_key"`
	Revision int32             `json:"revision"`
	Attempt  int32             `json:"attempt"`
	Items    []StepEventDetail `json:"items"`
}

// WorkerStepEventInput 表示 Worker 上报的单条步骤事件。
type WorkerStepEventInput struct {
	Seq       int64           `json:"seq"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

// ArtifactContent 表示产物文件的读取结果。
type ArtifactContent struct {
	ContentType string
	Data        []byte
}

// ArtifactRefEntry 记录按次隔离版本目录中的单个已生效产物指针（RFC 003 G6 / Spec 002 I5）。
type ArtifactRefEntry struct {
	StoredRel string `json:"stored_rel"`
	StepKey   string `json:"step_key"`
}

// StepExecutor 抽象单个节点类型的执行器。
type StepExecutor interface {
	Execute(ctx context.Context, execCtx *StepExecContext) StepExecResult
}

// StepExecContext 封装步骤执行所需的全部上下文。
type StepExecContext struct {
	RunID              int64
	StepRunID          int64
	Step               *ir.StepDef
	Def                *ir.Definition
	RunVars            ir.RunVars
	Params             map[string]any
	StepOutputs        map[string]map[string]any
	WorkspaceDir       string
	WorkspaceMode      string
	BranchName         string
	BaseCommit         string
	ExpectedHeadCommit string
	SpecPath           string
	RetryFeedback      string
	WorkerID           *int64
	Revision           int32
	Attempt            int32
	ArtifactRefs       map[string]ArtifactRefEntry
	DispatchTask       DispatchWorkerTaskFunc
}

// StepExecResult 封装步骤执行结果。
type StepExecResult struct {
	Status         consts.StepStatus
	Stdout         string
	Stderr         string
	ExitCode       *int32
	Artifacts      []string
	Outputs        map[string]any
	ErrorMessage   string
	StepBaseCommit string
	CommitSHA      string
	HeadCommit     string
	DiffStat       string
	DiffPatch      string
	SpecCommitted  bool
}

// RunListFilter 定义运行历史查询的可选过滤与统一服务端页码分页条件（RFC 004 / Spec 002 B13）。
type RunListFilter struct {
	WorkflowID  *int64
	ProjectID   *int64
	SpecPath    string
	Status      *consts.RunStatus
	TriggeredBy string
	Keyword     string
	Page        int
	PageSize    int
}

// RunSummary 表示运行历史列表中的单条摘要记录（含 Project 不可变快照与交付状态）。
type RunSummary struct {
	ID              int64      `json:"id"`
	WorkflowID      int64      `json:"workflow_id"`
	WorkflowKey     string     `json:"workflow_key"`
	WorkflowName    string     `json:"workflow_name"`
	WorkflowVersion int32      `json:"workflow_version"`
	ProjectID       *int64     `json:"project_id,omitempty"`
	ProjectKey      string     `json:"project_key"`
	ProjectName     string     `json:"project_name"`
	SpecPath        string     `json:"spec_path,omitempty"`
	WorkspaceMode   string     `json:"workspace_mode"`
	BranchName      string     `json:"branch_name,omitempty"`
	DeliveryStatus  string     `json:"delivery_status"`
	Status          string     `json:"status"`
	TriggerType     string     `json:"trigger_type"`
	TriggeredBy     string     `json:"triggered_by"`
	ErrorMessage    *string    `json:"error_message,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	FinishedAt      *time.Time `json:"finished_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

// RunListResult 表示运行历史统一服务端页码分页列表结果（Spec 002 B13）。
type RunListResult struct {
	Items    []RunSummary `json:"items"`
	Total    int          `json:"total"`
	Page     int          `json:"page"`
	PageSize int          `json:"page_size"`
}

// ApproveStepInput 定义人工审批输入参数（支持 approve / reject / retry，Spec 002 B11）。
type ApproveStepInput struct {
	RunID            int64
	StepKey          string
	Decision         string
	Comment          string
	ApprovedByUserID *int64
	ApprovedBy       string
}

// RunService 定义工作流执行实例与 Git 交付闭环领域服务接口。
type RunService interface {
	CreateRun(ctx context.Context, in CreateRunInput) (RunDetail, error)
	ListRuns(ctx context.Context, filter RunListFilter) (RunListResult, error)
	GetRun(ctx context.Context, runID int64) (RunDetail, error)
	GetStepLogs(ctx context.Context, runID int64, stepKey string, revision, attempt *int32) (StepLogsDetail, error)
	GetStepEvents(ctx context.Context, runID int64, stepKey string, revision, attempt *int32, afterSeq int64) (StepEventsResult, error)
	ReadArtifact(ctx context.Context, runID int64, relPath string) (ArtifactContent, error)
	ApproveStep(ctx context.Context, in ApproveStepInput) (StepRunDetail, error)
	CancelRun(ctx context.Context, runID int64) (RunDetail, error)

	// Spec 002 B15 Git Worktree 分支交付闭环接口。
	GetRunDiff(ctx context.Context, runID int64) (RunDiffResult, error)
	PushRunBranch(ctx context.Context, runID int64, in PushRunInput) (PushRunResult, error)
	MergeRunBranch(ctx context.Context, runID int64, in MergeRunInput) (MergeRunResult, error)
	DiscardRunBranch(ctx context.Context, runID int64) (DiscardRunResult, error)

	// Spec 002 B14 Worker 步骤任务协议方法。
	PollWorkerTask(ctx context.Context, workerID int64, timeoutSec int) (*WorkerTaskDTO, error)
	AppendWorkerTaskLogs(ctx context.Context, workerID, taskID int64, stdout, stderr string) error
	AppendWorkerTaskEvents(ctx context.Context, workerID, taskID int64, events []WorkerStepEventInput) error
	GetWorkerTaskStatus(ctx context.Context, workerID, taskID int64, leaseID string) (string, error)
	CompleteWorkerTask(ctx context.Context, workerID, taskID int64, comp WorkerTaskCompletion) error
	ReapExpiredStepTaskLeases(ctx context.Context) (int, error)

	// 生命周期管理（服务启动恢复、就绪校验与优雅关闭）。
	RecoverOnStartup(ctx context.Context) error
	EnsureRecovered(ctx context.Context) error
	Shutdown(ctx context.Context)
}

type stepFlight struct {
	revision int32
	cancel   context.CancelFunc
}

type runController struct {
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	inFlight map[string]stepFlight
}

type runService struct {
	workerSvc workersvc.WorkerService

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup

	ctrlMu      sync.Mutex
	controllers map[int64]*runController

	workerMu     sync.Mutex
	workerNotify map[int64]chan struct{}
	taskWaiters  map[int64]chan WorkerTaskCompletion

	recoverMu sync.Mutex
	recovered atomic.Bool

	executors map[string]StepExecutor
}

// NewRunService 构造工作流执行引擎领域服务（依赖 WorkerService 经 control 通道执行 Git/重置控制任务）。
func NewRunService(workerSvc workersvc.WorkerService) RunService {
	baseCtx, baseCancel := context.WithCancel(context.Background())
	svc := &runService{
		workerSvc:    workerSvc,
		baseCtx:      baseCtx,
		baseCancel:   baseCancel,
		controllers:  make(map[int64]*runController),
		workerNotify: make(map[int64]chan struct{}),
		taskWaiters:  make(map[int64]chan WorkerTaskCompletion),
		executors:    make(map[string]StepExecutor),
	}
	svc.executors[consts.StepTypeCommand] = &commandExecutor{}
	svc.executors[consts.StepTypeAgent] = &agentExecutor{}
	return svc
}

// RecoverOnStartup 在服务启动时在同一事务内扫描并清理重启瞬间滞留的孤儿任务、步骤与实例（Spec 002 B5 / I4）。
func (s *runService) RecoverOnStartup(ctx context.Context) error {
	if dal.Get() == nil {
		return nil
	}
	s.recoverMu.Lock()
	defer s.recoverMu.Unlock()
	if s.recovered.Load() {
		return nil
	}
	msg := "interrupted by server restart"
	err := dal.WithTx(ctx, func(q gen.Querier) error {
		if err := q.CancelOrphanWorkerTasks(ctx); err != nil {
			return fmt.Errorf("cancel orphan worker tasks: %w", err)
		}
		if err := q.CancelOrphanWorkerControlTasks(ctx); err != nil {
			return fmt.Errorf("cancel orphan worker control tasks: %w", err)
		}
		if err := q.MarkOrphanStepRunsFailed(ctx, &msg); err != nil {
			return fmt.Errorf("mark orphan step runs failed: %w", err)
		}
		if err := q.MarkOrphanRunsFailed(ctx, &msg); err != nil {
			return fmt.Errorf("mark orphan runs failed: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.recovered.Store(true)
	return nil
}

func (s *runService) ensureRecovered(ctx context.Context) error {
	if s.recovered.Load() {
		return nil
	}
	return s.RecoverOnStartup(ctx)
}

// EnsureRecovered 供健康检查（/readyz）确认启动期孤儿清理已完成。
func (s *runService) EnsureRecovered(ctx context.Context) error {
	return s.ensureRecovered(ctx)
}

// Shutdown 取消所有活跃执行实例的上下文并等待后台调度协程退出。
func (s *runService) Shutdown(ctx context.Context) {
	s.baseCancel()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (s *runService) getOrCreateController(runID int64) *runController {
	s.ctrlMu.Lock()
	defer s.ctrlMu.Unlock()
	if ctrl, ok := s.controllers[runID]; ok {
		return ctrl
	}
	rctx, rcancel := context.WithCancel(s.baseCtx)
	ctrl := &runController{
		ctx:      rctx,
		cancel:   rcancel,
		inFlight: make(map[string]stepFlight),
	}
	s.controllers[runID] = ctrl
	return ctrl
}

func (s *runService) cancelController(runID int64) {
	s.ctrlMu.Lock()
	ctrl, ok := s.controllers[runID]
	s.ctrlMu.Unlock()
	if ok {
		ctrl.cancel()
	}
}

func (s *runService) cleanupController(runID int64) {
	s.ctrlMu.Lock()
	ctrl, ok := s.controllers[runID]
	if ok {
		ctrl.cancel()
		delete(s.controllers, runID)
	}
	s.ctrlMu.Unlock()
}

// CreateRun 对 active 纯流程模板绑定目标 Project 与可选 Spec 创建执行实例（Spec 002 B4 / E1 / E4 / E6）。
func (s *runService) CreateRun(ctx context.Context, in CreateRunInput) (RunDetail, error) {
	if in.WorkflowID <= 0 {
		return RunDetail{}, errcode.InvalidParam("invalid workflow id")
	}
	if err := s.ensureRecovered(ctx); err != nil {
		return RunDetail{}, errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}

	wf, err := dal.Get().GetWorkflowByID(ctx, in.WorkflowID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RunDetail{}, errcode.NotFound("workflow not found")
		}
		return RunDetail{}, fmt.Errorf("get workflow %d: %w", in.WorkflowID, err)
	}
	if consts.WorkflowStatus(wf.Status) != consts.WorkflowStatusActive {
		return RunDetail{}, errcode.InvalidParam("only active workflow can be triggered")
	}
	if in.ExpectedVersion != nil {
		if *in.ExpectedVersion <= 0 {
			return RunDetail{}, errcode.InvalidParam("expected_version must be positive")
		}
		if wf.Version != *in.ExpectedVersion {
			return RunDetail{}, errcode.Conflict(fmt.Sprintf("workflow version conflict: expected v%d, current is v%d", *in.ExpectedVersion, wf.Version))
		}
	}

	// 解析目标 Project（请求体优先，否则回退模板 default_project_id，两者均空返回 400）。
	var targetProjectID int64
	switch {
	case in.ProjectID != nil && *in.ProjectID > 0:
		targetProjectID = *in.ProjectID
	case in.ProjectID != nil && *in.ProjectID <= 0:
		return RunDetail{}, errcode.InvalidParam("invalid project_id")
	case wf.DefaultProjectID != nil && *wf.DefaultProjectID > 0:
		targetProjectID = *wf.DefaultProjectID
	default:
		return RunDetail{}, errcode.InvalidParam("project_id is required when workflow has no default_project_id")
	}

	proj, err := dal.Get().GetProjectByID(ctx, targetProjectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RunDetail{}, errcode.InvalidParam(fmt.Sprintf("project_id %d not found", targetProjectID))
		}
		return RunDetail{}, fmt.Errorf("get project %d: %w", targetProjectID, err)
	}

	// 校验目标 Project 所属 Worker 未吊销且 normalized_repo_path 仍在 allowed_roots 安全边界内。
	workerMeta, err := wfsvc.LookupBoundWorkerMeta(ctx, &proj.WorkerID)
	if err != nil {
		return RunDetail{}, err
	}
	if !utils.IsPathWithinAnyRoot(proj.NormalizedRepoPath, workerMeta.AllowedRoots) {
		return RunDetail{}, errcode.InvalidParam(fmt.Sprintf("project repo_path %q is outside worker %q allowed_roots", proj.NormalizedRepoPath, workerMeta.Name))
	}

	// 校验目标 Worker 满足工作流中全部 Agent 的 cli_type 与可选 pinned_worker_id，并物化锁定 Run 定义快照。
	resolvedSnapshot, def, err := wfsvc.ResolveBindingsFromDAL(ctx, &proj.WorkerID, wf.Definition)
	if err != nil {
		return RunDetail{}, err
	}

	// 校验 workspace_mode（请求体优先，否则回退 Project.workspace_mode）。
	rawWSMode := strings.TrimSpace(in.WorkspaceMode)
	if rawWSMode == "" {
		rawWSMode = proj.WorkspaceMode
	}
	wsMode, err := wfsvc.NormalizeWorkspaceMode(rawWSMode)
	if err != nil {
		return RunDetail{}, errcode.InvalidParam(err.Error())
	}

	// 校验可选 spec_path（若模板引用 ${run.spec_path} 则必填，且必须位于 Project.spec_dir 内）。
	cleanSpecPath := ""
	if strings.TrimSpace(in.SpecPath) != "" {
		sp, spErr := utils.ValidateSafeMarkdownRelPath(in.SpecPath)
		if spErr != nil {
			return RunDetail{}, errcode.InvalidParam("invalid spec_path: " + spErr.Error())
		}
		specDir := strings.TrimSpace(proj.SpecDir)
		if specDir == "" {
			specDir = "docs/specs"
		}
		parentDir := path.Dir(sp)
		if parentDir == "." || !utils.IsRelDirWithin(parentDir, specDir) {
			return RunDetail{}, errcode.InvalidParam(fmt.Sprintf("spec_path %q must reside within project spec_dir %q", sp, specDir))
		}
		cleanSpecPath = sp
	} else if ir.ReferencesRunSpecPath(def) {
		return RunDetail{}, errcode.InvalidParam("spec_path is required because workflow definition references ${run.spec_path}")
	}

	// 合并并校验所有 ${params.<k>}。
	mergedParams, err := ir.ValidateAndMergeParams(def, in.Params)
	if err != nil {
		return RunDetail{}, errcode.InvalidParam(err.Error())
	}
	paramsRaw, err := json.Marshal(mergedParams)
	if err != nil {
		return RunDetail{}, fmt.Errorf("marshal run params: %w", err)
	}

	// 解析并校验 base_branch；git_worktree 模式下经 Worker 控制任务 git_resolve_base 校验合法 Git 仓库并锁定 base_commit。
	baseBranch := strings.TrimSpace(in.BaseBranch)
	if baseBranch == "" {
		baseBranch = strings.TrimSpace(proj.DefaultBranch)
	}
	if baseBranch != "" {
		if err := utils.ValidateGitRefName(baseBranch); err != nil {
			return RunDetail{}, errcode.InvalidParam("invalid base_branch: " + err.Error())
		}
	}

	baseCommit := ""
	if wsMode == "git_worktree" {
		if baseBranch == "" {
			return RunDetail{}, errcode.InvalidParam("base_branch is required for git_worktree mode when project has no default_branch")
		}
		resolvedSHA, gErr := s.resolveGitBaseOnWorker(ctx, proj.WorkerID, proj.ID, proj.NormalizedRepoPath, baseBranch, cleanSpecPath, proj.SpecDir)
		if gErr != nil {
			return RunDetail{}, gErr
		}
		baseCommit = resolvedSHA
	}

	// Spec 002 I2 / B4: in_place 模式下，与同 (worker_id, normalized_repo_path) 其他非终态 in_place Run 及在途 assistant_turn 双向互斥。
	if wsMode == "in_place" {
		cnt, cErr := dal.Get().CountActiveInPlaceRuns(ctx, gen.CountActiveInPlaceRunsParams{
			WorkerID:           &proj.WorkerID,
			NormalizedRepoPath: proj.NormalizedRepoPath,
		})
		if cErr != nil {
			return RunDetail{}, fmt.Errorf("check active in_place runs: %w", cErr)
		}
		if cnt > 0 {
			return RunDetail{}, errcode.Conflict("workspace is currently locked by an active in_place run")
		}
		asstCnt, aErr := dal.Get().CountActiveInPlaceAssistantTurns(ctx, gen.CountActiveInPlaceAssistantTurnsParams{
			WorkerID:           proj.WorkerID,
			NormalizedRepoPath: proj.NormalizedRepoPath,
		})
		if aErr != nil {
			return RunDetail{}, fmt.Errorf("check active assistant_turns: %w", aErr)
		}
		if asstCnt > 0 {
			return RunDetail{}, errcode.Conflict("workspace is currently locked by an active assistant turn")
		}
	}

	var createdRun gen.WorkflowRun
	var createdSteps []gen.WorkflowStepRun

	projIDCopy := proj.ID
	workerIDCopy := proj.WorkerID
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		if wsMode == "in_place" {
			asstCnt, aErr := q.CountActiveInPlaceAssistantTurns(ctx, gen.CountActiveInPlaceAssistantTurnsParams{
				WorkerID:           proj.WorkerID,
				NormalizedRepoPath: proj.NormalizedRepoPath,
			})
			if aErr != nil {
				return fmt.Errorf("check active assistant_turns in tx: %w", aErr)
			}
			if asstCnt > 0 {
				return errcode.Conflict("workspace is currently locked by an active assistant turn")
			}
		}

		runRow, txErr := q.CreateRun(ctx, gen.CreateRunParams{
			WorkflowID:         wf.ID,
			WorkflowVersion:    wf.Version,
			Status:             int16(consts.RunStatusPending),
			TriggerType:        int16(in.TriggerType),
			TriggeredBy:        in.TriggeredBy,
			TriggeredByUserID:  in.TriggeredByUserID,
			Params:             paramsRaw,
			DefinitionSnapshot: resolvedSnapshot,
			WorkspaceDir:       proj.NormalizedRepoPath,
			Outputs:            []byte(`{}`),
			WorkerID:           &workerIDCopy,
			WorkspaceMode:      wsMode,
			ProjectID:          &projIDCopy,
			ProjectKey:         proj.Key,
			ProjectName:        proj.Name,
			RepoPath:           proj.RepoPath,
			NormalizedRepoPath: proj.NormalizedRepoPath,
			SpecPath:           cleanSpecPath,
			BaseBranch:         baseBranch,
			BranchName:         "",
			BaseCommit:         baseCommit,
			HeadCommit:         baseCommit,
			DeliveryStatus:     consts.DeliveryStatusNone,
		})
		if txErr != nil {
			if isUniqueConstraintError(txErr) {
				return errcode.Conflict("workspace is currently locked by an active in_place run")
			}
			return fmt.Errorf("create workflow run: %w", txErr)
		}

		if wsMode == "git_worktree" {
			branchName := fmt.Sprintf("forgeflow/run-%d", runRow.ID)
			if bErr := q.UpdateRunBranchName(ctx, gen.UpdateRunBranchNameParams{
				ID:         runRow.ID,
				BranchName: branchName,
			}); bErr != nil {
				return fmt.Errorf("update run branch_name: %w", bErr)
			}
			runRow.BranchName = branchName
		}

		steps := make([]gen.WorkflowStepRun, 0, len(def.Steps))
		for i := range def.Steps {
			st := def.Steps[i]
			showDiff := true
			reviewFilesBytes := []byte(`[]`)
			if st.Type == consts.StepTypeApproval && st.ApprovalWith != nil {
				showDiff = st.ApprovalWith.EffectiveShowGitDiff()
				if len(st.ApprovalWith.ReviewFiles) > 0 {
					if b, mErr := json.Marshal(st.ApprovalWith.ReviewFiles); mErr == nil {
						reviewFilesBytes = b
					}
				}
			}
			sr, sErr := q.CreateStepRun(ctx, gen.CreateStepRunParams{
				RunID:       runRow.ID,
				StepKey:     st.Key,
				Status:      int16(consts.StepStatusPending),
				Output:      []byte(`{}`),
				StepType:    st.Type,
				Revision:    1,
				Attempt:     0,
				ShowGitDiff: showDiff,
				ReviewFiles: reviewFilesBytes,
			})
			if sErr != nil {
				return fmt.Errorf("create step run %q: %w", st.Key, sErr)
			}
			steps = append(steps, sr)
		}

		createdRun = runRow
		createdSteps = steps
		return nil
	})
	if err != nil {
		return RunDetail{}, err
	}

	s.scheduleAsync(createdRun.ID)
	return toRunDetail(createdRun, createdSteps), nil
}

const (
	defaultRunPageSize   = 20
	maxRunPageSize       = 100
	maxArtifactReadBytes = 16 << 20
)

func retryDB(ctx context.Context, opName string, fn func(context.Context) error) error {
	backoffs := []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond}
	var lastErr error
	for attempt, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				if lastErr == nil {
					lastErr = ctx.Err()
				}
				logger.Error(ctx, "background db operation aborted by context",
					zap.String("op", opName),
					zap.Int("attempt", attempt+1),
					zap.Error(lastErr),
				)
				return lastErr
			case <-timer.C:
			}
		}
		err := fn(ctx)
		if err == nil {
			return nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var bizErr *errcode.Error
		if errors.As(err, &bizErr) {
			return err
		}
		lastErr = err
		if attempt < len(backoffs)-1 {
			logger.Warn(ctx, "background db operation failed, retrying",
				zap.String("op", opName),
				zap.Int("attempt", attempt+1),
				zap.Error(err),
			)
		}
	}
	logger.Error(ctx, "background db operation failed after retries",
		zap.String("op", opName),
		zap.Int("attempts", len(backoffs)),
		zap.Error(lastErr),
	)
	return lastErr
}

// ListRuns 按 (created_at DESC, id DESC) 执行统一服务端页码分页，支持 project_id / spec_path / workflow_id / status / triggered_by / keyword（Spec 002 B13）。
func (s *runService) ListRuns(ctx context.Context, filter RunListFilter) (RunListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return RunListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	page := filter.Page
	if page == 0 {
		page = 1
	}
	if page < 0 {
		return RunListResult{}, errcode.InvalidParam("page must be a positive integer")
	}
	pageSize := filter.PageSize
	if pageSize == 0 {
		pageSize = defaultRunPageSize
	}
	if pageSize < 1 || pageSize > maxRunPageSize {
		return RunListResult{}, errcode.InvalidParam("page_size must be between 1 and 100")
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	countQB := psql.Select("COUNT(*)").From("workflow_runs r").
		Join("workflows w ON w.id = r.workflow_id")
	qb := psql.Select(
		"r.id",
		"r.workflow_id",
		"w.key",
		"w.name",
		"r.workflow_version",
		"r.project_id",
		"r.project_key",
		"r.project_name",
		"r.spec_path",
		"r.workspace_mode",
		"r.branch_name",
		"r.delivery_status",
		"r.status",
		"r.trigger_type",
		"r.triggered_by",
		"r.error_message",
		"r.started_at",
		"r.finished_at",
		"r.created_at",
	).From("workflow_runs r").
		Join("workflows w ON w.id = r.workflow_id")

	if filter.WorkflowID != nil {
		countQB = countQB.Where(sq.Eq{"r.workflow_id": *filter.WorkflowID})
		qb = qb.Where(sq.Eq{"r.workflow_id": *filter.WorkflowID})
	}
	if filter.ProjectID != nil {
		countQB = countQB.Where(sq.Eq{"r.project_id": *filter.ProjectID})
		qb = qb.Where(sq.Eq{"r.project_id": *filter.ProjectID})
	}
	if sp := strings.TrimSpace(filter.SpecPath); sp != "" {
		countQB = countQB.Where(sq.Eq{"r.spec_path": sp})
		qb = qb.Where(sq.Eq{"r.spec_path": sp})
	}
	if filter.Status != nil {
		countQB = countQB.Where(sq.Eq{"r.status": int16(*filter.Status)})
		qb = qb.Where(sq.Eq{"r.status": int16(*filter.Status)})
	}
	if tb := strings.ToLower(strings.TrimSpace(filter.TriggeredBy)); tb != "" {
		cond := sq.Expr("LOWER(r.triggered_by) = ?", tb)
		countQB = countQB.Where(cond)
		qb = qb.Where(cond)
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		pattern := "%" + kw + "%"
		cond := sq.Or{
			sq.ILike{"w.key": pattern},
			sq.ILike{"w.name": pattern},
			sq.ILike{"r.project_key": pattern},
			sq.ILike{"r.project_name": pattern},
			sq.ILike{"r.spec_path": pattern},
			sq.ILike{"r.branch_name": pattern},
			sq.ILike{"r.triggered_by": pattern},
			sq.Expr("CAST(r.id AS TEXT) ILIKE ?", pattern),
		}
		countQB = countQB.Where(cond)
		qb = qb.Where(cond)
	}

	countSQL, countArgs, err := countQB.ToSql()
	if err != nil {
		return RunListResult{}, fmt.Errorf("build count runs sql: %w", err)
	}
	var total int
	if err := pool.QueryRow(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return RunListResult{}, fmt.Errorf("count runs: %w", err)
	}

	offset := uint64((page - 1) * pageSize)
	qb = qb.OrderBy("r.created_at DESC", "r.id DESC").Limit(uint64(pageSize)).Offset(offset)

	querySQL, args, err := qb.ToSql()
	if err != nil {
		return RunListResult{}, fmt.Errorf("build list runs sql: %w", err)
	}

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return RunListResult{}, fmt.Errorf("query runs: %w", err)
	}
	defer rows.Close()

	items := make([]RunSummary, 0, pageSize)
	for rows.Next() {
		var (
			rec         RunSummary
			rawStatus   int16
			rawTrigType int16
		)
		if err := rows.Scan(
			&rec.ID,
			&rec.WorkflowID,
			&rec.WorkflowKey,
			&rec.WorkflowName,
			&rec.WorkflowVersion,
			&rec.ProjectID,
			&rec.ProjectKey,
			&rec.ProjectName,
			&rec.SpecPath,
			&rec.WorkspaceMode,
			&rec.BranchName,
			&rec.DeliveryStatus,
			&rawStatus,
			&rawTrigType,
			&rec.TriggeredBy,
			&rec.ErrorMessage,
			&rec.StartedAt,
			&rec.FinishedAt,
			&rec.CreatedAt,
		); err != nil {
			return RunListResult{}, fmt.Errorf("scan run summary row: %w", err)
		}
		rec.Status = consts.RunStatus(rawStatus).String()
		rec.TriggerType = consts.TriggerType(rawTrigType).String()
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		return RunListResult{}, fmt.Errorf("iterate run summary rows: %w", err)
	}

	return RunListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// GetRun 查询执行实例及其所有步骤详情（Spec 002 B7）。
func (s *runService) GetRun(ctx context.Context, runID int64) (RunDetail, error) {
	if runID <= 0 {
		return RunDetail{}, errcode.InvalidParam("invalid run id")
	}
	runRow, err := dal.Get().GetRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RunDetail{}, errcode.NotFound("run not found")
		}
		return RunDetail{}, fmt.Errorf("get run %d: %w", runID, err)
	}
	steps, err := dal.Get().ListStepRunsByRunID(ctx, runID)
	if err != nil {
		return RunDetail{}, fmt.Errorf("list step runs for run %d: %w", runID, err)
	}
	return toRunDetail(runRow, steps), nil
}

// GetStepLogs 查询步骤的标准输出、错误输出与产物路径清单（Spec 002 B8）。
func (s *runService) GetStepLogs(ctx context.Context, runID int64, stepKey string, revision, attempt *int32) (StepLogsDetail, error) {
	if runID <= 0 || strings.TrimSpace(stepKey) == "" {
		return StepLogsDetail{}, errcode.InvalidParam("invalid run id or step key")
	}
	stepRow, err := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   runID,
		StepKey: stepKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StepLogsDetail{}, errcode.NotFound("step run not found")
		}
		return StepLogsDetail{}, fmt.Errorf("get step run %d/%s: %w", runID, stepKey, err)
	}

	var att gen.WorkflowStepAttempt
	switch {
	case revision != nil && attempt != nil:
		att, err = dal.Get().GetStepAttemptByRevisionAndAttempt(ctx, gen.GetStepAttemptByRevisionAndAttemptParams{
			RunID:    runID,
			StepKey:  stepKey,
			Revision: *revision,
			Attempt:  *attempt,
		})
	case attempt != nil:
		att, err = dal.Get().GetStepAttemptByRevisionAndAttempt(ctx, gen.GetStepAttemptByRevisionAndAttemptParams{
			RunID:    runID,
			StepKey:  stepKey,
			Revision: stepRow.Revision,
			Attempt:  *attempt,
		})
	case revision != nil:
		att, err = dal.Get().GetLatestStepAttemptByRevision(ctx, gen.GetLatestStepAttemptByRevisionParams{
			RunID:    runID,
			StepKey:  stepKey,
			Revision: *revision,
		})
	default:
		att, err = dal.Get().GetLatestStepAttempt(ctx, gen.GetLatestStepAttemptParams{
			RunID:   runID,
			StepKey: stepKey,
		})
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if revision != nil || attempt != nil {
				return StepLogsDetail{}, errcode.NotFound("step attempt logs not found")
			}
			return StepLogsDetail{
				RunID:     runID,
				StepKey:   stepKey,
				Revision:  stepRow.Revision,
				Attempt:   stepRow.Attempt,
				Status:    consts.StepStatus(stepRow.Status).String(),
				Artifacts: []string{},
				Outputs:   decodeJSONMap(stepRow.Output),
			}, nil
		}
		return StepLogsDetail{}, fmt.Errorf("get step attempt logs %d/%s: %w", runID, stepKey, err)
	}

	return toStepLogsDetail(att), nil
}

// GetStepEvents 按 seq 正序增量查询步骤的结构化过程事件（Spec 002 B8）。
func (s *runService) GetStepEvents(ctx context.Context, runID int64, stepKey string, revision, attempt *int32, afterSeq int64) (StepEventsResult, error) {
	if runID <= 0 || strings.TrimSpace(stepKey) == "" {
		return StepEventsResult{}, errcode.InvalidParam("invalid run id or step key")
	}
	if afterSeq < 0 {
		return StepEventsResult{}, errcode.InvalidParam("after_seq must be >= 0")
	}
	stepRow, err := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   runID,
		StepKey: stepKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StepEventsResult{}, errcode.NotFound("step run not found")
		}
		return StepEventsResult{}, fmt.Errorf("get step run %d/%s: %w", runID, stepKey, err)
	}

	rev := stepRow.Revision
	att := maxInt32(stepRow.Attempt, 1)
	if revision == nil && attempt == nil {
		if coord, cErr := dal.Get().GetLatestStepEventCoord(ctx, gen.GetLatestStepEventCoordParams{
			RunID:   runID,
			StepKey: stepKey,
		}); cErr == nil {
			rev = coord.Revision
			att = coord.Attempt
		}
	} else {
		if revision != nil {
			rev = *revision
		}
		if attempt != nil {
			att = *attempt
		}
	}

	rows, err := dal.Get().ListStepEvents(ctx, gen.ListStepEventsParams{
		RunID:    runID,
		StepKey:  stepKey,
		Revision: rev,
		Attempt:  att,
		Seq:      afterSeq,
	})
	if err != nil {
		return StepEventsResult{}, fmt.Errorf("list step events %d/%s: %w", runID, stepKey, err)
	}
	items := make([]StepEventDetail, 0, len(rows))
	for _, r := range rows {
		items = append(items, StepEventDetail{
			Seq:       r.Seq,
			EventType: r.EventType,
			Payload:   append(json.RawMessage(nil), r.Payload...),
			CreatedAt: r.CreatedAt,
		})
	}
	return StepEventsResult{
		RunID:    runID,
		StepKey:  stepKey,
		Revision: rev,
		Attempt:  att,
		Items:    items,
	}, nil
}

// ReadArtifact 安全读取该 Run 已生效版本指针指向的归档产物，隔离模式绝不回退源仓库陈旧文件（Spec 002 I5 / B9）。
func (s *runService) ReadArtifact(ctx context.Context, runID int64, relPath string) (ArtifactContent, error) {
	if runID <= 0 {
		return ArtifactContent{}, errcode.InvalidParam("invalid run id")
	}
	cleaned, err := ir.ValidateSafeRelPath(relPath)
	if err != nil {
		return ArtifactContent{}, errcode.InvalidParam(err.Error())
	}

	runRow, err := dal.Get().GetRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ArtifactContent{}, errcode.NotFound("run not found")
		}
		return ArtifactContent{}, fmt.Errorf("get run %d: %w", runID, err)
	}

	refs := decodeArtifactRefs(runRow.ArtifactRefs)
	archiveRoot := runArchiveBaseDir(runRow.ID)

	// 优先读取已通过 DB 事务原子切换的独立版本归档目录指针（覆盖全部非 in_place Run 及 Worker 上传的产物）。
	if entry, ok := refs[cleaned]; ok && strings.TrimSpace(entry.StoredRel) != "" {
		return readArtifactFromRoot(archiveRoot, entry.StoredRel, cleaned)
	}
	// 非 in_place 隔离模式严禁回退读取源仓库同名文件（Spec 002 I5 / B9）。
	if strings.TrimSpace(runRow.WorkspaceMode) != "in_place" {
		return ArtifactContent{}, errcode.NotFound("artifact not found")
	}
	if strings.TrimSpace(runRow.NormalizedRepoPath) == "" {
		return ArtifactContent{}, errcode.NotFound("artifact not found")
	}
	return readArtifactFromRoot(runRow.NormalizedRepoPath, cleaned, cleaned)
}

func readArtifactFromRoot(root, relOnDisk, displayName string) (ArtifactContent, error) {
	fullPath, _, err := ir.ResolveWorkspacePath(root, relOnDisk)
	if err != nil {
		return ArtifactContent{}, errcode.InvalidParam(err.Error())
	}
	absRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		if os.IsNotExist(err) {
			return ArtifactContent{}, errcode.NotFound("artifact not found")
		}
		return ArtifactContent{}, fmt.Errorf("resolve artifact root symlinks: %w", err)
	}
	realTarget, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ArtifactContent{}, errcode.NotFound("artifact not found")
		}
		return ArtifactContent{}, fmt.Errorf("resolve artifact symlinks: %w", err)
	}
	rel, err := filepath.Rel(absRoot, realTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ArtifactContent{}, errcode.InvalidParam("artifact path escapes workspace")
	}
	info, err := os.Stat(realTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return ArtifactContent{}, errcode.NotFound("artifact not found")
		}
		return ArtifactContent{}, fmt.Errorf("stat artifact: %w", err)
	}
	if info.IsDir() {
		return ArtifactContent{}, errcode.NotFound("artifact not found")
	}
	if info.Size() > maxArtifactReadBytes {
		return ArtifactContent{}, errcode.PayloadTooLarge(fmt.Sprintf("artifact %q exceeds maximum read size (%d MiB)", displayName, maxArtifactReadBytes>>20))
	}
	f, err := os.Open(realTarget)
	if err != nil {
		return ArtifactContent{}, fmt.Errorf("open artifact: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxArtifactReadBytes+1))
	_ = f.Close()
	if err != nil {
		return ArtifactContent{}, fmt.Errorf("read artifact: %w", err)
	}
	if int64(len(data)) > maxArtifactReadBytes {
		return ArtifactContent{}, errcode.PayloadTooLarge(fmt.Sprintf("artifact %q exceeds maximum read size (%d MiB)", displayName, maxArtifactReadBytes>>20))
	}
	ct := detectArtifactContentType(displayName, data)
	return ArtifactContent{ContentType: ct, Data: data}, nil
}

// ApproveStep 对处于 waiting_approval 的人工审批步骤执行 approve / reject / retry（两阶段无长锁 Git 回滚，Spec 002 B11）。
func (s *runService) ApproveStep(ctx context.Context, in ApproveStepInput) (StepRunDetail, error) {
	runID, stepKey, decision, comment := in.RunID, strings.TrimSpace(in.StepKey), strings.TrimSpace(in.Decision), in.Comment
	if runID <= 0 || stepKey == "" {
		return StepRunDetail{}, errcode.InvalidParam("invalid run id or step key")
	}
	switch decision {
	case consts.ApprovalDecisionApprove, consts.ApprovalDecisionReject, consts.ApprovalDecisionRetry:
	default:
		return StepRunDetail{}, errcode.InvalidParam(fmt.Sprintf("invalid decision %q (must be 'approve', 'reject', or 'retry')", decision))
	}
	if err := s.ensureRecovered(ctx); err != nil {
		return StepRunDetail{}, errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}

	runRow, err := dal.Get().GetRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StepRunDetail{}, errcode.NotFound("run not found")
		}
		return StepRunDetail{}, fmt.Errorf("get run %d: %w", runID, err)
	}
	if consts.RunStatus(runRow.Status).IsTerminal() {
		return StepRunDetail{}, errcode.Conflict("run is already in terminal state")
	}

	stepRow, err := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   runID,
		StepKey: stepKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StepRunDetail{}, errcode.NotFound("step run not found")
		}
		return StepRunDetail{}, fmt.Errorf("get step run %d/%s: %w", runID, stepKey, err)
	}
	if stepRow.StepType != consts.StepTypeApproval || consts.StepStatus(stepRow.Status) != consts.StepStatusWaitingApproval {
		return StepRunDetail{}, errcode.Conflict("step is not waiting for approval")
	}

	if decision == consts.ApprovalDecisionRetry {
		return s.approveStepRetryTwoPhase(ctx, runRow, stepRow, in)
	}

	approved := decision == consts.ApprovalDecisionApprove
	now := time.Now().UTC()
	nextStatus := consts.StepStatusSucceeded
	var errMsg *string
	if !approved {
		nextStatus = consts.StepStatusFailed
		msg := strings.TrimSpace(comment)
		if msg == "" {
			msg = "approval rejected"
		}
		errMsg = &msg
	}

	rawApprovalMap := map[string]any{
		"decision": decision,
		"approved": approved,
		"comment":  comment,
	}
	rawApprovalBytes, _ := json.Marshal(rawApprovalMap)
	outMap := rawApprovalMap
	if def, dErr := ir.ValidateDefinition(runRow.DefinitionSnapshot); dErr == nil {
		if stepDef, ok := def.StepMap[stepKey]; ok && len(stepDef.Outputs) > 0 {
			extracted, _, exErr := extractStepOutputs(
				stepDef,
				runRow,
				decodeJSONMap(runRow.Params),
				loadStepOutputsMap(ctx, runID),
				string(rawApprovalBytes),
				rawApprovalMap,
			)
			if exErr != nil {
				return StepRunDetail{}, errcode.InvalidParam(exErr.Error())
			}
			outMap = extracted
		}
	}
	outBytes, _ := json.Marshal(outMap)

	var updated gen.WorkflowStepRun
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		lockedRun, lErr := q.GetRunByIDForUpdate(ctx, runID)
		if lErr != nil {
			if errors.Is(lErr, pgx.ErrNoRows) {
				return errcode.NotFound("run not found")
			}
			return fmt.Errorf("lock run %d: %w", runID, lErr)
		}
		if consts.RunStatus(lockedRun.Status).IsTerminal() {
			return errcode.Conflict("run is already in terminal state")
		}

		if _, cErr := q.CompareAndSwapStepStatus(ctx, gen.CompareAndSwapStepStatusParams{
			RunID:    runID,
			StepKey:  stepKey,
			Status:   int16(consts.StepStatusRunning),
			Status_2: int16(consts.StepStatusWaitingApproval),
		}); cErr != nil {
			if errors.Is(cErr, pgx.ErrNoRows) {
				return errcode.Conflict("step is not waiting for approval")
			}
			return fmt.Errorf("cas approval step: %w", cErr)
		}

		var uErr error
		updated, uErr = q.UpdateStepRunApproval(ctx, gen.UpdateStepRunApprovalParams{
			RunID:            runID,
			StepKey:          stepKey,
			Status:           int16(nextStatus),
			Revision:         stepRow.Revision,
			Attempt:          stepRow.Attempt,
			ExitCode:         nil,
			Output:           outBytes,
			ErrorMessage:     errMsg,
			StartedAt:        stepRow.StartedAt,
			FinishedAt:       &now,
			ApprovedByUserID: in.ApprovedByUserID,
			ApprovedBy:       in.ApprovedBy,
			ApprovalComment:  comment,
		})
		if uErr != nil {
			return fmt.Errorf("update approved step state: %w", uErr)
		}

		if _, aErr := q.UpsertStepAttempt(ctx, gen.UpsertStepAttemptParams{
			RunID:        runID,
			StepKey:      stepKey,
			Revision:     stepRow.Revision,
			Attempt:      maxInt32(stepRow.Attempt, 1),
			Status:       int16(nextStatus),
			Stdout:       fmt.Sprintf("decision=%s comment=%s\n", decision, comment),
			Stderr:       "",
			ExitCode:     nil,
			Artifacts:    []byte(`[]`),
			Outputs:      outBytes,
			ErrorMessage: errMsg,
			StartedAt:    derefTime(stepRow.StartedAt, now),
			FinishedAt:   &now,
		}); aErr != nil {
			return fmt.Errorf("upsert approval attempt: %w", aErr)
		}
		return nil
	})
	if err != nil {
		return StepRunDetail{}, err
	}

	s.dispatch(runID)
	return toStepRunDetail(updated), nil
}

// approveStepRetryTwoPhase 实现 RFC 003 G4 / Spec 002 B11 两阶段无长锁 approval retry（含 Git 精确回滚）。
func (s *runService) approveStepRetryTwoPhase(ctx context.Context, runRow gen.WorkflowRun, approvalRow gen.WorkflowStepRun, in ApproveStepInput) (StepRunDetail, error) {
	trimmedComment := strings.TrimSpace(in.Comment)
	if trimmedComment == "" {
		return StepRunDetail{}, errcode.InvalidParam("non-empty comment is required for decision='retry'")
	}
	def, err := ir.ValidateDefinition(runRow.DefinitionSnapshot)
	if err != nil {
		return StepRunDetail{}, fmt.Errorf("parse run definition snapshot: %w", err)
	}
	approvalDef, ok := def.StepMap[approvalRow.StepKey]
	if !ok || approvalDef.ApprovalWith == nil || approvalDef.ApprovalWith.OnRejectRetry == nil {
		return StepRunDetail{}, errcode.InvalidParam("approval step does not configure on_reject_retry")
	}
	cfg := approvalDef.ApprovalWith.OnRejectRetry
	targetKey := strings.TrimSpace(cfg.TargetStepKey)
	maxRetries := cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 3
	}

	allSteps, err := dal.Get().ListStepRunsByRunID(ctx, runRow.ID)
	if err != nil {
		return StepRunDetail{}, fmt.Errorf("list step runs for retry: %w", err)
	}
	stepByKey := make(map[string]gen.WorkflowStepRun, len(allSteps))
	for _, st := range allSteps {
		stepByKey[st.StepKey] = st
	}
	targetRow, ok := stepByKey[targetKey]
	if !ok {
		return StepRunDetail{}, errcode.InvalidParam(fmt.Sprintf("on_reject_retry target step %q not found", targetKey))
	}
	// Spec 002 B11: 严格满足 (revision - 1) < max_retries。
	if int(targetRow.Revision-1) >= maxRetries {
		return StepRunDetail{}, errcode.Conflict(fmt.Sprintf("retry limit reached for step %q (max_retries=%d)", targetKey, maxRetries))
	}

	// 计算受影响集合：{target_step_key} ∪ descendants(target_step_key)
	affectedSet := map[string]bool{targetKey: true}
	for dk := range def.Descendants[targetKey] {
		affectedSet[dk] = true
	}
	affectedKeys := make([]string, 0, len(affectedSet))
	for k := range affectedSet {
		affectedKeys = append(affectedKeys, k)
	}
	sort.Strings(affectedKeys)

	// 阶段 1（事务外）：确定是否需要 Git 回滚；取受影响集合按拓扑顺序最早一个产生过提交的可写步骤的 base_commit。
	rollbackCommit := ""
	needGitReset := false
	if runRow.WorkspaceMode == "git_worktree" {
		hasWritableCommit := false
		for _, k := range def.TopoOrder {
			if !affectedSet[k] {
				continue
			}
			sd := def.StepMap[k]
			sr := stepByKey[k]
			if sd != nil && sd.IsWritable() {
				if sr.CommitSha != "" {
					hasWritableCommit = true
					if rollbackCommit == "" && sr.BaseCommit != "" {
						rollbackCommit = sr.BaseCommit
					}
				} else if rollbackCommit == "" && sr.BaseCommit != "" {
					rollbackCommit = sr.BaseCommit
				}
			}
		}
		if hasWritableCommit {
			if rollbackCommit == "" {
				rollbackCommit = runRow.BaseCommit
			}
			if rollbackCommit != "" {
				needGitReset = true
			}
		}
	}

	var resetDiffStat, resetDiffPatch string
	if needGitReset {
		if runRow.WorkerID == nil || *runRow.WorkerID <= 0 {
			return StepRunDetail{}, errcode.InvalidParam("run has no associated worker for worktree_reset")
		}
		resetRes, rErr := s.resetWorktreeOnWorker(ctx, *runRow.WorkerID, runRow.ProjectID, runRow.NormalizedRepoPath, runRow.ID, runRow.BranchName, rollbackCommit, runRow.BaseCommit)
		if rErr != nil {
			return StepRunDetail{}, rErr
		}
		if resetRes.HeadCommit != rollbackCommit {
			return StepRunDetail{}, errcode.BadGateway(fmt.Sprintf("worktree_reset head mismatch: got %q want %q", resetRes.HeadCommit, rollbackCommit), nil)
		}
		resetDiffStat = resetRes.DiffStat
		resetDiffPatch = resetRes.DiffPatch
	}

	// 阶段 2（短 DB 行锁事务）：重检 waiting_approval 与 max_retries，更新受影响步骤 revision/attempt/状态与 Run git 状态。
	now := time.Now().UTC()
	var updatedApproval gen.WorkflowStepRun
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		lockedRun, lErr := q.GetRunByIDForUpdate(ctx, runRow.ID)
		if lErr != nil {
			if errors.Is(lErr, pgx.ErrNoRows) {
				return errcode.NotFound("run not found")
			}
			return fmt.Errorf("lock run for approval retry: %w", lErr)
		}
		if consts.RunStatus(lockedRun.Status).IsTerminal() {
			return errcode.Conflict("run is already in terminal state")
		}
		curApproval, sErr := q.GetStepRun(ctx, gen.GetStepRunParams{RunID: runRow.ID, StepKey: approvalRow.StepKey})
		if sErr != nil {
			return sErr
		}
		if consts.StepStatus(curApproval.Status) != consts.StepStatusWaitingApproval {
			return errcode.Conflict("step is no longer waiting for approval")
		}
		curTarget, tErr := q.GetStepRun(ctx, gen.GetStepRunParams{RunID: runRow.ID, StepKey: targetKey})
		if tErr != nil {
			return tErr
		}
		if int(curTarget.Revision-1) >= maxRetries {
			return errcode.Conflict(fmt.Sprintf("retry limit reached for step %q (max_retries=%d)", targetKey, maxRetries))
		}

		// 归档本次审批打回记录到 step_attempts（按历史 revision/attempt 完整留存）
		retryMeta, _ := json.Marshal(map[string]any{
			"decision":        consts.ApprovalDecisionRetry,
			"comment":         trimmedComment,
			"target_step_key": targetKey,
			"approved_by":     in.ApprovedBy,
		})
		if _, aErr := q.UpsertStepAttempt(ctx, gen.UpsertStepAttemptParams{
			RunID:        runRow.ID,
			StepKey:      approvalRow.StepKey,
			Revision:     curApproval.Revision,
			Attempt:      maxInt32(curApproval.Attempt, 1),
			Status:       int16(consts.StepStatusFailed),
			Stdout:       fmt.Sprintf("decision=retry target=%s comment=%s\n", targetKey, trimmedComment),
			Stderr:       "",
			ExitCode:     nil,
			Artifacts:    []byte(`[]`),
			Outputs:      retryMeta,
			ErrorMessage: &trimmedComment,
			StartedAt:    derefTime(curApproval.StartedAt, now),
			FinishedAt:   &now,
		}); aErr != nil {
			return fmt.Errorf("record approval retry attempt: %w", aErr)
		}

		// 递增受影响集合步骤 revision、重置 attempt=0、清空 outputs/commit_sha/base_commit/error_message/approved_by
		for _, k := range affectedKeys {
			curSt, gErr := q.GetStepRun(ctx, gen.GetStepRunParams{RunID: runRow.ID, StepKey: k})
			if gErr != nil {
				return gErr
			}
			feedback := ""
			if k == targetKey {
				feedback = trimmedComment
			}
			if rErr := q.ResetStepRunForRevision(ctx, gen.ResetStepRunForRevisionParams{
				RunID:         runRow.ID,
				StepKey:       k,
				Status:        int16(consts.StepStatusPending),
				Revision:      curSt.Revision + 1,
				RetryFeedback: feedback,
			}); rErr != nil {
				return fmt.Errorf("reset step %q for retry: %w", k, rErr)
			}
		}

		if cErr := q.CancelWorkerTasksByRunAndStepKeys(ctx, gen.CancelWorkerTasksByRunAndStepKeysParams{
			RunID:   runRow.ID,
			Column2: affectedKeys,
		}); cErr != nil {
			return fmt.Errorf("cancel stale worker tasks on retry: %w", cErr)
		}

		// 清理受影响步骤先前发布的产物指针，防止重试期间误读旧修订产物
		refs := decodeArtifactRefs(lockedRun.ArtifactRefs)
		refsChanged := false
		for rel, entry := range refs {
			if affectedSet[entry.StepKey] {
				delete(refs, rel)
				refsChanged = true
			}
		}
		if refsChanged {
			refsBytes, _ := json.Marshal(refs)
			if uErr := q.UpdateRunArtifactRefs(ctx, gen.UpdateRunArtifactRefsParams{
				ID:           runRow.ID,
				ArtifactRefs: refsBytes,
			}); uErr != nil {
				return fmt.Errorf("prune reset step artifact refs: %w", uErr)
			}
		}

		if needGitReset {
			nextDelivery := consts.DeliveryStatusPending
			if rollbackCommit == lockedRun.BaseCommit {
				nextDelivery = consts.DeliveryStatusNone
				resetDiffStat = ""
				resetDiffPatch = ""
			}
			if gErr := q.UpdateRunGitProgress(ctx, gen.UpdateRunGitProgressParams{
				ID:             runRow.ID,
				HeadCommit:     rollbackCommit,
				DeliveryStatus: nextDelivery,
				DiffStat:       resetDiffStat,
				DiffPatch:      truncateStringBytes(resetDiffPatch, maxStoredDiffPatchBytes),
			}); gErr != nil {
				return fmt.Errorf("update run git progress after reset: %w", gErr)
			}
		}

		if _, uErr := q.UpdateRunState(ctx, gen.UpdateRunStateParams{
			ID:           runRow.ID,
			Status:       int16(consts.RunStatusRunning),
			Outputs:      lockedRun.Outputs,
			ErrorMessage: nil,
			StartedAt:    lockedRun.StartedAt,
			FinishedAt:   nil,
		}); uErr != nil {
			return fmt.Errorf("resume run to running after retry: %w", uErr)
		}

		updatedApproval, err = q.GetStepRun(ctx, gen.GetStepRunParams{RunID: runRow.ID, StepKey: approvalRow.StepKey})
		return err
	})
	if err != nil {
		return StepRunDetail{}, err
	}

	ctrl := s.getOrCreateController(runRow.ID)
	ctrl.mu.Lock()
	for _, k := range affectedKeys {
		if fl, ok := ctrl.inFlight[k]; ok {
			fl.cancel()
			delete(ctrl.inFlight, k)
		}
	}
	ctrl.mu.Unlock()

	s.dispatch(runRow.ID)
	return toStepRunDetail(updatedApproval), nil
}

// CancelRun 取消处于非终态的执行实例并终止所有在途 Worker 子进程（Spec 002 B12）。
func (s *runService) CancelRun(ctx context.Context, runID int64) (RunDetail, error) {
	if runID <= 0 {
		return RunDetail{}, errcode.InvalidParam("invalid run id")
	}
	if err := s.ensureRecovered(ctx); err != nil {
		return RunDetail{}, errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}
	runRow, err := dal.Get().GetRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RunDetail{}, errcode.NotFound("run not found")
		}
		return RunDetail{}, fmt.Errorf("get run %d: %w", runID, err)
	}
	if consts.RunStatus(runRow.Status).IsTerminal() {
		return RunDetail{}, errcode.Conflict("run is already in terminal state")
	}

	s.cancelController(runID)

	now := time.Now().UTC()
	var updatedRun gen.WorkflowRun
	var updatedSteps []gen.WorkflowStepRun

	err = dal.WithTx(ctx, func(q gen.Querier) error {
		lockedRun, lErr := q.GetRunByIDForUpdate(ctx, runID)
		if lErr != nil {
			if errors.Is(lErr, pgx.ErrNoRows) {
				return errcode.NotFound("run not found")
			}
			return fmt.Errorf("lock run for cancel: %w", lErr)
		}
		if consts.RunStatus(lockedRun.Status).IsTerminal() {
			return errcode.Conflict("run is already in terminal state")
		}
		if cErr := q.CancelIncompleteStepRuns(ctx, runID); cErr != nil {
			return fmt.Errorf("cancel incomplete step runs: %w", cErr)
		}
		if wtErr := q.CancelWorkerTasksByRunID(ctx, runID); wtErr != nil {
			return fmt.Errorf("cancel worker tasks: %w", wtErr)
		}
		var uErr error
		updatedRun, uErr = q.UpdateRunState(ctx, gen.UpdateRunStateParams{
			ID:           runID,
			Status:       int16(consts.RunStatusCancelled),
			Outputs:      lockedRun.Outputs,
			ErrorMessage: lockedRun.ErrorMessage,
			StartedAt:    lockedRun.StartedAt,
			FinishedAt:   &now,
		})
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return errcode.Conflict("run is already in terminal state")
			}
			return fmt.Errorf("update cancelled run state: %w", uErr)
		}
		updatedSteps, uErr = q.ListStepRunsByRunID(ctx, runID)
		if uErr != nil {
			return fmt.Errorf("list step runs after cancel: %w", uErr)
		}
		return nil
	})
	if err != nil {
		return RunDetail{}, err
	}

	s.ctrlMu.Lock()
	ctrl, hasCtrl := s.controllers[runID]
	s.ctrlMu.Unlock()
	if hasCtrl {
		ctrl.mu.Lock()
		for k, fl := range ctrl.inFlight {
			fl.cancel()
			delete(ctrl.inFlight, k)
		}
		ctrl.mu.Unlock()
	}
	s.cleanupController(runID)
	return toRunDetail(updatedRun, updatedSteps), nil
}

func (s *runService) scheduleAsync(runID int64) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.dispatch(runID)
	}()
}

// dispatch 执行一次受锁保护的 DAG 状态推进，并并发启动所有就绪节点。
func (s *runService) dispatch(runID int64) {
	ctrl := s.getOrCreateController(runID)
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()

	dbCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	runRow, err := dal.Get().GetRunByID(dbCtx, runID)
	if err != nil {
		logger.Error(dbCtx, "dispatch load run failed", zap.Int64("run_id", runID), zap.Error(err))
		return
	}
	if consts.RunStatus(runRow.Status).IsTerminal() {
		s.cleanupController(runID)
		return
	}

	def, err := ir.ValidateDefinition(runRow.DefinitionSnapshot)
	if err != nil {
		msg := "invalid definition snapshot: " + err.Error()
		now := time.Now().UTC()
		_ = retryDB(dbCtx, "dispatch.mark_invalid_snapshot_failed", func(rctx context.Context) error {
			_, uErr := dal.Get().UpdateRunState(rctx, gen.UpdateRunStateParams{
				ID:           runID,
				Status:       int16(consts.RunStatusFailed),
				Outputs:      runRow.Outputs,
				ErrorMessage: &msg,
				StartedAt:    runRow.StartedAt,
				FinishedAt:   &now,
			})
			return uErr
		})
		s.cleanupController(runID)
		return
	}

	steps, err := dal.Get().ListStepRunsByRunID(dbCtx, runID)
	if err != nil {
		logger.Error(dbCtx, "dispatch list steps failed", zap.Int64("run_id", runID), zap.Error(err))
		return
	}

	stepByKey := make(map[string]gen.WorkflowStepRun, len(steps))
	stepOutputs := make(map[string]map[string]any, len(steps))
	for _, st := range steps {
		stepByKey[st.StepKey] = st
		stepOutputs[st.StepKey] = decodeJSONMap(st.Output)
	}

	now := time.Now().UTC()
	for _, st := range steps {
		stStatus := consts.StepStatus(st.Status)
		if stStatus == consts.StepStatusFailed || stStatus == consts.StepStatusCancelled {
			for descKey := range def.Descendants[st.StepKey] {
				desc := stepByKey[descKey]
				if consts.StepStatus(desc.Status) == consts.StepStatusPending {
					updated, uErr := dal.Get().UpdateStepRunStateIfActive(dbCtx, gen.UpdateStepRunStateIfActiveParams{
						RunID:        runID,
						StepKey:      descKey,
						Status:       int16(consts.StepStatusSkipped),
						Revision:     desc.Revision,
						Attempt:      desc.Attempt,
						ExitCode:     desc.ExitCode,
						Output:       desc.Output,
						ErrorMessage: desc.ErrorMessage,
						StartedAt:    desc.StartedAt,
						FinishedAt:   &now,
						BaseCommit:   "",
						CommitSha:    "",
					})
					if uErr != nil {
						if errors.Is(uErr, pgx.ErrNoRows) {
							return
						}
						continue
					}
					stepByKey[descKey] = updated
				}
			}
		}
	}

	var readyKeys []string
	for i := range def.Steps {
		stepDef := &def.Steps[i]
		sr := stepByKey[stepDef.Key]
		if consts.StepStatus(sr.Status) != consts.StepStatusPending {
			continue
		}
		if fl, busy := ctrl.inFlight[stepDef.Key]; busy {
			if fl.revision >= sr.Revision {
				continue
			}
			fl.cancel()
			delete(ctrl.inFlight, stepDef.Key)
		}
		allDepsSucceeded := true
		for _, dep := range stepDef.DependsOn {
			if consts.StepStatus(stepByKey[dep].Status) != consts.StepStatusSucceeded {
				allDepsSucceeded = false
				break
			}
		}
		if allDepsSucceeded {
			readyKeys = append(readyKeys, stepDef.Key)
		}
	}

	runVars := runVarsFromRow(runRow)
	params := decodeJSONMap(runRow.Params)
	startedCount := 0
	for _, key := range readyKeys {
		stepDef := def.StepMap[key]
		sr := stepByKey[key]
		if stepDef.Type == consts.StepTypeApproval {
			showDiff := true
			renderedReviewFiles := make([]string, 0)
			if stepDef.ApprovalWith != nil {
				showDiff = stepDef.ApprovalWith.EffectiveShowGitDiff()
				for _, rf := range stepDef.ApprovalWith.ReviewFiles {
					rendered, rErr := ir.RenderTemplate(rf, runVars, params, stepOutputs)
					if rErr == nil && strings.TrimSpace(rendered) != "" {
						renderedReviewFiles = append(renderedReviewFiles, rendered)
					}
				}
			}
			rfBytes, _ := json.Marshal(renderedReviewFiles)
			updated, uErr := dal.Get().UpdateStepRunReviewContext(dbCtx, gen.UpdateStepRunReviewContextParams{
				RunID:       runID,
				StepKey:     key,
				Status:      int16(consts.StepStatusWaitingApproval),
				Revision:    sr.Revision,
				Attempt:     maxInt32(sr.Attempt, 1),
				BaseCommit:  runRow.HeadCommit,
				ShowGitDiff: showDiff,
				ReviewFiles: rfBytes,
				StartedAt:   &now,
			})
			if uErr != nil {
				if errors.Is(uErr, pgx.ErrNoRows) {
					return
				}
				continue
			}
			stepByKey[key] = updated
			continue
		}

		nextAttempt := sr.Attempt + 1
		updated, uErr := dal.Get().UpdateStepRunStateIfActive(dbCtx, gen.UpdateStepRunStateIfActiveParams{
			RunID:        runID,
			StepKey:      key,
			Status:       int16(consts.StepStatusRunning),
			Revision:     sr.Revision,
			Attempt:      nextAttempt,
			ExitCode:     nil,
			Output:       []byte(`{}`),
			ErrorMessage: nil,
			StartedAt:    &now,
			FinishedAt:   nil,
			BaseCommit:   runRow.HeadCommit,
			CommitSha:    "",
		})
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return
			}
			logger.Error(dbCtx, "mark step running failed", zap.Int64("run_id", runID), zap.String("step_key", key), zap.Error(uErr))
			continue
		}
		stepByKey[key] = updated
		stepCtx, stepCancel := context.WithCancel(ctrl.ctx)
		ctrl.inFlight[key] = stepFlight{revision: updated.Revision, cancel: stepCancel}
		startedCount++

		outputsSnap := cloneNestedMap(stepOutputs)
		paramsSnap := cloneFlatMap(params)
		s.launchStep(stepCtx, stepCancel, ctrl, runRow, def, stepDef, updated, runVars, paramsSnap, outputsSnap)
	}

	s.recomputeAndPersistRunState(dbCtx, runRow, def, stepByKey, runVars, stepOutputs, startedCount > 0)
}

func (s *runService) recomputeAndPersistRunState(
	ctx context.Context,
	runRow gen.WorkflowRun,
	def *ir.Definition,
	stepByKey map[string]gen.WorkflowStepRun,
	runVars ir.RunVars,
	stepOutputs map[string]map[string]any,
	justStarted bool,
) {
	if consts.RunStatus(runRow.Status).IsTerminal() {
		return
	}

	var (
		hasRunning         bool
		hasWaitingApproval bool
		hasFailed          bool
		hasCancelled       bool
		hasPending         bool
		firstErr           *string
	)
	for _, st := range stepByKey {
		switch consts.StepStatus(st.Status) {
		case consts.StepStatusRunning:
			hasRunning = true
		case consts.StepStatusWaitingApproval:
			hasWaitingApproval = true
		case consts.StepStatusFailed:
			hasFailed = true
			if firstErr == nil && st.ErrorMessage != nil {
				firstErr = st.ErrorMessage
			}
		case consts.StepStatusCancelled:
			hasCancelled = true
		case consts.StepStatusPending:
			hasPending = true
		}
	}

	now := time.Now().UTC()
	var nextStatus consts.RunStatus
	var finishedAt *time.Time
	outputsBytes := runRow.Outputs
	errMsg := runRow.ErrorMessage

	switch {
	case justStarted || hasRunning:
		nextStatus = consts.RunStatusRunning
	case hasWaitingApproval:
		nextStatus = consts.RunStatusWaitingApproval
	case hasFailed:
		nextStatus = consts.RunStatusFailed
		finishedAt = &now
		if errMsg == nil {
			errMsg = firstErr
		}
	case hasCancelled:
		nextStatus = consts.RunStatusCancelled
		finishedAt = &now
	case !hasPending:
		topOutputs, rErr := renderTopOutputs(def, runVars, decodeJSONMap(runRow.Params), stepOutputs)
		if rErr != nil {
			msg := rErr.Error()
			errMsg = &msg
			nextStatus = consts.RunStatusFailed
			finishedAt = &now
		} else {
			if b, err := json.Marshal(topOutputs); err == nil {
				outputsBytes = b
			}
			nextStatus = consts.RunStatusSucceeded
			finishedAt = &now
		}
	default:
		nextStatus = consts.RunStatusRunning
	}

	_, err := dal.Get().UpdateRunState(ctx, gen.UpdateRunStateParams{
		ID:           runRow.ID,
		Status:       int16(nextStatus),
		Outputs:      outputsBytes,
		ErrorMessage: errMsg,
		StartedAt:    &now,
		FinishedAt:   finishedAt,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return
		}
		logger.Error(ctx, "update run state failed", zap.Int64("run_id", runRow.ID), zap.Error(err))
		return
	}
	if nextStatus.IsTerminal() {
		if nextStatus == consts.RunStatusCancelled {
			_ = dal.Get().CancelIncompleteStepRuns(ctx, runRow.ID)
		}
		s.cleanupController(runRow.ID)
	}
}

func (s *runService) launchStep(
	stepCtx context.Context,
	stepCancel context.CancelFunc,
	ctrl *runController,
	runRow gen.WorkflowRun,
	def *ir.Definition,
	stepDef *ir.StepDef,
	stepRow gen.WorkflowStepRun,
	runVars ir.RunVars,
	params map[string]any,
	stepOutputs map[string]map[string]any,
) {
	releaseFlight := func() bool {
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()
		if cur, ok := ctrl.inFlight[stepDef.Key]; ok && cur.revision == stepRow.Revision {
			delete(ctrl.inFlight, stepDef.Key)
			return true
		}
		return false
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			stepCancel()
			releaseFlight()
		}()

		exec, ok := s.executors[stepDef.Type]
		if !ok {
			releaseFlight()
			s.finishStep(runRow.ID, stepDef, stepRow, StepExecResult{
				Status:       consts.StepStatusFailed,
				ErrorMessage: fmt.Sprintf("executor for step type %q is not registered", stepDef.Type),
			})
			return
		}

		execCtx := &StepExecContext{
			RunID:              runRow.ID,
			StepRunID:          stepRow.ID,
			Step:               stepDef,
			Def:                def,
			RunVars:            runVars,
			Params:             params,
			StepOutputs:        stepOutputs,
			WorkspaceDir:       runRow.NormalizedRepoPath,
			WorkspaceMode:      runRow.WorkspaceMode,
			BranchName:         runRow.BranchName,
			BaseCommit:         runRow.BaseCommit,
			ExpectedHeadCommit: runRow.HeadCommit,
			SpecPath:           runRow.SpecPath,
			RetryFeedback:      stepRow.RetryFeedback,
			WorkerID:           runRow.WorkerID,
			Revision:           stepRow.Revision,
			Attempt:            stepRow.Attempt,
			ArtifactRefs:       decodeArtifactRefs(runRow.ArtifactRefs),
			DispatchTask:       s.dispatchWorkerTask,
		}
		res := exec.Execute(stepCtx, execCtx)
		stepRow.Attempt = execCtx.Attempt

		released := releaseFlight()
		if ctrl.ctx.Err() != nil {
			return
		}
		if stepCtx.Err() != nil {
			if released {
				s.scheduleAsync(runRow.ID)
			}
			return
		}
		s.finishStep(runRow.ID, stepDef, stepRow, res)
	}()
}

func (s *runService) finishStep(runID int64, stepDef *ir.StepDef, stepRow gen.WorkflowStepRun, res StepExecResult) {
	dbCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	curRun, err := dal.Get().GetRunByID(dbCtx, runID)
	if err != nil || consts.RunStatus(curRun.Status).IsTerminal() {
		return
	}

	now := time.Now().UTC()
	outBytes, _ := json.Marshal(nonNilMap(res.Outputs))
	artBytes, _ := json.Marshal(nonNilSlice(res.Artifacts))
	var errMsg *string
	if res.ErrorMessage != "" {
		msg := res.ErrorMessage
		errMsg = &msg
	}

	finalAttempt := maxInt32(stepRow.Attempt, 1)
	var attFinishedAt *time.Time
	if res.Status.IsTerminal() {
		attFinishedAt = &now
	}
	_ = retryDB(dbCtx, "finishStep.upsert_attempt", func(rctx context.Context) error {
		_, uErr := dal.Get().UpsertStepAttempt(rctx, gen.UpsertStepAttemptParams{
			RunID:        runID,
			StepKey:      stepDef.Key,
			Revision:     stepRow.Revision,
			Attempt:      finalAttempt,
			Status:       int16(res.Status),
			Stdout:       res.Stdout,
			Stderr:       res.Stderr,
			ExitCode:     res.ExitCode,
			Artifacts:    artBytes,
			Outputs:      outBytes,
			ErrorMessage: errMsg,
			StartedAt:    derefTime(stepRow.StartedAt, now),
			FinishedAt:   attFinishedAt,
		})
		return uErr
	})

	// 若在 git_worktree 模式下产生了新提交（含初始未提交 Spec 提交或步骤提交），同步更新 Run 的 head_commit / delivery_status / diff 摘要。
	if curRun.WorkspaceMode == "git_worktree" && (res.CommitSHA != "" || res.SpecCommitted || (res.HeadCommit != "" && res.HeadCommit != curRun.HeadCommit)) {
		newHead := res.HeadCommit
		if newHead == "" {
			newHead = res.CommitSHA
		}
		if newHead != "" {
			nextDelivery := curRun.DeliveryStatus
			if newHead != curRun.BaseCommit && (nextDelivery == consts.DeliveryStatusNone || nextDelivery == "") {
				nextDelivery = consts.DeliveryStatusPending
			} else if res.CommitSHA != "" && nextDelivery != consts.DeliveryStatusDiscarded {
				nextDelivery = consts.DeliveryStatusPending
			}
			_ = retryDB(dbCtx, "finishStep.update_run_git_progress", func(rctx context.Context) error {
				return dal.Get().UpdateRunGitProgress(rctx, gen.UpdateRunGitProgressParams{
					ID:             runID,
					HeadCommit:     newHead,
					DeliveryStatus: nextDelivery,
					DiffStat:       res.DiffStat,
					DiffPatch:      truncateStringBytes(res.DiffPatch, maxStoredDiffPatchBytes),
				})
			})
		}
	}

	var stepFinishedAt *time.Time
	if res.Status.IsTerminal() {
		stepFinishedAt = &now
	}
	_, err = dal.Get().UpdateStepRunStateIfActive(dbCtx, gen.UpdateStepRunStateIfActiveParams{
		RunID:        runID,
		StepKey:      stepDef.Key,
		Status:       int16(res.Status),
		Revision:     stepRow.Revision,
		Attempt:      finalAttempt,
		ExitCode:     res.ExitCode,
		Output:       outBytes,
		ErrorMessage: errMsg,
		StartedAt:    stepRow.StartedAt,
		FinishedAt:   stepFinishedAt,
		BaseCommit:   res.StepBaseCommit,
		CommitSha:    res.CommitSHA,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			logger.Info(dbCtx, "ignoring stale step completion (run terminal or revision superseded)",
				zap.Int64("run_id", runID), zap.String("step_key", stepDef.Key), zap.Int32("revision", stepRow.Revision))
			if latestRun, gErr := dal.Get().GetRunByID(dbCtx, runID); gErr == nil && !consts.RunStatus(latestRun.Status).IsTerminal() {
				s.scheduleAsync(runID)
			}
			return
		}
		logger.Error(dbCtx, "persist finished step state failed",
			zap.Int64("run_id", runID), zap.String("step_key", stepDef.Key), zap.Error(err))
		return
	}

	s.dispatch(runID)
}

func renderTopOutputs(def *ir.Definition, runVars ir.RunVars, params map[string]any, stepOutputs map[string]map[string]any) (map[string]any, error) {
	res := make(map[string]any, len(def.Outputs))
	for k, expr := range def.Outputs {
		rendered, err := ir.RenderTemplate(expr, runVars, params, stepOutputs)
		if err != nil {
			return nil, fmt.Errorf("render top output %q (%s): %w", k, expr, err)
		}
		res[k] = rendered
	}
	return res, nil
}

func runVarsFromRow(r gen.WorkflowRun) ir.RunVars {
	branch := ""
	if r.WorkspaceMode == "git_worktree" {
		branch = r.BranchName
	}
	return ir.RunVars{
		SpecPath: r.SpecPath,
		Branch:   branch,
	}
}

func toRunDetail(r gen.WorkflowRun, steps []gen.WorkflowStepRun) RunDetail {
	stepDTOs := make([]StepRunDetail, 0, len(steps))
	for _, st := range steps {
		stepDTOs = append(stepDTOs, toStepRunDetail(st))
	}
	return RunDetail{
		ID:                 r.ID,
		WorkflowID:         r.WorkflowID,
		WorkflowVersion:    r.WorkflowVersion,
		Status:             consts.RunStatus(r.Status).String(),
		ProjectID:          r.ProjectID,
		ProjectKey:         r.ProjectKey,
		ProjectName:        r.ProjectName,
		SpecPath:           r.SpecPath,
		WorkspaceMode:      r.WorkspaceMode,
		BranchName:         r.BranchName,
		BaseBranch:         r.BaseBranch,
		BaseCommit:         r.BaseCommit,
		HeadCommit:         r.HeadCommit,
		DeliveryStatus:     r.DeliveryStatus,
		MergedTargetBranch: r.MergedTargetBranch,
		MergeCommitSHA:     r.MergeCommitSha,
		MergedAt:           r.MergedAt,
		MergedBy:           r.MergedBy,
		DiffStat:           r.DiffStat,
		TriggerType:        consts.TriggerType(r.TriggerType).String(),
		TriggeredByUserID:  r.TriggeredByUserID,
		TriggeredBy:        r.TriggeredBy,
		Params:             decodeJSONMap(r.Params),
		Outputs:            decodeJSONMap(r.Outputs),
		DefinitionSnapshot: append(json.RawMessage(nil), r.DefinitionSnapshot...),
		ErrorMessage:       r.ErrorMessage,
		StartedAt:          r.StartedAt,
		FinishedAt:         r.FinishedAt,
		CreatedAt:          r.CreatedAt,
		Steps:              stepDTOs,
	}
}

func toStepRunDetail(st gen.WorkflowStepRun) StepRunDetail {
	reviewFiles := make([]string, 0)
	if len(st.ReviewFiles) > 0 {
		_ = json.Unmarshal(st.ReviewFiles, &reviewFiles)
	}
	if reviewFiles == nil {
		reviewFiles = make([]string, 0)
	}
	return StepRunDetail{
		StepKey:          st.StepKey,
		Type:             st.StepType,
		Status:           consts.StepStatus(st.Status).String(),
		Revision:         st.Revision,
		Attempt:          st.Attempt,
		BaseCommit:       st.BaseCommit,
		CommitSHA:        st.CommitSha,
		ExitCode:         st.ExitCode,
		Outputs:          decodeJSONMap(st.Output),
		ErrorMessage:     st.ErrorMessage,
		ShowGitDiff:      st.ShowGitDiff,
		ReviewFiles:      reviewFiles,
		ApprovedByUserID: st.ApprovedByUserID,
		ApprovedBy:       st.ApprovedBy,
		ApprovalComment:  st.ApprovalComment,
		StartedAt:        st.StartedAt,
		FinishedAt:       st.FinishedAt,
	}
}

func toStepLogsDetail(att gen.WorkflowStepAttempt) StepLogsDetail {
	var artifacts []string
	if len(att.Artifacts) > 0 {
		_ = json.Unmarshal(att.Artifacts, &artifacts)
	}
	if artifacts == nil {
		artifacts = []string{}
	}
	started := att.StartedAt
	return StepLogsDetail{
		RunID:        att.RunID,
		StepKey:      att.StepKey,
		Revision:     att.Revision,
		Attempt:      att.Attempt,
		Status:       consts.StepStatus(att.Status).String(),
		Stdout:       att.Stdout,
		Stderr:       att.Stderr,
		ExitCode:     att.ExitCode,
		Artifacts:    artifacts,
		Outputs:      decodeJSONMap(att.Outputs),
		ErrorMessage: att.ErrorMessage,
		StartedAt:    &started,
		FinishedAt:   att.FinishedAt,
	}
}

func loadStepOutputsMap(ctx context.Context, runID int64) map[string]map[string]any {
	steps, err := dal.Get().ListStepRunsByRunID(ctx, runID)
	if err != nil {
		return map[string]map[string]any{}
	}
	out := make(map[string]map[string]any, len(steps))
	for _, st := range steps {
		out[st.StepKey] = decodeJSONMap(st.Output)
	}
	return out
}

func decodeArtifactRefs(raw []byte) map[string]ArtifactRefEntry {
	out := make(map[string]ArtifactRefEntry)
	if len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		return make(map[string]ArtifactRefEntry)
	}
	return out
}

func decodeJSONMap(raw []byte) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func cloneFlatMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func cloneNestedMap(src map[string]map[string]any) map[string]map[string]any {
	dst := make(map[string]map[string]any, len(src))
	for k, inner := range src {
		dst[k] = cloneFlatMap(inner)
	}
	return dst
}

func derefTime(t *time.Time, fallback time.Time) time.Time {
	if t != nil {
		return *t
	}
	return fallback
}

func maxInt32(a, b int32) int32 {
	if a > b {
		return a
	}
	return b
}

func truncateStringBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes]
}

func detectArtifactContentType(relPath string, data []byte) string {
	ext := strings.ToLower(filepath.Ext(relPath))
	switch ext {
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".yaml", ".yml":
		return "text/yaml; charset=utf-8"
	case ".txt", ".log":
		return "text/plain; charset=utf-8"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	if len(data) == 0 {
		return "text/plain; charset=utf-8"
	}
	return http.DetectContentType(data)
}

func isUniqueConstraintError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
