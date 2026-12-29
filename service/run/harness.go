package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/pkg/llm"
	"github.com/richard667/forgeflow/pkg/proxy"
	"github.com/richard667/forgeflow/service/ir"
	"github.com/richard667/forgeflow/utils"
)

type harnessExecutor struct{}

type harnessCandidate struct {
	provider string
	modelRef string
}

// Execute 执行 harness 节点：通过密钥隔离本地代理调用外部 Coding Agent CLI，支持 fallback、隔离工作副本变更检测与 write_paths 白名单校验（Spec 003 B9/B10 & E7）。
func (e *harnessExecutor) Execute(ctx context.Context, ec *StepExecContext) StepExecResult {
	hw := ec.Step.HarnessWith
	if hw == nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: "missing harness with configuration"}
	}

	renderedPrompt, err := ir.RenderTemplate(hw.Prompt, ec.Params, ec.StepOutputs)
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render harness prompt: %v", err)}
	}

	// Spec 003 B11/B12 / R15 / R18 / F08: 只要模板绑定了 worker_id，所有 harness 节点（无论 agent_ref 还是纯 provider）均派发至目标 Worker 执行，并携带 fallback 候选列表。
	if ec.WorkerID != nil && *ec.WorkerID > 0 && ec.DispatchTask != nil {
		renderedIn := make([]string, 0, len(hw.InputFiles))
		for _, rawIn := range hw.InputFiles {
			rp, rErr := ir.RenderTemplate(rawIn, ec.Params, ec.StepOutputs)
			if rErr != nil {
				return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render input_file %q: %v", rawIn, rErr)}
			}
			renderedIn = append(renderedIn, rp)
		}
		declaredOutFiles, fErr := collectDeclaredOutputFiles(ec.Step, ec.Params, ec.StepOutputs)
		if fErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fErr.Error()}
		}
		artifactDir := runArtifactRoot(ec.RunID, ec.WorkspaceDir, ec.WorkspaceMode, true)
		agentProf := hw.MaterializedAgent
		if agentProf == nil {
			agentProf = &ir.MaterializedAgentProfile{
				Key:            "harness-" + hw.Provider,
				Name:           hw.Provider,
				CLIType:        hw.Provider,
				PermissionMode: "write_paths",
			}
		}
		fallbackCLIs := make([]string, 0, len(hw.Fallback))
		for _, fb := range hw.Fallback {
			if p := strings.TrimSpace(fb.Provider); p != "" {
				fallbackCLIs = append(fallbackCLIs, p)
			}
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
				// F08: 同步更新 workflow_step_runs.attempt（带活跃校验），防止重试日志互相覆写。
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
			comp, dErr := ec.DispatchTask(ctx, *ec.WorkerID, ec.RunID, ec.StepRunID, ec.Step.Key, "harness", WorkerTaskPayload{
				WorkspacePath:    ec.WorkspaceDir,
				WorkspaceMode:    ec.WorkspaceMode,
				Prompt:           renderedPrompt,
				InputFiles:       renderedIn,
				InlineInputFiles: inlineInputs,
				WritePaths:       hw.WritePaths,
				OutputFiles:      declaredOutFiles,
				FallbackCLIs:     fallbackCLIs,
				TimeoutSec:       timeoutSec,
				Revision:         ec.Revision,
				Attempt:          attemptNum,
				AgentProfile:     agentProf,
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
					msg = "worker harness task failed"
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
			exitZero := int32(0)
			outputs, artifacts, outErr := extractStepOutputs(ec.Step, artifactDir, ec.Params, ec.StepOutputs, comp.OutputText, map[string]any{
				"changed_files": comp.ChangedFiles,
				"exit_code":     int(exitZero),
			})
			if outErr == nil && strings.TrimSpace(ec.WorkspaceMode) != "in_place" {
				outErr = verifyUploadedArtifacts(artifacts, comp.Artifacts)
			}
			if outErr != nil {
				lastRes = StepExecResult{Status: consts.StepStatusFailed, Stdout: comp.Stdout, Stderr: comp.Stderr, ExitCode: &exitZero, ErrorMessage: outErr.Error()}
				ec.Attempt = attemptNum
				if retryIdx < maxRetries {
					recordFailedAttempt(ec, attemptNum, started, comp.Stdout, comp.Stderr, outErr.Error())
					continue
				}
				return lastRes
			}
			if len(artifacts) == 0 && len(comp.ChangedFiles) > 0 {
				artifacts = comp.ChangedFiles
			}
			ec.Attempt = attemptNum
			return StepExecResult{
				Status:    consts.StepStatusSucceeded,
				Stdout:    comp.Stdout,
				Stderr:    comp.Stderr,
				ExitCode:  &exitZero,
				Artifacts: artifacts,
				Outputs:   outputs,
			}
		}
		return lastRes
	}

	renderedInputs := make([]string, 0, len(hw.InputFiles))
	var inputSummary strings.Builder
	for _, rawIn := range hw.InputFiles {
		rp, rErr := ir.RenderTemplate(rawIn, ec.Params, ec.StepOutputs)
		if rErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("render input_file %q: %v", rawIn, rErr)}
		}
		fullPath, cleaned, pErr := ir.ResolveWorkspacePath(ec.WorkspaceDir, rp)
		if pErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("resolve input_file %q: %v", rawIn, pErr)}
		}
		data, rdErr := os.ReadFile(fullPath)
		if rdErr != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("read input_file %q: %v", cleaned, rdErr)}
		}
		renderedInputs = append(renderedInputs, cleaned)
		fmt.Fprintf(&inputSummary, "\n--- Input File: %s ---\n%s\n", cleaned, string(data))
	}

	fullPrompt := renderedPrompt
	if inputSummary.Len() > 0 {
		fullPrompt += "\n" + inputSummary.String()
	}

	candidates := make([]harnessCandidate, 0, 1+len(hw.Fallback))
	candidates = append(candidates, harnessCandidate{provider: hw.Provider, modelRef: hw.ModelRef})
	for _, fb := range hw.Fallback {
		mRef := fb.ModelRef
		if mRef == "" {
			mRef = hw.ModelRef
		}
		candidates = append(candidates, harnessCandidate{provider: fb.Provider, modelRef: mRef})
	}

	maxRetries := 0
	retryInterval := time.Duration(0)
	if ec.Step.Retry != nil {
		maxRetries = ec.Step.Retry.Limit
		retryInterval = time.Duration(ec.Step.Retry.IntervalSec) * time.Second
	}

	// R11: 固定初始 attempt 编号，防止多次重试编号跳号。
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
			}); errors.Is(uErr, pgx.ErrNoRows) {
				return StepExecResult{Status: consts.StepStatusCancelled}
			}
		}

		started := time.Now().UTC()
		res := executeHarnessWithFallback(ctx, ec, candidates, hw.WritePaths, renderedInputs, fullPrompt)
		if ctx.Err() != nil {
			return StepExecResult{Status: consts.StepStatusCancelled}
		}

		lastRes = res
		ec.Attempt = attemptNum
		if res.Status == consts.StepStatusSucceeded {
			return res
		}
		if retryIdx < maxRetries {
			recordFailedAttempt(ec, attemptNum, started, res.Stdout, res.Stderr, res.ErrorMessage)
		}
	}
	return lastRes
}

