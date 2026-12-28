package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/pkg/llm"
	assistantsvc "github.com/richard667/forgeflow/service/assistant"
	"github.com/richard667/forgeflow/service/ir"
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
	WorkspacePath string                       `json:"workspace_path"`
	WorkspaceMode string                       `json:"workspace_mode"`
	Cmd           string                       `json:"cmd,omitempty"`
	Env           map[string]string            `json:"env,omitempty"`
	Prompt        string                       `json:"prompt,omitempty"`
	SystemPrompt  string                       `json:"system_prompt,omitempty"`
	InputFiles    []string                     `json:"input_files,omitempty"`
	WritePaths    []string                     `json:"write_paths,omitempty"`
	OutputFile    string                       `json:"output_file,omitempty"`
	OutputFiles   []string                     `json:"output_files,omitempty"`
	OutputFormat  string                       `json:"output_format,omitempty"`
	SessionID     string                       `json:"session_id,omitempty"`
	History       []WorkerChatTurn             `json:"history,omitempty"`
	TimeoutSec    int                          `json:"timeout_sec,omitempty"`
	AgentProfile  *ir.MaterializedAgentProfile `json:"agent_profile,omitempty"`
}

// WorkerTaskDTO 表示 Worker 长轮询领取到的任务对象。
type WorkerTaskDTO struct {
	ID            int64                        `json:"id"`
	WorkerID      int64                        `json:"worker_id"`
	RunID         int64                        `json:"run_id"`
	StepRunID     int64                        `json:"step_run_id"`
	StepKey       string                       `json:"step_key"`
	Type          string                       `json:"type"`
	Status        string                       `json:"status"`
	WorkspacePath string                       `json:"workspace_path"`
	WorkspaceMode string                       `json:"workspace_mode"`
	Cmd           string                       `json:"cmd,omitempty"`
	Env           map[string]string            `json:"env,omitempty"`
	Prompt        string                       `json:"prompt,omitempty"`
	SystemPrompt  string                       `json:"system_prompt,omitempty"`
	InputFiles    []string                     `json:"input_files,omitempty"`
	WritePaths    []string                     `json:"write_paths,omitempty"`
	OutputFile    string                       `json:"output_file,omitempty"`
	OutputFiles   []string                     `json:"output_files,omitempty"`
	OutputFormat  string                       `json:"output_format,omitempty"`
	SessionID     string                       `json:"session_id,omitempty"`
	History       []WorkerChatTurn             `json:"history,omitempty"`
	TimeoutSec    int                          `json:"timeout_sec,omitempty"`
	AgentProfile  *ir.MaterializedAgentProfile `json:"agent_profile,omitempty"`
}

// WorkerTaskCompletion 表示 Worker 上报的任务终态结果。
type WorkerTaskCompletion struct {
	Status       string                 `json:"status"` // succeeded | failed | cancelled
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

	taskRow, err := dal.Get().CreateWorkerTask(ctx, gen.CreateWorkerTaskParams{
		WorkerID:  workerID,
		RunID:     runID,
		StepRunID: stepRunID,
		StepKey:   stepKey,
		TaskType:  taskType,
		Payload:   payloadBytes,
	})
	if err != nil {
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
		row, err := dal.Get().ClaimNextWorkerTask(ctx, workerID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, nil
			}
			return nil, fmt.Errorf("claim worker task: %w", err)
		}
		return toWorkerTaskDTO(row), nil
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

// AppendWorkerTaskLogs 接收 Worker 分批上传的日志并实时同步到 step_attempts 供前端和日志接口可读（R17 / Spec 002 B14）。
func (s *runService) AppendWorkerTaskLogs(ctx context.Context, workerID, taskID int64, stdout, stderr string) error {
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

	// 同步写入最新 step_attempt，保证 GET /api/v1/runs/:id/steps/:step_key/logs 实时可见。
	if sr, sErr := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   row.RunID,
		StepKey: row.StepKey,
	}); sErr == nil {
		now := time.Now().UTC()
		_, _ = dal.Get().UpsertStepAttempt(ctx, gen.UpsertStepAttemptParams{
			RunID:        row.RunID,
			StepKey:      row.StepKey,
			Revision:     sr.Revision,
			Attempt:      maxInt32(sr.Attempt, 1),
			Status:       sr.Status,
			Stdout:       row.Stdout,
			Stderr:       row.Stderr,
			ExitCode:     nil,
			Artifacts:    []byte(`[]`),
			Outputs:      []byte(`{}`),
			ErrorMessage: nil,
			StartedAt:    derefTime(sr.StartedAt, now),
			FinishedAt:   nil,
		})
	}
	return nil
}

// GetWorkerTaskStatus 供 Worker 查询任务当前状态及取消信号（Spec 002 B14）。
func (s *runService) GetWorkerTaskStatus(ctx context.Context, workerID, taskID int64) (string, error) {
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
	return row.Status, nil
}

