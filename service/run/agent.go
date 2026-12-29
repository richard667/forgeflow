package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/service/ir"
	"github.com/richard667/forgeflow/utils"
)

type agentExecutor struct{}

// Execute 执行统一 CLI agent 节点（Spec 003 B1-B7 / E2-E4）：
// 全部派发至目标 Project 所属 Worker 执行，支持只读独立 detached worktree、线性可写 write_paths 审计精准提交、
// 多 CLI 降级、fail_on_reject 严格布尔门禁与 approval retry 反馈注入。
func (e *agentExecutor) Execute(ctx context.Context, ec *StepExecContext) StepExecResult {
	aw := ec.Step.AgentWith
	if aw == nil || aw.MaterializedAgent == nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: "missing materialized CLI agent configuration"}
	}
	if ec.WorkerID == nil || *ec.WorkerID <= 0 || ec.DispatchTask == nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: "CLI agent step requires a bound project worker"}
	}

	userPrompt, err := ir.RenderTemplate(aw.Prompt, ec.RunVars, ec.Params, ec.StepOutputs)
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render prompt: %v", err)}
	}
	// Spec 003 B7: 当该步骤因 approval decision="retry" 被打回重跑（revision > 1）时，自动将人工审阅反馈注入 Prompt 上下文。
	if ec.Revision > 1 && strings.TrimSpace(ec.RetryFeedback) != "" {
		userPrompt = fmt.Sprintf("%s\n\n## 人工审批打回修订意见（Revision %d）\n%s",
			userPrompt, ec.Revision, strings.TrimSpace(ec.RetryFeedback))
	}

	renderedInputs := make([]string, 0, len(aw.InputFiles))
	for _, rawFile := range aw.InputFiles {
		rp, rErr := ir.RenderTemplate(rawFile, ec.RunVars, ec.Params, ec.StepOutputs)
		if rErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render input_file %q: %v", rawFile, rErr)}
		}
		renderedInputs = append(renderedInputs, rp)
	}

	renderedOutFile := ""
	if strings.TrimSpace(aw.OutputFile) != "" {
		var rErr error
		renderedOutFile, rErr = ir.RenderTemplate(aw.OutputFile, ec.RunVars, ec.Params, ec.StepOutputs)
		if rErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render output_file: %v", rErr)}
		}
		cleanOut, vErr := ir.ValidateSafeRelPath(renderedOutFile)
		if vErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("invalid output_file %q: %v", renderedOutFile, vErr)}
		}
		renderedOutFile = cleanOut
	}

	effectivePerm := ec.Step.EffectivePermissionMode()
	if effectivePerm == "" {
		effectivePerm = aw.MaterializedAgent.PermissionMode
	}
	if effectivePerm == "write_paths" && renderedOutFile != "" {
		if !utils.MatchWritePaths(renderedOutFile, aw.WritePaths, utils.IsCaseInsensitiveFS()) {
			return StepExecResult{
				Status:       consts.StepStatusFailed,
				ErrorMessage: fmt.Sprintf("rendered output_file %q violates write_paths", renderedOutFile),
			}
		}
	}

	// 将有效权限收紧后下发到 Worker 的 agent_profile 副本中（绝不修改原快照对象）。
	effProfile := *aw.MaterializedAgent
	effProfile.PermissionMode = effectivePerm

	declaredOutFiles, fErr := collectDeclaredOutputFiles(ec.Step, ec.RunVars, ec.Params, ec.StepOutputs)
	if fErr != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fErr.Error()}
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
				BaseCommit:   "",
				CommitSha:    "",
			}); errors.Is(uErr, pgx.ErrNoRows) {
				return StepExecResult{Status: consts.StepStatusCancelled}
			}
		}

		inlineInputs := collectRunArchiveInlineFiles(ctx, ec.RunID)
		started := time.Now().UTC()
		comp, dErr := ec.DispatchTask(ctx, *ec.WorkerID, ec.RunID, ec.StepRunID, ec.Step.Key, "agent", WorkerTaskPayload{
			WorkspacePath:      ec.WorkspaceDir,
			WorkspaceMode:      ec.WorkspaceMode,
			BranchName:         ec.BranchName,
			BaseCommit:         ec.BaseCommit,
			ExpectedHeadCommit: ec.ExpectedHeadCommit,
			SpecPath:           ec.SpecPath,
			IsReadonly:         effectivePerm == "readonly",
			Prompt:             userPrompt,
			InputFiles:         renderedInputs,
			InlineInputFiles:   inlineInputs,
			WritePaths:         aw.WritePaths,
			OutputFile:         renderedOutFile,
			OutputFiles:        declaredOutFiles,
			OutputFormat:       aw.OutputFormat,
			FallbackCLIs:       aw.FallbackCLITypes,
			TimeoutSec:         timeoutSec,
			Revision:           ec.Revision,
			Attempt:            attemptNum,
			AgentProfile:       &effProfile,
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
				Status:         consts.StepStatusFailed,
				Stdout:         comp.Stdout,
				Stderr:         comp.Stderr,
				ExitCode:       comp.ExitCode,
				ErrorMessage:   msg,
				StepBaseCommit: comp.StepBaseCommit,
				HeadCommit:     comp.HeadCommit,
				SpecCommitted:  comp.SpecCommitted,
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
					Status:         consts.StepStatusFailed,
					Stdout:         rawOut,
					Stderr:         msg,
					ErrorMessage:   msg,
					StepBaseCommit: comp.StepBaseCommit,
					HeadCommit:     comp.HeadCommit,
					SpecCommitted:  comp.SpecCommitted,
				}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, rawOut, msg, msg)
					continue
				}
				return lastRes
			}
		}

		freshRun, rErr := dal.Get().GetRunByID(context.Background(), ec.RunID)
		if rErr != nil {
			ec.Attempt = attemptNum
			return StepExecResult{Status: consts.StepStatusFailed, Stdout: rawOut, ErrorMessage: fmt.Sprintf("reload run: %v", rErr)}
		}
		changedFiles := comp.ChangedFiles
		if changedFiles == nil {
			changedFiles = []string{}
		}
		outputs, artifacts, outErr := extractStepOutputs(ec.Step, freshRun, ec.Params, ec.StepOutputs, candidate, map[string]any{
			"changed_files": changedFiles,
			"exit_code":     derefInt32(comp.ExitCode, 0),
			"commit_sha":    comp.CommitSHA,
		})
		if outErr == nil && strings.TrimSpace(ec.WorkspaceMode) != "in_place" {
			outErr = verifyUploadedArtifacts(artifacts, comp.Artifacts)
		}
		if outErr != nil {
			lastRes = StepExecResult{
				Status:         consts.StepStatusFailed,
				Stdout:         rawOut,
				Stderr:         outErr.Error(),
				ErrorMessage:   outErr.Error(),
				StepBaseCommit: comp.StepBaseCommit,
				HeadCommit:     comp.HeadCommit,
				SpecCommitted:  comp.SpecCommitted,
			}
			ec.Attempt = attemptNum
			if retryIdx < maxRetries {
				recordFailedAttempt(ec, attemptNum, started, rawOut, outErr.Error(), outErr.Error())
				continue
			}
			return lastRes
		}

		// Spec 003 I3 / B3 / E2: fail_on_reject 要求 $.approved 为严格布尔值；
		// 明确 approved=false 直接失败阻断下游（绝不触发 step.retry），仅非法 JSON 或缺布尔字段允许按 retry 重试。
		if aw.FailOnReject {
			approved, hasApproved := extractApprovedBool(outputs, parsedJSON)
			if !hasApproved {
				msg := "review output missing valid boolean 'approved' field"
				lastRes = StepExecResult{
					Status:         consts.StepStatusFailed,
					Stdout:         rawOut,
					Stderr:         msg,
					ErrorMessage:   msg,
					StepBaseCommit: comp.StepBaseCommit,
					HeadCommit:     comp.HeadCommit,
					SpecCommitted:  comp.SpecCommitted,
				}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, rawOut, msg, msg)
					continue
				}
				return lastRes
			}
			ec.Attempt = attemptNum
			if !approved {
				comments := extractCommentsString(outputs, parsedJSON)
				return StepExecResult{
					Status:         consts.StepStatusFailed,
					Stdout:         rawOut,
					Stderr:         comp.Stderr,
					ExitCode:       comp.ExitCode,
					Outputs:        outputs,
					Artifacts:      artifacts,
					ErrorMessage:   comments,
					StepBaseCommit: comp.StepBaseCommit,
					CommitSHA:      comp.CommitSHA,
					HeadCommit:     comp.HeadCommit,
					DiffStat:       comp.DiffStat,
					DiffPatch:      comp.DiffPatch,
					SpecCommitted:  comp.SpecCommitted,
				}
			}
		}

		ec.Attempt = attemptNum
		return StepExecResult{
			Status:         consts.StepStatusSucceeded,
			Stdout:         rawOut,
			Stderr:         comp.Stderr,
			ExitCode:       comp.ExitCode,
			Outputs:        outputs,
			Artifacts:      artifacts,
			StepBaseCommit: comp.StepBaseCommit,
			CommitSHA:      comp.CommitSHA,
			HeadCommit:     comp.HeadCommit,
			DiffStat:       comp.DiffStat,
			DiffPatch:      comp.DiffPatch,
			SpecCommitted:  comp.SpecCommitted,
		}
	}
	return lastRes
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

func stripMarkdownCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s
	}
	if strings.HasPrefix(lines[0], "```") {
		lines = lines[1:]
	}
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
		lines = lines[:len(lines)-1]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