func executeHarnessWithFallback(
	ctx context.Context,
	ec *StepExecContext,
	candidates []harnessCandidate,
	writePaths []string,
	inputFiles []string,
	fullPrompt string,
) StepExecResult {
	var lastRes StepExecResult
	for _, cand := range candidates {
		if ctx.Err() != nil {
			return StepExecResult{Status: consts.StepStatusCancelled}
		}
		res, canFallback := runSingleHarnessCandidate(ctx, ec, cand, writePaths, inputFiles, fullPrompt)
		if res.Status == consts.StepStatusSucceeded || res.Status == consts.StepStatusCancelled {
			return res
		}
		lastRes = res
		if !canFallback {
			return res
		}
	}
	return lastRes
}

func runSingleHarnessCandidate(
	parentCtx context.Context,
	ec *StepExecContext,
	cand harnessCandidate,
	writePaths []string,
	inputFiles []string,
	fullPrompt string,
) (StepExecResult, bool) {
	// 1. 解析模型配置并启动本地密钥隔离代理（如配置了 model_ref）。
	var (
		proxySrv    *proxy.Server
		realAPIKey  string
		modelCfg    ir.ModelConfig
		hasModelRef bool
	)
	if cand.modelRef != "" {
		cfg, ok := ec.Def.Models[cand.modelRef]
		if !ok {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("model_ref %q not found", cand.modelRef)}, false
		}
		apiKey, err := llm.ResolveAPIKey(cfg.APIKeyEnv)
		if err != nil {
			// Spec 003 E2: 环境变量缺失直接 failed，不泄露敏感信息，不走 fallback。
			return StepExecResult{Status: consts.StepStatusFailed, Stderr: err.Error(), ErrorMessage: err.Error()}, false
		}
		ps, err := proxy.Start(proxy.UpstreamConfig{
			Provider: cfg.Provider,
			Model:    cfg.Model,
			BaseURL:  cfg.BaseURL,
			APIKey:   apiKey,
		})
		if err != nil {
			return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("start local model proxy: %v", err)}, false
		}
		defer ps.Close()

		proxySrv = ps
		realAPIKey = apiKey
		modelCfg = cfg
		hasModelRef = true
	}

	// 2. 查找外部 CLI 二进制（支持 FORGEFLOW_HARNESS_<PROVIDER>_BIN 显式指定，未找到允许走 fallback）。
	binPath, err := resolveHarnessBinary(cand.provider)
	if err != nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			Stderr:       err.Error(),
			ErrorMessage: fmt.Sprintf("harness provider %q unavailable: %v", cand.provider, err),
		}, true
	}

	// 3. 创建独立隔离工作副本，确保并行 harness 互不干扰且越界修改零污染主工作区。
	sandboxWS, err := os.MkdirTemp("", "forgeflow-harness-*")
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("create harness sandbox workspace: %v", err)}, false
	}
	defer func() { _ = os.RemoveAll(sandboxWS) }() // 清理临时副本目录

	if ec.WorkspaceMu != nil {
		ec.WorkspaceMu.Lock()
	}
	copyErr := copyDirContents(ec.WorkspaceDir, sandboxWS)
	if ec.WorkspaceMu != nil {
		ec.WorkspaceMu.Unlock()
	}
	if copyErr != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("copy workspace for harness: %v", copyErr)}, false
	}

	beforeSnap, err := snapshotWorkspace(sandboxWS)
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, ErrorMessage: fmt.Sprintf("snapshot workspace before harness: %v", err)}, false
	}

	// 4. 构造无真实密钥的子进程环境变量（Spec 003 B10：剥离当前工作流声明的全部模型密钥）。
	childEnv := buildIsolatedHarnessEnv(cand.provider, proxySrv, modelCfg, hasModelRef, ec.Def.Models, realAPIKey, inputFiles, writePaths)
	args := buildHarnessArgs(cand.provider, fullPrompt)

	execCtx := parentCtx
	var cancel context.CancelFunc
	if ec.Step.TimeoutSec != nil && *ec.Step.TimeoutSec > 0 {
		execCtx, cancel = context.WithTimeout(parentCtx, time.Duration(*ec.Step.TimeoutSec)*time.Second)
		defer cancel()
	}

	cmd := exec.Command(binPath, args...)
	cmd.Dir = sandboxWS
	cmd.Env = childEnv
	cmd.Stdin = strings.NewReader(fullPrompt)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		msg := llm.SanitizeSecret(fmt.Sprintf("start harness %q: %v", cand.provider, err), realAPIKey)
		return StepExecResult{Status: consts.StepStatusFailed, Stderr: msg, ErrorMessage: msg}, true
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

	cleanStdout := llm.SanitizeSecret(stdoutBuf.String(), realAPIKey)
	cleanStderr := llm.SanitizeSecret(stderrBuf.String(), realAPIKey)

	if cancelled && parentCtx.Err() != nil {
		return StepExecResult{
			Status:   consts.StepStatusCancelled,
			Stdout:   cleanStdout,
			Stderr:   cleanStderr,
			ExitCode: &exitCode,
		}, false
	}
	if timedOut {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			Stdout:       cleanStdout,
			Stderr:       cleanStderr,
			ExitCode:     &exitCode,
			ErrorMessage: fmt.Sprintf("harness %q timed out after %ds", cand.provider, *ec.Step.TimeoutSec),
		}, true
	}
	if waitErr != nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			Stdout:       cleanStdout,
			Stderr:       cleanStderr,
			ExitCode:     &exitCode,
			ErrorMessage: fmt.Sprintf("harness %q exited with code %d", cand.provider, exitCode),
		}, true
	}

	// 5. 计算精确变更文件清单并校验 write_paths 白名单与无真实密钥落盘（Spec 003 B9/B10/E7）。
	afterSnap, err := snapshotWorkspace(sandboxWS)
	if err != nil {
		return StepExecResult{Status: consts.StepStatusFailed, Stdout: cleanStdout, Stderr: cleanStderr, ExitCode: &exitCode, ErrorMessage: fmt.Sprintf("snapshot workspace after harness: %v", err)}, false
	}

	changedFiles := diffSnapshots(beforeSnap, afterSnap)
	for _, relFile := range changedFiles {
		if len(writePaths) > 0 && !ir.PathMatchesWriteWhitelist(relFile, writePaths) {
			return StepExecResult{
				Status:       consts.StepStatusFailed,
				Stdout:       cleanStdout,
				Stderr:       cleanStderr,
				ExitCode:     &exitCode,
				ErrorMessage: fmt.Sprintf("harness modified file %q outside write_paths %v", relFile, writePaths),
			}, false
		}
		if realAPIKey != "" {
			if _, stillExists := afterSnap[relFile]; stillExists {
				data, rdErr := os.ReadFile(filepath.Join(sandboxWS, filepath.FromSlash(relFile)))
				if rdErr == nil && bytes.Contains(data, []byte(realAPIKey)) {
					return StepExecResult{
						Status:       consts.StepStatusFailed,
						Stdout:       cleanStdout,
						Stderr:       cleanStderr,
						ExitCode:     &exitCode,
						ErrorMessage: fmt.Sprintf("secret leakage detected in workspace file %q", relFile),
					}, false
				}
			}
		}
	}

	// 6. 校验全部通过后，加锁将变更原子同步回主工作区。
	if ec.WorkspaceMu != nil {
		ec.WorkspaceMu.Lock()
	}
	syncErr := syncChangedFiles(sandboxWS, ec.WorkspaceDir, changedFiles, afterSnap)
	if ec.WorkspaceMu != nil {
		ec.WorkspaceMu.Unlock()
	}
	if syncErr != nil {
		return StepExecResult{Status: consts.StepStatusFailed, Stdout: cleanStdout, Stderr: cleanStderr, ExitCode: &exitCode, ErrorMessage: fmt.Sprintf("sync harness changes: %v", syncErr)}, false
	}

	// 7. 按 Spec 002 B3 提取 outputs（builtin: changed_files / exit_code，及声明的 file 产物）。
	outputs, artifacts, outErr := extractStepOutputs(ec.Step, ec.WorkspaceDir, ec.Params, ec.StepOutputs, cleanStdout, map[string]any{
		"changed_files": changedFiles,
		"exit_code":     exitCode,
	})
	if outErr != nil {
		return StepExecResult{
			Status:       consts.StepStatusFailed,
			Stdout:       cleanStdout,
			Stderr:       cleanStderr,
			ExitCode:     &exitCode,
			ErrorMessage: outErr.Error(),
		}, false
	}
	if len(artifacts) == 0 && len(changedFiles) > 0 {
		artifacts = changedFiles
	}

	return StepExecResult{
		Status:    consts.StepStatusSucceeded,
		Stdout:    cleanStdout,
		Stderr:    cleanStderr,
		ExitCode:  &exitCode,
		Artifacts: artifacts,
		Outputs:   outputs,
	}, false
}

