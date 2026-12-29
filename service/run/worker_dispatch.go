package run

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/richard667/forgeflow/service/ir"
	"go.uber.org/zap"
)

const (
	maxStepEventPayloadBytes = 4096
	maxInlineArchiveBytes    = 4 << 20
)

// WorkerArtifactUpload 表示 Worker 上传回 Server 的文本产物文件。
type WorkerArtifactUpload struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// WorkerTaskPayload 表示 Server 下发给 Worker 的自包含步骤执行载荷（Spec 002 B14 / Spec 003）。
type WorkerTaskPayload struct {
	WorkspacePath      string                       `json:"workspace_path"`
	WorkspaceMode      string                       `json:"workspace_mode"`
	BranchName         string                       `json:"branch_name,omitempty"`
	BaseCommit         string                       `json:"base_commit,omitempty"`
	ExpectedHeadCommit string                       `json:"expected_head_commit,omitempty"`
	SpecPath           string                       `json:"spec_path,omitempty"`
	IsReadonly         bool                         `json:"is_readonly,omitempty"`
	Cmd                string                       `json:"cmd,omitempty"`
	Env                map[string]string            `json:"env,omitempty"`
	Prompt             string                       `json:"prompt,omitempty"`
	InputFiles         []string                     `json:"input_files,omitempty"`
	InlineInputFiles   map[string]string            `json:"inline_input_files,omitempty"`
	WritePaths         []string                     `json:"write_paths,omitempty"`
	OutputFile         string                       `json:"output_file,omitempty"`
	OutputFiles        []string                     `json:"output_files,omitempty"`
	OutputFormat       string                       `json:"output_format,omitempty"`
	FallbackCLIs       []string                     `json:"fallback_clis,omitempty"`
	TimeoutSec         int                          `json:"timeout_sec,omitempty"`
	Revision           int32                        `json:"revision,omitempty"`
	Attempt            int32                        `json:"attempt,omitempty"`
	AgentProfile       *ir.MaterializedAgentProfile `json:"agent_profile,omitempty"`
}

// WorkerTaskDTO 表示 Worker 长轮询领取到的步骤任务对象。
type WorkerTaskDTO struct {
	ID                 int64                        `json:"id"`
	WorkerID           int64                        `json:"worker_id"`
	RunID              int64                        `json:"run_id"`
	StepRunID          int64                        `json:"step_run_id"`
	StepKey            string                       `json:"step_key"`
	Type               string                       `json:"type"`
	Status             string                       `json:"status"`
	Revision           int32                        `json:"revision"`
	Attempt            int32                        `json:"attempt"`
	LeaseID            string                       `json:"lease_id"`
	LeaseExpiresAt     *time.Time                   `json:"lease_expires_at,omitempty"`
	WorkspacePath      string                       `json:"workspace_path"`
	WorkspaceMode      string                       `json:"workspace_mode"`
	BranchName         string                       `json:"branch_name,omitempty"`
	BaseCommit         string                       `json:"base_commit,omitempty"`
	ExpectedHeadCommit string                       `json:"expected_head_commit,omitempty"`
	SpecPath           string                       `json:"spec_path,omitempty"`
	IsReadonly         bool                         `json:"is_readonly,omitempty"`
	Cmd                string                       `json:"cmd,omitempty"`
	Env                map[string]string            `json:"env,omitempty"`
	Prompt             string                       `json:"prompt,omitempty"`
	InputFiles         []string                     `json:"input_files,omitempty"`
	InlineInputFiles   map[string]string            `json:"inline_input_files,omitempty"`
	WritePaths         []string                     `json:"write_paths,omitempty"`
	OutputFile         string                       `json:"output_file,omitempty"`
	OutputFiles        []string                     `json:"output_files,omitempty"`
	OutputFormat       string                       `json:"output_format,omitempty"`
	FallbackCLIs       []string                     `json:"fallback_clis,omitempty"`
	TimeoutSec         int                          `json:"timeout_sec,omitempty"`
	AgentProfile       *ir.MaterializedAgentProfile `json:"agent_profile,omitempty"`
}

