package workerclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/richard667/forgeflow/pkg/discovery"
)

// SkillFile 描述物化到工作区的 Skill 附属文件。
type SkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// MaterializedSkill 描述下发给 Worker 的 Skill 完整内容。
type MaterializedSkill struct {
	Key         string      `json:"key"`
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	Content     string      `json:"content"`
	Files       []SkillFile `json:"files,omitempty"`
}

// AgentProfile 描述下发给 Worker 的独立 CLI Agent 配置。
type AgentProfile struct {
	Key            string              `json:"key"`
	Name           string              `json:"name"`
	CLIType        string              `json:"cli_type"`
	AgentsMD       string              `json:"agents_md,omitempty"`
	SystemPrompt   string              `json:"system_prompt,omitempty"`
	PermissionMode string              `json:"permission_mode"`
	ExtraArgs      []string            `json:"extra_args,omitempty"`
	Skills         []MaterializedSkill `json:"skills,omitempty"`
}

// ChatTurn 描述用于兜底上下文拼接的历史消息。
type ChatTurn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// TaskPayload 表示从 Server 长轮询领取到的任务对象。
type TaskPayload struct {
	ID            int64             `json:"id"`
	RunID         int64             `json:"run_id"`
	StepKey       string            `json:"step_key"`
	Type          string            `json:"type"`
	WorkspacePath string            `json:"workspace_path"`
	WorkspaceMode string            `json:"workspace_mode"`
	Cmd           string            `json:"cmd,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Prompt        string            `json:"prompt,omitempty"`
	SystemPrompt  string            `json:"system_prompt,omitempty"`
	InputFiles    []string          `json:"input_files,omitempty"`
	WritePaths    []string          `json:"write_paths,omitempty"`
	OutputFile    string            `json:"output_file,omitempty"`
	OutputFormat  string            `json:"output_format,omitempty"`
	SessionID     string            `json:"session_id,omitempty"`
	History       []ChatTurn        `json:"history,omitempty"`
	TimeoutSec    int               `json:"timeout_sec,omitempty"`
	AgentProfile  *AgentProfile     `json:"agent_profile,omitempty"`
}

// ArtifactUpload 表示任务完成后回传给 Server 的产物文件。
type ArtifactUpload struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// TaskCompletion 表示上报给 Server 的任务终态载荷。
type TaskCompletion struct {
	Status       string           `json:"status"`
	ExitCode     *int32           `json:"exit_code,omitempty"`
	Stdout       string           `json:"stdout,omitempty"`
	Stderr       string           `json:"stderr,omitempty"`
	OutputText   string           `json:"output_text,omitempty"`
	ChangedFiles []string         `json:"changed_files,omitempty"`
	SessionID    string           `json:"session_id,omitempty"`
	ErrorMessage string           `json:"error_message,omitempty"`
	Artifacts    []ArtifactUpload `json:"artifacts,omitempty"`
}

// Runner 驱动本地或远程 Worker 的长轮询任务领取与隔离工作区执行循环。
type Runner struct {
	ServerURL   string
	WorkerID    int64
	WorkerToken string
	WorkRoot    string
	CustomSpecs []discovery.CustomSpec
	HTTPClient  *http.Client

	runDirsMu sync.Mutex
	runDirs   map[int64]string
}

// RunPollLoop 持续长轮询领取并执行任务，直至 ctx 取消。
func (r *Runner) RunPollLoop(ctx context.Context) {
	if r.HTTPClient == nil {
		r.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if r.runDirs == nil {
		r.runDirs = make(map[int64]string)
	}
	if r.WorkRoot == "" {
		r.WorkRoot = filepath.Join(os.TempDir(), "forgeflow-worker-runs")
	}
	_ = os.MkdirAll(r.WorkRoot, 0o755)

	for {
		if ctx.Err() != nil {
			return
		}
		task, err := r.pollOnce(ctx)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		if task == nil {
			continue
		}
		r.executeAndReport(ctx, task)
	}
}

func (r *Runner) pollOnce(ctx context.Context) (*TaskPayload, error) {
	url := fmt.Sprintf("%s/api/v1/workers/%d/poll", strings.TrimRight(r.ServerURL, "/"), r.WorkerID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(`{"timeout_sec":10}`)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.WorkerToken)
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("poll HTTP %d: %s", resp.StatusCode, string(body))
	}
	var parsed struct {
		Data struct {
			Task *TaskPayload `json:"task"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	return parsed.Data.Task, nil
}

