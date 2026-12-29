package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/service/ir"
)

type commandExecutor struct{}

// Execute 执行 command 节点：统一派发至 Project 所属 Worker 执行（支持变量渲染、环境变量注入、按 attempt 无跳号重试与产物验证，Spec 002 B10 / B14）。
func (e *commandExecutor) Execute(ctx context.Context, ec *StepExecContext) StepExecResult {
	cw := ec.Step.CommandWith
	if cw == nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			ErrorMessage: "missing command with configuration",
		}
	}
	if ec.WorkerID == nil || *ec.WorkerID <= 0 || ec.DispatchTask == nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			ErrorMessage: "command step requires a bound project worker",
		}
	}

	renderedCmd, err := ir.RenderTemplate(cw.Cmd, ec.RunVars, ec.Params, ec.StepOutputs)
	if err != nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			ErrorMessage: fmt.Sprintf("render command template: %v", err),
		}
	}

	renderedEnv := make(map[string]string, len(cw.Env))
	for k, v := range cw.Env {
		rv, rErr := ir.RenderTemplate(v, ec.RunVars, ec.Params, ec.StepOutputs)
		if rErr != nil {
			return StepExecResult{
				Status:       consts.StepStatusFailed,
				ErrorMessage: fmt.Sprintf("render env %s: %v", k, rErr),
			}
		}
		renderedEnv[k] = rv
	}

	declaredOutFiles, fErr := collectDeclaredOutputFiles(ec.Step, ec.RunVars, ec.Params, ec.StepOutputs)
	if fErr != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fErr.Error()}
	}

	maxRetries := 0
	retryInterval := time.Duration(0)
	if ec.Step.Retry != nil {
		maxRetries = ec.Step.Retry.Limit
		retryInterval = time.Duration(ec.Step.Retry.IntervalSec) * time.Second
	}

	timeoutSec := 0
	if ec.Step.TimeoutSec != nil {
		timeoutSec = *ec.Step.TimeoutSec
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

		started := time.Now().UTC()
		inlineInputs := collectRunArchiveInlineFiles(ctx, ec.RunID)
		comp, dErr := ec.DispatchTask(ctx, *ec.WorkerID, ec.RunID, ec.StepRunID, ec.Step.Key, "command", WorkerTaskPayload{
			WorkspacePath:      ec.WorkspaceDir,
			WorkspaceMode:      ec.WorkspaceMode,
			BranchName:         ec.BranchName,
			BaseCommit:         ec.BaseCommit,
			ExpectedHeadCommit: ec.ExpectedHeadCommit,
			SpecPath:           ec.SpecPath,
			Cmd:                renderedCmd,
			Env:                renderedEnv,
			InlineInputFiles:   inlineInputs,
			OutputFiles:        declaredOutFiles,
			TimeoutSec:         timeoutSec,
			Revision:           ec.Revision,
			Attempt:            attemptNum,
		})

		var res StepExecResult
		switch {
		case dErr != nil:
			if ctx.Err() != nil {
				return StepExecResult{Status: consts.StepStatusCancelled}
			}
			res = StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: dErr.Error()}
		case comp.Status == "cancelled":
			return StepExecResult{Status: consts.StepStatusCancelled, Stdout: comp.Stdout, Stderr: comp.Stderr, ErrorMessage: comp.ErrorMessage}
		case comp.Status != "succeeded":
			msg := comp.ErrorMessage
			if msg == "" {
				msg = "worker command failed"
			}
			res = StepExecResult{
				Status:         consts.StepStatusFailed,
				Stdout:         comp.Stdout,
				Stderr:         comp.Stderr,
				ExitCode:       comp.ExitCode,
				ErrorMessage:   msg,
				StepBaseCommit: comp.StepBaseCommit,
				HeadCommit:     comp.HeadCommit,
				SpecCommitted:  comp.SpecCommitted,
			}
		case comp.ExitCode != nil && *comp.ExitCode != 0:
			res = StepExecResult{
				Status:         consts.StepStatusFailed,
				Stdout:         comp.Stdout,
				Stderr:         comp.Stderr,
				ExitCode:       comp.ExitCode,
				ErrorMessage:   fmt.Sprintf("worker reported succeeded with non-zero exit code %d", *comp.ExitCode),
				StepBaseCommit: comp.StepBaseCommit,
				HeadCommit:     comp.HeadCommit,
				SpecCommitted:  comp.SpecCommitted,
			}
		default:
			exitZero := int32(0)
			res = StepExecResult{
				Status:         consts.StepStatusSucceeded,
				Stdout:         comp.Stdout,
				Stderr:         comp.Stderr,
				ExitCode:       &exitZero,
				StepBaseCommit: comp.StepBaseCommit,
				CommitSHA:      comp.CommitSHA,
				HeadCommit:     comp.HeadCommit,
				DiffStat:       comp.DiffStat,
				DiffPatch:      comp.DiffPatch,
				SpecCommitted:  comp.SpecCommitted,
			}
		}

		if res.Status == consts.StepStatusSucceeded {
			freshRun, rErr := dal.Get().GetRunByID(context.Background(), ec.RunID)
			if rErr != nil {
				res.Status = consts.StepStatusFailed
				res.ErrorMessage = fmt.Sprintf("reload run for output extraction: %v", rErr)
			} else {
				outputs, artifacts, outErr := extractStepOutputs(ec.Step, freshRun, ec.Params, ec.StepOutputs, res.Stdout, map[string]any{
					"exit_code": derefInt32(res.ExitCode, 0),
				})
				if outErr == nil && strings.TrimSpace(ec.WorkspaceMode) != "in_place" {
					outErr = verifyUploadedArtifacts(artifacts, comp.Artifacts)
				}
				if outErr != nil {
					res.Status = consts.StepStatusFailed
					res.ErrorMessage = outErr.Error()
				} else {
					res.Outputs = outputs
					res.Artifacts = artifacts
				}
			}
		}

		lastRes = res
		if res.Status == consts.StepStatusSucceeded {
			ec.Attempt = attemptNum
			return res
		}
		if retryIdx < maxRetries {
			finished := time.Now().UTC()
			var errPtr *string
			if res.ErrorMessage != "" {
				m := res.ErrorMessage
				errPtr = &m
			}
			_, _ = dal.Get().UpsertStepAttempt(context.Background(), gen.UpsertStepAttemptParams{
				RunID:        ec.RunID,
				StepKey:      ec.Step.Key,
				Revision:     ec.Revision,
				Attempt:      attemptNum,
				Status:       int16(res.Status),
				Stdout:       res.Stdout,
				Stderr:       res.Stderr,
				ExitCode:     res.ExitCode,
				Artifacts:    []byte(`[]`),
				Outputs:      []byte(`{}`),
				ErrorMessage: errPtr,
				StartedAt:    started,
				FinishedAt:   &finished,
			})
		}
		ec.Attempt = attemptNum
	}
	return lastRes
}

