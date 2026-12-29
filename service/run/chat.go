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
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/service/ir"
	"go.uber.org/zap"
)

const chatFormatInstruction = "\n\nWhen you have gathered enough requirement details to propose finalizing the specification, respond with a JSON object: {\"assistant_message\": \"...\", \"ready_to_complete\": true, \"draft_spec\": \"# Spec ...\"}; otherwise reply normally or with ready_to_complete=false."

// isCLIAgentChat 判断 chat 节点是否应派发给独立 CLI Agent（兼容 R02：旧版 37354f0 Run 快照同时带有 agent_ref 和已物化的 model_ref，应走 LLM 分支）。
func isCLIAgentChat(cw *ir.ChatWith) bool {
	if cw == nil {
		return false
	}
	if cw.MaterializedAgent != nil {
		return true
	}
	return strings.TrimSpace(cw.AgentRef) != "" && strings.TrimSpace(cw.ModelRef) == "" && strings.TrimSpace(cw.AssistantRef) == ""
}

// mergeCancelContexts 合并 HTTP 请求上下文与 Run 控制器上下文，任一取消即立即传播取消信号（R07）。
func mergeCancelContexts(reqCtx, runCtx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(reqCtx)
	stop := context.AfterFunc(runCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

type chatExecutor struct{}

// Execute 启动 chat 节点：支持 AI 小助手（assistant_ref）、独立 CLI Agent（agent_ref）与传统 model_ref，生成首轮引导消息并进入 waiting_input（Spec 003 B3/B12）。
func (e *chatExecutor) Execute(ctx context.Context, ec *StepExecContext) StepExecResult {
	cw := ec.Step.ChatWith
	if cw == nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			ErrorMessage: "missing chat with configuration",
		}
	}

	sysPrompt, err := ir.RenderTemplate(cw.SystemPrompt, ec.Params, ec.StepOutputs)
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render system_prompt: %v", err)}
	}
	initPrompt := "请根据系统指令发起首轮需求澄清提问。"
	if strings.TrimSpace(cw.InitialPrompt) != "" {
		rendered, rErr := ir.RenderTemplate(cw.InitialPrompt, ec.Params, ec.StepOutputs)
		if rErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render initial_prompt: %v", rErr)}
		}
		initPrompt = rendered
	}

	var replyRaw string
	if isCLIAgentChat(cw) {
		if ec.WorkerID == nil || *ec.WorkerID <= 0 || ec.DispatchTask == nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: "CLI agent chat step requires a bound worker_id"}
		}
		timeoutSec := 0
		if ec.Step.TimeoutSec != nil {
			timeoutSec = *ec.Step.TimeoutSec
		}
		maxRetries := 0
		retryInterval := time.Duration(0)
		if ec.Step.Retry != nil {
			maxRetries = ec.Step.Retry.Limit
			retryInterval = time.Duration(ec.Step.Retry.IntervalSec) * time.Second
		}
		baseAttempt := maxInt32(ec.Attempt, 1)
		var lastErrRes StepExecResult
		succeeded := false
		for retryIdx := 0; retryIdx <= maxRetries; retryIdx++ {
			if ctx.Err() != nil {
				return StepExecResult{Status: consts.StepStatusCancelled}
			}
			attemptNum := baseAttempt + int32(retryIdx)
			if retryIdx > 0 {
				if retryInterval > 0 {
					timer := time.NewTimer(retryInterval)
					select {
					case <-ctx.Done():
						timer.Stop()
						return StepExecResult{Status: consts.StepStatusCancelled}
					case <-timer.C:
					}
				}
				now := time.Now().UTC()
				if _, uErr := dal.Get().UpdateStepRunStateIfActive(context.Background(), gen.UpdateStepRunStateIfActiveParams{
					RunID:        ec.RunID,
					StepKey:      ec.Step.Key,
					Status:       int16(consts.StepStatusRunning),
					Revision:     ec.Revision,
					Attempt:      attemptNum,
					ExitCode:     nil,
					Output:       []byte(`{}`),
					ErrorMessage: nil,
					StartedAt:    &now,
					FinishedAt:   nil,
				}); errors.Is(uErr, pgx.ErrNoRows) {
					return StepExecResult{Status: consts.StepStatusCancelled}
				}
			}
			started := time.Now().UTC()
			comp, dErr := ec.DispatchTask(ctx, *ec.WorkerID, ec.RunID, ec.StepRunID, ec.Step.Key, "chat_turn", WorkerTaskPayload{
				WorkspacePath: ec.WorkspaceDir,
				WorkspaceMode: ec.WorkspaceMode,
				Prompt:        initPrompt,
				SystemPrompt:  sysPrompt + chatFormatInstruction,
				SessionID:     ec.CLISessionID,
				TimeoutSec:    timeoutSec,
				Revision:      ec.Revision,
				Attempt:       attemptNum,
				AgentProfile:  cw.MaterializedAgent,
			})
			if dErr != nil {
				if ctx.Err() != nil {
					return StepExecResult{Status: consts.StepStatusCancelled}
				}
				lastErrRes = StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: dErr.Error()}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, "", dErr.Error(), dErr.Error())
					continue
				}
				return lastErrRes
			}
			if comp.Status == "cancelled" {
				return StepExecResult{Status: consts.StepStatusCancelled, Stdout: comp.Stdout, Stderr: comp.Stderr}
			}
			if comp.Status != "succeeded" || (comp.ExitCode != nil && *comp.ExitCode != 0) {
				msg := comp.ErrorMessage
				if msg == "" {
					msg = "CLI chat initialization failed"
				}
				if comp.ExitCode != nil && *comp.ExitCode != 0 {
					msg = fmt.Sprintf("CLI chat exited with non-zero code %d: %s", *comp.ExitCode, msg)
				}
				lastErrRes = StepExecResult{Status: consts.StepStatusFailed, Stdout: comp.Stdout, Stderr: comp.Stderr, ExitCode: comp.ExitCode, ErrorMessage: msg}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, comp.Stdout, comp.Stderr, msg)
					continue
				}
				return lastErrRes
			}
			if strings.TrimSpace(comp.SessionID) != "" {
				_ = dal.Get().UpdateStepRunCLISessionID(context.Background(), gen.UpdateStepRunCLISessionIDParams{
					RunID:        ec.RunID,
					StepKey:      ec.Step.Key,
					CliSessionID: strings.TrimSpace(comp.SessionID),
				})
			}
			replyRaw = comp.OutputText
			if replyRaw == "" {
				replyRaw = comp.Stdout
			}
			ec.Attempt = attemptNum
			succeeded = true
			break
		}
		if !succeeded {
			return lastErrRes
		}
	} else {
		req, reqErr := resolveLLMRequestForStep(ctx, ec.Def, cw.ModelRef, cw.AssistantRef, sysPrompt+chatFormatInstruction, []llm.Message{
			{Role: "user", Content: initPrompt},
		}, false)
		if reqErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: reqErr.Error()}
		}
		resp, callErr := callLLMWithRetry(ctx, ec.Step.TimeoutSec, ec.Step.Retry, req)
		if callErr != nil {
			if ctx.Err() != nil {
				return StepExecResult{Status: consts.StepStatusCancelled}
			}
			return StepExecResult{
				Status:       consts.StepStatusFailed,
				Stderr:       callErr.Error(),
				ErrorMessage: callErr.Error(),
			}
		}
		replyRaw = resp.Content
	}

	parsed := parseChatReply(replyRaw)
	persistCtx, persistCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer persistCancel()

	var maxTurn int32
	if err := retryDB(persistCtx, "chat.initial_get_max_turn", func(rctx context.Context) error {
		mt, gErr := dal.Get().GetMaxChatTurn(rctx, gen.GetMaxChatTurnParams{
			RunID:   ec.RunID,
			StepKey: ec.Step.Key,
		})
		if gErr != nil {
			return gErr
		}
		maxTurn = mt
		return nil
	}); err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("get max chat turn: %v", err)}
	}

	if err := retryDB(persistCtx, "chat.initial_create_message", func(rctx context.Context) error {
		_, cErr := dal.Get().CreateChatMessage(rctx, gen.CreateChatMessageParams{
			RunID:           ec.RunID,
			StepKey:         ec.Step.Key,
			Revision:        ec.Revision,
			Turn:            maxTurn + 1,
			Role:            "assistant",
			Content:         parsed.AssistantMessage,
			ReadyToComplete: parsed.ReadyToComplete,
			DraftSpec:       parsed.DraftSpec,
		})
		return cErr
	}); err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("persist initial chat message: %v", err)}
	}

	return StepExecResult{
		Status: consts.StepStatusWaitingInput,
		Stdout: parsed.AssistantMessage,
	}
}

