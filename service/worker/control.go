package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
)

// 控制任务类型常量（RFC 001 / Spec 002 B14 / Spec 007）。
const (
	ControlKindFSResolveRepo  = "fs_resolve_repo"
	ControlKindFSListSpecs    = "fs_list_specs"
	ControlKindFSReadSpec     = "fs_read_spec"
	ControlKindFSWriteSpec    = "fs_write_spec"
	ControlKindGitInfo        = "git_info"
	ControlKindGitResolveBase = "git_resolve_base"
	ControlKindGitDiff        = "git_diff"
	ControlKindGitPush        = "git_push"
	ControlKindGitMerge       = "git_merge"
	ControlKindGitDiscard     = "git_discard"
	ControlKindWorktreeReset  = "worktree_reset"
	ControlKindAssistantTurn  = "assistant_turn"
)

// DispatchControlTaskInput 定义向目标 Worker 派发同步或流式控制任务的入参。
type DispatchControlTaskInput struct {
	WorkerID           int64
	ProjectID          *int64
	Kind               string
	Payload            any
	Timeout            time.Duration
	BeforeEnqueueCheck func(q gen.Querier) error
	OnEvent            func(ControlTaskEvent)
}

// ControlTaskDTO 表示 Worker 长轮询领取到的控制任务。
type ControlTaskDTO struct {
	ID             int64           `json:"id"`
	WorkerID       int64           `json:"worker_id"`
	ProjectID      *int64          `json:"project_id,omitempty"`
	Kind           string          `json:"kind"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	LeaseID        string          `json:"lease_id"`
	LeaseExpiresAt *time.Time      `json:"lease_expires_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
}

// ControlTaskStatus 表示控制任务状态检查与续租响应。
type ControlTaskStatus struct {
	Status    string `json:"status"`
	Cancelled bool   `json:"cancelled"`
}