func collectDeclaredOutputFiles(step *ir.StepDef, runVars ir.RunVars, params map[string]any, stepOutputs map[string]map[string]any) ([]string, error) {
	if step == nil || len(step.Outputs) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool)
	files := make([]string, 0, len(step.Outputs))
	for _, spec := range step.Outputs {
		if spec.From != "file" {
			continue
		}
		rendered, err := ir.RenderTemplate(spec.Path, runVars, params, stepOutputs)
		if err != nil {
			return nil, fmt.Errorf("render declared output file %q: %w", spec.Path, err)
		}
		cleaned, err := ir.ValidateSafeRelPath(rendered)
		if err != nil {
			return nil, fmt.Errorf("invalid declared output file %q: %w", rendered, err)
		}
		if !seen[cleaned] {
			seen[cleaned] = true
			files = append(files, cleaned)
		}
	}
	return files, nil
}

// extractStepOutputs 按 Spec 002 B3 统一规则提取 file / json / builtin 输出。
func extractStepOutputs(
	step *ir.StepDef,
	runRow gen.WorkflowRun,
	params map[string]any,
	stepOutputs map[string]map[string]any,
	jsonCandidate string,
	builtins map[string]any,
) (map[string]any, []string, error) {
	outputs := make(map[string]any, len(step.Outputs))
	artifacts := make([]string, 0)
	runVars := runVarsFromRow(runRow)
	refs := decodeArtifactRefs(runRow.ArtifactRefs)
	archiveRoot := runArchiveBaseDir(runRow.ID)

	var parsedJSON any
	var jsonParsed bool

	for outKey, spec := range step.Outputs {
		switch spec.From {
		case "file":
			renderedPath, err := ir.RenderTemplate(spec.Path, runVars, params, stepOutputs)
			if err != nil {
				return nil, nil, fmt.Errorf("output %q path render failed: %w", outKey, err)
			}
			cleaned, err := ir.ValidateSafeRelPath(renderedPath)
			if err != nil {
				return nil, nil, fmt.Errorf("output %q invalid path: %w", outKey, err)
			}
			found := false
			if entry, ok := refs[cleaned]; ok && entry.StoredRel != "" {
				if fullPath, _, rErr := ir.ResolveWorkspacePath(archiveRoot, entry.StoredRel); rErr == nil {
					if info, sErr := os.Stat(fullPath); sErr == nil && !info.IsDir() {
						found = true
					}
				}
			}
			if !found && strings.TrimSpace(runRow.WorkspaceMode) == "in_place" && strings.TrimSpace(runRow.NormalizedRepoPath) != "" {
				if fullPath, _, rErr := ir.ResolveWorkspacePath(runRow.NormalizedRepoPath, cleaned); rErr == nil {
					if info, sErr := os.Stat(fullPath); sErr == nil && !info.IsDir() {
						found = true
					}
				}
			}
			if !found {
				return nil, nil, fmt.Errorf("output %q required artifact file %q not found", outKey, cleaned)
			}
			outputs[outKey] = cleaned
			artifacts = append(artifacts, cleaned)

		case "json":
			if !jsonParsed {
				if err := json.Unmarshal([]byte(jsonCandidate), &parsedJSON); err != nil {
					return nil, nil, fmt.Errorf("output %q requires valid JSON output: %w", outKey, err)
				}
				jsonParsed = true
			}
			val, ok := ir.ExtractJSONPath(parsedJSON, spec.Path)
			if !ok {
				return nil, nil, fmt.Errorf("output %q JSONPath %q not found", outKey, spec.Path)
			}
			outputs[outKey] = val

		case "builtin":
			val, ok := builtins[spec.Path]
			if !ok {
				return nil, nil, fmt.Errorf("output %q builtin field %q unavailable", outKey, spec.Path)
			}
			outputs[outKey] = val
		}
	}

	return outputs, artifacts, nil
}

func derefInt32(p *int32, fallback int32) int32 {
	if p != nil {
		return *p
	}
	return fallback
}