// revertChatStepToWaiting 在同步对话/定稿失败时将步骤从 running 安全回退至 waiting_input（带有限重试与错误日志，防止 DB 瞬时抖动导致永久卡死）。
func (s *runService) revertChatStepToWaiting(runID int64, stepKey string) {
	bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if cur, gErr := dal.Get().GetRunByID(bgCtx, runID); gErr == nil && consts.RunStatus(cur.Status).IsTerminal() {
		return
	}
	err := retryDB(bgCtx, "chat.revert_to_waiting", func(rctx context.Context) error {
		_, casErr := dal.Get().CompareAndSwapStepStatus(rctx, gen.CompareAndSwapStepStatusParams{
			RunID:    runID,
			StepKey:  stepKey,
			Status:   int16(consts.StepStatusWaitingInput),
			Status_2: int16(consts.StepStatusRunning),
		})
		return casErr
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.Error(bgCtx, "failed to revert chat step to waiting_input",
			zap.Int64("run_id", runID),
			zap.String("step_key", stepKey),
			zap.Error(err),
		)
	}
	s.dispatch(runID)
}

// SendChatMessage 向处于 waiting_input 的 chat 步骤提交用户消息并返回同步 AI 回复（Spec 003 B4 & E3/E4 / R48）。
func (s *runService) SendChatMessage(ctx context.Context, runID int64, stepKey, content string) (ChatReplyDetail, error) {
	if runID <= 0 || strings.TrimSpace(stepKey) == "" {
		return ChatReplyDetail{}, errcode.InvalidParam("invalid run id or step key")
	}
	if err := s.ensureRecovered(ctx); err != nil {
		return ChatReplyDetail{}, errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}

	runRow, stepRow, def, stepDef, err := loadChatStepForInteraction(ctx, runID, stepKey)
	if err != nil {
		return ChatReplyDetail{}, err
	}

	// 原子抢占 waiting_input -> running，防止并发双发破坏轮次顺序。
	if _, err := dal.Get().CompareAndSwapStepStatus(ctx, gen.CompareAndSwapStepStatusParams{
		RunID:    runID,
		StepKey:  stepKey,
		Status:   int16(consts.StepStatusRunning),
		Status_2: int16(consts.StepStatusWaitingInput),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ChatReplyDetail{}, errcode.Conflict("chat step is not waiting for input")
		}
		return ChatReplyDetail{}, fmt.Errorf("cas chat step running: %w", err)
	}

	// 临时将 Run 标记为 running（不覆盖 finished_at）。
	s.setRunRunningBestEffort(runRow)

	// R07: 合并 HTTP 请求上下文与 Run 控制器上下文，并发 CancelRun 时立即中止同步模型调用。
	ctrl := s.getOrCreateController(runID)
	callCtx, callCancel := mergeCancelContexts(ctx, ctrl.ctx)
	defer callCancel()

	// 保证在出错回退时，若 Run 未进入终态，步骤与 Run 恢复保持 waiting_input，不丢失任何历史状态（Spec 003 B4/E3）。
	revertToWaiting := func() {
		s.revertChatStepToWaiting(runID, stepKey)
	}

	history, err := dal.Get().ListChatMessages(ctx, gen.ListChatMessagesParams{
		RunID:   runID,
		StepKey: stepKey,
	})
	if err != nil {
		revertToWaiting()
		return ChatReplyDetail{}, fmt.Errorf("list chat messages: %w", err)
	}

	cw := stepDef.ChatWith
	params := decodeJSONMap(runRow.Params)
	stepOutputs := loadStepOutputsMap(ctx, runID)

	sysPrompt, err := ir.RenderTemplate(cw.SystemPrompt, params, stepOutputs)
	if err != nil {
		revertToWaiting()
		return ChatReplyDetail{}, errcode.InvalidParam(err.Error())
	}

	var replyRaw string
	if isCLIAgentChat(cw) {
		if runRow.WorkerID == nil || *runRow.WorkerID <= 0 {
			revertToWaiting()
			return ChatReplyDetail{}, errcode.ServiceUnavailable("CLI agent chat step missing bound worker", nil)
		}
		workerHist := make([]WorkerChatTurn, 0, len(history))
		for _, m := range history {
			workerHist = append(workerHist, WorkerChatTurn{Role: m.Role, Content: m.Content})
		}
		timeoutSec := 0
		if stepDef.TimeoutSec != nil {
			timeoutSec = *stepDef.TimeoutSec
		}
		comp, dErr := s.dispatchWorkerTask(callCtx, *runRow.WorkerID, runID, stepRow.ID, stepKey, "chat_turn", WorkerTaskPayload{
			WorkspacePath: runRow.WorkspaceDir,
			WorkspaceMode: runRow.WorkspaceMode,
			Prompt:        content,
			SystemPrompt:  sysPrompt + chatFormatInstruction,
			SessionID:     stepRow.CliSessionID,
			History:       workerHist,
			TimeoutSec:    timeoutSec,
			Revision:      stepRow.Revision,
			Attempt:       maxInt32(stepRow.Attempt, 1),
			AgentProfile:  cw.MaterializedAgent,
		})
		if ctrl.ctx.Err() != nil {
			return ChatReplyDetail{}, errcode.Conflict("run was cancelled")
		}
		if dErr != nil || comp.Status != "succeeded" || (comp.ExitCode != nil && *comp.ExitCode != 0) {
			revertToWaiting()
			msg := "worker chat turn failed"
			if comp.ExitCode != nil && *comp.ExitCode != 0 {
				msg = fmt.Sprintf("worker chat turn exited with non-zero code %d", *comp.ExitCode)
			} else if comp.ErrorMessage != "" {
				msg = comp.ErrorMessage
			} else if dErr != nil {
				msg = dErr.Error()
			}
			return ChatReplyDetail{}, errcode.ServiceUnavailable(msg, nil)
		}
		if sid := strings.TrimSpace(comp.SessionID); sid != "" {
			if sErr := retryDB(ctx, "chat.update_cli_session_id", func(rctx context.Context) error {
				return dal.Get().UpdateStepRunCLISessionID(rctx, gen.UpdateStepRunCLISessionIDParams{
					RunID:        runID,
					StepKey:      stepKey,
					CliSessionID: sid,
				})
			}); sErr != nil {
				logger.Warn(ctx, "persist cli session id failed (will fallback to history concat on next turn)",
					zap.Int64("run_id", runID),
					zap.String("step_key", stepKey),
					zap.Error(sErr),
				)
			}
		}
		replyRaw = comp.OutputText
		if replyRaw == "" {
			replyRaw = comp.Stdout
		}
	} else {
		llmMsgs := toLLMMessages(history)
		llmMsgs = append(llmMsgs, llm.Message{Role: "user", Content: content})

		req, reqErr := resolveLLMRequestForStep(callCtx, def, cw.ModelRef, cw.AssistantRef, sysPrompt+chatFormatInstruction, llmMsgs, false)
		if reqErr != nil {
			revertToWaiting()
			return ChatReplyDetail{}, errcode.ServiceUnavailable(reqErr.Error(), nil)
		}
		resp, callErr := callLLMWithRetry(callCtx, stepDef.TimeoutSec, stepDef.Retry, req)
		if ctrl.ctx.Err() != nil {
			return ChatReplyDetail{}, errcode.Conflict("run was cancelled")
		}
		if callErr != nil {
			revertToWaiting()
			return ChatReplyDetail{}, mapSyncLLMError(callErr)
		}
		replyRaw = resp.Content
	}

	parsed := parseChatReply(replyRaw)
	var assistantTurn int32

	err = dal.WithTx(ctx, func(q gen.Querier) error {
		// R07: 事务内先以 UpdateStepRunStateIfActive 校验 Run 未终态且 revision 一致，防止取消后落库新消息。
		if _, txErr := q.UpdateStepRunStateIfActive(ctx, gen.UpdateStepRunStateIfActiveParams{
			RunID:        runID,
			StepKey:      stepKey,
			Status:       int16(consts.StepStatusWaitingInput),
			Revision:     stepRow.Revision,
			Attempt:      maxInt32(stepRow.Attempt, 1),
			ExitCode:     nil,
			Output:       stepRow.Output,
			ErrorMessage: nil,
			StartedAt:    stepRow.StartedAt,
			FinishedAt:   nil,
		}); txErr != nil {
			if errors.Is(txErr, pgx.ErrNoRows) {
				return errcode.Conflict("run is already in terminal state or step revision changed")
			}
			return fmt.Errorf("restore chat step waiting_input: %w", txErr)
		}
		maxTurn, tErr := q.GetMaxChatTurn(ctx, gen.GetMaxChatTurnParams{
			RunID:   runID,
			StepKey: stepKey,
		})
		if tErr != nil {
			return fmt.Errorf("get max chat turn: %w", tErr)
		}
		userTurn := maxTurn + 1
		assistantTurn = maxTurn + 2
		if _, txErr := q.CreateChatMessage(ctx, gen.CreateChatMessageParams{
			RunID:           runID,
			StepKey:         stepKey,
			Revision:        stepRow.Revision,
			Turn:            userTurn,
			Role:            "user",
			Content:         content,
			ReadyToComplete: false,
			DraftSpec:       nil,
		}); txErr != nil {
			return fmt.Errorf("insert user chat message: %w", txErr)
		}
		if _, txErr := q.CreateChatMessage(ctx, gen.CreateChatMessageParams{
			RunID:           runID,
			StepKey:         stepKey,
			Revision:        stepRow.Revision,
			Turn:            assistantTurn,
			Role:            "assistant",
			Content:         parsed.AssistantMessage,
			ReadyToComplete: parsed.ReadyToComplete,
			DraftSpec:       parsed.DraftSpec,
		}); txErr != nil {
			return fmt.Errorf("insert assistant chat message: %w", txErr)
		}
		return nil
	})
	if err != nil {
		var biz *errcode.Error
		if errors.As(err, &biz) {
			return ChatReplyDetail{}, err
		}
		revertToWaiting()
		return ChatReplyDetail{}, err
	}

	s.dispatch(runID)

	return ChatReplyDetail{
		Turn:             assistantTurn,
		Revision:         stepRow.Revision,
		AssistantMessage: parsed.AssistantMessage,
		ReadyToComplete:  parsed.ReadyToComplete,
		DraftSpec:        parsed.DraftSpec,
	}, nil
}

// ConfirmChatStep 执行双向定稿：按三级优先级确定最终 Spec 内容并落盘、发布输出并恢复下游调度（Spec 003 B5 / R48）。
func (s *runService) ConfirmChatStep(ctx context.Context, runID int64, stepKey, specContent string) (ChatConfirmDetail, error) {
	if runID <= 0 || strings.TrimSpace(stepKey) == "" {
		return ChatConfirmDetail{}, errcode.InvalidParam("invalid run id or step key")
	}
	if err := s.ensureRecovered(ctx); err != nil {
		return ChatConfirmDetail{}, errcode.ServiceUnavailable("startup orphan recovery not completed", err)
	}

	runRow, stepRow, def, stepDef, err := loadChatStepForInteraction(ctx, runID, stepKey)
	if err != nil {
		return ChatConfirmDetail{}, err
	}

	if _, err := dal.Get().CompareAndSwapStepStatus(ctx, gen.CompareAndSwapStepStatusParams{
		RunID:    runID,
		StepKey:  stepKey,
		Status:   int16(consts.StepStatusRunning),
		Status_2: int16(consts.StepStatusWaitingInput),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ChatConfirmDetail{}, errcode.Conflict("chat step is not waiting for input")
		}
		return ChatConfirmDetail{}, fmt.Errorf("cas chat step confirm: %w", err)
	}

	s.setRunRunningBestEffort(runRow)

	ctrl := s.getOrCreateController(runID)
	callCtx, callCancel := mergeCancelContexts(ctx, ctrl.ctx)
	defer callCancel()

	revertToWaiting := func() {
		s.revertChatStepToWaiting(runID, stepKey)
	}

	cw := stepDef.ChatWith
	params := decodeJSONMap(runRow.Params)
	stepOutputs := loadStepOutputsMap(ctx, runID)

	// Spec 003 B5 / R13 三级优先级：
	// ① 请求体提供非空 spec_content；
	// ② 当前修订“最新一轮” AI 回复本身带有非空 draft_spec（不误取更早轮次的过期草案）；
	// ③ 调用模型基于完整对话历史汇总生成。
	finalSpec := strings.TrimSpace(specContent)
	if finalSpec == "" {
		latestAI, dErr := dal.Get().GetLatestAssistantChatMessage(ctx, gen.GetLatestAssistantChatMessageParams{
			RunID:    runID,
			StepKey:  stepKey,
			Revision: stepRow.Revision,
		})
		if dErr == nil && latestAI.DraftSpec != nil && strings.TrimSpace(*latestAI.DraftSpec) != "" {
			finalSpec = *latestAI.DraftSpec
		}
	}
	if finalSpec == "" {
		history, hErr := dal.Get().ListChatMessages(ctx, gen.ListChatMessagesParams{
			RunID:   runID,
			StepKey: stepKey,
		})
		if hErr != nil {
			revertToWaiting()
			return ChatConfirmDetail{}, fmt.Errorf("list chat messages for confirm: %w", hErr)
		}
		sysPrompt, rErr := ir.RenderTemplate(cw.SystemPrompt, params, stepOutputs)
		if rErr != nil {
			revertToWaiting()
			return ChatConfirmDetail{}, errcode.InvalidParam(rErr.Error())
		}
		msgs := toLLMMessages(history)
		confirmPrompt := "请立即基于以上全部对话历史与评审意见，输出最终完整定稿的 Markdown Spec 文档正文。"
		if isCLIAgentChat(cw) {
			if runRow.WorkerID == nil || *runRow.WorkerID <= 0 {
				revertToWaiting()
				return ChatConfirmDetail{}, errcode.ServiceUnavailable("CLI agent chat step missing bound worker", nil)
			}
			workerHist := make([]WorkerChatTurn, 0, len(history))
			for _, m := range history {
				workerHist = append(workerHist, WorkerChatTurn{Role: m.Role, Content: m.Content})
			}
			timeoutSec := 0
			if stepDef.TimeoutSec != nil {
				timeoutSec = *stepDef.TimeoutSec
			}
			comp, dErr := s.dispatchWorkerTask(callCtx, *runRow.WorkerID, runID, stepRow.ID, stepKey, "chat_turn", WorkerTaskPayload{
				WorkspacePath: runRow.WorkspaceDir,
				WorkspaceMode: runRow.WorkspaceMode,
				Prompt:        confirmPrompt,
				SystemPrompt:  sysPrompt,
				SessionID:     stepRow.CliSessionID,
				History:       workerHist,
				TimeoutSec:    timeoutSec,
				Revision:      stepRow.Revision,
				Attempt:       maxInt32(stepRow.Attempt, 1),
				AgentProfile:  cw.MaterializedAgent,
			})
			if ctrl.ctx.Err() != nil {
				return ChatConfirmDetail{}, errcode.Conflict("run was cancelled")
			}
			if dErr != nil || comp.Status != "succeeded" || (comp.ExitCode != nil && *comp.ExitCode != 0) {
				revertToWaiting()
				return ChatConfirmDetail{}, errcode.ServiceUnavailable("worker confirm summarization failed", nil)
			}
			raw := comp.OutputText
			if raw == "" {
				raw = comp.Stdout
			}
			parsed := parseChatReply(raw)
			if parsed.DraftSpec != nil && strings.TrimSpace(*parsed.DraftSpec) != "" {
				finalSpec = *parsed.DraftSpec
			} else {
				finalSpec = parsed.AssistantMessage
			}
		} else {
			msgs = append(msgs, llm.Message{
				Role:    "user",
				Content: confirmPrompt,
			})
			req, reqErr := resolveLLMRequestForStep(callCtx, def, cw.ModelRef, cw.AssistantRef, sysPrompt, msgs, false)
			if reqErr != nil {
				revertToWaiting()
				return ChatConfirmDetail{}, errcode.ServiceUnavailable(reqErr.Error(), nil)
			}
			resp, lErr := callLLMWithRetry(callCtx, stepDef.TimeoutSec, stepDef.Retry, req)
			if ctrl.ctx.Err() != nil {
				return ChatConfirmDetail{}, errcode.Conflict("run was cancelled")
			}
			if lErr != nil {
				revertToWaiting()
				return ChatConfirmDetail{}, mapSyncLLMError(lErr)
			}
			parsed := parseChatReply(resp.Content)
			if parsed.DraftSpec != nil && strings.TrimSpace(*parsed.DraftSpec) != "" {
				finalSpec = *parsed.DraftSpec
			} else {
				finalSpec = parsed.AssistantMessage
			}
		}
	}

	if ctrl.ctx.Err() != nil {
		return ChatConfirmDetail{}, errcode.Conflict("run was cancelled")
	}

	renderedOutFile, err := ir.RenderTemplate(cw.OutputFile, params, stepOutputs)
	if err != nil {
		revertToWaiting()
		return ChatConfirmDetail{}, errcode.InvalidParam(err.Error())
	}
	// F08: 非 in_place Worker Run 将定稿 Spec 写入该 Run 的独立归档目录（避免污染源仓库），并由服务端下发给下游 Worker。
	targetDir := runArtifactRoot(runRow.ID, runRow.WorkspaceDir, runRow.WorkspaceMode, runRow.WorkerID != nil)
	fullPath, cleanedRel, err := ir.ResolveWorkspaceWritePath(targetDir, renderedOutFile)
	if err != nil {
		revertToWaiting()
		return ChatConfirmDetail{}, errcode.InvalidParam(err.Error())
	}
	if curRun, gErr := dal.Get().GetRunByID(ctx, runID); gErr == nil && consts.RunStatus(curRun.Status).IsTerminal() {
		return ChatConfirmDetail{}, errcode.Conflict("run is already in terminal state")
	}
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o750); err != nil {
		revertToWaiting()
		return ChatConfirmDetail{}, fmt.Errorf("mkdir for spec output: %w", err)
	}
	if err := os.WriteFile(fullPath, []byte(finalSpec), 0o600); err != nil {
		revertToWaiting()
		return ChatConfirmDetail{}, fmt.Errorf("write spec output file: %w", err)
	}

	outputs, artifacts, err := extractStepOutputs(stepDef, targetDir, params, stepOutputs, "", map[string]any{})
	if err != nil {
		revertToWaiting()
		return ChatConfirmDetail{}, errcode.InvalidParam(err.Error())
	}
	if len(artifacts) == 0 {
		artifacts = []string{cleanedRel}
	}

	now := time.Now().UTC()
	outBytes, _ := json.Marshal(nonNilMap(outputs))
	artBytes, _ := json.Marshal(nonNilSlice(artifacts))

	if _, err := dal.Get().UpdateStepRunStateIfActive(ctx, gen.UpdateStepRunStateIfActiveParams{
		RunID:        runID,
		StepKey:      stepKey,
		Status:       int16(consts.StepStatusSucceeded),
		Revision:     stepRow.Revision,
		Attempt:      maxInt32(stepRow.Attempt, 1),
		ExitCode:     nil,
		Output:       outBytes,
		ErrorMessage: nil,
		StartedAt:    stepRow.StartedAt,
		FinishedAt:   &now,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ChatConfirmDetail{}, errcode.Conflict("run is already in terminal state or step revision changed")
		}
		// F06: 遇到瞬时 DB 错误时回滚到 waiting_input，防止步骤永久卡死在 running。
		revertToWaiting()
		return ChatConfirmDetail{}, fmt.Errorf("mark chat step succeeded: %w", err)
	}

	_, _ = dal.Get().UpsertStepAttempt(ctx, gen.UpsertStepAttemptParams{
		RunID:        runID,
		StepKey:      stepKey,
		Revision:     stepRow.Revision,
		Attempt:      maxInt32(stepRow.Attempt, 1),
		Status:       int16(consts.StepStatusSucceeded),
		Stdout:       fmt.Sprintf("confirmed spec written to %s\n", cleanedRel),
		Stderr:       "",
		ExitCode:     nil,
		Artifacts:    artBytes,
		Outputs:      outBytes,
		ErrorMessage: nil,
		StartedAt:    derefTime(stepRow.StartedAt, now),
		FinishedAt:   &now,
	})

	// 同步唤醒调度器触发下游节点（如 review_spec）。
	s.dispatch(runID)

	return ChatConfirmDetail{
		StepKey:  stepKey,
		Revision: stepRow.Revision,
		Status:   consts.StepStatusSucceeded.String(),
		Outputs:  outputs,
	}, nil
}

