package run

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/pkg/llm"
	assistantsvc "github.com/richard667/forgeflow/service/assistant"
	"github.com/richard667/forgeflow/service/ir"
	"go.uber.org/zap"
)

// WorkerChatTurn 表示下发给 Worker 的历史对话消息条目（用于 CLI Session Resume 失败时兜底拼接）。
type WorkerChatTurn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// WorkerArtifactUpload 表示 Worker 上传回 Server 的文本产物文件。
type WorkerArtifactUpload struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// WorkerTaskPayload 表示 Server 下发给 Worker 的自包含步骤执行载荷（Spec 002 B14 / Spec 003 B12）。
type WorkerTaskPayload struct {
	WorkspacePath    string                       `json:"workspace_path"`
	WorkspaceMode    string                       `json:"workspace_mode"`
	Cmd              string                       `json:"cmd,omitempty"`
	Env              map[string]string            `json:"env,omitempty"`
	Prompt           string                       `json:"prompt,omitempty"`
	SystemPrompt     string                       `json:"system_prompt,omitempty"`
	InputFiles       []string                     `json:"input_files,omitempty"`
	InlineInputFiles map[string]string            `json:"inline_input_files,omitempty"`
	WritePaths       []string                     `json:"write_paths,omitempty"`
	OutputFile       string                       `json:"output_file,omitempty"`
	OutputFiles      []string                     `json:"output_files,omitempty"`
	OutputFormat     string                       `json:"output_format,omitempty"`
	SessionID        string                       `json:"session_id,omitempty"`
	History          []WorkerChatTurn             `json:"history,omitempty"`
	FallbackCLIs     []string                     `json:"fallback_clis,omitempty"`
	TimeoutSec       int                          `json:"timeout_sec,omitempty"`
	Revision         int32                        `json:"revision,omitempty"`
	Attempt          int32                        `json:"attempt,omitempty"`
	AgentProfile     *ir.MaterializedAgentProfile `json:"agent_profile,omitempty"`
}

// WorkerTaskDTO 表示 Worker 长轮询领取到的任务对象。
type WorkerTaskDTO struct {
	ID               int64                        `json:"id"`
	WorkerID         int64                        `json:"worker_id"`
	RunID            int64                        `json:"run_id"`
	StepRunID        int64                        `json:"step_run_id"`
	StepKey          string                       `json:"step_key"`
	Type             string                       `json:"type"`
	Status           string                       `json:"status"`
	LeaseID          string                       `json:"lease_id"`
	LeaseExpiresAt   *time.Time                   `json:"lease_expires_at,omitempty"`
	WorkspacePath    string                       `json:"workspace_path"`
	WorkspaceMode    string                       `json:"workspace_mode"`
	Cmd              string                       `json:"cmd,omitempty"`
	Env              map[string]string            `json:"env,omitempty"`
	Prompt           string                       `json:"prompt,omitempty"`
	SystemPrompt     string                       `json:"system_prompt,omitempty"`
	InputFiles       []string                     `json:"input_files,omitempty"`
	InlineInputFiles map[string]string            `json:"inline_input_files,omitempty"`
	WritePaths       []string                     `json:"write_paths,omitempty"`
	OutputFile       string                       `json:"output_file,omitempty"`
	OutputFiles      []string                     `json:"output_files,omitempty"`
	OutputFormat     string                       `json:"output_format,omitempty"`
	SessionID        string                       `json:"session_id,omitempty"`
	History          []WorkerChatTurn             `json:"history,omitempty"`
	FallbackCLIs     []string                     `json:"fallback_clis,omitempty"`
	TimeoutSec       int                          `json:"timeout_sec,omitempty"`
	AgentProfile     *ir.MaterializedAgentProfile `json:"agent_profile,omitempty"`
}

// WorkerTaskCompletion 表示 Worker 上报的任务终态结果。
type WorkerTaskCompletion struct {
	Status       string                 `json:"status"` // succeeded | failed | cancelled
	LeaseID      string                 `json:"lease_id,omitempty"`
	ExitCode     *int32                 `json:"exit_code,omitempty"`
	Stdout       string                 `json:"stdout,omitempty"`
	Stderr       string                 `json:"stderr,omitempty"`
	OutputText   string                 `json:"output_text,omitempty"`
	OutputJSON   any                    `json:"output_json,omitempty"`
	ChangedFiles []string               `json:"changed_files,omitempty"`
	SessionID    string                 `json:"session_id,omitempty"`
	ErrorMessage string                 `json:"error_message,omitempty"`
	Artifacts    []WorkerArtifactUpload `json:"artifacts,omitempty"`
}

// DispatchWorkerTaskFunc 定义将步骤任务派发至绑定 Worker 并等待完成的函数签名。
type DispatchWorkerTaskFunc func(
	ctx context.Context,
	workerID int64,
	runID int64,
	stepRunID int64,
	stepKey string,
	taskType string,
	payload WorkerTaskPayload,
) (WorkerTaskCompletion, error)

func (s *runService) workerNotifyChan(workerID int64) chan struct{} {
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	ch, ok := s.workerNotify[workerID]
	if !ok {
		ch = make(chan struct{}, 1)
		s.workerNotify[workerID] = ch
	}
	return ch
}