// ControlTaskEvent 表示控制任务（如 assistant_turn）上报的流式事件条目。
type ControlTaskEvent struct {
	Seq       int64           `json:"seq"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

// ControlTaskCompletion 表示 Worker 回报的控制任务终态载荷。
type ControlTaskCompletion struct {
	Status       string          `json:"status"` // succeeded | failed | cancelled
	LeaseID      string          `json:"lease_id"`
	Result       json.RawMessage `json:"result,omitempty"`
	ErrorMessage string          `json:"error_message,omitempty"`
}

func (s *workerService) controlNotifyChan(workerID int64) chan struct{} {
	s.ctrlMu.Lock()
	defer s.ctrlMu.Unlock()
	ch, ok := s.ctrlNotify[workerID]
	if !ok {
		ch = make(chan struct{}, 1)
		s.ctrlNotify[workerID] = ch
	}
	return ch
}

func (s *workerService) signalControlWorker(workerID int64) {
	ch := s.controlNotifyChan(workerID)
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *workerService) registerControlBroker(taskID int64, withEvents bool) (chan ControlTaskCompletion, chan ControlTaskEvent) {
	s.ctrlMu.Lock()
	defer s.ctrlMu.Unlock()
	waitCh := make(chan ControlTaskCompletion, 1)
	s.ctrlWaiters[taskID] = waitCh
	var evCh chan ControlTaskEvent
	if withEvents {
		evCh = make(chan ControlTaskEvent, 256)
		s.ctrlEvents[taskID] = evCh
	}
	return waitCh, evCh
}

func (s *workerService) unregisterControlBroker(taskID int64) {
	s.ctrlMu.Lock()
	delete(s.ctrlWaiters, taskID)
	delete(s.ctrlEvents, taskID)
	s.ctrlMu.Unlock()
}

func (s *workerService) notifyControlWaiter(taskID int64, comp ControlTaskCompletion) {
	s.ctrlMu.Lock()
	ch, ok := s.ctrlWaiters[taskID]
	s.ctrlMu.Unlock()
	if ok {
		select {
		case ch <- comp:
		default:
		}
	}
}

func leaseTTL() time.Duration {
	if cfg := config.Get(); cfg != nil {
		return cfg.Worker.LeaseTTL()
	}
	return 90 * time.Second
}

func defaultControlTimeout(kind string) time.Duration {
	switch kind {
	case ControlKindGitDiff, ControlKindGitPush, ControlKindGitMerge, ControlKindGitDiscard, ControlKindWorktreeReset:
		return 120 * time.Second
	case ControlKindAssistantTurn:
		return 300 * time.Second
	default:
		if cfg := config.Get(); cfg != nil {
			return cfg.Worker.ControlTimeout()
		}
		return 15 * time.Second
	}
}

// DispatchControlTask 经由目标 Worker 的独立 control 通道派发并等待控制任务完成（Spec 007 / RFC 001）。
func (s *workerService) DispatchControlTask(ctx context.Context, in DispatchControlTaskInput) (ControlTaskCompletion, error) {
	if in.WorkerID <= 0 {
		return ControlTaskCompletion{}, errcode.InvalidParam("invalid worker_id")
	}
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		return ControlTaskCompletion{}, errcode.InvalidParam("control task kind is required")
	}

	wRow, err := dal.Get().GetWorkerByID(ctx, in.WorkerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ControlTaskCompletion{}, errcode.InvalidParam(fmt.Sprintf("worker_id %d not found", in.WorkerID))
		}
		return ControlTaskCompletion{}, fmt.Errorf("lookup worker %d: %w", in.WorkerID, err)
	}
	if wRow.Revoked {
		return ControlTaskCompletion{}, errcode.InvalidParam(fmt.Sprintf("worker %q (id=%d) is revoked", wRow.Name, wRow.ID))
	}
	if computeStatus(wRow.Revoked, wRow.LastHeartbeatAt) == "offline" {
		return ControlTaskCompletion{}, errcode.ServiceUnavailable(fmt.Sprintf("worker %q (id=%d) is offline", wRow.Name, wRow.ID), nil)
	}

	payloadBytes := []byte(`{}`)
	if in.Payload != nil {
		b, mErr := json.Marshal(in.Payload)
		if mErr != nil {
			return ControlTaskCompletion{}, fmt.Errorf("marshal control task payload: %w", mErr)
		}
		payloadBytes = b
	}

	var taskRow gen.WorkerControlTask
	var waitCh chan ControlTaskCompletion
	var evCh chan ControlTaskEvent
	registeredID := int64(0)

	txErr := dal.WithTx(ctx, func(q gen.Querier) error {
		if in.BeforeEnqueueCheck != nil {
			if chkErr := in.BeforeEnqueueCheck(q); chkErr != nil {
				return chkErr
			}
		}
		row, cErr := q.CreateWorkerControlTask(ctx, gen.CreateWorkerControlTaskParams{
			ID:        in.WorkerID,
			ProjectID: in.ProjectID,
			Kind:      kind,
			Payload:   payloadBytes,
		})
		if cErr != nil {
			if errors.Is(cErr, pgx.ErrNoRows) {
				return errcode.InvalidParam(fmt.Sprintf("worker (id=%d) is revoked or unavailable", in.WorkerID))
			}
			return fmt.Errorf("create worker control task: %w", cErr)
		}
		taskRow = row
		// RFC 002 / Spec 006 B4: 在事务提交对 Worker 可见之前完成内存 eventBroker 与必达终态槽位注册，彻底消除竞态窗口。
		waitCh, evCh = s.registerControlBroker(row.ID, in.OnEvent != nil)
		registeredID = row.ID
		return nil
	})
	if txErr != nil {
		if registeredID > 0 {
			s.unregisterControlBroker(registeredID)
		}
		return ControlTaskCompletion{}, txErr
	}
	defer s.unregisterControlBroker(taskRow.ID)
	s.signalControlWorker(in.WorkerID)

	drainEvents := func() {
		if evCh == nil || in.OnEvent == nil {
			return
		}
		for {
			select {
			case ev := <-evCh:
				in.OnEvent(ev)
			default:
				return
			}
		}
	}

	timeout := in.Timeout
	if timeout <= 0 {
		timeout = defaultControlTimeout(kind)
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	checkDB := func() (ControlTaskCompletion, bool) {
		row, rErr := dal.Get().GetWorkerControlTaskByID(waitCtx, gen.GetWorkerControlTaskByIDParams{
			ID:       taskRow.ID,
			WorkerID: in.WorkerID,
		})
		if rErr != nil {
			return ControlTaskCompletion{}, false
		}
		switch row.Status {
		case "succeeded", "failed", "cancelled":
			return ControlTaskCompletion{
				Status:       row.Status,
				LeaseID:      row.LeaseID,
				Result:       json.RawMessage(row.Result),
				ErrorMessage: row.ErrorMessage,
			}, true
		default:
			if w, wErr := dal.Get().GetWorkerByID(waitCtx, in.WorkerID); wErr == nil && w.Revoked {
				_ = dal.Get().CancelWorkerControlTask(waitCtx, taskRow.ID)
				return ControlTaskCompletion{
					Status:       "failed",
					ErrorMessage: fmt.Sprintf("worker %q (id=%d) was revoked", w.Name, w.ID),
				}, true
			}
			return ControlTaskCompletion{}, false
		}
	}

	if comp, done := checkDB(); done {
		drainEvents()
		return comp, nil
	}

	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case ev := <-evCh:
			if in.OnEvent != nil {
				in.OnEvent(ev)
			}
		case comp := <-waitCh:
			drainEvents()
			return comp, nil
		case <-ticker.C:
			drainEvents()
			if comp, done := checkDB(); done {
				drainEvents()
				return comp, nil
			}
		case <-waitCtx.Done():
			bgCtx, bgCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = dal.Get().CancelWorkerControlTask(bgCtx, taskRow.ID)
			bgCancel()
			s.signalControlWorker(in.WorkerID)
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return ControlTaskCompletion{}, errcode.GatewayTimeout(fmt.Sprintf("worker control task %s timed out after %s", kind, timeout), waitCtx.Err())
			}
			return ControlTaskCompletion{}, ctx.Err()
		}
	}
}

// PollControlTask 供 Worker 长轮询领取控制通道任务，严格执行短控制任务(8)与小助手回合(2)独立并发配额（Spec 002 B14）。
func (s *workerService) PollControlTask(ctx context.Context, workerID int64, timeoutSec int) (*ControlTaskDTO, error) {
	if workerID <= 0 {
		return nil, errcode.InvalidParam("invalid worker id")
	}
	if timeoutSec <= 0 {
		timeoutSec = 10
	}
	if timeoutSec > 15 {
		timeoutSec = 15
	}

	tryClaim := func() (*ControlTaskDTO, error) {
		var claimed *ControlTaskDTO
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
			shortActive, sErr := q.CountActiveWorkerShortControlLeases(ctx, workerID)
			if sErr != nil {
				return sErr
			}
			asstActive, aErr := q.CountActiveWorkerAssistantTurnLeases(ctx, workerID)
			if aErr != nil {
				return aErr
			}
			allowShort := shortActive < MaxShortControlSlots
			allowAsst := asstActive < MaxAssistantTurnSlots
			if !allowShort && !allowAsst {
				return nil
			}
			lid, lErr := generateSecureToken("ffcl_")
			if lErr != nil {
				return lErr
			}
			exp := time.Now().Add(leaseTTL())
			row, cErr := q.ClaimNextWorkerControlTask(ctx, gen.ClaimNextWorkerControlTaskParams{
				WorkerID:       workerID,
				LeaseID:        lid,
				LeaseExpiresAt: &exp,
				Column4:        allowShort,
				Column5:        allowAsst,
			})
			if cErr != nil {
				if errors.Is(cErr, pgx.ErrNoRows) {
					return nil
				}
				return cErr
			}
			claimed = &ControlTaskDTO{
				ID:             row.ID,
				WorkerID:       row.WorkerID,
				ProjectID:      row.ProjectID,
				Kind:           row.Kind,
				Payload:        json.RawMessage(row.Payload),
				Status:         row.Status,
				LeaseID:        row.LeaseID,
				LeaseExpiresAt: row.LeaseExpiresAt,
				CreatedAt:      row.CreatedAt,
			}
			return nil
		})
		return claimed, err
	}

	if dto, err := tryClaim(); err != nil || dto != nil {
		return dto, err
	}

	notifyCh := s.controlNotifyChan(workerID)
	deadline := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(1 * time.Second)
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

// GetControlTaskStatus 查询控制任务状态并在 running 时刷新租约过期时间（Spec 002 B14）。
func (s *workerService) GetControlTaskStatus(ctx context.Context, workerID, taskID int64, leaseID string) (ControlTaskStatus, error) {
	row, err := dal.Get().GetWorkerControlTaskByID(ctx, gen.GetWorkerControlTaskByIDParams{
		ID:       taskID,
		WorkerID: workerID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ControlTaskStatus{}, errcode.NotFound("worker control task not found")
		}
		return ControlTaskStatus{}, fmt.Errorf("get control task status: %w", err)
	}
	if row.Status == "running" {
		exp := time.Now().Add(leaseTTL())
		if _, rErr := dal.Get().RenewWorkerControlTaskLease(ctx, gen.RenewWorkerControlTaskLeaseParams{
			ID:             taskID,
			WorkerID:       workerID,
			LeaseExpiresAt: &exp,
			Column4:        strings.TrimSpace(leaseID),
		}); rErr != nil {
			return ControlTaskStatus{}, fmt.Errorf("renew control task lease: %w", rErr)
		}
	}
	return ControlTaskStatus{
		Status:    row.Status,
		Cancelled: row.Status == "cancelled",
	}, nil
}

// AppendControlTaskEvents 接收控制任务流式事件推送（供 assistant_turn 实时输出，Spec 002 B14）。
func (s *workerService) AppendControlTaskEvents(ctx context.Context, workerID, taskID int64, events []ControlTaskEvent) error {
	row, err := dal.Get().GetWorkerControlTaskByID(ctx, gen.GetWorkerControlTaskByIDParams{
		ID:       taskID,
		WorkerID: workerID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcode.NotFound("worker control task not found")
		}
		return fmt.Errorf("get control task for events: %w", err)
	}
	if row.Status != "queued" && row.Status != "running" {
		return errcode.Conflict("worker control task is already terminal")
	}
	s.ctrlMu.Lock()
	ch, ok := s.ctrlEvents[taskID]
	s.ctrlMu.Unlock()
	if ok {
		for _, ev := range events {
			select {
			case ch <- ev:
			default:
			}
		}
	}
	return nil
}

// CompleteControlTask 接收控制任务终态结果，严格校验 lease_id 与幂等/冲突语义（Spec 002 B14）。
func (s *workerService) CompleteControlTask(ctx context.Context, workerID, taskID int64, comp ControlTaskCompletion) error {
	st := strings.TrimSpace(comp.Status)
	switch st {
	case "succeeded", "failed", "cancelled":
	default:
		return errcode.InvalidParam(fmt.Sprintf("invalid completion status: %q", st))
	}
	comp.Status = st
	leaseID := strings.TrimSpace(comp.LeaseID)
	if leaseID == "" {
		return errcode.InvalidParam("lease_id is required")
	}
	comp.LeaseID = leaseID

	var finalComp ControlTaskCompletion
	err := dal.WithTx(ctx, func(q gen.Querier) error {
		fresh, lErr := q.GetWorkerControlTaskByIDForUpdate(ctx, gen.GetWorkerControlTaskByIDForUpdateParams{
			ID:       taskID,
			WorkerID: workerID,
		})
		if lErr != nil {
			if errors.Is(lErr, pgx.ErrNoRows) {
				return errcode.NotFound("worker control task not found")
			}
			return fmt.Errorf("lock control task %d: %w", taskID, lErr)
		}

		if fresh.Status == "succeeded" || fresh.Status == "failed" || fresh.Status == "cancelled" {
			if fresh.Status == st && fresh.LeaseID == leaseID && controlPayloadsEquivalent(fresh.Result, comp.Result, fresh.ErrorMessage, comp.ErrorMessage) {
				finalComp = ControlTaskCompletion{
					Status:       fresh.Status,
					LeaseID:      fresh.LeaseID,
					Result:       json.RawMessage(fresh.Result),
					ErrorMessage: fresh.ErrorMessage,
				}
				return nil
			}
			return errcode.Conflict("worker control task already completed with different status, lease, or payload")
		}

		if fresh.LeaseID != leaseID {
			return errcode.Conflict("lease_id mismatch for worker control task")
		}
		if fresh.LeaseExpiresAt != nil && time.Now().After(*fresh.LeaseExpiresAt) {
			return errcode.Conflict("worker control task lease has expired")
		}

		resBytes := []byte(comp.Result)
		if len(bytes.TrimSpace(resBytes)) == 0 {
			resBytes = []byte(`{}`)
		}
		row, cErr := q.CompleteWorkerControlTask(ctx, gen.CompleteWorkerControlTaskParams{
			ID:           taskID,
			WorkerID:     workerID,
			Status:       st,
			Result:       resBytes,
			ErrorMessage: comp.ErrorMessage,
			LeaseID:      leaseID,
		})
		if cErr != nil {
			if errors.Is(cErr, pgx.ErrNoRows) {
				return errcode.Conflict("worker control task lease expired or already terminal")
			}
			return fmt.Errorf("complete control task %d: %w", taskID, cErr)
		}
		finalComp = ControlTaskCompletion{
			Status:       row.Status,
			LeaseID:      row.LeaseID,
			Result:       json.RawMessage(row.Result),
			ErrorMessage: row.ErrorMessage,
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.notifyControlWaiter(taskID, finalComp)
	// 唤醒同 Worker 上可能排队等待同一仓库串行槽位的下一个 assistant_turn（RFC 002 G2）。
	s.signalControlWorker(workerID)
	return nil
}

// CancelOrphanControlTasks 在服务端启动恢复期取消所有遗留未完成控制任务（RFC 001）。
func (s *workerService) CancelOrphanControlTasks(ctx context.Context) error {
	return dal.Get().CancelOrphanWorkerControlTasks(ctx)
}

// ReapExpiredControlTaskLeases 扫描并回收所有租约过期的控制任务，唤醒等待者并返回回收数量（RFC 001）。
func (s *workerService) ReapExpiredControlTaskLeases(ctx context.Context) (int, error) {
	rows, err := dal.Get().ReapExpiredWorkerControlTaskLeases(ctx)
	if err != nil {
		return 0, fmt.Errorf("reap expired control task leases: %w", err)
	}
	for _, row := range rows {
		s.notifyControlWaiter(row.ID, ControlTaskCompletion{
			Status:       "failed",
			LeaseID:      row.LeaseID,
			ErrorMessage: row.ErrorMessage,
		})
		s.signalControlWorker(row.WorkerID)
	}
	return len(rows), nil
}

func controlPayloadsEquivalent(stored []byte, incoming json.RawMessage, storedErr, incomingErr string) bool {
	if storedErr != incomingErr {
		return false
	}
	a := bytes.TrimSpace(stored)
	b := bytes.TrimSpace(incoming)
	if len(a) == 0 {
		a = []byte(`{}`)
	}
	if len(b) == 0 {
		b = []byte(`{}`)
	}
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return bytes.Equal(a, b)
	}
	ca, _ := json.Marshal(va)
	cb, _ := json.Marshal(vb)
	return bytes.Equal(ca, cb)
}