// ListChatMessages 按时间正序返回 chat 步骤全部历史对话（Spec 003 B6）。
func (s *runService) ListChatMessages(ctx context.Context, runID int64, stepKey string) ([]ChatMessageDetail, error) {
	if runID <= 0 || strings.TrimSpace(stepKey) == "" {
		return nil, errcode.InvalidParam("invalid run id or step key")
	}
	stepRow, err := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   runID,
		StepKey: stepKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errcode.NotFound("step run not found")
		}
		return nil, fmt.Errorf("get step run %d/%s: %w", runID, stepKey, err)
	}
	if stepRow.StepType != consts.StepTypeChat {
		return nil, errcode.Conflict("step is not a chat step")
	}

	rows, err := dal.Get().ListChatMessages(ctx, gen.ListChatMessagesParams{
		RunID:   runID,
		StepKey: stepKey,
	})
	if err != nil {
		return nil, fmt.Errorf("list chat messages %d/%s: %w", runID, stepKey, err)
	}

	out := make([]ChatMessageDetail, 0, len(rows))
	for _, r := range rows {
		out = append(out, ChatMessageDetail{
			Revision:        r.Revision,
			Turn:            r.Turn,
			Role:            r.Role,
			Content:         r.Content,
			ReadyToComplete: r.ReadyToComplete,
			DraftSpec:       r.DraftSpec,
			CreatedAt:       r.CreatedAt,
		})
	}
	return out, nil
}

