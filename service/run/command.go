package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/service/ir"
)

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
	envList := os.Environ()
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

	// Spec 002 B14: 当 Run 绑定了 Worker 时，将 command 步骤派发至该 Worker 通过长轮询执行。
	if ec.WorkerID != nil && *ec.WorkerID > 0 && ec.DispatchTask != nil {
		timeoutSec := 0
		if ec.Step.TimeoutSec != nil {
			timeoutSec = *ec.Step.TimeoutSec
		}
		comp, dErr := ec.DispatchTask(ctx, *ec.WorkerID, ec.RunID, ec.StepRunID, ec.Step.Key, "command", WorkerTaskPayload{
			WorkspacePath: ec.WorkspaceDir,
			WorkspaceMode: ec.WorkspaceMode,
			Cmd:           renderedCmd,
			Env:           renderedEnv,
			TimeoutSec:    timeoutSec,
		})
		if dErr != nil {
			if ctx.Err() != nil {
				return StepExecResult{Status: consts.StepStatusCancelled}
			}
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: dErr.Error()}
		}
		if comp.Status == "cancelled" {
			return StepExecResult{Status: consts.StepStatusCancelled, Stdout: comp.Stdout, Stderr: comp.Stderr}
		}
		if comp.Status != "succeeded" {
			msg := comp.ErrorMessage
			if msg == "" {
				msg = "remote worker command failed"
			}
			return StepExecResult{
				Status:       consts.StepStatusFailed,
				Stdout:       comp.Stdout,
				Stderr:       comp.Stderr,
				ExitCode:     comp.ExitCode,
				ErrorMessage: msg,
			}
		}
		exitZero := int32(0)
		if comp.ExitCode != nil {
			exitZero = *comp.ExitCode
		}
		outputs, artifacts, outErr := extractStepOutputs(ec.Step, ec.WorkspaceDir, ec.Params, ec.StepOutputs, comp.Stdout, map[string]any{
			"exit_code": int(exitZero),
		})
		if outErr != nil {
			return StepExecResult{
				Status:       consts.StepStatusFailed,
				Stdout:       comp.Stdout,
				Stderr:       comp.Stderr,
				ExitCode:     &exitZero,
				ErrorMessage: outErr.Error(),
			}
		}
		return StepExecResult{
			Status:    consts.StepStatusSucceeded,
			Stdout:    comp.Stdout,
			Stderr:    comp.Stderr,
			ExitCode:  &exitZero,
			Artifacts: artifacts,
			Outputs:   outputs,
		}
	}

	maxRetries := 0
	retryInterval := time.Duration(0)
	if ec.Step.Retry != nil {
		maxRetries = ec.Step.Retry.Limit
		retryInterval = time.Duration(ec.Step.Retry.IntervalSec) * time.Second
	}

	var lastRes StepExecResult
	for retryIdx := 0; retryIdx <= maxRetries; retryIdx++ {
		if ctx.Err() != nil {
			return StepExecResult{Status: consts.StepStatusCancelled}
		}
		attemptNum := ec.Attempt + int32(retryIdx)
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
			_, _ = dal.Get().UpdateStepRunState(context.Background(), gen.UpdateStepRunStateParams{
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
			})
		}

		started := time.Now().UTC()
		res := runShellCommand(ctx, ec.WorkspaceDir, renderedCmd, envList, ec.Step.TimeoutSec)
		if ctx.Err() != nil {
			return StepExecResult{Status: consts.StepStatusCancelled}
		}

		if res.Status == consts.StepStatusSucceeded {
			outputs, artifacts, outErr := extractStepOutputs(ec.Step, ec.WorkspaceDir, ec.Params, ec.StepOutputs, res.Stdout, map[string]any{
				"exit_code": derefInt32(res.ExitCode, 0),
			})
			if outErr != nil {
				res.Status = consts.StepStatusFailed
				res.ErrorMessage = outErr.Error()
			} else {
				res.Outputs = outputs
				res.Artifacts = artifacts
			}
		}

		lastRes = res
		// 若还会继续重试，先将本次失败 attempt 归档到 workflow_step_attempts 以便日志追溯。
		if res.Status == consts.StepStatusSucceeded {
			// 若经过重试才成功，把最新的 attempt 回写进 ec 方便 finishStep 记录。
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
