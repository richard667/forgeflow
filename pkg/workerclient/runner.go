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
	"github.com/richard667/forgeflow/utils"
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
	OutputFiles   []string          `json:"output_files,omitempty"`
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
	cmd := exec.Command("sh", "-c", task.Cmd)
	cmd.Dir = workDir
	env := sanitizeChildEnv(os.Environ())
	for k, v := range task.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env

	stdoutStr, stderrStr, code, timedOut, cancelled, err := runCmdWithProcessGroup(ctx, cmd)
	if cancelled {
		return TaskCompletion{Status: "cancelled", Stdout: stdoutStr, Stderr: stderrStr}
	}
	if timedOut {
		return TaskCompletion{
			Status:       "failed",
			Stdout:       stdoutStr,
			Stderr:       stderrStr,
			ErrorMessage: "command execution timed out",
		}
	}
	if err != nil {
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &code,
			Stdout:       stdoutStr,
			Stderr:       stderrStr,
			ErrorMessage: fmt.Sprintf("command exited with code %d: %v", code, err),
		}
	}
	artifacts := collectOutputFileArtifacts(workDir, task.OutputFiles, task.OutputFile)
	return TaskCompletion{
		Status:     "succeeded",
		ExitCode:   &code,
		Stdout:     stdoutStr,
		Stderr:     stderrStr,
		OutputText: stdoutStr,
		Artifacts:  artifacts,
	}
}

// runCmdWithProcessGroup 启动子进程并置入独立进程组，在 ctx 取消/超时瞬间立即终止整个进程组（防止持有管道的子孙进程拖延返回，R19）。
func runCmdWithProcessGroup(ctx context.Context, cmd *exec.Cmd) (stdout, stderr string, exitCode int32, timedOut, cancelled bool, err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if startErr := cmd.Start(); startErr != nil {
		return "", startErr.Error(), 1, false, false, startErr
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case err = <-waitCh:
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case err = <-waitCh:
			case <-time.After(150 * time.Millisecond):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				err = <-waitCh
			}
		} else {
			err = <-waitCh
		}
		if ctx.Err() == context.DeadlineExceeded {
			timedOut = true
		} else {
			cancelled = true
		}
	}

	code := int32(0)
	if err != nil {
		code = 1
		var exitErr *exec.ExitError
		if errorAs(err, &exitErr) {
			code = int32(exitErr.ExitCode())
		}
	}
	return outBuf.String(), errBuf.String(), code, timedOut, cancelled, err
}

func collectOutputFileArtifacts(workDir string, outputFiles []string, outputFile string) []ArtifactUpload {
	seen := make(map[string]bool)
	var list []string
	if strings.TrimSpace(outputFile) != "" {
		list = append(list, strings.TrimSpace(outputFile))
	}
	for _, f := range outputFiles {
		if trimmed := strings.TrimSpace(f); trimmed != "" {
			list = append(list, trimmed)
		}
	}
	artifacts := make([]ArtifactUpload, 0, len(list))
	for _, rel := range list {
		full, clean, err := resolveSafeWorkPath(workDir, rel, false)
		if err != nil || seen[clean] {
			continue
		}
		seen[clean] = true
		if data, err := os.ReadFile(full); err == nil {
			artifacts = append(artifacts, ArtifactUpload{Path: clean, Content: string(data)})
		}
	}
	return artifacts
}

// sanitizeChildEnv 剥离平台敏感服务端环境变量（F01 / R40），保留宿主机 CLI 登录态与常规开发工具环境。
func sanitizeChildEnv(env []string) []string {
	return utils.SanitizePlatformEnv(env)
}

func validateSafeRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("path must not be empty")
	}
	if strings.ContainsRune(trimmed, '\\') {
		return "", fmt.Errorf("invalid path %q: backslashes are not allowed", raw)
	}
	if strings.HasPrefix(trimmed, "/") || filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("invalid path %q: absolute path is forbidden", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid path %q: path traversal '..' is forbidden", raw)
		}
	}
	cleaned := filepath.ToSlash(filepath.Clean(trimmed))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid path %q: escapes workspace", raw)
	}
	return cleaned, nil
}