func loadChatStepForInteraction(ctx context.Context, runID int64, stepKey string) (gen.WorkflowRun, gen.WorkflowStepRun, *ir.Definition, *ir.StepDef, error) {
	runRow, err := dal.Get().GetRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, errcode.NotFound("run not found")
		}
		return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, fmt.Errorf("get run %d: %w", runID, err)
	}
	stepRow, err := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   runID,
		StepKey: stepKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, errcode.NotFound("step run not found")
		}
		return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, fmt.Errorf("get step run %d/%s: %w", runID, stepKey, err)
	}
	if consts.RunStatus(runRow.Status).IsTerminal() {
		return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, errcode.Conflict("run is already in terminal state")
	}
	if stepRow.StepType != consts.StepTypeChat || consts.StepStatus(stepRow.Status) != consts.StepStatusWaitingInput {
		return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, errcode.Conflict("step is not a chat step waiting for input")
	}

	def, err := ir.ParseDefinitionSnapshot(runRow.DefinitionSnapshot)
	if err != nil {
		return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, fmt.Errorf("parse run definition snapshot: %w", err)
	}
	stepDef, ok := def.StepMap[stepKey]
	if !ok || stepDef.ChatWith == nil {
		return gen.WorkflowRun{}, gen.WorkflowStepRun{}, nil, nil, errcode.NotFound("step definition not found")
	}
	return runRow, stepRow, def, stepDef, nil
}