func (s *runService) signalWorker(workerID int64) {
	ch := s.workerNotifyChan(workerID)
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *runService) registerTaskWaiter(taskID int64) chan WorkerTaskCompletion {
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	ch := make(chan WorkerTaskCompletion, 1)
	s.taskWaiters[taskID] = ch
	return ch
}

func (s *runService) unregisterTaskWaiter(taskID int64) {
	s.workerMu.Lock()
	delete(s.taskWaiters, taskID)
	s.workerMu.Unlock()
}

func (s *runService) notifyTaskWaiter(taskID int64, comp WorkerTaskCompletion) {
	s.workerMu.Lock()
	ch, ok := s.taskWaiters[taskID]
	s.workerMu.Unlock()
	if ok {
		select {
		case ch <- comp:
		default:
		}
	}
}

// dispatchWorkerTask 创建持久化 worker_tasks 任务、唤醒长轮询 Worker 并等待结果或取消。
func (s *runService) dispatchWorkerTask(
	ctx context.Context,
	workerID int64,
	runID int64,
	stepRunID int64,
	stepKey string,
	taskType string,
	payload WorkerTaskPayload,
) (WorkerTaskCompletion, error) {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return WorkerTaskCompletion{}, fmt.Errorf("marshal worker task payload: %w", err)
	}

	// R05/R55: 原子入队（SQL 层面校验 workers.revoked = FALSE），并显式写入 >= 1 的 revision 与 attempt。
	taskRow, err := dal.Get().CreateWorkerTask(ctx, gen.CreateWorkerTaskParams{
		ID:        workerID,
		RunID:     runID,
		StepRunID: stepRunID,
		StepKey:   stepKey,
		TaskType:  taskType,
		Payload:   payloadBytes,
		Revision:  maxInt32(payload.Revision, 1),
		Attempt:   maxInt32(payload.Attempt, 1),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return WorkerTaskCompletion{
				Status:       "failed",
				ErrorMessage: fmt.Sprintf("bound worker (id=%d) is revoked or unavailable", workerID),
			}, nil
		}
		return WorkerTaskCompletion{}, fmt.Errorf("create worker task: %w", err)
	}

	waitCh := s.registerTaskWaiter(taskRow.ID)
	defer s.unregisterTaskWaiter(taskRow.ID)

	// 立即唤醒正在长轮询的 Worker。
	s.signalWorker(workerID)

	waitCtx := ctx
	var cancel context.CancelFunc
	if payload.TimeoutSec > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, time.Duration(payload.TimeoutSec)*time.Second)
		defer cancel()
	}

	// R05/R16: 以 PostgreSQL 状态为准，注册后立即复查并定时兜底，防止通知竞态或节点吊销导致永久挂起。
	checkDBTerminal := func() (WorkerTaskCompletion, bool) {
		row, rErr := dal.Get().GetWorkerTaskByID(waitCtx, gen.GetWorkerTaskByIDParams{
			ID:       taskRow.ID,
			WorkerID: workerID,
		})
		if rErr != nil {
			if errors.Is(rErr, pgx.ErrNoRows) {
				return WorkerTaskCompletion{
					Status:       "failed",
					ErrorMessage: "worker task removed (bound worker unavailable)",
				}, true
			}
			return WorkerTaskCompletion{}, false
		}
		switch row.Status {
		case "succeeded", "failed":
			var comp WorkerTaskCompletion
			if len(row.Result) > 0 {
				_ = json.Unmarshal(row.Result, &comp)
			}
			if comp.Status == "" {
				comp.Status = row.Status
			}
			return comp, true
		case "cancelled":
			// 区分主动取消与节点吊销取消：若节点已被吊销则返回失败。
			if w, wErr := dal.Get().GetWorkerByID(waitCtx, workerID); wErr == nil && w.Revoked {
				return WorkerTaskCompletion{
					Status:       "failed",
					ErrorMessage: fmt.Sprintf("bound worker %q (id=%d) was revoked", w.Name, w.ID),
				}, true
			}
			return WorkerTaskCompletion{Status: "cancelled", ErrorMessage: "worker task cancelled"}, true
		default:
			// R05/R16: 若绑定节点已被吊销，或在执行期间心跳超时失联，主动收敛任务为失败避免永久挂起。
			if w, wErr := dal.Get().GetWorkerByID(waitCtx, workerID); wErr == nil {
				if w.Revoked {
					_ = dal.Get().CancelWorkerTask(waitCtx, taskRow.ID)
					return WorkerTaskCompletion{
						Status:       "failed",
						ErrorMessage: fmt.Sprintf("bound worker %q (id=%d) was revoked", w.Name, w.ID),
					}, true
				}
				hbTimeout := 45 * time.Second
				if cfg := config.Get(); cfg != nil {
					hbTimeout = cfg.Worker.HeartbeatTimeout()
				}
				if row.Status == "running" && time.Since(w.LastHeartbeatAt) > hbTimeout && time.Since(row.UpdatedAt) > hbTimeout {
					_ = dal.Get().CancelWorkerTask(waitCtx, taskRow.ID)
					return WorkerTaskCompletion{
						Status:       "failed",
						ErrorMessage: fmt.Sprintf("bound worker %q (id=%d) went offline while running task", w.Name, w.ID),
					}, true
				}
				if row.Status == "queued" && time.Since(w.LastHeartbeatAt) > 2*hbTimeout && time.Since(row.CreatedAt) > 2*hbTimeout {
					_ = dal.Get().CancelWorkerTask(waitCtx, taskRow.ID)
					return WorkerTaskCompletion{
						Status:       "failed",
						ErrorMessage: fmt.Sprintf("bound worker %q (id=%d) stayed offline before claiming task", w.Name, w.ID),
					}, true
				}
			}
			return WorkerTaskCompletion{}, false
		}
	}

	if comp, done := checkDBTerminal(); done {
		return comp, nil
	}

	pollTicker := time.NewTicker(1 * time.Second)
	defer pollTicker.Stop()

	for {
		select {
		case comp := <-waitCh:
			return comp, nil
		case <-pollTicker.C:
			if comp, done := checkDBTerminal(); done {
				return comp, nil
			}
		case <-waitCtx.Done():
			bgCtx, bgCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = dal.Get().CancelWorkerTask(bgCtx, taskRow.ID)
			bgCancel()
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return WorkerTaskCompletion{
					Status:       "failed",
					ErrorMessage: "worker task execution timed out",
				}, nil
			}
			return WorkerTaskCompletion{Status: "cancelled"}, ctx.Err()
		}
	}
}