func resolveRealPathBestEffort(rawPath string) (string, error) {
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return "", err
	}
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		real, evalErr := filepath.EvalSymlinks(cur)
		if evalErr == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return filepath.Clean(real), nil
		}
		if !os.IsNotExist(evalErr) {
			return "", evalErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(absPath), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isWithinWorkRoot(realRoot, candidate string) bool {
	rel, err := filepath.Rel(realRoot, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveSafeWorkPath(workDir, relPath string, forWrite bool) (string, string, error) {
	cleaned, err := validateSafeRelPath(relPath)
	if err != nil {
		return "", "", err
	}
	realRoot, err := resolveRealPathBestEffort(workDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve workdir: %w", err)
	}
	segs := strings.Split(cleaned, "/")
	cur := realRoot
	for i, seg := range segs {
		next := filepath.Join(cur, seg)
		info, lErr := os.Lstat(next)
		if lErr != nil {
			if os.IsNotExist(lErr) {
				finalPath := next
				if i+1 < len(segs) {
					finalPath = filepath.Join(append([]string{next}, segs[i+1:]...)...)
				}
				if !isWithinWorkRoot(realRoot, finalPath) {
					return "", "", fmt.Errorf("path %q escapes workspace", relPath)
				}
				return finalPath, cleaned, nil
			}
			return "", "", lErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if forWrite && i == len(segs)-1 {
				return "", "", fmt.Errorf("path %q is a symlink and cannot be written", relPath)
			}
			resolved, sErr := filepath.EvalSymlinks(next)
			if sErr != nil {
				return "", "", fmt.Errorf("path %q contains unresolvable symlink: %w", relPath, sErr)
			}
			if !isWithinWorkRoot(realRoot, resolved) {
				return "", "", fmt.Errorf("path %q escapes workspace via symlink", relPath)
			}
			cur = resolved
			continue
		}
		cur = next
	}
	if !isWithinWorkRoot(realRoot, cur) {
		return "", "", fmt.Errorf("path %q escapes workspace", relPath)
	}
	return cur, cleaned, nil
}

type overlayFileRecord struct {
	Path        string
	Existed     bool
	OrigContent []byte
	OrigMode    os.FileMode
}

// OverlayState 记录本次任务按次注入到工作区的精确目录与文件变更，供任务结束后无损清理还原（R03 / Spec 003 B12）。
type OverlayState struct {
	WorkDir     string
	CreatedDirs []string
	Files       []overlayFileRecord
	recorded    map[string]bool
	cleaned     bool
}

func (o *OverlayState) mkdirAllTracked(dir string) error {
	cleanDir := filepath.Clean(dir)
	cleanRoot := filepath.Clean(o.WorkDir)
	rel, err := filepath.Rel(cleanRoot, cleanDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("overlay directory %q escapes workspace", dir)
	}
	if rel == "." {
		return nil
	}
	cur := cleanRoot
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, lErr := os.Lstat(cur)
		switch {
		case lErr == nil:
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing to traverse symlink %q during overlay injection", cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("existing non-directory %q blocks overlay directory creation", cur)
			}
		case os.IsNotExist(lErr):
			if mkErr := os.Mkdir(cur, 0o750); mkErr != nil {
				if os.IsExist(mkErr) {
					continue
				}
				return mkErr
			}
			o.CreatedDirs = append(o.CreatedDirs, cur)
		default:
			return lErr
		}
	}
	return nil
}

func (o *OverlayState) writeFileTracked(path string, content []byte, perm os.FileMode) error {
	cleanPath := filepath.Clean(path)
	if !isWithinWorkRoot(o.WorkDir, cleanPath) {
		return fmt.Errorf("overlay file %q escapes workspace", path)
	}
	if o.recorded == nil {
		o.recorded = make(map[string]bool)
	}
	if !o.recorded[cleanPath] {
		info, err := os.Lstat(cleanPath)
		switch {
		case err == nil:
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing to overwrite symlink %q during overlay injection", cleanPath)
			}
			if info.IsDir() {
				return fmt.Errorf("cannot overwrite existing directory %q with injected file", cleanPath)
			}
			orig, rErr := os.ReadFile(cleanPath)
			if rErr != nil {
				return fmt.Errorf("backup existing file %q before injection: %w", cleanPath, rErr)
			}
			o.Files = append(o.Files, overlayFileRecord{
				Path:        cleanPath,
				Existed:     true,
				OrigContent: orig,
				OrigMode:    info.Mode().Perm(),
			})
		case os.IsNotExist(err):
			o.Files = append(o.Files, overlayFileRecord{
				Path:    cleanPath,
				Existed: false,
			})
		default:
			return err
		}
		o.recorded[cleanPath] = true
	}
	return os.WriteFile(cleanPath, content, perm)
}