func resolveHarnessBinary(provider string) (string, error) {
	overrideEnv := "FORGEFLOW_HARNESS_" + strings.ToUpper(provider) + "_BIN"
	if custom := strings.TrimSpace(os.Getenv(overrideEnv)); custom != "" {
		if info, err := os.Stat(custom); err != nil || info.IsDir() {
			return "", fmt.Errorf("configured binary %s=%q not found", overrideEnv, custom)
		}
		return custom, nil
	}
	return exec.LookPath(provider)
}

func buildHarnessArgs(provider, prompt string) []string {
	switch provider {
	case "claude":
		return []string{"-p", prompt}
	case "codex":
		return []string{"exec", prompt}
	case "opencode":
		return []string{"run", prompt}
	default:
		return []string{prompt}
	}
}

func buildIsolatedHarnessEnv(
	provider string,
	proxySrv *proxy.Server,
	modelCfg ir.ModelConfig,
	hasModelRef bool,
	allModels map[string]ir.ModelConfig,
	realAPIKey string,
	inputFiles []string,
	writePaths []string,
) []string {
	// 收集本工作流所有模型声明的密钥环境变量名及对应非空值，全部从外部 CLI 子进程隔离（Spec 003 B10）。
	blockedEnvNames := make(map[string]bool, len(allModels)+4)
	blockedSecrets := make([]string, 0, len(allModels)+1)
	if realAPIKey != "" {
		blockedSecrets = append(blockedSecrets, realAPIKey)
	}
	if modelCfg.APIKeyEnv != "" {
		blockedEnvNames[modelCfg.APIKeyEnv] = true
	}
	for _, mc := range allModels {
		if mc.APIKeyEnv != "" {
			blockedEnvNames[mc.APIKeyEnv] = true
			if val := strings.TrimSpace(os.Getenv(mc.APIKeyEnv)); val != "" {
				blockedSecrets = append(blockedSecrets, val)
			}
		}
	}

	allBlockedSecrets := append(append([]string(nil), blockedSecrets...), platformSecretsFromConfig()...)
	sanitizedEnv := utils.SanitizePlatformEnv(os.Environ(), allBlockedSecrets...)
	baseEnv := make([]string, 0, len(sanitizedEnv)+12)
	for _, kv := range sanitizedEnv {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		if blockedEnvNames[k] {
			continue
		}
		// 清除常见模型密钥环境变量，防止泄露到 CLI 子进程。
		if hasModelRef && (k == "ANTHROPIC_API_KEY" || k == "OPENAI_API_KEY" || k == "HF_TOKEN") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}

	baseEnv = append(baseEnv,
		"FORGEFLOW_HARNESS_PROVIDER="+provider,
		"FORGEFLOW_INPUT_FILES="+strings.Join(inputFiles, ","),
		"FORGEFLOW_WRITE_PATHS="+strings.Join(writePaths, ","),
	)

	if hasModelRef && proxySrv != nil {
		baseEnv = append(baseEnv,
			"FORGEFLOW_PROXY_URL="+proxySrv.BaseURL,
			"FORGEFLOW_PROXY_TOKEN="+proxySrv.Placeholder,
			"FORGEFLOW_MODEL="+modelCfg.Model,
			"FORGEFLOW_MODEL_PROVIDER="+modelCfg.Provider,
			"ANTHROPIC_BASE_URL="+proxySrv.BaseURL,
			"ANTHROPIC_API_KEY="+proxySrv.Placeholder,
			"ANTHROPIC_AUTH_TOKEN="+proxySrv.Placeholder,
			"OPENAI_BASE_URL="+proxySrv.BaseURL+"/v1",
			"OPENAI_API_KEY="+proxySrv.Placeholder,
			"HF_TOKEN="+proxySrv.Placeholder,
		)
	}
	return baseEnv
}

