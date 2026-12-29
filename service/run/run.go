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
	"path/filepath"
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
	wfsvc "github.com/richard667/forgeflow/service/workflow"
	"go.uber.org/zap"
)

// CreateRunInput 定义触发 Workflow 执行实例的输入参数。
type CreateRunInput struct {
	WorkflowID        int64
	TriggerType       consts.TriggerType
	TriggeredBy       string
	TriggeredByUserID *int64
	Params            map[string]any
	ExpectedVersion   *int32
}

// StepRunDetail 表示单个步骤实例的领域模型。
type StepRunDetail struct {
	StepKey          string         `json:"step_key"`
	Type             string         `json:"type"`
	Status           string         `json:"status"`
	Revision         int32          `json:"revision"`
	Attempt          int32          `json:"attempt"`
	ExitCode         *int32         `json:"exit_code,omitempty"`
	Outputs          map[string]any `json:"outputs"`
	ErrorMessage     *string        `json:"error_message,omitempty"`
	ApprovedByUserID *int64         `json:"approved_by_user_id,omitempty"`
	ApprovedBy       string         `json:"approved_by,omitempty"`
	ApprovalComment  string         `json:"approval_comment,omitempty"`
	StartedAt        *time.Time     `json:"started_at,omitempty"`
	FinishedAt       *time.Time     `json:"finished_at,omitempty"`
}