// WorkerTaskCompletion 表示 Worker 上报的步骤任务终态结果。
type WorkerTaskCompletion struct {
	Status         string                 `json:"status"` // succeeded | failed | cancelled
	LeaseID        string                 `json:"lease_id,omitempty"`
	ExitCode       *int32                 `json:"exit_code,omitempty"`
	Stdout         string                 `json:"stdout,omitempty"`
	Stderr         string                 `json:"stderr,omitempty"`
	OutputText     string                 `json:"output_text,omitempty"`
	ChangedFiles   []string               `json:"changed_files,omitempty"`
	StepBaseCommit string                 `json:"step_base_commit,omitempty"`
	CommitSHA      string                 `json:"commit_sha,omitempty"`
	HeadCommit     string                 `json:"head_commit,omitempty"`
	DiffStat       string                 `json:"diff_stat,omitempty"`
	DiffPatch      string                 `json:"diff_patch,omitempty"`
	SpecCommitted  bool                   `json:"spec_committed,omitempty"`
	ErrorMessage   string                 `json:"error_message,omitempty"`
	Artifacts      []WorkerArtifactUpload `json:"artifacts,omitempty"`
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
	s.signalWorker(workerID)

	waitCtx := ctx
	var cancel context.CancelFunc
	if payload.TimeoutSec > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, time.Duration(payload.TimeoutSec)*time.Second)
		defer cancel()
	}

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
			return decodeStoredWorkerCompletion(row), true
		case "cancelled":
			if w, wErr := dal.Get().GetWorkerByID(waitCtx, workerID); wErr == nil && w.Revoked {
				return WorkerTaskCompletion{
					Status:       "failed",
					ErrorMessage: fmt.Sprintf("bound worker %q (id=%d) was revoked", w.Name, w.ID),
				}, true
			}
			return WorkerTaskCompletion{Status: "cancelled", ErrorMessage: "worker task cancelled"}, true
		default:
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

// AppendWorkerTaskLogs 接收 Worker 分批上传的日志并实时同步到 step_attempts（Spec 002 B14）。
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

// AppendWorkerTaskEvents 接收 Worker 实时上报的结构化观测事件，按 (task_id, seq) 幂等去重并截断超长 payload 至 4 KiB（Spec 002 B14）。
func (s *runService) AppendWorkerTaskEvents(ctx context.Context, workerID, taskID int64, events []WorkerStepEventInput) error {
	if err := s.ensureRecovered(ctx); err != nil {
		return errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}
	for i, ev := range events {
		if ev.Seq <= 0 {
			return errcode.InvalidParam(fmt.Sprintf("events[%d].seq must be positive", i))
		}
		switch ev.EventType {
		case "thinking", "tool_call", "tool_result", "file_change", "status":
		default:
			return errcode.InvalidParam(fmt.Sprintf("events[%d].event_type %q is unsupported", i, ev.EventType))
		}
	}

	taskRow, err := dal.Get().GetWorkerTaskByID(ctx, gen.GetWorkerTaskByIDParams{
		ID:       taskID,
		WorkerID: workerID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcode.NotFound("worker task not found")
		}
		return fmt.Errorf("get worker task for events: %w", err)
	}
	if taskRow.Status != "queued" && taskRow.Status != "running" {
		return errcode.Conflict("worker task is already terminal")
	}

	runRow, rErr := dal.Get().GetRunByID(ctx, taskRow.RunID)
	if rErr != nil {
		return fmt.Errorf("load run for events: %w", rErr)
	}
	if consts.RunStatus(runRow.Status).IsTerminal() {
		return errcode.Conflict("run is already in terminal state")
	}

	sr, sErr := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   taskRow.RunID,
		StepKey: taskRow.StepKey,
	})
	if sErr != nil {
		return fmt.Errorf("load step run for events: %w", sErr)
	}
	if sr.Revision != taskRow.Revision {
		return errcode.Conflict("worker task revision superseded")
	}

	for _, ev := range events {
		payloadBytes := normalizeEventPayload(ev.Payload)
		if iErr := dal.Get().InsertStepEvent(ctx, gen.InsertStepEventParams{
			TaskID:    taskRow.ID,
			RunID:     taskRow.RunID,
			StepKey:   taskRow.StepKey,
			Revision:  taskRow.Revision,
			Attempt:   maxInt32(taskRow.Attempt, 1),
			Seq:       ev.Seq,
			EventType: ev.EventType,
			Payload:   payloadBytes,
		}); iErr != nil {
			return fmt.Errorf("insert step event seq=%d: %w", ev.Seq, iErr)
		}
	}
	return nil
}