// InjectAgentOverlay 将 Agent 绑定的 Skills（.claude/skills 与 .agents/skills）和 AGENTS.md 临时物化到工作区。
// 仅记录本次新建的目录与写入的文件；已存在文件会完整备份内容与权限，拒绝穿越符号链接，清理时无损还原（R03 / F02）。
func InjectAgentOverlay(workDir string, prof *AgentProfile) (st *OverlayState, retErr error) {
	realRoot, err := resolveRealPathBestEffort(workDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir for overlay: %w", err)
	}
	st = &OverlayState{
		WorkDir:  realRoot,
		recorded: make(map[string]bool),
	}
	if prof == nil {
		return st, nil
	}
	defer func() {
		if retErr != nil {
			st.Cleanup()
		}
	}()

	for _, sk := range prof.Skills {
		skKey := strings.TrimSpace(sk.Key)
		if skKey == "" || skKey == "." || skKey == ".." || strings.ContainsAny(skKey, `/\`) {
			return st, fmt.Errorf("invalid skill key %q for overlay injection", sk.Key)
		}
		for _, rootRel := range []string{
			filepath.Join(".claude", "skills", skKey),
			filepath.Join(".agents", "skills", skKey),
		} {
			skillDir := filepath.Join(realRoot, rootRel)
			if err := st.mkdirAllTracked(skillDir); err != nil {
				return st, err
			}

			skillMD := filepath.Join(skillDir, "SKILL.md")
			if err := st.writeFileTracked(skillMD, []byte(sk.Content), 0o600); err != nil {
				return st, err
			}
			for _, f := range sk.Files {
				cleanRel, vErr := validateSafeRelPath(f.Path)
				if vErr != nil {
					return st, fmt.Errorf("invalid skill file path %q: %w", f.Path, vErr)
				}
				fPath := filepath.Join(skillDir, filepath.FromSlash(cleanRel))
				if err := st.mkdirAllTracked(filepath.Dir(fPath)); err != nil {
					return st, err
				}
				if err := st.writeFileTracked(fPath, []byte(f.Content), 0o600); err != nil {
					return st, err
				}
			}
		}
	}

	if strings.TrimSpace(prof.AgentsMD) != "" {
		target := filepath.Join(realRoot, "AGENTS.md")
		info, lErr := os.Lstat(target)
		if lErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return st, fmt.Errorf("refusing to overwrite symlink %q during overlay injection", target)
			}
			orig, rErr := os.ReadFile(target)
			if rErr != nil {
				return st, rErr
			}
			merged := string(orig) + "\n\n<!-- forgeflow-injected-agents-md -->\n" + prof.AgentsMD + "\n"
			if wErr := st.writeFileTracked(target, []byte(merged), 0o600); wErr != nil {
				return st, wErr
			}
		} else if os.IsNotExist(lErr) {
			if wErr := st.writeFileTracked(target, []byte(prof.AgentsMD), 0o600); wErr != nil {
				return st, wErr
			}
		} else {
			return st, err
		}
	}
	return st, nil
}

// Cleanup 幂等清理所有本次注入新建的文件/空目录并还原被覆盖的原始文件，绝不删除仓库已有文件（R03）。
func (o *OverlayState) Cleanup() {
	if o == nil || o.cleaned {
		return
	}
	for i := len(o.Files) - 1; i >= 0; i-- {
		rec := o.Files[i]
		if rec.Existed {
			mode := rec.OrigMode
			if mode == 0 {
				mode = 0o600
			}
			_ = os.WriteFile(rec.Path, rec.OrigContent, mode)
		} else {
			_ = os.Remove(rec.Path)
		}
	}
	for i := len(o.CreatedDirs) - 1; i >= 0; i-- {
		_ = os.Remove(o.CreatedDirs[i])
	}
	o.cleaned = true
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

	// 3. 拼装输入文件上下文与完整提示词（R20: 任一声明的 input_file 缺失时显式失败，绝不静默略过）。
	prompt, pErr := buildCLITaskPrompt(workDir, task)
	if pErr != nil {
		return TaskCompletion{Status: "failed", ErrorMessage: pErr.Error()}
	}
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

	// R20: readonly 禁止任何文件修改/删除；只要声明了 write_paths 就严格校验（不受 permission_mode 放宽）。
	if prof.PermissionMode == "readonly" && len(changed) > 0 {
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &exitCode,
			Stdout:       stdout,
			Stderr:       stderr,
			ChangedFiles: changed,
			ErrorMessage: fmt.Sprintf("readonly agent modified workspace files: %v", changed),
		}
	}
	if len(task.WritePaths) > 0 {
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

	artifacts := collectOutputFileArtifacts(workDir, task.OutputFiles, task.OutputFile)
	if strings.TrimSpace(task.OutputFile) != "" && len(artifacts) == 0 && strings.TrimSpace(stdout) != "" {
		outTarget, cleanOut, pErr := resolveSafeWorkPath(workDir, task.OutputFile, true)
		if pErr != nil {
			return TaskCompletion{
				Status:       "failed",
				ExitCode:     &exitCode,
				Stdout:       stdout,
				Stderr:       stderr,
				ErrorMessage: fmt.Sprintf("invalid output_file %q: %v", task.OutputFile, pErr),
			}
		}
		if prof.PermissionMode != "readonly" {
			if err := os.MkdirAll(filepath.Dir(outTarget), 0o750); err != nil {
				return TaskCompletion{
					Status:       "failed",
					ExitCode:     &exitCode,
					Stdout:       stdout,
					Stderr:       stderr,
					ErrorMessage: fmt.Sprintf("mkdir output_file %q: %v", cleanOut, err),
				}
			}
			if err := os.WriteFile(outTarget, []byte(stdout), 0o600); err != nil {
				return TaskCompletion{
					Status:       "failed",
					ExitCode:     &exitCode,
					Stdout:       stdout,
					Stderr:       stderr,
					ErrorMessage: fmt.Sprintf("write output_file %q: %v", cleanOut, err),
				}
			}
		}
		artifacts = append(artifacts, ArtifactUpload{Path: cleanOut, Content: stdout})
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
	// 复用宿主机 CLI 登录态同时剥离平台服务端敏感配置（R40）。
	cmd.Env = sanitizeChildEnv(os.Environ())

	stdoutStr, stderrStr, code, _, _, err := runCmdWithProcessGroup(ctx, cmd)
	return stdoutStr, stderrStr, code, resumeSessionID, err
}

func buildCLITaskPrompt(workDir string, task *TaskPayload) (string, error) {
	var b strings.Builder
	if strings.TrimSpace(task.Prompt) != "" {
		b.WriteString(strings.TrimSpace(task.Prompt))
	} else {
		b.WriteString("请按照工作区中的 AGENTS.md 与 Skills 规范完成本次任务。")
	}
	for _, rel := range task.InputFiles {
		full, clean, err := resolveSafeWorkPath(workDir, rel, false)
		if err != nil {
			return "", fmt.Errorf("invalid input_file path %q: %w", rel, err)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return "", fmt.Errorf("required input_file %q missing or unreadable: %w", clean, err)
		}
		fmt.Fprintf(&b, "\n\n--- Input File: %s ---\n%s\n", clean, string(data))
	}
	return b.String(), nil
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
	var lastErr error
	// R16: 网络抖动或瞬时 5xx 时自动重试上报，防止任务已完成但调度器一直等待。
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*300) * time.Millisecond)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+r.WorkerToken)
		resp, err := r.HTTPClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		lastErr = fmt.Errorf("complete HTTP %d: %s", resp.StatusCode, string(raw))
		if resp.StatusCode < 500 {
			return lastErr
		}
	}
	return lastErr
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
		// F02: 跳过符号链接与非普通文件，避免复制仓库外敏感文件或被断链中断任务。
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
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
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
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
	seen := make(map[string]bool)
	changed := make([]string, 0)
	for rel, hash := range after {
		if before[rel] != hash {
			changed = append(changed, rel)
			seen[rel] = true
		}
	}
	// R20: 同时检测被删除的文件，防止越界删除或只读模式删除文件漏报。
	for rel := range before {
		if _, exists := after[rel]; !exists && !seen[rel] {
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