// PollWorkerTask 供 Worker 通过 HTTP 长轮询领取分配给自己的下一个待执行步骤任务（Spec 002 B14）。
func (s *runService) PollWorkerTask(ctx context.Context, workerID int64, timeoutSec int) (*WorkerTaskDTO, error) {
	if workerID <= 0 {
		return nil, errcode.InvalidParam("invalid worker id")
	}
	// R04/R40: 启动恢复尚未完成前禁止领取任何任务；若 DB 已恢复则自动补执行恢复。
	if err := s.ensureRecovered(ctx); err != nil {
		return nil, errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}
	if timeoutSec <= 0 {
		timeoutSec = 10
	}
	if timeoutSec > 15 {
		timeoutSec = 15
	}

	tryClaim := func() (*WorkerTaskDTO, error) {
		var claimed *WorkerTaskDTO
		err := dal.WithTx(ctx, func(q gen.Querier) error {
			w, wErr := q.GetWorkerByIDForUpdate(ctx, workerID)
			if wErr != nil {
				if errors.Is(wErr, pgx.ErrNoRows) {
					return errcode.Unauthorized("worker not found")
				}
				return wErr
			}
			if w.Revoked {
				return errcode.Unauthorized("worker credentials have been revoked")
			}
			maxConc := int64(w.MaxConcurrency)
			if maxConc <= 0 {
				maxConc = 4
			}
			active, aErr := q.CountActiveWorkerStepLeases(ctx, workerID)
			if aErr != nil {
				return aErr
			}
			if active >= maxConc {
				return nil
			}
			lid, lErr := generateLeaseID("ffls_")
			if lErr != nil {
				return lErr
			}
			exp := time.Now().Add(stepLeaseTTL())
			row, cErr := q.ClaimNextWorkerTask(ctx, gen.ClaimNextWorkerTaskParams{
				WorkerID:       workerID,
				LeaseID:        lid,
				LeaseExpiresAt: &exp,
			})
			if cErr != nil {
				if errors.Is(cErr, pgx.ErrNoRows) {
					return nil
				}
				return cErr
			}
			claimed = toWorkerTaskDTO(row)
			return nil
		})
		if err != nil {
			var bizErr *errcode.Error
			if errors.As(err, &bizErr) {
				return nil, err
			}
			return nil, fmt.Errorf("claim worker task: %w", err)
		}
		return claimed, nil
	}

	if dto, err := tryClaim(); err != nil || dto != nil {
		return dto, err
	}

	notifyCh := s.workerNotifyChan(workerID)
	deadline := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer deadline.Stop()
	// R41: 任务入队时由 notifyCh 立即唤醒，降低兜底轮询频率至 2s 以减少空闲节点数据库查询开销。
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, nil
		case <-deadline.C:
			return tryClaim()
		case <-notifyCh:
			if dto, err := tryClaim(); err != nil || dto != nil {
				return dto, err
			}
		case <-ticker.C:
			if dto, err := tryClaim(); err != nil || dto != nil {
				return dto, err
			}
		}
	}
}