func (s *runService) setRunRunningBestEffort(runRow gen.WorkflowRun) {
	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	_, _ = dal.Get().UpdateRunState(bgCtx, gen.UpdateRunStateParams{
		ID:           runRow.ID,
		Status:       int16(consts.RunStatusRunning),
		Outputs:      runRow.Outputs,
		ErrorMessage: runRow.ErrorMessage,
		StartedAt:    &now,
		FinishedAt:   nil,
	})
}

func loadStepOutputsMap(ctx context.Context, runID int64) map[string]map[string]any {
	steps, err := dal.Get().ListStepRunsByRunID(ctx, runID)
	if err != nil {
		return map[string]map[string]any{}
	}
	m := make(map[string]map[string]any, len(steps))
	for _, st := range steps {
		m[st.StepKey] = decodeJSONMap(st.Output)
	}
	return m
}

func toLLMMessages(rows []gen.WorkflowChatMessage) []llm.Message {
	msgs := make([]llm.Message, 0, len(rows))
	for _, r := range rows {
		switch r.Role {
		case "assistant":
			msgs = append(msgs, llm.Message{Role: "assistant", Content: r.Content})
		case "review_feedback":
			msgs = append(msgs, llm.Message{Role: "user", Content: "[Spec Review Feedback]: " + r.Content})
		default:
			msgs = append(msgs, llm.Message{Role: "user", Content: r.Content})
		}
	}
	return msgs
}

