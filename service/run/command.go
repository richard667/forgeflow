package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/service/ir"
	"github.com/richard667/forgeflow/utils"
)

func platformSecretsFromConfig() []string {
	cfg := config.Get()
	if cfg == nil {
		return nil
	}
	secrets := make([]string, 0, 4+len(cfg.Auth.Users))
	if cfg.Database.DSN != "" {
		secrets = append(secrets, cfg.Database.DSN)
	}
	if cfg.Auth.JWTSecret != "" {
		secrets = append(secrets, cfg.Auth.JWTSecret)
	}
	if cfg.Crypto.MasterKey != "" {
		secrets = append(secrets, cfg.Crypto.MasterKey)
	}
	for _, pw := range cfg.Auth.Users {
		if pw != "" {
			secrets = append(secrets, pw)
		}
	}
	return secrets
}

type commandExecutor struct{}

// Execute 执行 command 节点：支持模板变量渲染、环境变量注入、超时与取消时终止整个进程组、自动重试以及产物校验（Spec 002 B10 & E5）。
func (e *commandExecutor) Execute(ctx context.Context, ec *StepExecContext) StepExecResult {
	cw := ec.Step.CommandWith
	if cw == nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			ErrorMessage: "missing command with configuration",
		}
	}

	renderedCmd, err := ir.RenderTemplate(cw.Cmd, ec.Params, ec.StepOutputs)
	if err != nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			ErrorMessage: fmt.Sprintf("render command template: %v", err),
		}
	}

	renderedEnv := make(map[string]string, len(cw.Env))
	envList := utils.SanitizePlatformEnv(os.Environ(), platformSecretsFromConfig()...)
	for k, v := range cw.Env {
		rv, rErr := ir.RenderTemplate(v, ec.Params, ec.StepOutputs)
		if rErr != nil {
			return StepExecResult{
				Status:       consts.StepStatusFailed,
				ErrorMessage: fmt.Sprintf("render env %s: %v", k, rErr),
			}
		}
		renderedEnv[k] = rv
		envList = append(envList, k+"="+rv)
	}

	declaredOutFiles, fErr := collectDeclaredOutputFiles(ec.Step, ec.Params, ec.StepOutputs)
	if fErr != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fErr.Error()}
	}

	maxRetries := 0
	retryInterval := time.Duration(0)
	if ec.Step.Retry != nil {
		maxRetries = ec.Step.Retry.Limit
		retryInterval = time.Duration(ec.Step.Retry.IntervalSec) * time.Second
	}

	// R11/R18: 固定初始 attempt 编号，并将 Worker 派发与本地执行统一纳入重试循环。
	baseAttempt := maxInt32(ec.Attempt, 1)
	isRemote := ec.WorkerID != nil && *ec.WorkerID > 0 && ec.DispatchTask != nil
	artifactDir := runArtifactRoot(ec.RunID, ec.WorkspaceDir, ec.WorkspaceMode, isRemote)
	var lastRes StepExecResult
	for retryIdx := 0; retryIdx <= maxRetries; retryIdx++ {
		if ctx.Err() != nil {
			return StepExecResult{Status: consts.StepStatusCancelled}
		}
		attemptNum := baseAttempt + int32(retryIdx)
		if retryIdx > 0 {
			// 更新当前步骤 attempt 计数并等待重试间隔。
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
		var res StepExecResult
		var uploadedArts []WorkerArtifactUpload
		if isRemote {
			timeoutSec := 0
			if ec.Step.TimeoutSec != nil {
				timeoutSec = *ec.Step.TimeoutSec
			}
			inlineInputs := collectRunArchiveInlineFiles(ec.RunID, ec.WorkspaceDir, ec.WorkspaceMode, true)
			comp, dErr := ec.DispatchTask(ctx, *ec.WorkerID, ec.RunID, ec.StepRunID, ec.Step.Key, "command", WorkerTaskPayload{
				WorkspacePath:    ec.WorkspaceDir,
				WorkspaceMode:    ec.WorkspaceMode,
				Cmd:              renderedCmd,
				Env:              renderedEnv,
				InlineInputFiles: inlineInputs,
				OutputFiles:      declaredOutFiles,
				TimeoutSec:       timeoutSec,
				Revision:         ec.Revision,
				Attempt:          attemptNum,
			})
			uploadedArts = comp.Artifacts
			if dErr != nil {
				if ctx.Err() != nil {
					return StepExecResult{Status: consts.StepStatusCancelled}
				}
				res = StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: dErr.Error()}
			} else if comp.Status == "cancelled" {
				// R10: 区分用户取消与 Worker 自报取消（非用户取消绝不可标记成功）。
				if ctx.Err() != nil {
					return StepExecResult{Status: consts.StepStatusCancelled, Stdout: comp.Stdout, Stderr: comp.Stderr}
				}
				return StepExecResult{Status: consts.StepStatusCancelled, Stdout: comp.Stdout, Stderr: comp.Stderr, ErrorMessage: comp.ErrorMessage}
			} else if comp.Status != "succeeded" {
				msg := comp.ErrorMessage
				if msg == "" {
					msg = "remote worker command failed"
				}
				res = StepExecResult{
					Status:       consts.StepStatusFailed,
					Stdout:       comp.Stdout,
					Stderr:       comp.Stderr,
					ExitCode:     comp.ExitCode,
					ErrorMessage: msg,
				}
			} else if comp.ExitCode != nil && *comp.ExitCode != 0 {
				// R10: 退出码非零即使状态报 succeeded 也必须判定为失败。
				res = StepExecResult{
					Status:       consts.StepStatusFailed,
					Stdout:       comp.Stdout,
					Stderr:       comp.Stderr,
					ExitCode:     comp.ExitCode,
					ErrorMessage: fmt.Sprintf("worker reported succeeded with non-zero exit code %d", *comp.ExitCode),
				}
			} else {
				exitZero := int32(0)
				res = StepExecResult{
					Status:   consts.StepStatusSucceeded,
					Stdout:   comp.Stdout,
					Stderr:   comp.Stderr,
					ExitCode: &exitZero,
				}
			}
		} else {
			res = runShellCommand(ctx, ec.WorkspaceDir, renderedCmd, envList, ec.Step.TimeoutSec)
			if ctx.Err() != nil {
				return StepExecResult{Status: consts.StepStatusCancelled}
			}
		}

		if res.Status == consts.StepStatusSucceeded {
			outputs, artifacts, outErr := extractStepOutputs(ec.Step, artifactDir, ec.Params, ec.StepOutputs, res.Stdout, map[string]any{
				"exit_code": derefInt32(res.ExitCode, 0),
			})
			// R53: 非 in_place 远程命令必须验证每个必需文件产物由本次尝试产出，防止沿用先前失败尝试的残留文件。
			if outErr == nil && isRemote && strings.TrimSpace(ec.WorkspaceMode) != "in_place" {
				outErr = verifyUploadedArtifacts(artifacts, uploadedArts)
			}
			if outErr != nil {
				res.Status = consts.StepStatusFailed
				res.ErrorMessage = outErr.Error()
			} else {
				res.Outputs = outputs
				res.Artifacts = artifacts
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

func collectDeclaredOutputFiles(step *ir.StepDef, params map[string]any, stepOutputs map[string]map[string]any) ([]string, error) {
	if step == nil || len(step.Outputs) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool)
	files := make([]string, 0, len(step.Outputs))
	for _, spec := range step.Outputs {
		if spec.From != "file" {
			continue
		}
		rendered, err := ir.RenderTemplate(spec.Path, params, stepOutputs)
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

func runShellCommand(parentCtx context.Context, workDir, cmdStr string, env []string, timeoutSec *int) StepExecResult {
	execCtx := parentCtx
	var cancel context.CancelFunc
	if timeoutSec != nil && *timeoutSec > 0 {
		execCtx, cancel = context.WithTimeout(parentCtx, time.Duration(*timeoutSec)*time.Second)
		defer cancel()
	}

	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			Stderr:       err.Error(),
			ErrorMessage: fmt.Sprintf("start command: %v", err),
		}
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var waitErr error
	timedOut := false
	cancelled := false

	select {
	case waitErr = <-waitDone:
	case <-execCtx.Done():
		// 终止整个进程组，防止子孙进程泄漏。
		killProcessGroup(cmd)
		waitErr = <-waitDone
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			timedOut = true
		} else {
			cancelled = true
		}
	}

	exitCode := int32(0)
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = int32(exitErr.ExitCode())
		} else {
			exitCode = -1
		}
	}

	if cancelled && parentCtx.Err() != nil {
		return StepExecResult{
			Status:   consts.StepStatusCancelled,
			Stdout:   stdoutBuf.String(),
			Stderr:   stderrBuf.String(),
			ExitCode: &exitCode,
		}
	}
	if timedOut {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			Stdout:       stdoutBuf.String(),
			Stderr:       stderrBuf.String(),
			ExitCode:     &exitCode,
			ErrorMessage: fmt.Sprintf("command timed out after %ds", *timeoutSec),
		}
	}
	if waitErr != nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			Stdout:       stdoutBuf.String(),
			Stderr:       stderrBuf.String(),
			ExitCode:     &exitCode,
			ErrorMessage: fmt.Sprintf("command exited with code %d", exitCode),
		}
	}

	return StepExecResult{
		Status:   consts.StepStatusSucceeded,
		Stdout:   stdoutBuf.String(),
		Stderr:   stderrBuf.String(),
		ExitCode: &exitCode,
	}
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err == nil && pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL) // 超时或取消时强制清理进程组
		return
	}
	_ = cmd.Process.Kill() // 兜底直接杀死子进程
}

// extractStepOutputs 按 Spec 002 B3 统一规则提取 file / json / builtin 输出。
func extractStepOutputs(
	step *ir.StepDef,
	workspaceDir string,
	params map[string]any,
	stepOutputs map[string]map[string]any,
	jsonCandidate string,
	builtins map[string]any,
) (map[string]any, []string, error) {
	outputs := make(map[string]any, len(step.Outputs))
	artifacts := make([]string, 0)

	var parsedJSON any
	var jsonParsed bool

	for outKey, spec := range step.Outputs {
		switch spec.From {
		case "file":
			renderedPath, err := ir.RenderTemplate(spec.Path, params, stepOutputs)
			if err != nil {
				return nil, nil, fmt.Errorf("output %q path render failed: %w", outKey, err)
			}
			fullPath, cleaned, err := ir.ResolveWorkspacePath(workspaceDir, renderedPath)
			if err != nil {
				return nil, nil, fmt.Errorf("output %q invalid path: %w", outKey, err)
			}
			info, err := os.Stat(fullPath)
			if err != nil || info.IsDir() {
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
