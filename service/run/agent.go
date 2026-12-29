package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/service/ir"
	"go.uber.org/zap"
)

type agentExecutor struct{}

// Execute 执行 agent 节点：支持独立 CLI Agent（派发至绑定 Worker 隔离注入执行）、AI 小助手（assistant_ref）与传统 model_ref（Spec 003 B7/B8/B11/B12）。
func (e *agentExecutor) Execute(ctx context.Context, ec *StepExecContext) StepExecResult {
	aw := ec.Step.AgentWith
	if aw == nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: "missing agent with configuration"}
	}

	sysPrompt, err := ir.RenderTemplate(aw.SystemPrompt, ec.Params, ec.StepOutputs)
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render system_prompt: %v", err)}
	}
	userPrompt, err := ir.RenderTemplate(aw.Prompt, ec.Params, ec.StepOutputs)
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render prompt: %v", err)}
	}

	// Spec 003 B11/B12: 绑定独立 CLI Agent（agent_ref）时，派发至绑定 Worker 执行（隔离注入 Skills 与 AGENTS.md）。
	// R02 兼容：旧版 37354f0 Run 快照中同时存在 agent_ref 与已物化的 model_ref（无 materialized_agent），应走 LLM 分支。
	if aw.MaterializedAgent != nil || (strings.TrimSpace(aw.AgentRef) != "" && strings.TrimSpace(aw.ModelRef) == "" && strings.TrimSpace(aw.AssistantRef) == "") {
		if ec.WorkerID == nil || *ec.WorkerID <= 0 || ec.DispatchTask == nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: "CLI agent step requires a bound worker_id"}
		}
		renderedInputs := make([]string, 0, len(aw.InputFiles))
		for _, rawFile := range aw.InputFiles {
			rp, rErr := ir.RenderTemplate(rawFile, ec.Params, ec.StepOutputs)
			if rErr != nil {
				return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render input_file %q: %v", rawFile, rErr)}
			}
			renderedInputs = append(renderedInputs, rp)
		}
		renderedOutFile := ""
		if strings.TrimSpace(aw.OutputFile) != "" {
			var rErr error
			renderedOutFile, rErr = ir.RenderTemplate(aw.OutputFile, ec.Params, ec.StepOutputs)
			if rErr != nil {
				return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render output_file: %v", rErr)}
			}
		}
		declaredOutFiles, fErr := collectDeclaredOutputFiles(ec.Step, ec.Params, ec.StepOutputs)
		if fErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fErr.Error()}
		}
		artifactDir := runArtifactRoot(ec.RunID, ec.WorkspaceDir, ec.WorkspaceMode, true)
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
		var lastRes StepExecResult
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
				// F08: 重试时先同步更新 workflow_step_runs.attempt（并校验 Run/revision 仍活跃）。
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
			inlineInputs := collectRunArchiveInlineFiles(ec.RunID, ec.WorkspaceDir, ec.WorkspaceMode, true)
			started := time.Now().UTC()
			comp, dErr := ec.DispatchTask(ctx, *ec.WorkerID, ec.RunID, ec.StepRunID, ec.Step.Key, "agent", WorkerTaskPayload{
				WorkspacePath:    ec.WorkspaceDir,
				WorkspaceMode:    ec.WorkspaceMode,
				Prompt:           userPrompt,
				SystemPrompt:     sysPrompt,
				InputFiles:       renderedInputs,
				InlineInputFiles: inlineInputs,
				WritePaths:       aw.WritePaths,
				OutputFile:       renderedOutFile,
				OutputFiles:      declaredOutFiles,
				OutputFormat:     aw.OutputFormat,
				TimeoutSec:       timeoutSec,
				Revision:         ec.Revision,
				Attempt:          attemptNum,
				AgentProfile:     aw.MaterializedAgent,
			})
			if dErr != nil {
				if ctx.Err() != nil {
					return StepExecResult{Status: consts.StepStatusCancelled}
				}
				lastRes = StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: dErr.Error()}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, "", dErr.Error(), dErr.Error())
					continue
				}
				return lastRes
			}
			if comp.Status == "cancelled" {
				return StepExecResult{Status: consts.StepStatusCancelled, Stdout: comp.Stdout, Stderr: comp.Stderr}
			}
			if comp.Status != "succeeded" || (comp.ExitCode != nil && *comp.ExitCode != 0) {
				msg := comp.ErrorMessage
				if msg == "" {
					msg = "CLI agent execution failed on worker"
				}
				lastRes = StepExecResult{
					Status:       consts.StepStatusFailed,
					Stdout:       comp.Stdout,
					Stderr:       comp.Stderr,
					ExitCode:     comp.ExitCode,
					ErrorMessage: msg,
				}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, comp.Stdout, comp.Stderr, msg)
					continue
				}
				return lastRes
			}

			rawOut := comp.OutputText
			if rawOut == "" {
				rawOut = comp.Stdout
			}
			candidate := stripMarkdownCodeFence(rawOut)
			var parsedJSON any
			if aw.OutputFormat == "json" {
				if jErr := json.Unmarshal([]byte(candidate), &parsedJSON); jErr != nil {
					msg := fmt.Sprintf("CLI agent output is not valid JSON: %v", jErr)
					lastRes = StepExecResult{
						Status:       consts.StepStatusFailed,
						Stdout:       rawOut,
						Stderr:       msg,
						ErrorMessage: msg,
					}
					ec.Attempt = attemptNum
					if retryIdx < maxRetries {
						recordFailedAttempt(ec, attemptNum, started, rawOut, msg, msg)
						continue
					}
					return lastRes
				}
			}

			outputs, artifacts, outErr := extractStepOutputs(ec.Step, artifactDir, ec.Params, ec.StepOutputs, candidate, map[string]any{
				"changed_files": comp.ChangedFiles,
			})
			if outErr == nil && strings.TrimSpace(ec.WorkspaceMode) != "in_place" {
				outErr = verifyUploadedArtifacts(artifacts, comp.Artifacts)
			}
			if outErr != nil {
				lastRes = StepExecResult{Status: consts.StepStatusFailed, Stdout: rawOut, Stderr: outErr.Error(), ErrorMessage: outErr.Error()}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, rawOut, outErr.Error(), outErr.Error())
					continue
				}
				return lastRes
			}

			// R51: 评审门禁（on_reject / fail_on_reject）必须严格提取到布尔型 approved；仅 true 放行，false 拒绝，非布尔/缺失按无效评审重试或失败。
			if aw.OnReject != nil || aw.FailOnReject {
				approved, hasApproved := extractApprovedBool(outputs, parsedJSON)
				if !hasApproved {
					msg := "review output missing valid boolean 'approved' field"
					lastRes = StepExecResult{
						Status:       consts.StepStatusFailed,
						Stdout:       rawOut,
						Stderr:       msg,
						ErrorMessage: msg,
					}
					ec.Attempt = attemptNum
					if retryIdx < maxRetries {
						recordFailedAttempt(ec, attemptNum, started, rawOut, msg, msg)
						continue
					}
					return lastRes
				}
				ec.Attempt = attemptNum
				res := StepExecResult{
					Status:    consts.StepStatusSucceeded,
					Stdout:    rawOut,
					Stderr:    comp.Stderr,
					ExitCode:  comp.ExitCode,
					Outputs:   outputs,
					Artifacts: artifacts,
				}
				if !approved {
					comments := extractCommentsString(outputs, parsedJSON)
					res.Status = consts.StepStatusFailed
					res.ErrorMessage = comments
					if aw.OnReject != nil {
						maxRev := aw.OnReject.MaxRevisions
						if maxRev <= 0 {
							maxRev = 3
						}
						res.PushBack = &PushBackAction{
							TargetStepKey: aw.OnReject.TargetStepKey,
							MaxRevisions:  maxRev,
							Comments:      comments,
						}
					}
				}
				return res
			}

			ec.Attempt = attemptNum
			return StepExecResult{
				Status:    consts.StepStatusSucceeded,
				Stdout:    rawOut,
				Stderr:    comp.Stderr,
				ExitCode:  comp.ExitCode,
				Outputs:   outputs,
				Artifacts: artifacts,
			}
		}
		return lastRes
	}

	// F08: 读取全部声明的 input_files（非 in_place Worker Run 优先读取独立归档目录再回退源码目录）。
	hasWorker := ec.WorkerID != nil && *ec.WorkerID > 0
	targetDir := runArtifactRoot(ec.RunID, ec.WorkspaceDir, ec.WorkspaceMode, hasWorker)
	var inputSection strings.Builder
	for _, rawFile := range aw.InputFiles {
		renderedPath, rErr := ir.RenderTemplate(rawFile, ec.Params, ec.StepOutputs)
		if rErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render input_file %q: %v", rawFile, rErr)}
		}
		fullPath, cleaned, pErr := resolveStepInputFile(ec.RunID, ec.WorkspaceDir, ec.WorkspaceMode, hasWorker, renderedPath)
		if pErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("resolve input_file %q: %v", rawFile, pErr)}
		}
		data, rdErr := os.ReadFile(fullPath)
		if rdErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("read input_file %q: %v", cleaned, rdErr)}
		}
		fmt.Fprintf(&inputSection, "\n--- File: %s ---\n%s\n", cleaned, string(data))
	}

	var fullUserMsg strings.Builder
	if strings.TrimSpace(userPrompt) != "" {
		fullUserMsg.WriteString(userPrompt)
	} else {
		fullUserMsg.WriteString("请严格按照系统指令处理以下输入并输出结果。")
	}
	if inputSection.Len() > 0 {
		fullUserMsg.WriteString("\n\n输入文件内容：")
		fullUserMsg.WriteString(inputSection.String())
	}

	maxRetries := 0
	retryInterval := time.Duration(0)
	if ec.Step.Retry != nil {
		maxRetries = ec.Step.Retry.Limit
		retryInterval = time.Duration(ec.Step.Retry.IntervalSec) * time.Second
	}

	req, reqErr := resolveLLMRequestForStep(ctx, ec.Def, aw.ModelRef, aw.AssistantRef, sysPrompt, []llm.Message{
		{Role: "user", Content: fullUserMsg.String()},
	}, aw.OutputFormat == "json")
	if reqErr != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: reqErr.Error()}
	}

	var lastErr error
	var lastRaw string

	for retryIdx := 0; retryIdx <= maxRetries; retryIdx++ {
		if ctx.Err() != nil {
			return StepExecResult{Status: consts.StepStatusCancelled}
		}
		attemptNum := ec.Attempt + int32(retryIdx)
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

		callCtx := ctx
		var cancel context.CancelFunc
		if ec.Step.TimeoutSec != nil && *ec.Step.TimeoutSec > 0 {
			callCtx, cancel = context.WithTimeout(ctx, time.Duration(*ec.Step.TimeoutSec)*time.Second)
		}
		started := time.Now().UTC()
		resp, callErr := llm.Get().Chat(callCtx, req)
		if cancel != nil {
			cancel()
		}
		if ctx.Err() != nil {
			return StepExecResult{Status: consts.StepStatusCancelled}
		}

		if callErr != nil {
			lastErr = callErr
			var missingKey *llm.MissingAPIKeyError
			if errors.As(callErr, &missingKey) {
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, Stderr: callErr.Error(), ErrorMessage: callErr.Error()}
			}
			var upErr *llm.UpstreamError
			nonTransient := errors.As(callErr, &upErr) && !upErr.Transient
			if nonTransient || retryIdx == maxRetries {
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, Stderr: callErr.Error(), ErrorMessage: callErr.Error()}
			}
			recordFailedAttempt(ec, attemptNum, started, "", callErr.Error(), callErr.Error())
			continue
		}

		lastRaw = resp.Content
		candidate := stripMarkdownCodeFence(resp.Content)

		// 若声明 output_format = json，先校验 JSON 合法性（Spec 003 E5）。
		var parsedJSON any
		if aw.OutputFormat == "json" {
			if jErr := json.Unmarshal([]byte(candidate), &parsedJSON); jErr != nil {
				lastErr = fmt.Errorf("agent output is not valid JSON: %w", jErr)
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, resp.Content, lastErr.Error(), lastErr.Error())
					continue
				}
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, Stdout: resp.Content, Stderr: lastErr.Error(), ErrorMessage: lastErr.Error()}
			}
		}

		// 若声明 output_file，落盘生成文档。
		var writtenRel string
		if strings.TrimSpace(aw.OutputFile) != "" {
			renderedOut, rErr := ir.RenderTemplate(aw.OutputFile, ec.Params, ec.StepOutputs)
			if rErr != nil {
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render output_file: %v", rErr)}
			}
			fullOut, cleanedOut, pErr := ir.ResolveWorkspaceWritePath(targetDir, renderedOut)
			if pErr != nil {
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("resolve output_file: %v", pErr)}
			}
			if mkErr := os.MkdirAll(filepath.Dir(fullOut), 0o750); mkErr != nil {
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("mkdir output_file: %v", mkErr)}
			}
			if wErr := os.WriteFile(fullOut, []byte(resp.Content), 0o600); wErr != nil {
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("write output_file: %v", wErr)}
			}
			writtenRel = cleanedOut
		}

		// 按 Spec 002 B3 提取 outputs（含 JSONPath 校验；非 in_place Worker Run 从独立归档目录提取）。
		outputs, artifacts, outErr := extractStepOutputs(ec.Step, targetDir, ec.Params, ec.StepOutputs, candidate, map[string]any{})
		if outErr != nil {
			lastErr = outErr
			if retryIdx < maxRetries {
				recordFailedAttempt(ec, attemptNum, started, resp.Content, outErr.Error(), outErr.Error())
				continue
			}
			ec.Attempt = attemptNum
			return StepExecResult{Status: consts.StepStatusFailed, Stdout: resp.Content, Stderr: outErr.Error(), ErrorMessage: outErr.Error()}
		}
		if writtenRel != "" && len(artifacts) == 0 {
			artifacts = []string{writtenRel}
		}

		// Spec 003 B8 / R09 / R14 / R51: 评审门禁（on_reject / fail_on_reject）必须严格提取布尔型 approved，非布尔/缺失绝不可放行下游。
		if aw.OnReject != nil || aw.FailOnReject {
			approved, hasApproved := extractApprovedBool(outputs, parsedJSON)
			if !hasApproved {
				lastErr = errors.New("review output missing valid boolean 'approved' field")
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, resp.Content, lastErr.Error(), lastErr.Error())
					continue
				}
				ec.Attempt = attemptNum
				return StepExecResult{Status: consts.StepStatusFailed, Stdout: resp.Content, Stderr: lastErr.Error(), ErrorMessage: lastErr.Error()}
			}
			ec.Attempt = attemptNum
			res := StepExecResult{
				Status:    consts.StepStatusSucceeded,
				Stdout:    resp.Content,
				Outputs:   outputs,
				Artifacts: artifacts,
			}
			if !approved {
				comments := extractCommentsString(outputs, parsedJSON)
				// R09: 默认置为 Failed，即使 handlePushBack 异常失败也绝不会误放行下游。
				res.Status = consts.StepStatusFailed
				res.ErrorMessage = comments
				if aw.OnReject != nil {
					maxRev := aw.OnReject.MaxRevisions
					if maxRev <= 0 {
						maxRev = 3
					}
					res.PushBack = &PushBackAction{
						TargetStepKey: aw.OnReject.TargetStepKey,
						MaxRevisions:  maxRev,
						Comments:      comments,
					}
				}
			}
			return res
		}

		ec.Attempt = attemptNum
		return StepExecResult{
			Status:    consts.StepStatusSucceeded,
			Stdout:    resp.Content,
			Outputs:   outputs,
			Artifacts: artifacts,
		}
	}

	errText := "agent step failed"
	if lastErr != nil {
		errText = lastErr.Error()
	}
	return StepExecResult{
		Status:       consts.StepStatusFailed,
		Stdout:       lastRaw,
		Stderr:       errText,
		ErrorMessage: errText,
	}
}