type parsedChatReply struct {
	AssistantMessage string
	ReadyToComplete  bool
	DraftSpec        *string
}

func parseChatReply(raw string) parsedChatReply {
	candidate := stripMarkdownCodeFence(strings.TrimSpace(raw))
	var structured struct {
		AssistantMessage string `json:"assistant_message"`
		Reply            string `json:"reply"`
		ReadyToComplete  bool   `json:"ready_to_complete"`
		DraftSpec        string `json:"draft_spec"`
	}
	if err := json.Unmarshal([]byte(candidate), &structured); err == nil {
		msg := strings.TrimSpace(structured.AssistantMessage)
		if msg == "" {
			msg = strings.TrimSpace(structured.Reply)
		}
		if msg != "" {
			var draftPtr *string
			if structured.ReadyToComplete && strings.TrimSpace(structured.DraftSpec) != "" {
				d := structured.DraftSpec
				draftPtr = &d
			}
			return parsedChatReply{
				AssistantMessage: msg,
				ReadyToComplete:  structured.ReadyToComplete,
				DraftSpec:        draftPtr,
			}
		}
	}
	return parsedChatReply{
		AssistantMessage: strings.TrimSpace(raw),
		ReadyToComplete:  false,
		DraftSpec:        nil,
	}
}

func stripMarkdownCodeFence(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) < 3 {
		return trimmed
	}
	if strings.TrimSpace(lines[len(lines)-1]) == "```" {
		return strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
	}
	return trimmed
}