// AppendWorkerTaskLogs 接收 Worker 分批上传的日志并实时同步到 step_attempts 供前端和日志接口可读（R17 / R48 / Spec 002 B14）。
func (s *runService) AppendWorkerTaskLogs(ctx context.Context, workerID, taskID int64, stdout, stderr string) error {
	if err := s.ensureRecovered(ctx); err != nil {
		return errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}
	row, err := dal.Get().AppendWorkerTaskLogs(ctx, gen.AppendWorkerTaskLogsParams{
		ID:       taskID,
		WorkerID: workerID,
		Stdout:   stdout,
		Stderr:   stderr,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcode.Conflict("worker task not found or already terminal")
		}
		return fmt.Errorf("append worker task logs: %w", err)
	}

	// F08/F15: 按 worker_tasks 绑定的 (revision, attempt) 增量追加到 step_attempts，错误显式返回绝不静默丢日志。
	sr, sErr := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   row.RunID,
		StepKey: row.StepKey,
	})
	if sErr != nil {
		if errors.Is(sErr, pgx.ErrNoRows) {
			return errcode.Conflict("step run for worker task not found")
		}
		return fmt.Errorf("load step run for worker log append: %w", sErr)
	}
	if sr.Revision != row.Revision {
		logger.Warn(ctx, "ignoring worker log append for superseded revision",
			zap.Int64("task_id", taskID),
			zap.Int64("run_id", row.RunID),
			zap.String("step_key", row.StepKey),
			zap.Int32("task_revision", row.Revision),
			zap.Int32("step_revision", sr.Revision),
		)
		return errcode.Conflict("worker task revision superseded")
	}
	now := time.Now().UTC()
	if aErr := retryDB(ctx, "worker.append_step_attempt_logs", func(rctx context.Context) error {
		return dal.Get().AppendStepAttemptLogs(rctx, gen.AppendStepAttemptLogsParams{
			RunID:     row.RunID,
			StepKey:   row.StepKey,
			Revision:  row.Revision,
			Attempt:   maxInt32(row.Attempt, 1),
			Status:    sr.Status,
			Stdout:    stdout,
			Stderr:    stderr,
			StartedAt: derefTime(sr.StartedAt, now),
		})
	}); aErr != nil {
		return fmt.Errorf("append step attempt logs: %w", aErr)
	}
	return nil
}

// GetWorkerTaskStatus 供 Worker 查询任务当前状态、取消信号并在 running 时续租（Spec 002 B14）。
func (s *runService) GetWorkerTaskStatus(ctx context.Context, workerID, taskID int64, leaseID string) (string, error) {
	row, err := dal.Get().GetWorkerTaskByID(ctx, gen.GetWorkerTaskByIDParams{
		ID:       taskID,
		WorkerID: workerID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errcode.NotFound("worker task not found")
		}
		return "", fmt.Errorf("get worker task status: %w", err)
	}
	if row.Status == "running" {
		exp := time.Now().Add(stepLeaseTTL())
		if _, rErr := dal.Get().RenewWorkerTaskLease(ctx, gen.RenewWorkerTaskLeaseParams{
			ID:             taskID,
			WorkerID:       workerID,
			LeaseExpiresAt: &exp,
			Column4:        strings.TrimSpace(leaseID),
		}); rErr != nil {
			return "", fmt.Errorf("renew worker task lease: %w", rErr)
		}
	}
	return row.Status, nil
}

// ReapExpiredStepTaskLeases 扫描并回收租约过期的步骤任务，唤醒 Run 引擎推进失败并释放并发槽位（RFC 001 / Spec 002 B14）。
func (s *runService) ReapExpiredStepTaskLeases(ctx context.Context) (int, error) {
	failComp := WorkerTaskCompletion{
		Status:       "failed",
		ErrorMessage: "worker lease expired",
	}
	resBytes, _ := json.Marshal(failComp)
	rows, err := dal.Get().ReapExpiredWorkerTaskLeases(ctx, resBytes)
	if err != nil {
		return 0, fmt.Errorf("reap expired worker task leases: %w", err)
	}
	for _, row := range rows {
		s.notifyTaskWaiter(row.ID, failComp)
		s.signalWorker(row.WorkerID)
	}
	return len(rows), nil
}

func stepLeaseTTL() time.Duration {
	if cfg := config.Get(); cfg != nil {
		return cfg.Worker.LeaseTTL()
	}
	return 90 * time.Second
}