func (r *Runner) executeAndReport(parentCtx context.Context, task *TaskPayload) {
	execCtx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	if task.TimeoutSec > 0 {
		var tCancel context.CancelFunc
		execCtx, tCancel = context.WithTimeout(execCtx, time.Duration(task.TimeoutSec)*time.Second)
		defer tCancel()
	}

	// 后台轮询取消状态，感知 Server 侧 CancelRun 信号。
	go func() {
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-execCtx.Done():
				return
			case <-ticker.C:
				if st, err := r.getTaskStatus(execCtx, task.ID); err == nil && st == "cancelled" {
					cancel()
					return
				}
			}
		}
	}()

	comp := r.ExecuteTask(execCtx, task)
	if comp.Stdout != "" || comp.Stderr != "" {
		_ = r.uploadLogs(parentCtx, task.ID, comp.Stdout, comp.Stderr)
	}
	if err := r.reportCompletion(parentCtx, task.ID, comp); err != nil {
		log.Printf("worker %d report completion for task %d failed: %v", r.WorkerID, task.ID, err)
	}
}

// ExecuteTask 在准备好的工作区中执行单个任务（支持 command / agent / harness / chat_turn），并在退出前清理注入的 Skills/AGENTS.md。
func (r *Runner) ExecuteTask(ctx context.Context, task *TaskPayload) TaskCompletion {
	workDir, err := r.prepareWorkspace(task.RunID, task.WorkspacePath, task.WorkspaceMode)
	if err != nil {
		return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("prepare workspace: %v", err)}
	}

	if task.Type == "command" {
		return r.runCommandTask(ctx, workDir, task)
	}
	return r.runCLIAgentTask(ctx, workDir, task)
}

func (r *Runner) prepareWorkspace(runID int64, basePath, mode string) (string, error) {
	r.runDirsMu.Lock()
	if existing, ok := r.runDirs[runID]; ok {
		r.runDirsMu.Unlock()
		return existing, nil
	}
	r.runDirsMu.Unlock()

	base := strings.TrimSpace(basePath)
	m := strings.TrimSpace(mode)
	if m == "" {
		m = "isolated_copy"
	}

	var target string
	switch {
	case base == "":
		target = filepath.Join(r.WorkRoot, fmt.Sprintf("run-%d", runID))
		if err := os.MkdirAll(target, 0o750); err != nil {
			return "", err
		}
	case m == "in_place":
		if err := os.MkdirAll(base, 0o750); err != nil {
			return "", err
		}
		target = base
	case m == "git_worktree":
		target = filepath.Join(r.WorkRoot, fmt.Sprintf("run-%d-wt", runID))
		if _, err := os.Stat(filepath.Join(base, ".git")); err == nil {
			cmd := exec.Command("git", "-C", base, "worktree", "add", "--detach", target, "HEAD")
			if out, wErr := cmd.CombinedOutput(); wErr != nil {
				// 若非合法 git 仓或 worktree 失败，平滑降级为 isolated_copy
				log.Printf("git worktree add failed (%v: %s), falling back to isolated_copy", wErr, string(out))
				if cErr := copyDirClean(base, target); cErr != nil {
					return "", cErr
				}
			}
		} else {
			if err := copyDirClean(base, target); err != nil {
				return "", err
			}
		}
	default: // isolated_copy
		target = filepath.Join(r.WorkRoot, fmt.Sprintf("run-%d-copy", runID))
		if _, err := os.Stat(base); err == nil {
			if err := copyDirClean(base, target); err != nil {
				return "", err
			}
		} else {
			if err := os.MkdirAll(target, 0o750); err != nil {
				return "", err
			}
		}
	}

	r.runDirsMu.Lock()
	r.runDirs[runID] = target
	r.runDirsMu.Unlock()
	return target, nil
}