// CompleteWorkerTask 接收 Worker 上报的任务终态结果：先校验并落盘产物、合并流式日志，再原子提交 DB 终态（支持幂等重报，F04 / Spec 002 B14）。
func (s *runService) CompleteWorkerTask(ctx context.Context, workerID, taskID int64, comp WorkerTaskCompletion) error {
	st := strings.TrimSpace(comp.Status)
	if st == "" {
		st = "succeeded"
	}
	switch st {
	case "succeeded", "failed", "cancelled":
	default:
		return errcode.InvalidParam(fmt.Sprintf("invalid completion status: %q", st))
	}
	comp.Status = st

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

	// F04: 若任务已终态，相同终态视为幂等重报（200），冲突终态返回 409。
	if existing.Status == "succeeded" || existing.Status == "failed" || existing.Status == "cancelled" {
		if existing.Status == st {
			stored := decodeStoredWorkerCompletion(existing)
			s.notifyTaskWaiter(existing.ID, stored)
			return nil
		}
		return errcode.Conflict(fmt.Sprintf("worker task already terminal with status %q", existing.Status))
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

	// F04/R15: 先校验全部产物路径并落盘，再提交 DB 终态，杜绝 checkDBTerminal 抢读到未落盘产物或失败后不可重试。
	if len(comp.Artifacts) > 0 {
		targetRoot := runArtifactRoot(runRow.ID, runRow.WorkspaceDir, runRow.WorkspaceMode, runRow.WorkerID != nil)
		if targetRoot != "" {
			type resolvedArtifact struct {
				fullPath string
				relPath  string
				content  string
			}
			resolved := make([]resolvedArtifact, 0, len(comp.Artifacts))
			for _, art := range comp.Artifacts {
				fullPath, cleaned, pErr := ir.ResolveWorkspaceWritePath(targetRoot, art.Path)
				if pErr != nil {
					return errcode.InvalidParam(fmt.Sprintf("invalid uploaded artifact path %q: %v", art.Path, pErr))
				}
				resolved = append(resolved, resolvedArtifact{
					fullPath: fullPath,
					relPath:  cleaned,
					content:  art.Content,
				})
			}
			for _, art := range resolved {
				if mkErr := os.MkdirAll(filepath.Dir(art.fullPath), 0o750); mkErr != nil {
					return fmt.Errorf("mkdir for uploaded artifact %q: %w", art.relPath, mkErr)
				}
				if wErr := os.WriteFile(art.fullPath, []byte(art.content), 0o600); wErr != nil {
					return fmt.Errorf("write uploaded artifact %q: %w", art.relPath, wErr)
				}
			}
		}
	}

	finalComp := comp
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		fresh, lErr := q.GetWorkerTaskByID(ctx, gen.GetWorkerTaskByIDParams{
			ID:       taskID,
			WorkerID: workerID,
		})
		if lErr != nil {
			if errors.Is(lErr, pgx.ErrNoRows) {
				return errcode.NotFound("worker task not found")
			}
			return fmt.Errorf("reload worker task in tx: %w", lErr)
		}
		if fresh.Status == "succeeded" || fresh.Status == "failed" || fresh.Status == "cancelled" {
			if fresh.Status == st {
				finalComp = decodeStoredWorkerCompletion(fresh)
				return nil
			}
			return errcode.Conflict(fmt.Sprintf("worker task already terminal with status %q", fresh.Status))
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
		}); cErr != nil {
			if errors.Is(cErr, pgx.ErrNoRows) {
				return errcode.Conflict("worker task cannot be completed (run terminal or already updated)")
			}
			return fmt.Errorf("complete worker task: %w", cErr)
		}
		finalComp = merged
		return nil
	})
	if err != nil {
		return err
	}

	s.notifyTaskWaiter(taskID, finalComp)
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

// runArtifactRoot 返回服务端存放/校验 Run 产物的目录：非 in_place 的 Worker Run 使用独立归档目录，避免污染源仓库且隔离并发运行（R15）。
func runArtifactRoot(runID int64, workspaceDir, workspaceMode string, hasWorker bool) string {
	if hasWorker && strings.TrimSpace(workspaceMode) != "in_place" {
		return filepath.Join(os.TempDir(), "forgeflow-run-artifacts", fmt.Sprintf("run-%d", runID))
	}
	return workspaceDir
}

func toWorkerTaskDTO(r gen.WorkerTask) *WorkerTaskDTO {
	var p WorkerTaskPayload
	if len(r.Payload) > 0 {
		_ = json.Unmarshal(r.Payload, &p)
	}
	return &WorkerTaskDTO{
		ID:            r.ID,
		WorkerID:      r.WorkerID,
		RunID:         r.RunID,
		StepRunID:     r.StepRunID,
		StepKey:       r.StepKey,
		Type:          r.TaskType,
		Status:        r.Status,
		WorkspacePath: p.WorkspacePath,
		WorkspaceMode: p.WorkspaceMode,
		Cmd:           p.Cmd,
		Env:           p.Env,
		Prompt:        p.Prompt,
		SystemPrompt:  p.SystemPrompt,
		InputFiles:    p.InputFiles,
		WritePaths:    p.WritePaths,
		OutputFile:    p.OutputFile,
		OutputFiles:   p.OutputFiles,
		OutputFormat:  p.OutputFormat,
		SessionID:     p.SessionID,
		History:       p.History,
		TimeoutSec:    p.TimeoutSec,
		AgentProfile:  p.AgentProfile,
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