func generateLeaseID(prefix string) (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

// CompleteWorkerTask 接收 Worker 上报的任务终态结果：先校验路径冲突并在独立暂存目录落盘、合并流式日志，再原子提交 DB 终态（F04 / R10 / R48 / R52 / R53）。
func (s *runService) CompleteWorkerTask(ctx context.Context, workerID, taskID int64, comp WorkerTaskCompletion) error {
	if err := s.ensureRecovered(ctx); err != nil {
		return errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}
	// R10 + Spec 002 B14: 强制要求显式 status 与 lease_id。
	st := strings.TrimSpace(comp.Status)
	switch st {
	case "succeeded", "failed", "cancelled":
	default:
		return errcode.InvalidParam(fmt.Sprintf("invalid completion status: %q (must be succeeded, failed, or cancelled)", st))
	}
	comp.Status = st
	leaseID := strings.TrimSpace(comp.LeaseID)
	if leaseID == "" {
		return errcode.InvalidParam("lease_id is required")
	}
	comp.LeaseID = leaseID

	existing, err := dal.Get().GetWorkerTaskByID(ctx, gen.GetWorkerTaskByIDParams{
		ID:       taskID,
		WorkerID: workerID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcode.NotFound("worker task not found")
		}
		return fmt.Errorf("load worker task: %w", err)
	}

	// F04/R52/B14: 任务已终态时，仅当状态、lease_id 与核心载荷一致时视为幂等重报（200），冲突返回 409。
	if existing.Status == "succeeded" || existing.Status == "failed" || existing.Status == "cancelled" {
		if existing.Status == st && existing.LeaseID == leaseID {
			stored := decodeStoredWorkerCompletion(existing)
			if completionsEquivalent(stored, mergeWorkerTaskLogs(comp, existing.Stdout, existing.Stderr)) {
				s.notifyTaskWaiter(existing.ID, stored)
				return nil
			}
			return errcode.Conflict("worker task already completed with different payload")
		}
		return errcode.Conflict(fmt.Sprintf("worker task already terminal with status %q", existing.Status))
	}
	if existing.LeaseID != leaseID {
		return errcode.Conflict("lease_id mismatch for worker task")
	}
	if existing.LeaseExpiresAt != nil && time.Now().After(*existing.LeaseExpiresAt) {
		return errcode.Conflict("worker task lease has expired")
	}

	runRow, rErr := dal.Get().GetRunByID(ctx, existing.RunID)
	if rErr != nil {
		if errors.Is(rErr, pgx.ErrNoRows) {
			return errcode.NotFound("run for worker task not found")
		}
		return fmt.Errorf("load run for worker task: %w", rErr)
	}
	if consts.RunStatus(runRow.Status).IsTerminal() {
		return errcode.Conflict("run is already in terminal state")
	}

	// F04/R52/R53: 校验全部产物路径（含大小写无关路径树前缀冲突），仅先写入独立暂存目录；
	// 严格在事务内通过 FOR UPDATE 行锁完成状态 CAS 后才发布到最终路径，避免并发/事务失败提前覆盖最终产物！
	type stagedFile struct {
		stagePath string
		finalPath string
		relPath   string
	}
	var stagedFiles []stagedFile

	shouldPublishArtifacts := st == "succeeded" && (comp.ExitCode == nil || *comp.ExitCode == 0)
	if len(comp.Artifacts) > 0 {
		targetRoot := runArtifactRoot(runRow.ID, runRow.WorkspaceDir, runRow.WorkspaceMode, runRow.WorkerID != nil)
		if targetRoot != "" {
			type resolvedArtifact struct {
				fullPath string
				relPath  string
				content  string
			}
			resolved := make([]resolvedArtifact, 0, len(comp.Artifacts))
			seenLower := make(map[string]string, len(comp.Artifacts))
			for _, art := range comp.Artifacts {
				fullPath, cleaned, pErr := ir.ResolveWorkspaceWritePath(targetRoot, art.Path)
				if pErr != nil {
					return errcode.InvalidParam(fmt.Sprintf("invalid uploaded artifact path %q: %v", art.Path, pErr))
				}
				lower := strings.ToLower(cleaned)
				if orig, dup := seenLower[lower]; dup {
					return errcode.InvalidParam(fmt.Sprintf("duplicate artifact path %q (conflicts with %q)", cleaned, orig))
				}
				for existingLower, orig := range seenLower {
					if strings.HasPrefix(lower, existingLower+"/") || strings.HasPrefix(existingLower, lower+"/") {
						return errcode.InvalidParam(fmt.Sprintf("artifact path %q conflicts with %q", cleaned, orig))
					}
				}
				seenLower[lower] = cleaned
				resolved = append(resolved, resolvedArtifact{
					fullPath: fullPath,
					relPath:  cleaned,
					content:  art.Content,
				})
			}

			if shouldPublishArtifacts {
				if mkErr := os.MkdirAll(targetRoot, 0o750); mkErr != nil {
					return fmt.Errorf("mkdir artifact root: %w", mkErr)
				}
				stageDir, sErr := os.MkdirTemp(targetRoot, fmt.Sprintf(".ff-stage-%d-*", taskID))
				if sErr != nil {
					return fmt.Errorf("create artifact staging dir: %w", sErr)
				}
				defer func() { _ = os.RemoveAll(stageDir) }()

				stagedFiles = make([]stagedFile, 0, len(resolved))
				for _, art := range resolved {
					stPath := filepath.Join(stageDir, filepath.FromSlash(art.relPath))
					if mkErr := os.MkdirAll(filepath.Dir(stPath), 0o750); mkErr != nil {
						return fmt.Errorf("stage mkdir for artifact %q: %w", art.relPath, mkErr)
					}
					if wErr := os.WriteFile(stPath, []byte(art.content), 0o600); wErr != nil {
						return fmt.Errorf("stage write artifact %q: %w", art.relPath, wErr)
					}
					stagedFiles = append(stagedFiles, stagedFile{
						stagePath: stPath,
						finalPath: art.fullPath,
						relPath:   art.relPath,
					})
				}
			}
		}
	}

	finalComp := comp
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		// 使用 FOR UPDATE 锁定任务行，彻底串行化针对同一 task 的并发完成上报。
		fresh, lErr := q.GetWorkerTaskByIDForUpdate(ctx, gen.GetWorkerTaskByIDForUpdateParams{
			ID:       taskID,
			WorkerID: workerID,
		})
		if lErr != nil {
			if errors.Is(lErr, pgx.ErrNoRows) {
				return errcode.NotFound("worker task not found")
			}
			return fmt.Errorf("lock worker task in tx: %w", lErr)
		}
		if fresh.Status == "succeeded" || fresh.Status == "failed" || fresh.Status == "cancelled" {
			if fresh.Status == st && fresh.LeaseID == leaseID {
				stored := decodeStoredWorkerCompletion(fresh)
				if completionsEquivalent(stored, mergeWorkerTaskLogs(comp, fresh.Stdout, fresh.Stderr)) {
					finalComp = stored
					return nil
				}
				return errcode.Conflict("worker task already completed with different payload")
			}
			return errcode.Conflict(fmt.Sprintf("worker task already terminal with status %q", fresh.Status))
		}
		if fresh.LeaseID != leaseID {
			return errcode.Conflict("lease_id mismatch for worker task")
		}
		if fresh.LeaseExpiresAt != nil && time.Now().After(*fresh.LeaseExpiresAt) {
			return errcode.Conflict("worker task lease has expired")
		}

		// F04: 先合并流式累计日志，再序列化存入 worker_tasks.result，确保 DB 兜底路径不丢日志。
		merged := mergeWorkerTaskLogs(comp, fresh.Stdout, fresh.Stderr)
		resBytes, mErr := json.Marshal(merged)
		if mErr != nil {
			return fmt.Errorf("marshal worker task completion: %w", mErr)
		}
		if _, cErr := q.CompleteWorkerTask(ctx, gen.CompleteWorkerTaskParams{
			ID:       taskID,
			WorkerID: workerID,
			Status:   st,
			Result:   resBytes,
			LeaseID:  leaseID,
		}); cErr != nil {
			if errors.Is(cErr, pgx.ErrNoRows) {
				return errcode.Conflict("worker task cannot be completed (lease expired, run terminal, or already updated)")
			}
			return fmt.Errorf("complete worker task: %w", cErr)
		}

		// 仅在事务行锁与终态 CAS 均成功后发布暂存产物；若发布失败则清理已搬运文件并返回错误回滚事务。
		if len(stagedFiles) > 0 {
			published := make([]string, 0, len(stagedFiles))
			for _, sf := range stagedFiles {
				if mkErr := os.MkdirAll(filepath.Dir(sf.finalPath), 0o750); mkErr != nil {
					for _, p := range published {
						_ = os.Remove(p)
					}
					return fmt.Errorf("mkdir for uploaded artifact %q: %w", sf.relPath, mkErr)
				}
				if rErr := os.Rename(sf.stagePath, sf.finalPath); rErr != nil {
					for _, p := range published {
						_ = os.Remove(p)
					}
					return fmt.Errorf("publish uploaded artifact %q: %w", sf.relPath, rErr)
				}
				published = append(published, sf.finalPath)
			}
		}

		finalComp = merged
		return nil
	})
	if err != nil {
		return err
	}

	s.notifyTaskWaiter(taskID, finalComp)
	s.signalWorker(workerID)
	return nil
}