func normalizeEventPayload(raw json.RawMessage) []byte {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []byte(`{}`)
	}
	if !json.Valid([]byte(trimmed)) {
		b, _ := json.Marshal(map[string]any{"raw": truncateStringBytes(trimmed, maxStepEventPayloadBytes-64)})
		return b
	}
	if len(trimmed) <= maxStepEventPayloadBytes {
		return []byte(trimmed)
	}
	preview := truncateStringBytes(trimmed, maxStepEventPayloadBytes-128)
	b, _ := json.Marshal(map[string]any{
		"truncated": true,
		"preview":   preview,
	})
	return b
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

// ReapExpiredStepTaskLeases 扫描并回收租约过期的步骤任务，唤醒 Run 引擎推进失败并释放并发槽位（Spec 002 I4 / B14）。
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

// CompleteWorkerTask 接收 Worker 上报的步骤任务终态结果：
// 产物先写入按次隔离目录 <artifacts_dir>/run-<id>/task-<tid>-att-<n>/，仅在 DB 行锁事务提交成功后切换 artifact_refs 生效指针（RFC 003 G6 / Spec 002 I5）。
func (s *runService) CompleteWorkerTask(ctx context.Context, workerID, taskID int64, comp WorkerTaskCompletion) error {
	if err := s.ensureRecovered(ctx); err != nil {
		return errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}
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

	// 1. 校验全部上传产物路径并写入按次隔离不可变版本目录 run-<id>/task-<tid>-att-<n>/（零覆盖风险）。
	shouldPublishArtifacts := st == "succeeded" && (comp.ExitCode == nil || *comp.ExitCode == 0)
	versionSubdir := fmt.Sprintf("task-%d-att-%d", existing.ID, maxInt32(existing.Attempt, 1))
	archiveBase := runArchiveBaseDir(runRow.ID)
	versionDir := filepath.Join(archiveBase, versionSubdir)
	newArtifactRefs := make(map[string]ArtifactRefEntry)
	wroteVersionDir := false

	if len(comp.Artifacts) > 0 {
		type validatedArt struct {
			cleaned string
			content string
		}
		validated := make([]validatedArt, 0, len(comp.Artifacts))
		seenLower := make(map[string]string, len(comp.Artifacts))
		for _, art := range comp.Artifacts {
			cleaned, pErr := ir.ValidateSafeRelPath(art.Path)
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
			validated = append(validated, validatedArt{cleaned: cleaned, content: art.Content})
		}

		if shouldPublishArtifacts {
			if mkErr := os.MkdirAll(versionDir, 0o750); mkErr != nil {
				return fmt.Errorf("mkdir versioned artifact dir: %w", mkErr)
			}
			wroteVersionDir = true
			for _, art := range validated {
				targetPath, _, rErr := ir.ResolveWorkspaceWritePath(versionDir, art.cleaned)
				if rErr != nil {
					_ = os.RemoveAll(versionDir)
					return errcode.InvalidParam(fmt.Sprintf("invalid artifact target %q: %v", art.cleaned, rErr))
				}
				if mkErr := os.MkdirAll(filepath.Dir(targetPath), 0o750); mkErr != nil {
					_ = os.RemoveAll(versionDir)
					return fmt.Errorf("mkdir for artifact %q: %w", art.cleaned, mkErr)
				}
				if wErr := os.WriteFile(targetPath, []byte(art.content), 0o600); wErr != nil {
					_ = os.RemoveAll(versionDir)
					return fmt.Errorf("write versioned artifact %q: %w", art.cleaned, wErr)
				}
				newArtifactRefs[art.cleaned] = ArtifactRefEntry{
					StoredRel: filepath.ToSlash(filepath.Join(versionSubdir, art.cleaned)),
					StepKey:   existing.StepKey,
				}
			}
		}
	}

	// 2. 在短 DB 事务内先锁定任务行和 Run 行完成 CAS，提交成功后新版本指针原子生效；失败则回滚并清理版本目录。
	finalComp := comp
	err = dal.WithTx(ctx, func(q gen.Querier) error {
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

		if len(newArtifactRefs) > 0 {
			lockedRun, rLockErr := q.GetRunByIDForUpdate(ctx, fresh.RunID)
			if rLockErr != nil {
				return fmt.Errorf("lock run to publish artifact refs: %w", rLockErr)
			}
			refs := decodeArtifactRefs(lockedRun.ArtifactRefs)
			for k, v := range newArtifactRefs {
				refs[k] = v
			}
			refsBytes, _ := json.Marshal(refs)
			if uErr := q.UpdateRunArtifactRefs(ctx, gen.UpdateRunArtifactRefsParams{
				ID:           fresh.RunID,
				ArtifactRefs: refsBytes,
			}); uErr != nil {
				return fmt.Errorf("update run artifact refs: %w", uErr)
			}
		}

		finalComp = merged
		return nil
	})
	if err != nil {
		if wroteVersionDir {
			_ = os.RemoveAll(versionDir)
		}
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

func runArchiveBaseDir(runID int64) string {
	baseDir := filepath.Join(".", "data", "artifacts")
	if cfg := config.Get(); cfg != nil && strings.TrimSpace(cfg.Storage.ArtifactsDir) != "" {
		baseDir = strings.TrimSpace(cfg.Storage.ArtifactsDir)
	}
	return filepath.Join(baseDir, fmt.Sprintf("run-%d", runID))
}

// collectRunArchiveInlineFiles 读取该 Run 已生效指针指向的所有归档产物，随后续步骤任务内联下发到 Worker（供下游 input_files 读取上游 readonly 归档方案，Spec 003 B3）。
func collectRunArchiveInlineFiles(ctx context.Context, runID int64) map[string]string {
	runRow, err := dal.Get().GetRunByID(ctx, runID)
	if err != nil {
		return nil
	}
	refs := decodeArtifactRefs(runRow.ArtifactRefs)
	if len(refs) == 0 {
		return nil
	}
	archiveRoot := runArchiveBaseDir(runID)
	out := make(map[string]string, len(refs))
	totalBytes := 0
	for rel, entry := range refs {
		if entry.StoredRel == "" {
			continue
		}
		fullPath, _, rErr := ir.ResolveWorkspacePath(archiveRoot, entry.StoredRel)
		if rErr != nil {
			continue
		}
		info, sErr := os.Stat(fullPath)
		if sErr != nil || info.IsDir() || info.Size() > 512*1024 {
			continue
		}
		if totalBytes+int(info.Size()) > maxInlineArchiveBytes {
			break
		}
		data, rdErr := os.ReadFile(fullPath)
		if rdErr != nil {
			continue
		}
		out[rel] = string(data)
		totalBytes += len(data)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toWorkerTaskDTO(row gen.WorkerTask) *WorkerTaskDTO {
	var p WorkerTaskPayload
	_ = json.Unmarshal(row.Payload, &p)
	return &WorkerTaskDTO{
		ID:                 row.ID,
		WorkerID:           row.WorkerID,
		RunID:              row.RunID,
		StepRunID:          row.StepRunID,
		StepKey:            row.StepKey,
		Type:               row.TaskType,
		Status:             row.Status,
		Revision:           row.Revision,
		Attempt:            row.Attempt,
		LeaseID:            row.LeaseID,
		LeaseExpiresAt:     row.LeaseExpiresAt,
		WorkspacePath:      p.WorkspacePath,
		WorkspaceMode:      p.WorkspaceMode,
		BranchName:         p.BranchName,
		BaseCommit:         p.BaseCommit,
		ExpectedHeadCommit: p.ExpectedHeadCommit,
		SpecPath:           p.SpecPath,
		IsReadonly:         p.IsReadonly,
		Cmd:                p.Cmd,
		Env:                p.Env,
		Prompt:             p.Prompt,
		InputFiles:         p.InputFiles,
		InlineInputFiles:   p.InlineInputFiles,
		WritePaths:         p.WritePaths,
		OutputFile:         p.OutputFile,
		OutputFiles:        p.OutputFiles,
		OutputFormat:       p.OutputFormat,
		FallbackCLIs:       p.FallbackCLIs,
		TimeoutSec:         p.TimeoutSec,
		AgentProfile:       p.AgentProfile,
	}
}