func copyDirContents(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return copyFile(p, target)
	})
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }() // 关闭源文件

	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }() // 关闭目标文件

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return nil
}

func snapshotWorkspace(root string) (map[string]string, error) {
	snap := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		hash, err := hashFile(p)
		if err != nil {
			return err
		}
		snap[filepath.ToSlash(rel)] = hash
		return nil
	})
	return snap, err
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // 关闭哈希读取文件
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func diffSnapshots(before, after map[string]string) []string {
	changed := make([]string, 0)
	for rel, afterHash := range after {
		if beforeHash, ok := before[rel]; !ok || beforeHash != afterHash {
			changed = append(changed, rel)
		}
	}
	for rel := range before {
		if _, ok := after[rel]; !ok {
			changed = append(changed, rel)
		}
	}
	sort.Strings(changed)
	return changed
}

func syncChangedFiles(sandboxWS, mainWS string, changedFiles []string, afterSnap map[string]string) error {
	for _, rel := range changedFiles {
		dst := filepath.Join(mainWS, filepath.FromSlash(rel))
		if _, exists := afterSnap[rel]; exists {
			src := filepath.Join(sandboxWS, filepath.FromSlash(rel))
			if err := copyFile(src, dst); err != nil {
				return err
			}
		} else {
			if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}