func (r *Runner) runCommandTask(ctx context.Context, workDir string, task *TaskPayload) TaskCompletion {
	cmd := exec.CommandContext(ctx, "sh", "-c", task.Cmd)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := os.Environ()
	for k, v := range task.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if ctx.Err() != nil {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return TaskCompletion{Status: "cancelled", Stdout: stdout.String(), Stderr: stderr.String()}
	}

	code := int32(0)
	if err != nil {
		code = 1
		var exitErr *exec.ExitError
		if ok := errorAs(err, &exitErr); ok {
			code = int32(exitErr.ExitCode())
		}
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &code,
			Stdout:       stdout.String(),
			Stderr:       stderr.String(),
			ErrorMessage: fmt.Sprintf("command exited with code %d: %v", code, err),
		}
	}
	return TaskCompletion{
		Status:     "succeeded",
		ExitCode:   &code,
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		OutputText: stdout.String(),
	}
}

// OverlayState 记录按次运行注入到工作区的临时文件，供任务结束后无痕清理（Spec 003 B12）。
type OverlayState struct {
	WorkDir        string
	CreatedPaths   []string
	HadAgentsMD    bool
	OrigAgentsMD   []byte
	AgentsMDTarget string
}

// InjectAgentOverlay 将 Agent 绑定的 Skills（.claude/skills 与 .agents/skills）和 AGENTS.md 临时物化到工作区。
func InjectAgentOverlay(workDir string, prof *AgentProfile) (*OverlayState, error) {
	st := &OverlayState{WorkDir: workDir}
	if prof == nil {
		return st, nil
	}

	for _, sk := range prof.Skills {
		for _, rootRel := range []string{
			filepath.Join(".claude", "skills", sk.Key),
			filepath.Join(".agents", "skills", sk.Key),
		} {
			skillDir := filepath.Join(workDir, rootRel)
			if err := os.MkdirAll(skillDir, 0o750); err != nil {
				return st, err
			}
			st.CreatedPaths = append(st.CreatedPaths, skillDir)

			skillMD := filepath.Join(skillDir, "SKILL.md")
			if err := os.WriteFile(skillMD, []byte(sk.Content), 0o600); err != nil {
				return st, err
			}
			for _, f := range sk.Files {
				fPath := filepath.Join(skillDir, filepath.FromSlash(f.Path))
				if err := os.MkdirAll(filepath.Dir(fPath), 0o750); err != nil {
					return st, err
				}
				if err := os.WriteFile(fPath, []byte(f.Content), 0o600); err != nil {
					return st, err
				}
			}
		}
	}

	if strings.TrimSpace(prof.AgentsMD) != "" {
		target := filepath.Join(workDir, "AGENTS.md")
		st.AgentsMDTarget = target
		if orig, err := os.ReadFile(target); err == nil {
			st.HadAgentsMD = true
			st.OrigAgentsMD = orig
			merged := string(orig) + "\n\n<!-- forgeflow-injected-agents-md -->\n" + prof.AgentsMD + "\n"
			if wErr := os.WriteFile(target, []byte(merged), 0o600); wErr != nil {
				return st, wErr
			}
		} else {
			if wErr := os.WriteFile(target, []byte(prof.AgentsMD), 0o600); wErr != nil {
				return st, wErr
			}
		}
	}
	return st, nil
}