func completionsEquivalent(a, b WorkerTaskCompletion) bool {
	if a.Status != b.Status || a.OutputText != b.OutputText || a.ErrorMessage != b.ErrorMessage {
		return false
	}
	if (a.ExitCode == nil) != (b.ExitCode == nil) {
		return false
	}
	if a.ExitCode != nil && *a.ExitCode != *b.ExitCode {
		return false
	}
	return reflect.DeepEqual(a.Artifacts, b.Artifacts)
}

// verifyUploadedArtifacts 校验远程非 in_place 步骤所需的全部 file 类型产物均由本次尝试上传，杜绝沿用先前失败尝试残留文件（R53）。
func verifyUploadedArtifacts(required []string, uploaded []WorkerArtifactUpload) error {
	if len(required) == 0 {
		return nil
	}
	present := make(map[string]bool, len(uploaded))
	for _, u := range uploaded {
		if cleaned, err := ir.ValidateSafeRelPath(u.Path); err == nil {
			present[cleaned] = true
		}
	}
	for _, req := range required {
		if !present[req] {
			return fmt.Errorf("required artifact file %q was not produced by this attempt", req)
		}
	}
	return nil
}

func mergeWorkerTaskLogs(comp WorkerTaskCompletion, streamedStdout, streamedStderr string) WorkerTaskCompletion {
	if comp.Stdout == "" && streamedStdout != "" {
		comp.Stdout = streamedStdout
	} else if comp.Stdout != "" && streamedStdout != "" && !strings.Contains(comp.Stdout, streamedStdout) {
		comp.Stdout = streamedStdout + comp.Stdout
	}
	if comp.Stderr == "" && streamedStderr != "" {
		comp.Stderr = streamedStderr
	} else if comp.Stderr != "" && streamedStderr != "" && !strings.Contains(comp.Stderr, streamedStderr) {
		comp.Stderr = streamedStderr + comp.Stderr
	}
	return comp
}

func decodeStoredWorkerCompletion(row gen.WorkerTask) WorkerTaskCompletion {
	var comp WorkerTaskCompletion
	if len(row.Result) > 0 {
		_ = json.Unmarshal(row.Result, &comp)
	}
	if comp.Status == "" {
		comp.Status = row.Status
	}
	return mergeWorkerTaskLogs(comp, row.Stdout, row.Stderr)
}