func recordFailedAttempt(ec *StepExecContext, attemptNum int32, started time.Time, stdout, stderr, errMsg string) {
	finished := time.Now().UTC()
	m := errMsg
	_, _ = dal.Get().UpsertStepAttempt(context.Background(), gen.UpsertStepAttemptParams{
		RunID:        ec.RunID,
		StepKey:      ec.Step.Key,
		Revision:     ec.Revision,
		Attempt:      attemptNum,
		Status:       int16(consts.StepStatusFailed),
		Stdout:       stdout,
		Stderr:       stderr,
		ExitCode:     nil,
		Artifacts:    []byte(`[]`),
		Outputs:      []byte(`{}`),
		ErrorMessage: &m,
		StartedAt:    started,
		FinishedAt:   &finished,
	})
}

func extractApprovedBool(outputs map[string]any, parsedJSON any) (bool, bool) {
	if v, ok := outputs["approved"]; ok {
		if b, ok := v.(bool); ok {
			return b, true
		}
	}
	if v, ok := ir.ExtractJSONPath(parsedJSON, "$.approved"); ok {
		if b, ok := v.(bool); ok {
			return b, true
		}
	}
	return false, false
}

func extractCommentsString(outputs map[string]any, parsedJSON any) string {
	if v, ok := outputs["comments"]; ok {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	if v, ok := ir.ExtractJSONPath(parsedJSON, "$.comments"); ok {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return "spec review rejected"
}

// handlePushBack 执行 Spec Review 自动打回续聊（Spec 003 B8 & E6）。
func (s *runService) handlePushBack(
	ctx context.Context,
	runRow gen.WorkflowRun,
	def *ir.Definition,
	reviewStep *ir.StepDef,
	reviewRow gen.WorkflowStepRun,
	res *StepExecResult,
) bool {
	pb := res.PushBack
	if pb == nil {
		return false
	}

	targetRow, err := dal.Get().GetStepRun(ctx, gen.GetStepRunParams{
		RunID:   runRow.ID,
		StepKey: pb.TargetStepKey,
	})
	if err != nil {
		logger.Error(ctx, "push_back load target step failed", zap.Int64("run_id", runRow.ID), zap.String("target", pb.TargetStepKey), zap.Error(err))
		return false
	}

	// Spec 003 E6: 达到 max_revisions 上限（revision >= max_revisions）不再回退，评审节点置 failed 并记录 max_revisions_exceeded。
	if int(targetRow.Revision) >= pb.MaxRevisions {
		now := time.Now().UTC()
		errMsg := "max_revisions_exceeded"
		outBytes, _ := json.Marshal(nonNilMap(res.Outputs))
		_ = retryDB(ctx, "push_back.max_revisions_upsert_attempt", func(rctx context.Context) error {
			_, uErr := dal.Get().UpsertStepAttempt(rctx, gen.UpsertStepAttemptParams{
				RunID:        runRow.ID,
				StepKey:      reviewStep.Key,
				Revision:     reviewRow.Revision,
				Attempt:      maxInt32(reviewRow.Attempt, 1),
				Status:       int16(consts.StepStatusFailed),
				Stdout:       res.Stdout,
				Stderr:       errMsg,
				ExitCode:     nil,
				Artifacts:    []byte(`[]`),
				Outputs:      outBytes,
				ErrorMessage: &errMsg,
				StartedAt:    derefTime(reviewRow.StartedAt, now),
				FinishedAt:   &now,
			})
			return uErr
		})
		if uErr := retryDB(ctx, "push_back.max_revisions_update_step", func(rctx context.Context) error {
			_, sErr := dal.Get().UpdateStepRunStateIfActive(rctx, gen.UpdateStepRunStateIfActiveParams{
				RunID:        runRow.ID,
				StepKey:      reviewStep.Key,
				Status:       int16(consts.StepStatusFailed),
				Revision:     reviewRow.Revision,
				Attempt:      maxInt32(reviewRow.Attempt, 1),
				ExitCode:     nil,
				Output:       outBytes,
				ErrorMessage: &errMsg,
				StartedAt:    reviewRow.StartedAt,
				FinishedAt:   &now,
			})
			return sErr
		}); uErr != nil && !errors.Is(uErr, pgx.ErrNoRows) {
			logger.Error(ctx, "push_back max_revisions update step failed after retries",
				zap.Int64("run_id", runRow.ID), zap.String("step_key", reviewStep.Key), zap.Error(uErr))
		}
		s.dispatch(runRow.ID)
		return true
	}

	// R08/R09/F06: 未达上限时，在同一事务内先锁 workflow_runs 行（与 CancelRun 严格串行化），原子写入 review_feedback、递增 revision、重置受影响下游并取消旧修订 worker_tasks。
	newRev := targetRow.Revision + 1
	descKeys := make([]string, 0, len(def.Descendants[pb.TargetStepKey]))
	for k := range def.Descendants[pb.TargetStepKey] {
		descKeys = append(descKeys, k)
	}
	sort.Strings(descKeys)

	err = retryDB(ctx, "push_back.transaction", func(rctx context.Context) error {
		return dal.WithTx(rctx, func(q gen.Querier) error {
			lockedRun, lErr := q.GetRunByIDForUpdate(rctx, runRow.ID)
			if lErr != nil {
				return fmt.Errorf("lock run for push_back: %w", lErr)
			}
			if consts.RunStatus(lockedRun.Status).IsTerminal() {
				return pgx.ErrNoRows
			}
			maxTurn, tErr := q.GetMaxChatTurn(rctx, gen.GetMaxChatTurnParams{
				RunID:   runRow.ID,
				StepKey: pb.TargetStepKey,
			})
			if tErr != nil {
				return fmt.Errorf("get max chat turn: %w", tErr)
			}
			if _, fErr := q.CreateChatMessage(rctx, gen.CreateChatMessageParams{
				RunID:           runRow.ID,
				StepKey:         pb.TargetStepKey,
				Revision:        newRev,
				Turn:            maxTurn + 1,
				Role:            "review_feedback",
				Content:         pb.Comments,
				ReadyToComplete: false,
				DraftSpec:       nil,
			}); fErr != nil {
				return fmt.Errorf("insert review_feedback: %w", fErr)
			}
			if _, txErr := q.UpdateStepRunStateIfActive(rctx, gen.UpdateStepRunStateIfActiveParams{
				RunID:        runRow.ID,
				StepKey:      pb.TargetStepKey,
				Status:       int16(consts.StepStatusWaitingInput),
				Revision:     targetRow.Revision,
				Attempt:      targetRow.Attempt,
				ExitCode:     nil,
				Output:       []byte(`{}`),
				ErrorMessage: nil,
				StartedAt:    targetRow.StartedAt,
				FinishedAt:   nil,
			}); txErr != nil {
				return fmt.Errorf("guard target chat step before revision bump: %w", txErr)
			}
			if _, txErr := q.UpdateStepRunState(rctx, gen.UpdateStepRunStateParams{
				RunID:        runRow.ID,
				StepKey:      pb.TargetStepKey,
				Status:       int16(consts.StepStatusWaitingInput),
				Revision:     newRev,
				Attempt:      targetRow.Attempt,
				ExitCode:     nil,
				Output:       []byte(`{}`),
				ErrorMessage: nil,
				StartedAt:    targetRow.StartedAt,
				FinishedAt:   nil,
			}); txErr != nil {
				return fmt.Errorf("reset target chat step to waiting_input: %w", txErr)
			}
			for _, dk := range descKeys {
				if txErr := q.ResetStepRunForRevision(rctx, gen.ResetStepRunForRevisionParams{
					RunID:    runRow.ID,
					StepKey:  dk,
					Status:   int16(consts.StepStatusPending),
					Revision: newRev,
				}); txErr != nil {
					return fmt.Errorf("reset downstream step %q: %w", dk, txErr)
				}
			}
			// R08/R50: 仅取消受本次打回影响的目标步骤及后代步骤的排队/在途 Worker 任务，绝不误伤并行独立分支。
			affectedStepKeys := append([]string{pb.TargetStepKey}, descKeys...)
			if cErr := q.CancelWorkerTasksByRunAndStepKeys(rctx, gen.CancelWorkerTasksByRunAndStepKeysParams{
				RunID:   runRow.ID,
				Column2: affectedStepKeys,
			}); cErr != nil {
				return fmt.Errorf("cancel stale worker tasks on push_back: %w", cErr)
			}
			return nil
		})
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return true
		}
		logger.Error(ctx, "push_back transaction failed after retries", zap.Int64("run_id", runRow.ID), zap.Error(err))
		res.Status = consts.StepStatusFailed
		res.ErrorMessage = fmt.Sprintf("push_back transaction failed after retries: %v", err)
		return false
	}

	// F03: 立即取消所有被重置下游步骤的旧修订本地协程并从 inFlight 摘除，防止与并行步骤触发永久死锁。
	ctrl := s.getOrCreateController(runRow.ID)
	ctrl.mu.Lock()
	for _, dk := range descKeys {
		if fl, ok := ctrl.inFlight[dk]; ok && fl.revision < newRev {
			fl.cancel()
			delete(ctrl.inFlight, dk)
		}
	}
	ctrl.mu.Unlock()

	// R09/F06: 使用关联 Run 取消信号的独立预算上下文生成澄清追问（覆盖 model_ref / assistant_ref / agent_ref），
	// 并在事务内动态读取最新 MaxChatTurn + 校验 Run 非终态及 revision 未变更后安全写入。
	if targetDef, ok := def.StepMap[pb.TargetStepKey]; ok && targetDef.ChatWith != nil && ctrl.ctx.Err() == nil {
		baseFollowCtx, baseCancel := context.WithTimeout(context.Background(), 20*time.Second)
		followCtx, followCancel := mergeCancelContexts(baseFollowCtx, ctrl.ctx)
		history, hErr := dal.Get().ListChatMessages(followCtx, gen.ListChatMessagesParams{
			RunID:   runRow.ID,
			StepKey: pb.TargetStepKey,
		})
		if hErr == nil {
			params := decodeJSONMap(runRow.Params)
			stepOutputs := loadStepOutputsMap(followCtx, runRow.ID)
			sysPrompt, _ := ir.RenderTemplate(targetDef.ChatWith.SystemPrompt, params, stepOutputs)
			followPrompt := "Spec 评审未通过，请结合上述评审反馈，向用户提出针对性的澄清追问以修订 Spec。"

			var followRaw string
			var followErr error
			if isCLIAgentChat(targetDef.ChatWith) {
				if runRow.WorkerID != nil && *runRow.WorkerID > 0 {
					workerHist := make([]WorkerChatTurn, 0, len(history))
					for _, m := range history {
						workerHist = append(workerHist, WorkerChatTurn{Role: m.Role, Content: m.Content})
					}
					comp, dErr := s.dispatchWorkerTask(followCtx, *runRow.WorkerID, runRow.ID, targetRow.ID, pb.TargetStepKey, "chat_turn", WorkerTaskPayload{
						WorkspacePath: runRow.WorkspaceDir,
						WorkspaceMode: runRow.WorkspaceMode,
						Prompt:        followPrompt,
						SystemPrompt:  sysPrompt + chatFormatInstruction,
						SessionID:     targetRow.CliSessionID,
						History:       workerHist,
						TimeoutSec:    20,
						Revision:      newRev,
						Attempt:       maxInt32(targetRow.Attempt, 1),
						AgentProfile:  targetDef.ChatWith.MaterializedAgent,
					})
					if dErr != nil {
						followErr = dErr
					} else if comp.Status != "succeeded" || (comp.ExitCode != nil && *comp.ExitCode != 0) {
						msg := comp.ErrorMessage
						if msg == "" {
							msg = "worker CLI follow-up failed"
						}
						followErr = errors.New(msg)
					} else {
						followRaw = comp.OutputText
						if followRaw == "" {
							followRaw = comp.Stdout
						}
						if strings.TrimSpace(comp.SessionID) != "" {
							_ = dal.Get().UpdateStepRunCLISessionID(followCtx, gen.UpdateStepRunCLISessionIDParams{
								RunID:        runRow.ID,
								StepKey:      pb.TargetStepKey,
								CliSessionID: strings.TrimSpace(comp.SessionID),
							})
						}
					}
				}
			} else {
				msgs := toLLMMessages(history)
				msgs = append(msgs, llm.Message{
					Role:    "user",
					Content: followPrompt,
				})
				req, rErr := resolveLLMRequestForStep(followCtx, def, targetDef.ChatWith.ModelRef, targetDef.ChatWith.AssistantRef, sysPrompt+chatFormatInstruction, msgs, false)
				if rErr != nil {
					followErr = rErr
				} else {
					followResp, fErr := llm.Get().Chat(followCtx, req)
					if fErr != nil {
						followErr = fErr
					} else {
						followRaw = followResp.Content
					}
				}
			}

			if followErr != nil {
				logger.Warn(followCtx, "push_back follow-up question generation failed, keeping review_feedback",
					zap.Int64("run_id", runRow.ID), zap.String("target", pb.TargetStepKey), zap.Error(followErr))
			} else if strings.TrimSpace(followRaw) != "" && ctrl.ctx.Err() == nil {
				parsed := parseChatReply(followRaw)
				_ = dal.WithTx(followCtx, func(q gen.Querier) error {
					lockedRun, lErr := q.GetRunByIDForUpdate(followCtx, runRow.ID)
					if lErr != nil || consts.RunStatus(lockedRun.Status).IsTerminal() {
						return nil
					}
					curStep, sErr := q.GetStepRun(followCtx, gen.GetStepRunParams{
						RunID:   runRow.ID,
						StepKey: pb.TargetStepKey,
					})
					if sErr != nil || curStep.Revision != newRev || consts.StepStatus(curStep.Status) != consts.StepStatusWaitingInput {
						return nil
					}
					latestTurn, tErr := q.GetMaxChatTurn(followCtx, gen.GetMaxChatTurnParams{
						RunID:   runRow.ID,
						StepKey: pb.TargetStepKey,
					})
					if tErr != nil {
						return tErr
					}
					_, cErr := q.CreateChatMessage(followCtx, gen.CreateChatMessageParams{
						RunID:           runRow.ID,
						StepKey:         pb.TargetStepKey,
						Revision:        newRev,
						Turn:            latestTurn + 1,
						Role:            "assistant",
						Content:         parsed.AssistantMessage,
						ReadyToComplete: parsed.ReadyToComplete,
						DraftSpec:       parsed.DraftSpec,
					})
					return cErr
				})
			}
		}
		followCancel()
		baseCancel()
	}

	s.dispatch(runRow.ID)
	return true
}