// Cleanup 清理所有平台临时注入的 Skill 目录并还原原始 AGENTS.md，确保零污染。
func (o *OverlayState) Cleanup() {
	if o == nil {
		return
	}
	for _, p := range o.CreatedPaths {
		_ = os.RemoveAll(p)
	}
	// 如果空目录残留，温和尝试清理（非空时 os.Remove 会安全忽略）
	_ = os.Remove(filepath.Join(o.WorkDir, ".claude", "skills"))
	_ = os.Remove(filepath.Join(o.WorkDir, ".claude"))
	_ = os.Remove(filepath.Join(o.WorkDir, ".agents", "skills"))
	_ = os.Remove(filepath.Join(o.WorkDir, ".agents"))

	if o.AgentsMDTarget != "" {
		if o.HadAgentsMD {
			_ = os.WriteFile(o.AgentsMDTarget, o.OrigAgentsMD, 0o600)
		} else {
			_ = os.Remove(o.AgentsMDTarget)
		}
	}
}

func (r *Runner) runCLIAgentTask(ctx context.Context, workDir string, task *TaskPayload) TaskCompletion {
	prof := task.AgentProfile
	if prof == nil {
		return TaskCompletion{Status: "failed", ErrorMessage: "missing materialized agent profile"}
	}

	// 1. 注入前对工作区文件做指纹快照，用于精确计算 changed_files（排除注入文件）。
	beforeSnap := snapshotDirHashes(workDir)

	// 2. 按次隔离注入 Skills & AGENTS.md，并保证无论成功/失败/取消都无痕清理！
	overlay, err := InjectAgentOverlay(workDir, prof)
	defer overlay.Cleanup()
	if err != nil {
		return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("inject agent overlay: %v", err)}
	}

	// 3. 拼装输入文件上下文与完整提示词。
	prompt := buildCLITaskPrompt(workDir, task)
	sysPrompt := strings.TrimSpace(prof.SystemPrompt)
	if strings.TrimSpace(task.SystemPrompt) != "" && strings.TrimSpace(task.SystemPrompt) != sysPrompt {
		if sysPrompt != "" {
			sysPrompt += "\n\n" + strings.TrimSpace(task.SystemPrompt)
		} else {
			sysPrompt = strings.TrimSpace(task.SystemPrompt)
		}
	}

	// 4. 定位本机已发现的 CLI 二进制，直接复用宿主机 CLI 登录环境。
	binPath, customCmd := r.resolveCLIBinary(ctx, prof.CLIType)
	if binPath == "" && customCmd == "" {
		return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("CLI runtime %q not found on worker", prof.CLIType)}
	}

	// 5. 若是 chat_turn 且有既有 session_id，优先尝试原生 Session Resume；失败则平滑回退历史拼接！
	var stdout, stderr string
	var exitCode int32
	var newSessionID string
	var runErr error

	if task.Type == "chat_turn" && strings.TrimSpace(task.SessionID) != "" && prof.CLIType == "claude" {
		stdout, stderr, exitCode, newSessionID, runErr = invokeCLI(ctx, workDir, binPath, customCmd, prof, sysPrompt, prompt, task.SessionID)
		if runErr != nil && ctx.Err() == nil && len(task.History) > 0 {
			fallbackPrompt := buildHistoryConcatPrompt(task.History, prompt)
			stdout, stderr, exitCode, newSessionID, runErr = invokeCLI(ctx, workDir, binPath, customCmd, prof, sysPrompt, fallbackPrompt, "")
		}
	} else {
		effectivePrompt := prompt
		if task.Type == "chat_turn" && len(task.History) > 0 {
			effectivePrompt = buildHistoryConcatPrompt(task.History, prompt)
		}
		stdout, stderr, exitCode, newSessionID, runErr = invokeCLI(ctx, workDir, binPath, customCmd, prof, sysPrompt, effectivePrompt, "")
	}

	if ctx.Err() != nil {
		return TaskCompletion{Status: "cancelled", Stdout: stdout, Stderr: stderr}
	}
	if runErr != nil {
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &exitCode,
			Stdout:       stdout,
			Stderr:       stderr,
			ErrorMessage: fmt.Sprintf("CLI %s exited %d: %v", prof.CLIType, exitCode, runErr),
		}
	}

	// 6. 提前清理注入文件，再计算真实代码变更与输出产物！
	overlay.Cleanup()

	afterSnap := snapshotDirHashes(workDir)
	changed := diffSnapshots(beforeSnap, afterSnap)

	if prof.PermissionMode == "write_paths" && len(task.WritePaths) > 0 {
		for _, f := range changed {
			if !matchesWritePaths(f, task.WritePaths) {
				return TaskCompletion{
					Status:       "failed",
					ExitCode:     &exitCode,
					Stdout:       stdout,
					Stderr:       stderr,
					ChangedFiles: changed,
					ErrorMessage: fmt.Sprintf("modified file %q violates write_paths whitelist %v", f, task.WritePaths),
				}
			}
		}
	}

	var artifacts []ArtifactUpload
	if strings.TrimSpace(task.OutputFile) != "" {
		outTarget := filepath.Join(workDir, filepath.FromSlash(task.OutputFile))
		if data, rErr := os.ReadFile(outTarget); rErr == nil {
			artifacts = append(artifacts, ArtifactUpload{Path: task.OutputFile, Content: string(data)})
		} else if strings.TrimSpace(stdout) != "" {
			_ = os.MkdirAll(filepath.Dir(outTarget), 0o750)
			_ = os.WriteFile(outTarget, []byte(stdout), 0o600)
			artifacts = append(artifacts, ArtifactUpload{Path: task.OutputFile, Content: stdout})
		}
	}

	return TaskCompletion{
		Status:       "succeeded",
		ExitCode:     &exitCode,
		Stdout:       stdout,
		Stderr:       stderr,
		OutputText:   stdout,
		ChangedFiles: changed,
		SessionID:    newSessionID,
		Artifacts:    artifacts,
	}
}