// runArtifactRoot 返回服务端存放/校验 Run 产物的目录：非 in_place 的 Worker Run 使用配置化的持久归档目录，避免系统 /tmp 清理导致产物丢失且隔离并发运行（R15/F08）。
func runArtifactRoot(runID int64, workspaceDir, workspaceMode string, hasWorker bool) string {
	if hasWorker && strings.TrimSpace(workspaceMode) != "in_place" {
		baseDir := filepath.Join(".", "data", "artifacts")
		if cfg := config.Get(); cfg != nil && strings.TrimSpace(cfg.Storage.ArtifactsDir) != "" {
			baseDir = strings.TrimSpace(cfg.Storage.ArtifactsDir)
		}
		return filepath.Join(baseDir, fmt.Sprintf("run-%d", runID))
	}
	return workspaceDir
}

// resolveStepInputFile 在非 in_place Worker Run 中优先读取 Server 独立归档目录中的上游产物，再回退读取工作区源码（F08）。
func resolveStepInputFile(runID int64, workspaceDir, workspaceMode string, hasWorker bool, relPath string) (string, string, error) {
	if hasWorker && strings.TrimSpace(workspaceMode) != "in_place" {
		artRoot := runArtifactRoot(runID, workspaceDir, workspaceMode, true)
		if full, cleaned, err := ir.ResolveWorkspacePath(artRoot, relPath); err == nil {
			if info, sErr := os.Stat(full); sErr == nil && !info.IsDir() {
				return full, cleaned, nil
			}
		}
	}
	return ir.ResolveWorkspacePath(workspaceDir, relPath)
}

// collectRunArchiveInlineFiles 收集服务端独立归档目录中的所有上游产物文件，下发给远程 Worker 隔离副本（覆盖 command/agent/harness，R15/F08）。
func collectRunArchiveInlineFiles(runID int64, workspaceDir, workspaceMode string, hasWorker bool) map[string]string {
	if !hasWorker || strings.TrimSpace(workspaceMode) == "in_place" {
		return nil
	}
	artRoot := runArtifactRoot(runID, workspaceDir, workspaceMode, true)
	if _, err := os.Stat(artRoot); err != nil {
		return nil
	}
	out := make(map[string]string)
	const maxFiles = 64
	const maxFileBytes = 2 << 20
	_ = filepath.WalkDir(artRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".ff-stage-") {
				return filepath.SkipDir
			}
			return nil
		}
		if len(out) >= maxFiles || d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || info.Size() > maxFileBytes {
			return nil
		}
		rel, rErr := filepath.Rel(artRoot, p)
		if rErr != nil {
			return nil
		}
		cleaned, vErr := ir.ValidateSafeRelPath(filepath.ToSlash(rel))
		if vErr != nil {
			return nil
		}
		if data, rdErr := os.ReadFile(p); rdErr == nil {
			out[cleaned] = string(data)
		}
		return nil
	})
	if len(out) == 0 {
		return nil
	}
	return out
}

func toWorkerTaskDTO(r gen.WorkerTask) *WorkerTaskDTO {
	var p WorkerTaskPayload
	if len(r.Payload) > 0 {
		_ = json.Unmarshal(r.Payload, &p)
	}
	return &WorkerTaskDTO{
		ID:               r.ID,
		WorkerID:         r.WorkerID,
		RunID:            r.RunID,
		StepRunID:        r.StepRunID,
		StepKey:          r.StepKey,
		Type:             r.TaskType,
		Status:           r.Status,
		LeaseID:          r.LeaseID,
		LeaseExpiresAt:   r.LeaseExpiresAt,
		WorkspacePath:    p.WorkspacePath,
		WorkspaceMode:    p.WorkspaceMode,
		Cmd:              p.Cmd,
		Env:              p.Env,
		Prompt:           p.Prompt,
		SystemPrompt:     p.SystemPrompt,
		InputFiles:       p.InputFiles,
		InlineInputFiles: p.InlineInputFiles,
		WritePaths:       p.WritePaths,
		OutputFile:       p.OutputFile,
		OutputFiles:      p.OutputFiles,
		OutputFormat:     p.OutputFormat,
		SessionID:        p.SessionID,
		History:          p.History,
		FallbackCLIs:     p.FallbackCLIs,
		TimeoutSec:       p.TimeoutSec,
		AgentProfile:     p.AgentProfile,
	}
}

// resolveAssistantRuntime 可在单测中替换以解耦数据库依赖，默认调用 AssistantService 解析运行时密钥与配置。
var resolveAssistantRuntime = func(ctx context.Context, key string) (assistantsvc.RuntimeConfig, error) {
	return assistantsvc.NewAssistantService().ResolveRuntimeConfig(ctx, key)
}

func composeStepSystemPrompt(basePrompt, stepOverride string) string {
	base := strings.TrimSpace(basePrompt)
	override := strings.TrimSpace(stepOverride)
	if override == "" {
		return base
	}
	if base == "" {
		return override
	}
	// F05: 避免与旧快照中已拷贝进 with.system_prompt 的基础系统提示词/Skills 重复拼接。
	if override == base || strings.HasPrefix(override, base) {
		return override
	}
	return base + "\n\n" + override
}