// RunDetail 表示执行实例完整详情的领域模型。
type RunDetail struct {
	ID                 int64           `json:"id"`
	WorkflowID         int64           `json:"workflow_id"`
	WorkflowVersion    int32           `json:"workflow_version"`
	Status             string          `json:"status"`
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

// StepLogsDetail 表示步骤执行日志与产物清单。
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

// ArtifactContent 表示产物文件的读取结果。
type ArtifactContent struct {
	ContentType string
	Data        []byte
}

// ChatMessageDetail 表示 chat 节点历史对话消息（Spec 003）。
type ChatMessageDetail struct {
	Revision        int32     `json:"revision"`
	Turn            int32     `json:"turn"`
	Role            string    `json:"role"`
	Content         string    `json:"content"`
	ReadyToComplete bool      `json:"ready_to_complete,omitempty"`
	DraftSpec       *string   `json:"draft_spec,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// ChatReplyDetail 表示向 chat 节点发送用户消息后的同步回复（Spec 003）。
type ChatReplyDetail struct {
	Turn             int32   `json:"turn"`
	Revision         int32   `json:"revision"`
	AssistantMessage string  `json:"assistant_message"`
	ReadyToComplete  bool    `json:"ready_to_complete"`
	DraftSpec        *string `json:"draft_spec,omitempty"`
}

// ChatConfirmDetail 表示确认定稿 chat 节点的响应（Spec 003）。
type ChatConfirmDetail struct {
	StepKey  string         `json:"step_key"`
	Revision int32          `json:"revision"`
	Status   string         `json:"status"`
	Outputs  map[string]any `json:"outputs"`
}

// StepExecutor 抽象单个节点类型的执行器，便于 Spec 002/003 分模块扩展。
type StepExecutor interface {
	Execute(ctx context.Context, execCtx *StepExecContext) StepExecResult
}

// StepExecContext 封装步骤执行所需的全部上下文。
type StepExecContext struct {
	RunID         int64
	StepRunID     int64
	Step          *ir.StepDef
	Def           *ir.Definition
	Params        map[string]any
	StepOutputs   map[string]map[string]any
	WorkspaceDir  string
	WorkspaceMode string
	WorkerID      *int64
	CLISessionID  string
	Revision      int32
	Attempt       int32
	WorkspaceMu   *sync.Mutex
	DispatchTask  DispatchWorkerTaskFunc
}

// StepExecResult 封装步骤执行结果。
type StepExecResult struct {
	Status       consts.StepStatus
	Stdout       string
	Stderr       string
	ExitCode     *int32
	Artifacts    []string
	Outputs      map[string]any
	ErrorMessage string
	// PushBack 仅用于 agent 节点评审不通过触发打回续聊（Spec 003 B8）。
	PushBack *PushBackAction
}

// PushBackAction 描述评审打回目标 chat 节点的动作。
type PushBackAction struct {
	TargetStepKey string
	MaxRevisions  int
	Comments      string
}

// RunListFilter 定义运行历史查询的可选过滤与统一服务端页码分页条件（RFC 004 / Spec 002 B13）。
type RunListFilter struct {
	WorkflowID  *int64
	Status      *consts.RunStatus
	TriggeredBy string
	Keyword     string
	Page        int
	PageSize    int
}

// RunSummary 表示运行历史列表中的单条摘要记录。
type RunSummary struct {
	ID              int64      `json:"id"`
	WorkflowID      int64      `json:"workflow_id"`
	WorkflowKey     string     `json:"workflow_key"`
	WorkflowName    string     `json:"workflow_name"`
	WorkflowVersion int32      `json:"workflow_version"`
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

// ApproveStepInput 定义人工审批输入参数（含操作人归属）。
type ApproveStepInput struct {
	RunID            int64
	StepKey          string
	Approved         bool
	Comment          string
	ApprovedByUserID *int64
	ApprovedBy       string
}

// RunService 定义工作流执行实例领域服务接口。
type RunService interface {
	CreateRun(ctx context.Context, in CreateRunInput) (RunDetail, error)
	ListRuns(ctx context.Context, filter RunListFilter) (RunListResult, error)
	GetRun(ctx context.Context, runID int64) (RunDetail, error)
	GetStepLogs(ctx context.Context, runID int64, stepKey string, revision, attempt *int32) (StepLogsDetail, error)
	ReadArtifact(ctx context.Context, runID int64, relPath string) (ArtifactContent, error)
	ApproveStep(ctx context.Context, in ApproveStepInput) (StepRunDetail, error)
	CancelRun(ctx context.Context, runID int64) (RunDetail, error)

	// Spec 003 chat 节点交互方法。
	SendChatMessage(ctx context.Context, runID int64, stepKey, content string) (ChatReplyDetail, error)
	ConfirmChatStep(ctx context.Context, runID int64, stepKey, specContent string) (ChatConfirmDetail, error)
	ListChatMessages(ctx context.Context, runID int64, stepKey string) ([]ChatMessageDetail, error)

	// Spec 002 B14 Worker 长轮询任务协议方法。
	PollWorkerTask(ctx context.Context, workerID int64, timeoutSec int) (*WorkerTaskDTO, error)
	AppendWorkerTaskLogs(ctx context.Context, workerID, taskID int64, stdout, stderr string) error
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
	mu          sync.Mutex
	workspaceMu sync.Mutex
	ctx         context.Context
	cancel      context.CancelFunc
	inFlight    map[string]stepFlight
}

type runService struct {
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

// NewRunService 构造工作流执行引擎领域服务。
func NewRunService() RunService {
	baseCtx, baseCancel := context.WithCancel(context.Background())
	svc := &runService{
		baseCtx:      baseCtx,
		baseCancel:   baseCancel,
		controllers:  make(map[int64]*runController),
		workerNotify: make(map[int64]chan struct{}),
		taskWaiters:  make(map[int64]chan WorkerTaskCompletion),
		executors:    make(map[string]StepExecutor),
	}
	svc.executors[consts.StepTypeCommand] = &commandExecutor{}
	svc.executors[consts.StepTypeChat] = &chatExecutor{}
	svc.executors[consts.StepTypeAgent] = &agentExecutor{}
	svc.executors[consts.StepTypeHarness] = &harnessExecutor{}
	return svc
}

// RegisterExecutor 注册或覆盖指定节点类型的执行器（供 Spec 003 注入或测试替换）。
func (s *runService) RegisterExecutor(stepType string, exec StepExecutor) {
	s.executors[stepType] = exec
}

// RecoverOnStartup 在服务启动时在同一事务内扫描并清理重启瞬间滞留的孤儿任务、步骤与实例（R04 / Spec 002 B5）。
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

// EnsureRecovered 供健康检查（/readyz）确认启动期孤儿清理已完成（F11）。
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

// CreateRun 创建工作流执行实例并异步启动 DAG 调度（Spec 002 B4 / R48 / R49）。
func (s *runService) CreateRun(ctx context.Context, in CreateRunInput) (RunDetail, error) {
	if in.WorkflowID <= 0 {
		return RunDetail{}, errcode.InvalidParam("invalid workflow id")
	}
	// R48: 启动期孤儿清理完成前禁止创建新 Run，杜绝首次 poll 补偿恢复误杀本次启动后创建的新 Run。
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
	// R38: 支持可选 expected_version 校验，防止另一窗口发布新版本后静默运行非预期版本。
	if in.ExpectedVersion != nil {
		if *in.ExpectedVersion <= 0 {
			return RunDetail{}, errcode.InvalidParam("expected_version must be positive")
		}
		if wf.Version != *in.ExpectedVersion {
			return RunDetail{}, errcode.Conflict(fmt.Sprintf("workflow version conflict: expected v%d, current is v%d", *in.ExpectedVersion, wf.Version))
		}
	}

	resolvedSnapshot, def, err := wfsvc.ResolveBindingsFromDAL(ctx, wf.WorkerID, wf.Definition)
	if err != nil {
		return RunDetail{}, err
	}

	mergedParams, err := ir.ValidateAndMergeParams(def, in.Params)
	if err != nil {
		return RunDetail{}, errcode.InvalidParam(err.Error())
	}

	paramsRaw, err := json.Marshal(mergedParams)
	if err != nil {
		return RunDetail{}, fmt.Errorf("marshal run params: %w", err)
	}

	wsMode := wf.WorkspaceMode
	if strings.TrimSpace(wsMode) == "" {
		wsMode = "isolated_copy"
	}
	baseWorkspace := strings.TrimSpace(wf.WorkspacePath)
	if baseWorkspace == "" {
		baseWorkspace = strings.TrimSpace(def.Workspace)
	}
	// R49: 仅当未绑定 Worker 或绑定本机内置 Worker 时才调用本机 EvalSymlinks；远端路径仅做词法 Clean，绝不被 Server 本机文件系统改写。
	isLocalWorker := wf.WorkerID == nil
	if wf.WorkerID != nil {
		if wm, wErr := wfsvc.LookupBoundWorkerMeta(ctx, wf.WorkerID); wErr == nil && wm != nil {
			isLocalWorker = wm.IsBuiltin
		}
	}
	baseWorkspace = normalizeWorkspacePath(baseWorkspace, isLocalWorker)

	// Spec 002 B15 / R06: in_place 模式下，同一 (worker_id, workspace_path) 仅允许一个非终态 Run 执行。
	// 应用层先做快速检查，数据库由部分唯一索引 uq_workflow_runs_active_in_place 保证强并发互斥。
	if wf.WorkerID != nil && wsMode == "in_place" && baseWorkspace != "" {
		cnt, cErr := dal.Get().CountActiveInPlaceRuns(ctx, gen.CountActiveInPlaceRunsParams{
			WorkerID:     wf.WorkerID,
			WorkspaceDir: baseWorkspace,
		})
		if cErr != nil {
			return RunDetail{}, fmt.Errorf("check active in_place runs: %w", cErr)
		}
		if cnt > 0 {
			return RunDetail{}, errcode.Conflict("workspace is currently locked by an active in_place run")
		}
	}

	var createdRun gen.WorkflowRun
	var createdSteps []gen.WorkflowStepRun

	err = dal.WithTx(ctx, func(q gen.Querier) error {
		runRow, txErr := q.CreateRun(ctx, gen.CreateRunParams{
			WorkflowID:         wf.ID,
			WorkflowVersion:    wf.Version,
			Status:             int16(consts.RunStatusPending),
			TriggerType:        int16(in.TriggerType),
			TriggeredBy:        in.TriggeredBy,
			TriggeredByUserID:  in.TriggeredByUserID,
			Params:             paramsRaw,
			DefinitionSnapshot: resolvedSnapshot,
			WorkspaceDir:       baseWorkspace,
			Outputs:            []byte(`{}`),
			WorkerID:           wf.WorkerID,
			WorkspaceMode:      wsMode,
		})
		if txErr != nil {
			if isUniqueConstraintError(txErr) {
				return errcode.Conflict("workspace is currently locked by an active in_place run")
			}
			return fmt.Errorf("create workflow run: %w", txErr)
		}

		wsDir := baseWorkspace
		if strings.TrimSpace(wsDir) == "" {
			wsBase := filepath.Join(os.TempDir(), "forgeflow-workspaces")
			if mkErr := os.MkdirAll(wsBase, 0o750); mkErr != nil {
				return fmt.Errorf("create run workspace base %q: %w", wsBase, mkErr)
			}
			var tmpErr error
			wsDir, tmpErr = os.MkdirTemp(wsBase, fmt.Sprintf("run-%d-*", runRow.ID))
			if tmpErr != nil {
				return fmt.Errorf("create isolated run workspace: %w", tmpErr)
			}
		} else if wf.WorkerID == nil {
			if mkErr := os.MkdirAll(wsDir, 0o750); mkErr != nil {
				return fmt.Errorf("create run workspace %q: %w", wsDir, mkErr)
			}
		}
		if wsDir != runRow.WorkspaceDir {
			if updErr := q.UpdateRunWorkspace(ctx, gen.UpdateRunWorkspaceParams{
				ID:           runRow.ID,
				WorkspaceDir: wsDir,
			}); updErr != nil {
				return fmt.Errorf("update run workspace: %w", updErr)
			}
			runRow.WorkspaceDir = wsDir
		}

		steps := make([]gen.WorkflowStepRun, 0, len(def.Steps))
		for i := range def.Steps {
			st := def.Steps[i]
			sr, sErr := q.CreateStepRun(ctx, gen.CreateStepRunParams{
				RunID:    runRow.ID,
				StepKey:  st.Key,
				Status:   int16(consts.StepStatusPending),
				Output:   []byte(`{}`),
				StepType: st.Type,
				Revision: 1,
				Attempt:  0,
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
	defaultRunPageSize = 20
	maxRunPageSize     = 100
	// maxArtifactReadBytes 限制单次 ReadArtifact 读取的最大文件体积（16 MiB），超限返回 413。
	maxArtifactReadBytes = 16 << 20
)

// retryDB 对关键后台状态回写执行有限次短退避重试，跳过 pgx.ErrNoRows 与业务错误，耗尽后记录结构化 Error 日志。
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

// ListRuns 按 (created_at DESC, id DESC) 执行统一服务端页码分页（Spec 002 B13 / RFC 004）。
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

// ReadArtifact 安全读取指定 Run 工作区内的产物文件内容（Spec 002 B9）。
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
	// R15/F08: 非 in_place 的 Worker Run 仅从该 Run 的独立归档目录读取产物，绝不回退读 Server 源仓库陈旧文件。
	var candidateRoots []string
	if runRow.WorkerID != nil && strings.TrimSpace(runRow.WorkspaceMode) != "in_place" {
		candidateRoots = []string{runArtifactRoot(runRow.ID, runRow.WorkspaceDir, runRow.WorkspaceMode, true)}
	} else if runRow.WorkspaceDir != "" {
		candidateRoots = []string{runRow.WorkspaceDir}
	}
	if len(candidateRoots) == 0 {
		return ArtifactContent{}, errcode.NotFound("artifact not found")
	}

	for _, root := range candidateRoots {
		fullPath, _, err := ir.ResolveWorkspacePath(root, cleaned)
		if err != nil {
			return ArtifactContent{}, errcode.InvalidParam(err.Error())
		}

		absRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return ArtifactContent{}, fmt.Errorf("resolve workspace symlinks: %w", err)
		}
		realTarget, err := filepath.EvalSymlinks(fullPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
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
				continue
			}
			return ArtifactContent{}, fmt.Errorf("stat artifact: %w", err)
		}
		if info.IsDir() {
			continue
		}
		if info.Size() > maxArtifactReadBytes {
			return ArtifactContent{}, errcode.PayloadTooLarge(fmt.Sprintf("artifact %q exceeds maximum read size (%d MiB)", cleaned, maxArtifactReadBytes>>20))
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
			return ArtifactContent{}, errcode.PayloadTooLarge(fmt.Sprintf("artifact %q exceeds maximum read size (%d MiB)", cleaned, maxArtifactReadBytes>>20))
		}

		ct := detectArtifactContentType(cleaned, data)
		return ArtifactContent{ContentType: ct, Data: data}, nil
	}
	return ArtifactContent{}, errcode.NotFound("artifact not found")
}

// ApproveStep 对处于 waiting_approval 的人工审批步骤执行同意或拒绝，并记录审批操作人（Spec 002 B11 / RFC 004）。
func (s *runService) ApproveStep(ctx context.Context, in ApproveStepInput) (StepRunDetail, error) {
	runID, stepKey, approved, comment := in.RunID, in.StepKey, in.Approved, in.Comment
	if runID <= 0 || strings.TrimSpace(stepKey) == "" {
		return StepRunDetail{}, errcode.InvalidParam("invalid run id or step key")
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
		"approved": approved,
		"comment":  comment,
	}
	rawApprovalBytes, _ := json.Marshal(rawApprovalMap)
	outMap := rawApprovalMap
	if def, dErr := ir.ValidateDefinition(runRow.DefinitionSnapshot); dErr == nil {
		if stepDef, ok := def.StepMap[stepKey]; ok && len(stepDef.Outputs) > 0 {
			extracted, _, exErr := extractStepOutputs(stepDef, runRow.WorkspaceDir, decodeJSONMap(runRow.Params), loadStepOutputsMap(ctx, runID), string(rawApprovalBytes), rawApprovalMap)
			if exErr != nil {
				return StepRunDetail{}, errcode.InvalidParam(exErr.Error())
			}
			outMap = extracted
		}
	}
	outBytes, _ := json.Marshal(outMap)

	// F06: 在同一事务内锁定 Run 行并原子完成 CAS + 终态更新 + Attempt 写入，杜绝半途失败导致步骤卡死在 running。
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
			if errors.Is(uErr, pgx.ErrNoRows) {
				return errcode.Conflict("run is already in terminal state")
			}
			return fmt.Errorf("update approved step state: %w", uErr)
		}

		if _, aErr := q.UpsertStepAttempt(ctx, gen.UpsertStepAttemptParams{
			RunID:        runID,
			StepKey:      stepKey,
			Revision:     stepRow.Revision,
			Attempt:      maxInt32(stepRow.Attempt, 1),
			Status:       int16(nextStatus),
			Stdout:       fmt.Sprintf("approved=%v comment=%s\n", approved, comment),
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

	// 同步推进一步并唤醒后续节点调度，确保调用方随后查询状态一致。
	s.dispatch(runID)
	return toStepRunDetail(updated), nil
}

// CancelRun 取消处于非终态的执行实例并终止所有在途子进程与模型调用（Spec 002 B12 / F06 / R48）。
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

	// 先取消内存中的执行上下文，立即向在途子进程组/HTTP 请求传播取消信号。
	s.cancelController(runID)

	now := time.Now().UTC()
	var updatedRun gen.WorkflowRun
	var updatedSteps []gen.WorkflowStepRun

	// F06: 在事务内使用 SELECT ... FOR UPDATE 锁定 workflow_runs 行，与 handlePushBack/ApproveStep 严格串行化。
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

	// 等待并发中的 dispatch 释放控制器锁，同时取消并清空全部在途步骤登记，确保无延迟步骤写回（F06）。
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

	// 1. 若有步骤已 failed 或 cancelled，将其所有仍为 pending 的传递下游步骤置为 skipped（Spec 002 B6 / F06 / F10）。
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

	// 2. 查找所有就绪的 pending 节点（所有 depends_on 均为 succeeded）。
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
			// F03: 旧修订在途协程已被新修订取代，立即取消并摘除，防止新修订永久卡死在 pending。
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

	// 3. 推进就绪节点（approval 直接进入 waiting_approval；其余节点置为 running 并异步并行执行）。
	params := decodeJSONMap(runRow.Params)
	startedCount := 0
	for _, key := range readyKeys {
		stepDef := def.StepMap[key]
		sr := stepByKey[key]
		if stepDef.Type == consts.StepTypeApproval {
			updated, uErr := dal.Get().UpdateStepRunStateIfActive(dbCtx, gen.UpdateStepRunStateIfActiveParams{
				RunID:        runID,
				StepKey:      key,
				Status:       int16(consts.StepStatusWaitingApproval),
				Revision:     sr.Revision,
				Attempt:      maxInt32(sr.Attempt, 1),
				ExitCode:     nil,
				Output:       sr.Output,
				ErrorMessage: nil,
				StartedAt:    &now,
				FinishedAt:   nil,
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
		})
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				// F06: Run 已并发终态（如取消）或 revision 已变更，立即中止不再启动新协程。
				return
			}
			logger.Error(dbCtx, "mark step running failed", zap.Int64("run_id", runID), zap.String("step_key", key), zap.Error(uErr))
			continue
		}
		stepByKey[key] = updated
		stepCtx, stepCancel := context.WithCancel(ctrl.ctx)
		ctrl.inFlight[key] = stepFlight{revision: updated.Revision, cancel: stepCancel}
		startedCount++

		// 深拷贝上游 outputs 快照，确保并行协程无共享 map 竞争。
		outputsSnap := cloneNestedMap(stepOutputs)
		paramsSnap := cloneFlatMap(params)
		s.launchStep(stepCtx, stepCancel, ctrl, runRow, def, stepDef, updated, paramsSnap, outputsSnap)
	}

	// 4. 根据全部步骤当前状态计算 Run 状态并持久化（Spec 002 B5 & B6）。
	s.recomputeAndPersistRunState(dbCtx, runRow, def, stepByKey, stepOutputs, startedCount > 0)
}

func (s *runService) recomputeAndPersistRunState(
	ctx context.Context,
	runRow gen.WorkflowRun,
	def *ir.Definition,
	stepByKey map[string]gen.WorkflowStepRun,
	stepOutputs map[string]map[string]any,
	justStarted bool,
) {
	if consts.RunStatus(runRow.Status).IsTerminal() {
		return
	}

	var (
		hasRunning         bool
		hasWaitingInput    bool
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
		case consts.StepStatusWaitingInput:
			hasWaitingInput = true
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
	case hasWaitingInput:
		// Spec 002 B5: 无 running 且无就绪步骤时，waiting_input 优先于 waiting_approval。
		nextStatus = consts.RunStatusWaitingInput
	case hasWaitingApproval:
		nextStatus = consts.RunStatusWaitingApproval
	case hasFailed:
		nextStatus = consts.RunStatusFailed
		finishedAt = &now
		if errMsg == nil {
			errMsg = firstErr
		}
	case hasCancelled:
		// R10: 存在已取消步骤时，禁止判定 Run 为 succeeded。
		nextStatus = consts.RunStatusCancelled
		finishedAt = &now
	case !hasPending:
		// 全部步骤终结且无失败/取消，汇总顶层 outputs；若表达式渲染失败则置 Run failed（R12）。
		topOutputs, rErr := renderTopOutputs(def, decodeJSONMap(runRow.Params), stepOutputs)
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
			// Run 已进入终态（如并发取消），保持终态不被覆盖（R07）。
			return
		}
		logger.Error(ctx, "update run state failed", zap.Int64("run_id", runRow.ID), zap.Error(err))
		return
	}
	if nextStatus.IsTerminal() {
		// R10: Run 进入 cancelled 终态时同步清理任何残留未完成步骤，确保终态 Run 不含 pending/waiting 步骤。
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
			s.finishStep(runRow.ID, def, stepDef, stepRow, StepExecResult{
				Status:       consts.StepStatusFailed,
				ErrorMessage: fmt.Sprintf("executor for step type %q is not registered", stepDef.Type),
			})
			return
		}

		execCtx := &StepExecContext{
			RunID:         runRow.ID,
			StepRunID:     stepRow.ID,
			Step:          stepDef,
			Def:           def,
			Params:        params,
			StepOutputs:   stepOutputs,
			WorkspaceDir:  runRow.WorkspaceDir,
			WorkspaceMode: runRow.WorkspaceMode,
			WorkerID:      runRow.WorkerID,
			CLISessionID:  stepRow.CliSessionID,
			Revision:      stepRow.Revision,
			Attempt:       stepRow.Attempt,
			WorkspaceMu:   &ctrl.workspaceMu,
			DispatchTask:  s.dispatchWorkerTask,
		}
		res := exec.Execute(stepCtx, execCtx)
		stepRow.Attempt = execCtx.Attempt

		released := releaseFlight()
		// 若运行期间整个 Run 已被取消，直接退出不覆盖 cancelled 状态。
		if ctrl.ctx.Err() != nil {
			return
		}
		// F03: 若仅本步骤旧修订被评审打回取消，不回写陈旧状态，并兜底触发一次调度推进新修订。
		if stepCtx.Err() != nil {
			if released {
				s.scheduleAsync(runRow.ID)
			}
			return
		}
		s.finishStep(runRow.ID, def, stepDef, stepRow, res)
	}()
}

func (s *runService) finishStep(runID int64, def *ir.Definition, stepDef *ir.StepDef, stepRow gen.WorkflowStepRun, res StepExecResult) {
	dbCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 再次检查 Run 是否在执行期间已被取消。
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

	finalAttempt := stepRow.Attempt
	if finalAttempt <= 0 {
		finalAttempt = 1
	}

	// 记录本次尝试日志与输出（含历史修订审计），失败时执行有限次重试并记录错误日志。
	var attFinishedAt *time.Time
	if res.Status.IsTerminal() || res.PushBack != nil {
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

	// 若触发了 Spec 003 B8 评审打回续聊，交由 push_back 处理器处理。
	if res.PushBack != nil {
		if handled := s.handlePushBack(dbCtx, curRun, def, stepDef, stepRow, &res); handled {
			return
		}
		// 若打回事务重试后仍失败，刷新 errMsg 确保明确记录打回失败原因。
		if res.ErrorMessage != "" {
			msg := res.ErrorMessage
			errMsg = &msg
		}
	}

	var stepFinishedAt *time.Time
	if res.Status.IsTerminal() {
		stepFinishedAt = &now
	}
	// R07/R08: 仅当 Run 仍处于非终态且步骤 revision 未被评审打回递增时才回写步骤状态；过期分支仅留存 attempt 日志。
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
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			logger.Info(dbCtx, "ignoring stale step completion (run terminal or revision superseded)",
				zap.Int64("run_id", runID), zap.String("step_key", stepDef.Key), zap.Int32("revision", stepRow.Revision))
			// F03: 若 Run 未终态（如旧修订被新修订取代），兜底触发一次调度避免新修订残留 pending。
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

func renderTopOutputs(def *ir.Definition, params map[string]any, stepOutputs map[string]map[string]any) (map[string]any, error) {
	res := make(map[string]any, len(def.Outputs))
	for k, expr := range def.Outputs {
		rendered, err := ir.RenderTemplate(expr, params, stepOutputs)
		if err != nil {
			return nil, fmt.Errorf("render top output %q (%s): %w", k, expr, err)
		}
		res[k] = rendered
	}
	return res, nil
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
	return StepRunDetail{
		StepKey:          st.StepKey,
		Type:             st.StepType,
		Status:           consts.StepStatus(st.Status).String(),
		Revision:         st.Revision,
		Attempt:          st.Attempt,
		ExitCode:         st.ExitCode,
		Outputs:          decodeJSONMap(st.Output),
		ErrorMessage:     st.ErrorMessage,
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

func normalizeWorkspacePath(raw string, evalLocalSymlinks bool) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	if evalLocalSymlinks {
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			return filepath.Clean(resolved)
		}
	}
	return clean
}

func isUniqueConstraintError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