func (r *Runner) resolveCLIBinary(ctx context.Context, cliType string) (string, string) {
	runtimes := discovery.Discover(ctx, r.CustomSpecs)
	for _, rt := range runtimes {
		if rt.CLIType == cliType && rt.Available {
			return rt.BinaryPath, rt.CustomCommand
		}
	}
	if p, err := exec.LookPath(cliType); err == nil {
		return p, ""
	}
	return "", ""
}

func invokeCLI(
	ctx context.Context,
	workDir, binPath, customCmd string,
	prof *AgentProfile,
	sysPrompt, prompt, resumeSessionID string,
) (string, string, int32, string, error) {
	var cmd *exec.Cmd
	switch {
	case customCmd != "":
		cmd = exec.CommandContext(ctx, "sh", "-c", customCmd)
		cmd.Stdin = strings.NewReader(prompt)
	case prof.CLIType == "claude":
		args := []string{"-p", prompt}
		if sysPrompt != "" {
			args = append(args, "--append-system-prompt", sysPrompt)
		}
		if resumeSessionID != "" {
			args = append(args, "--resume", resumeSessionID)
		}
		switch prof.PermissionMode {
		case "full_auto":
			args = append(args, "--dangerously-skip-permissions")
		case "readonly":
			args = append(args, "--permission-mode", "plan")
		}
		args = append(args, prof.ExtraArgs...)
		cmd = exec.CommandContext(ctx, binPath, args...)
	case prof.CLIType == "codex":
		combined := prompt
		if sysPrompt != "" {
			combined = sysPrompt + "\n\n" + prompt
		}
		args := []string{"exec", combined}
		if prof.PermissionMode == "full_auto" {
			args = append(args, "--full-auto")
		}
		args = append(args, prof.ExtraArgs...)
		cmd = exec.CommandContext(ctx, binPath, args...)
	case prof.CLIType == "opencode":
		combined := prompt
		if sysPrompt != "" {
			combined = sysPrompt + "\n\n" + prompt
		}
		args := append([]string{"run", combined}, prof.ExtraArgs...)
		cmd = exec.CommandContext(ctx, binPath, args...)
	default: // gemini or other CLI supporting -p
		combined := prompt
		if sysPrompt != "" {
			combined = sysPrompt + "\n\n" + prompt
		}
		args := append([]string{"-p", combined}, prof.ExtraArgs...)
		cmd = exec.CommandContext(ctx, binPath, args...)
	}

	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// 直接继承宿主机环境变量（复用本机 CLI 登录态，平台不托管 CLI 密钥）
	cmd.Env = os.Environ()

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	code := int32(0)
	if err != nil {
		code = 1
		var exitErr *exec.ExitError
		if errorAs(err, &exitErr) {
			code = int32(exitErr.ExitCode())
		}
	}
	return stdout.String(), stderr.String(), code, resumeSessionID, err
}