func hasResolvedCredentials(plainKey, apiKeyEnv string) bool {
	if strings.TrimSpace(plainKey) != "" {
		return true
	}
	if envName := strings.TrimSpace(apiKeyEnv); envName != "" && strings.TrimSpace(os.Getenv(envName)) != "" {
		return true
	}
	return false
}

// resolveLLMRequestForStep 统一解析步骤的 LLM 调用配置：优先支持 AI 小助手（assistant_ref，内存解密密钥+拼装 Skills），兼容原有 model_ref。
func resolveLLMRequestForStep(
	ctx context.Context,
	def *ir.Definition,
	modelRef string,
	assistantRef string,
	stepSystemPrompt string,
	msgs []llm.Message,
	jsonMode bool,
) (llm.Request, error) {
	if ref := strings.TrimSpace(assistantRef); ref != "" {
		// R23/F05: 优先使用 Run 创建时冻结在 definition_snapshot 中的非敏感配置与 Skills，仅动态加载受控凭据。
		if frozen, hasFrozen := def.Assistants[ref]; hasFrozen && strings.TrimSpace(frozen.Provider) != "" && strings.TrimSpace(frozen.Model) != "" {
			plainKey := ""
			apiKeyEnv := frozen.APIKeyEnv
			if rtCfg, rErr := resolveAssistantRuntime(ctx, ref); rErr == nil {
				// R56: 校验不可复用的 AssistantID 与冻结端点一致，防止删除重建同名助手后将新凭据错发至旧端点。
				if frozen.AssistantID > 0 {
					if rtCfg.Assistant.ID != frozen.AssistantID ||
						strings.TrimSpace(rtCfg.Assistant.Provider) != strings.TrimSpace(frozen.Provider) ||
						strings.TrimSpace(rtCfg.Assistant.BaseURL) != strings.TrimSpace(frozen.BaseURL) {
						return llm.Request{}, errcode.ServiceUnavailable("assistant credentials mismatch: assistant was recreated or endpoint changed since run started", nil)
					}
				}
				plainKey = rtCfg.APIKeyPlain
				if apiKeyEnv == "" {
					apiKeyEnv = rtCfg.Assistant.APIKeyEnv
				}
			} else {
				var bizErr *errcode.Error
				isNotFound := errors.As(rErr, &bizErr) && bizErr.Code == errcode.CodeNotFound
				if !isNotFound {
					return llm.Request{}, rErr
				}
				// 若小助手已被删除但快照保留有效 APIKeyEnv 且宿主机已设置，则允许回退；否则明确报错。
				if !hasResolvedCredentials("", apiKeyEnv) {
					return llm.Request{}, errcode.ServiceUnavailable("assistant credentials unavailable", rErr)
				}
			}
			if !hasResolvedCredentials(plainKey, apiKeyEnv) {
				return llm.Request{}, errcode.ServiceUnavailable("assistant credentials unavailable: missing api_key or api_key_env", nil)
			}
			sysPrompt := composeStepSystemPrompt(frozen.SystemPrompt, stepSystemPrompt)
			return llm.Request{
				Provider:    frozen.Provider,
				Model:       frozen.Model,
				BaseURL:     frozen.BaseURL,
				APIKey:      plainKey,
				APIKeyEnv:   apiKeyEnv,
				System:      sysPrompt,
				Messages:    msgs,
				Temperature: frozen.Temperature,
				MaxTokens:   frozen.MaxTokens,
				JSONMode:    jsonMode,
			}, nil
		}

		rtCfg, err := resolveAssistantRuntime(ctx, ref)
		if err != nil {
			return llm.Request{}, err
		}
		if !hasResolvedCredentials(rtCfg.APIKeyPlain, rtCfg.Assistant.APIKeyEnv) {
			return llm.Request{}, errcode.ServiceUnavailable("assistant credentials unavailable: missing api_key or api_key_env", nil)
		}
		sysPrompt := composeStepSystemPrompt(rtCfg.SystemPrompt, stepSystemPrompt)
		var maxTok *int
		if rtCfg.Assistant.MaxTokens != nil {
			v := int(*rtCfg.Assistant.MaxTokens)
			maxTok = &v
		}
		return llm.Request{
			Provider:    rtCfg.Assistant.Provider,
			Model:       rtCfg.Assistant.Model,
			BaseURL:     rtCfg.Assistant.BaseURL,
			APIKey:      rtCfg.APIKeyPlain,
			APIKeyEnv:   rtCfg.Assistant.APIKeyEnv,
			System:      sysPrompt,
			Messages:    msgs,
			Temperature: rtCfg.Assistant.Temperature,
			MaxTokens:   maxTok,
			JSONMode:    jsonMode,
		}, nil
	}

	modelCfg, ok := def.Models[modelRef]
	if !ok {
		return llm.Request{}, fmt.Errorf("model_ref %q not found", modelRef)
	}
	return buildLLMRequest(modelCfg, stepSystemPrompt, msgs, jsonMode), nil
}