func buildLLMRequest(cfg ir.ModelConfig, system string, msgs []llm.Message, jsonMode bool) llm.Request {
	return llm.Request{
		Provider:    cfg.Provider,
		Model:       cfg.Model,
		BaseURL:     cfg.BaseURL,
		APIKeyEnv:   cfg.APIKeyEnv,
		System:      system,
		Messages:    msgs,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
		JSONMode:    jsonMode,
	}
}

func callLLMWithRetry(parentCtx context.Context, timeoutSec *int, retry *ir.RetryPolicy, req llm.Request) (llm.Response, error) {
	maxRetries := 0
	interval := time.Duration(0)
	if retry != nil {
		maxRetries = retry.Limit
		interval = time.Duration(retry.IntervalSec) * time.Second
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if parentCtx.Err() != nil {
			return llm.Response{}, parentCtx.Err()
		}
		if attempt > 0 && interval > 0 {
			timer := time.NewTimer(interval)
			select {
			case <-parentCtx.Done():
				timer.Stop()
				return llm.Response{}, parentCtx.Err()
			case <-timer.C:
			}
		}

		callCtx := parentCtx
		var cancel context.CancelFunc
		if timeoutSec != nil && *timeoutSec > 0 {
			callCtx, cancel = context.WithTimeout(parentCtx, time.Duration(*timeoutSec)*time.Second)
		}
		resp, err := llm.Get().Chat(callCtx, req)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			return resp, nil
		}
		lastErr = err

		var missingKey *llm.MissingAPIKeyError
		if errors.As(err, &missingKey) {
			return llm.Response{}, err
		}
		var upErr *llm.UpstreamError
		if errors.As(err, &upErr) && !upErr.Transient {
			return llm.Response{}, err
		}
	}
	return llm.Response{}, lastErr
}

func mapSyncLLMError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errcode.GatewayTimeout("model request timed out", err)
	}
	var upErr *llm.UpstreamError
	if errors.As(err, &upErr) && upErr.Timeout {
		return errcode.GatewayTimeout("model request timed out", err)
	}
	return errcode.ServiceUnavailable("model service unavailable: "+err.Error(), err)
}