func buildCLITaskPrompt(workDir string, task *TaskPayload) string {
	var b strings.Builder
	if strings.TrimSpace(task.Prompt) != "" {
		b.WriteString(strings.TrimSpace(task.Prompt))
	} else {
		b.WriteString("请按照工作区中的 AGENTS.md 与 Skills 规范完成本次任务。")
	}
	for _, rel := range task.InputFiles {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		if data, err := os.ReadFile(full); err == nil {
			fmt.Fprintf(&b, "\n\n--- Input File: %s ---\n%s\n", rel, string(data))
		}
	}
	return b.String()
}

func buildHistoryConcatPrompt(history []ChatTurn, latest string) string {
	var b strings.Builder
	b.WriteString("# Conversation History\n")
	for _, h := range history {
		fmt.Fprintf(&b, "[%s]: %s\n", h.Role, h.Content)
	}
	b.WriteString("\n# Latest User Message\n")
	b.WriteString(latest)
	return b.String()
}

func (r *Runner) uploadLogs(ctx context.Context, taskID int64, stdout, stderr string) error {
	url := fmt.Sprintf("%s/api/v1/workers/%d/tasks/%d/logs", strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID)
	body, _ := json.Marshal(map[string]string{"stdout": stdout, "stderr": stderr})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.WorkerToken)
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return nil
}

func (r *Runner) getTaskStatus(ctx context.Context, taskID int64) (string, error) {
	url := fmt.Sprintf("%s/api/v1/workers/%d/tasks/%d/status", strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+r.WorkerToken)
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var parsed struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	return parsed.Data.Status, nil
}

func (r *Runner) reportCompletion(ctx context.Context, taskID int64, comp TaskCompletion) error {
	url := fmt.Sprintf("%s/api/v1/workers/%d/tasks/%d/complete", strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID)
	body, _ := json.Marshal(comp)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.WorkerToken)
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("complete HTTP %d: %s", resp.StatusCode, string(raw))
	}
	return nil
}

func copyDirClean(src, dst string) error {
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, _ := d.Info()
		mode := fs.FileMode(0o600)
		if info != nil {
			mode = info.Mode() & 0o777
		}
		return os.WriteFile(target, data, mode)
	})
}

func snapshotDirHashes(root string) map[string]string {
	out := make(map[string]string)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return out
}

func diffSnapshots(before, after map[string]string) []string {
	changed := make([]string, 0)
	for rel, hash := range after {
		if before[rel] != hash {
			changed = append(changed, rel)
		}
	}
	sort.Strings(changed)
	return changed
}

func matchesWritePaths(rel string, allowed []string) bool {
	for _, prefix := range allowed {
		p := strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(prefix)), "/")
		if p == "" || rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

func errorAs(err error, target any) bool {
	if ee, ok := err.(*exec.ExitError); ok {
		if dst, ok2 := target.(**exec.ExitError); ok2 {
			*dst = ee
			return true
		}
	}
	return false
}
