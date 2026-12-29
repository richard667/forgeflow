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
	"sync/atomic"
	"syscall"
	"time"

	"github.com/richard667/forgeflow/pkg/discovery"
	"github.com/richard667/forgeflow/utils"
)

const (
	maxStreamBufBytes    = 8 << 20   // RFC 003 G6: Worker 单流缓冲区内存上限 8 MiB
	maxLogChunkBytes     = 512 << 10 // RFC 003 G6 / Spec 002 B14: 单批 /logs 上报上限 512 KiB
	truncatedStreamLabel = "\n[truncated: output exceeded 8 MiB limit]\n"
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

// StepEventUpload 表示 Worker 上报的单条结构化过程事件（Spec 002 B14）。
type StepEventUpload struct {
	Seq       int64           `json:"seq"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

// TaskPayload 表示从 Server 长轮询领取到的步骤任务对象（Spec 002 B14）。
type TaskPayload struct {
	ID                 int64             `json:"id"`
	RunID              int64             `json:"run_id"`
	StepKey            string            `json:"step_key"`
	Type               string            `json:"type"`
	Revision           int32             `json:"revision"`
	Attempt            int32             `json:"attempt"`
	LeaseID            string            `json:"lease_id"`
	WorkspacePath      string            `json:"workspace_path"`
	WorkspaceMode      string            `json:"workspace_mode"`
	BranchName         string            `json:"branch_name,omitempty"`
	BaseCommit         string            `json:"base_commit,omitempty"`
	ExpectedHeadCommit string            `json:"expected_head_commit,omitempty"`
	SpecPath           string            `json:"spec_path,omitempty"`
	IsReadonly         bool              `json:"is_readonly,omitempty"`
	Cmd                string            `json:"cmd,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	Prompt             string            `json:"prompt,omitempty"`
	InputFiles         []string          `json:"input_files,omitempty"`
	InlineInputFiles   map[string]string `json:"inline_input_files,omitempty"`
	WritePaths         []string          `json:"write_paths,omitempty"`
	OutputFile         string            `json:"output_file,omitempty"`
	OutputFiles        []string          `json:"output_files,omitempty"`
	OutputFormat       string            `json:"output_format,omitempty"`
	FallbackCLIs       []string          `json:"fallback_clis,omitempty"`
	TimeoutSec         int               `json:"timeout_sec,omitempty"`
	AgentProfile       *AgentProfile     `json:"agent_profile,omitempty"`
}

// ArtifactUpload 表示任务完成后回传给 Server 的产物文件。
type ArtifactUpload struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// TaskCompletion 表示上报给 Server 的步骤任务终态载荷（Spec 002 B14 / B15）。
type TaskCompletion struct {
	Status         string           `json:"status"`
	LeaseID        string           `json:"lease_id,omitempty"`
	ExitCode       *int32           `json:"exit_code,omitempty"`
	Stdout         string           `json:"stdout,omitempty"`
	Stderr         string           `json:"stderr,omitempty"`
	OutputText     string           `json:"output_text,omitempty"`
	ChangedFiles   []string         `json:"changed_files,omitempty"`
	StepBaseCommit string           `json:"step_base_commit,omitempty"`
	CommitSHA      string           `json:"commit_sha,omitempty"`
	HeadCommit     string           `json:"head_commit,omitempty"`
	DiffStat       string           `json:"diff_stat,omitempty"`
	DiffPatch      string           `json:"diff_patch,omitempty"`
	SpecCommitted  bool             `json:"spec_committed,omitempty"`
	ErrorMessage   string           `json:"error_message,omitempty"`
	Artifacts      []ArtifactUpload `json:"artifacts,omitempty"`
}

type runDirEntry struct {
	path       string
	basePath   string
	mode       string
	branchName string
	lastUsed   time.Time
}

// Runner 驱动本地或远程 Worker 的双通道长轮询任务领取、隔离工作区执行与 Git 交付闭环（RFC 001 / RFC 003 / Spec 002 B14-B15）。
type Runner struct {
	ServerURL      string
	WorkerID       int64
	WorkerToken    string
	WorkRoot       string
	AllowedRoots   []string
	MaxConcurrency int
	HTTPClient     *http.Client

	runDirsMu sync.Mutex
	runDirs   map[int64]runDirEntry

	repoLocksMu sync.Mutex
	repoLocks   map[string]*sync.Mutex
}

// RunPollLoop 启动步骤通道与独立控制通道并发长轮询循环，直至 ctx 取消。
func (r *Runner) RunPollLoop(ctx context.Context) {
	if r.HTTPClient == nil {
		r.HTTPClient = &http.Client{Timeout: 35 * time.Second}
	}
	r.runDirsMu.Lock()
	if r.runDirs == nil {
		r.runDirs = make(map[int64]runDirEntry)
	}
	r.runDirsMu.Unlock()
	r.ensureWorkRoot()
	defer r.CleanupAllWorkspaces()

	stepSlots := r.MaxConcurrency
	if stepSlots < 1 || stepSlots > 64 {
		stepSlots = 4
	}
	const controlSlots = 4

	var wg sync.WaitGroup
	for i := 0; i < stepSlots; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			r.runStepPollWorker(ctx, slot == 0)
		}(i)
	}
	for i := 0; i < controlSlots; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.runControlPollWorker(ctx)
		}()
	}
	wg.Wait()
}

func (r *Runner) runStepPollWorker(ctx context.Context, doEvict bool) {
	for {
		if ctx.Err() != nil {
			return
		}
		if doEvict {
			r.evictStaleWorkspaces(30*time.Minute, 32)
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

// CleanupRunWorkspace 清理单个 Run 在本地创建的隔离工作副本（git_worktree 命名分支与 in_place 源目录绝不自动删除，RFC 003 G2）。
func (r *Runner) CleanupRunWorkspace(runID int64) {
	r.runDirsMu.Lock()
	entry, ok := r.runDirs[runID]
	if ok && entry.mode != "git_worktree" {
		delete(r.runDirs, runID)
	}
	r.runDirsMu.Unlock()
	if !ok || entry.mode == "git_worktree" {
		return
	}
	cleanupRunDirEntry(entry)
}

// CleanupAllWorkspaces 在 Worker 关闭时仅清理临时 isolated_copy 目录，严禁删除未显式 discard 的 git_worktree 命名分支（RFC 003 G2）。
func (r *Runner) CleanupAllWorkspaces() {
	r.runDirsMu.Lock()
	entries := make([]runDirEntry, 0, len(r.runDirs))
	for id, e := range r.runDirs {
		if e.mode == "git_worktree" {
			continue
		}
		entries = append(entries, e)
		delete(r.runDirs, id)
	}
	r.runDirsMu.Unlock()
	for _, e := range entries {
		cleanupRunDirEntry(e)
	}
}

func (r *Runner) evictStaleWorkspaces(maxIdle time.Duration, maxEntries int) {
	now := time.Now()
	var evicted []runDirEntry
	r.runDirsMu.Lock()
	for id, e := range r.runDirs {
		// git_worktree 分支和目录由显式 git/discard 回收，不参与自动淘汰，确保 waiting_approval 恢复与后续 diff/merge 可用。
		if e.mode == "git_worktree" {
			continue
		}
		if now.Sub(e.lastUsed) > maxIdle {
			evicted = append(evicted, e)
			delete(r.runDirs, id)
		}
	}
	if maxEntries > 0 && len(r.runDirs) > maxEntries {
		type idEntry struct {
			id    int64
			entry runDirEntry
		}
		all := make([]idEntry, 0, len(r.runDirs))
		for id, e := range r.runDirs {
			if e.mode != "git_worktree" {
				all = append(all, idEntry{id: id, entry: e})
			}
		}
		sort.Slice(all, func(i, j int) bool {
			return all[i].entry.lastUsed.Before(all[j].entry.lastUsed)
		})
		for i := 0; i < len(all)-maxEntries; i++ {
			evicted = append(evicted, all[i].entry)
			delete(r.runDirs, all[i].id)
		}
	}
	r.runDirsMu.Unlock()
	for _, e := range evicted {
		cleanupRunDirEntry(e)
	}
}

func cleanupRunDirEntry(e runDirEntry) {
	if e.mode == "in_place" || e.mode == "git_worktree" || strings.TrimSpace(e.path) == "" {
		return
	}
	_ = os.RemoveAll(e.path)
}

func (r *Runner) pollOnce(ctx context.Context) (*TaskPayload, error) {
	url := fmt.Sprintf("%s/api/v1/workers/%d/poll", strings.TrimRight(r.ServerURL, "/"), r.WorkerID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(`{"channel":"step","timeout_sec":10}`)))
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

	var leaseRevoked atomic.Bool
	var cancelPollWG sync.WaitGroup
	cancelPollWG.Add(1)
	defer func() {
		cancel()
		cancelPollWG.Wait()
	}()
	// 独立后台续租与取消轮询协程（主 CLI 阻塞期间保持续租并及时感知取消信号，Spec 002 B14）。
	go func() {
		defer cancelPollWG.Done()
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-execCtx.Done():
				return
			case <-ticker.C:
				st, err := r.getTaskStatus(execCtx, task.ID, task.LeaseID)
				if err == nil && st == "cancelled" {
					leaseRevoked.Store(true)
					cancel()
					return
				}
			}
		}
	}()

	// 挂载分片实时日志回调与事件上报序号生成器。
	streamedOut, streamedErr := 0, 0
	var streamMu sync.Mutex
	var execCtxWithHooks = execCtx
	if r.ServerURL != "" && task.ID > 0 {
		execCtxWithHooks = context.WithValue(execCtxWithHooks, logFlushCtxKey{}, func(outChunk, errChunk string) {
			if outChunk == "" && errChunk == "" {
				return
			}
			logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer logCancel()
			if err := r.uploadLogsChunked(logCtx, task.ID, outChunk, errChunk); err != nil {
				log.Printf("worker %d stream upload logs for task %d failed: %v", r.WorkerID, task.ID, err)
				return
			}
			streamMu.Lock()
			streamedOut += len(outChunk)
			streamedErr += len(errChunk)
			streamMu.Unlock()
		})
		var eventSeq atomic.Int64
		execCtxWithHooks = context.WithValue(execCtxWithHooks, eventEmitCtxKey{}, func(evType string, payload map[string]any) {
			seq := eventSeq.Add(1)
			rawPayload, _ := json.Marshal(payload)
			evCtx, evCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer evCancel()
			_ = r.uploadEvents(evCtx, task.ID, []StepEventUpload{{
				Seq:       seq,
				EventType: evType,
				Payload:   json.RawMessage(rawPayload),
			}})
		})
	}

	comp := r.ExecuteTask(execCtxWithHooks, task)
	comp.LeaseID = task.LeaseID
	if leaseRevoked.Load() && comp.Status != "cancelled" {
		comp.Status = "cancelled"
	}
	cancel()
	cancelPollWG.Wait()

	reportCtx, reportCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer reportCancel()
	streamMu.Lock()
	remOut := ""
	if len(comp.Stdout) > streamedOut {
		remOut = comp.Stdout[streamedOut:]
	}
	remErr := ""
	if len(comp.Stderr) > streamedErr {
		remErr = comp.Stderr[streamedErr:]
	}
	streamMu.Unlock()
	if remOut != "" || remErr != "" {
		if err := r.uploadLogsChunked(reportCtx, task.ID, remOut, remErr); err != nil {
			log.Printf("worker %d upload final logs for task %d failed: %v", r.WorkerID, task.ID, err)
		}
	}
	if err := r.reportCompletion(reportCtx, task.ID, comp); err != nil {
		log.Printf("worker %d report completion for task %d failed: %v", r.WorkerID, task.ID, err)
	}
}

type preparedWorkspace struct {
	workDir       string
	realRepo      string
	mode          string
	branchName    string
	headCommit    string
	specCommitted bool
	cleanup       func()
}

// ExecuteTask 在准备好的工作区（或独立只读 detached Worktree）中执行 command 或 agent 步骤任务（RFC 003 / Spec 002 / Spec 003）。
func (r *Runner) ExecuteTask(ctx context.Context, task *TaskPayload) TaskCompletion {
	prep, err := r.prepareTaskWorkspace(ctx, task)
	if err != nil {
		return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("prepare workspace: %v", err)}
	}
	if prep.cleanup != nil {
		defer prep.cleanup()
	}

	// 对于 readonly 独立临时目录或 command 步骤，将上游已归档的 InlineInputFiles 物化进工作目录（写入前于 baseline 采集）；
	// 对于可写 git_worktree 的 agent 步骤，不把归档文件写入 git 树，改由 buildCLITaskPrompt 直接内存注入，避免污染写路径审计或提交。
	if len(task.InlineInputFiles) > 0 && strings.TrimSpace(prep.mode) != "in_place" {
		shouldMaterializeOnDisk := task.Type == "command" || task.IsReadonly || prep.mode != "git_worktree"
		if shouldMaterializeOnDisk {
			for rel, content := range task.InlineInputFiles {
				full, _, pErr := resolveSafeWorkPath(prep.workDir, rel, true)
				if pErr != nil {
					return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("invalid inline_input_file %q: %v", rel, pErr)}
				}
				if mkErr := os.MkdirAll(filepath.Dir(full), 0o750); mkErr != nil {
					return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("mkdir inline_input_file %q: %v", rel, mkErr)}
				}
				if wErr := os.WriteFile(full, []byte(content), 0o600); wErr != nil {
					return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("write inline_input_file %q: %v", rel, wErr)}
				}
			}
		}
	}

	var comp TaskCompletion
	if task.Type == "command" {
		comp = r.runCommandTaskWithGit(ctx, prep, task)
	} else {
		comp = r.runCLIAgentTaskWithGit(ctx, prep, task)
	}

	if prep.specCommitted {
		comp.SpecCommitted = true
		if comp.HeadCommit == "" {
			comp.HeadCommit = prep.headCommit
		}
	}
	if comp.StepBaseCommit == "" && prep.headCommit != "" {
		comp.StepBaseCommit = prep.headCommit
	}
	return comp
}

func (r *Runner) prepareTaskWorkspace(ctx context.Context, task *TaskPayload) (preparedWorkspace, error) {
	base := strings.TrimSpace(task.WorkspacePath)
	mode := strings.TrimSpace(task.WorkspaceMode)
	if mode == "" {
		mode = "isolated_copy"
	}
	workRoot := r.ensureWorkRoot()

	// 1. git_worktree 模式（RFC 003 G2 / Spec 002 I3 / B15）：严格要求合法 Git 仓库，绝不静默降级！
	if mode == "git_worktree" {
		if base == "" {
			return preparedWorkspace{}, fmt.Errorf("git_worktree requires non-empty workspace_path")
		}
		realRepo, err := resolveRealPathBestEffort(base)
		if err != nil {
			return preparedWorkspace{}, fmt.Errorf("resolve repo path: %w", err)
		}
		branch := strings.TrimSpace(task.BranchName)
		if branch == "" {
			branch = fmt.Sprintf("forgeflow/run-%d", task.RunID)
		}
		baseCommit := strings.TrimSpace(task.BaseCommit)
		wtDir := filepath.Join(workRoot, fmt.Sprintf("run-%d-wt", task.RunID))

		repoMu := r.repoLock(realRepo)
		repoMu.Lock()

		isGitOut, gErr := runGitCommand(ctx, realRepo, "rev-parse", "--is-inside-work-tree")
		if gErr != nil || strings.TrimSpace(isGitOut) != "true" {
			repoMu.Unlock()
			return preparedWorkspace{}, fmt.Errorf("target directory %q is not a valid git repository (git_worktree forbids fallback)", realRepo)
		}

		curHead := ""
		specCommitted := false

		// 检查命名分支是否已存在（幂等恢复 vs 首次创建）。
		existingHeadOut, existErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
		if existErr == nil && strings.TrimSpace(existingHeadOut) != "" {
			curHead = strings.TrimSpace(existingHeadOut)
			if exp := strings.TrimSpace(task.ExpectedHeadCommit); exp != "" && curHead != exp {
				repoMu.Unlock()
				return preparedWorkspace{}, fmt.Errorf("branch_diverged: local branch %q HEAD (%s) differs from expected DB head_commit (%s)", branch, curHead, exp)
			}
			if !task.IsReadonly {
				if err := ensureNamedBranchWorktreeLocked(ctx, realRepo, wtDir, branch, curHead); err != nil {
					repoMu.Unlock()
					return preparedWorkspace{}, err
				}
			}
		} else {
			if baseCommit == "" {
				headOut, hErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "HEAD^{commit}")
				if hErr != nil {
					repoMu.Unlock()
					return preparedWorkspace{}, fmt.Errorf("resolve base_commit failed: %w", hErr)
				}
				baseCommit = strings.TrimSpace(headOut)
			}
			if err := ensureNamedBranchWorktreeLocked(ctx, realRepo, wtDir, branch, baseCommit); err != nil {
				repoMu.Unlock()
				return preparedWorkspace{}, err
			}
			curHead = baseCommit

			// 若 spec_path 在源工作区未提交或已修改，仅同步该单文件并提交初始 Spec Commit（RFC 003 G2 / Spec 002 B15）。
			if sp := strings.TrimSpace(task.SpecPath); sp != "" {
				committed, newHead, sErr := syncUncommittedSpecLocked(ctx, realRepo, wtDir, task.RunID, sp)
				if sErr != nil {
					repoMu.Unlock()
					return preparedWorkspace{}, sErr
				}
				if committed {
					specCommitted = true
					curHead = newHead
				}
			}
		}

		r.runDirsMu.Lock()
		if r.runDirs == nil {
			r.runDirs = make(map[int64]runDirEntry)
		}
		r.runDirs[task.RunID] = runDirEntry{
			path:       wtDir,
			basePath:   realRepo,
			mode:       "git_worktree",
			branchName: branch,
			lastUsed:   time.Now(),
		}
		r.runDirsMu.Unlock()

		// Spec 003 B3 / RFC 003 G1: readonly agent 在独立的临时 detached Worktree 运行，结束后无条件清理。
		if task.IsReadonly {
			roDir := filepath.Join(workRoot, fmt.Sprintf("run-%d-ro-%s-r%d-a%d-%d",
				task.RunID, sanitizePathToken(task.StepKey), maxInt32(task.Revision, 1), maxInt32(task.Attempt, 1), time.Now().UnixNano()))
			_ = os.RemoveAll(roDir)
			if out, wErr := runGitCombined(ctx, realRepo, "worktree", "add", "--detach", roDir, curHead); wErr != nil {
				repoMu.Unlock()
				return preparedWorkspace{}, fmt.Errorf("create readonly detached worktree failed: %s", sanitizeGitErrorText(out))
			}
			repoMu.Unlock()
			return preparedWorkspace{
				workDir:       roDir,
				realRepo:      realRepo,
				mode:          "git_worktree",
				branchName:    branch,
				headCommit:    curHead,
				specCommitted: specCommitted,
				cleanup: func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cleanCancel()
					repoMu.Lock()
					_, _ = runGitCombined(cleanCtx, realRepo, "worktree", "remove", "--force", roDir)
					_ = os.RemoveAll(roDir)
					_, _ = runGitCombined(cleanCtx, realRepo, "worktree", "prune")
					repoMu.Unlock()
				},
			}, nil
		}

		repoMu.Unlock()
		return preparedWorkspace{
			workDir:       wtDir,
			realRepo:      realRepo,
			mode:          "git_worktree",
			branchName:    branch,
			headCommit:    curHead,
			specCommitted: specCommitted,
		}, nil
	}

	// 2. 非 Git 模式（isolated_copy / in_place）
	workDir, err := r.prepareNonGitWorkspace(task.RunID, base, mode)
	if err != nil {
		return preparedWorkspace{}, err
	}
	if task.IsReadonly {
		roDir := filepath.Join(workRoot, fmt.Sprintf("run-%d-ro-%s-r%d-a%d-%d",
			task.RunID, sanitizePathToken(task.StepKey), maxInt32(task.Revision, 1), maxInt32(task.Attempt, 1), time.Now().UnixNano()))
		if err := copyDirClean(workDir, roDir); err != nil {
			return preparedWorkspace{}, fmt.Errorf("create readonly copy: %w", err)
		}
		return preparedWorkspace{
			workDir:  roDir,
			realRepo: workDir,
			mode:     mode,
			cleanup:  func() { _ = os.RemoveAll(roDir) },
		}, nil
	}
	return preparedWorkspace{
		workDir:  workDir,
		realRepo: base,
		mode:     mode,
	}, nil
}

func syncUncommittedSpecLocked(ctx context.Context, realRepo, wtDir string, runID int64, relSpecPath string) (bool, string, error) {
	cleanSP, err := utils.ValidateSafeMarkdownRelPath(relSpecPath)
	if err != nil {
		return false, "", fmt.Errorf("invalid spec_path %q: %w", relSpecPath, err)
	}
	if err := verifyNoSymlinkSegments(realRepo, cleanSP); err != nil {
		return false, "", fmt.Errorf("spec_path %q symlink rejected: %w", cleanSP, err)
	}
	srcPath := filepath.Join(realRepo, filepath.FromSlash(cleanSP))
	info, err := os.Lstat(srcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, "", nil
		}
		return false, "", fmt.Errorf("stat source spec %q: %w", cleanSP, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, "", fmt.Errorf("spec_path %q must be a regular file (not symlink)", cleanSP)
	}
	srcBytes, err := os.ReadFile(srcPath)
	if err != nil {
		return false, "", fmt.Errorf("read source spec %q: %w", cleanSP, err)
	}

	dstPath, _, pErr := resolveSafeWorkPath(wtDir, cleanSP, true)
	if pErr != nil {
		return false, "", fmt.Errorf("resolve worktree spec %q: %w", cleanSP, pErr)
	}
	if existingBytes, rErr := os.ReadFile(dstPath); rErr == nil && bytes.Equal(existingBytes, srcBytes) {
		return false, "", nil
	}

	if mkErr := os.MkdirAll(filepath.Dir(dstPath), 0o755); mkErr != nil {
		return false, "", fmt.Errorf("mkdir worktree spec dir: %w", mkErr)
	}
	if wErr := os.WriteFile(dstPath, srcBytes, 0o644); wErr != nil {
		return false, "", fmt.Errorf("copy spec into worktree: %w", wErr)
	}
	if out, aErr := runGitCombined(ctx, wtDir, "add", "--", cleanSP); aErr != nil {
		return false, "", fmt.Errorf("git add spec %q failed: %s", cleanSP, sanitizeGitErrorText(out))
	}
	if _, qErr := runGitCommand(ctx, wtDir, "diff", "--cached", "--quiet"); qErr == nil {
		return false, "", nil
	}
	commitMsg := fmt.Sprintf("forgeflow(run-%d): include spec %s", runID, cleanSP)
	if out, cErr := runGitCombined(ctx, wtDir,
		"-c", "user.name=forgeflow",
		"-c", "user.email=forgeflow@local",
		"commit", "-m", commitMsg,
	); cErr != nil {
		return false, "", fmt.Errorf("git commit initial spec failed: %s", sanitizeGitErrorText(out))
	}
	headOut, hErr := runGitCommand(ctx, wtDir, "rev-parse", "HEAD")
	if hErr != nil {
		return false, "", fmt.Errorf("read HEAD after spec commit: %w", hErr)
	}
	return true, strings.TrimSpace(headOut), nil
}

func (r *Runner) prepareNonGitWorkspace(runID int64, basePath, mode string) (string, error) {
	r.runDirsMu.Lock()
	if r.runDirs == nil {
		r.runDirs = make(map[int64]runDirEntry)
	}
	if existing, ok := r.runDirs[runID]; ok {
		existing.lastUsed = time.Now()
		r.runDirs[runID] = existing
		r.runDirsMu.Unlock()
		return existing.path, nil
	}
	r.runDirsMu.Unlock()

	workRoot := r.ensureWorkRoot()
	var target string
	switch {
	case basePath == "":
		target = filepath.Join(workRoot, fmt.Sprintf("run-%d", runID))
		if err := os.MkdirAll(target, 0o750); err != nil {
			return "", err
		}
	case mode == "in_place":
		if err := os.MkdirAll(basePath, 0o750); err != nil {
			return "", err
		}
		target = basePath
	default: // isolated_copy
		target = filepath.Join(workRoot, fmt.Sprintf("run-%d-copy", runID))
		if _, err := os.Stat(basePath); err == nil {
			if err := copyDirClean(basePath, target); err != nil {
				return "", err
			}
		} else {
			_ = os.RemoveAll(target)
			if err := os.MkdirAll(target, 0o750); err != nil {
				return "", err
			}
		}
	}

	r.runDirsMu.Lock()
	r.runDirs[runID] = runDirEntry{
		path:     target,
		basePath: basePath,
		mode:     mode,
		lastUsed: time.Now(),
	}
	r.runDirsMu.Unlock()
	return target, nil
}

func (r *Runner) runCommandTask(ctx context.Context, workDir string, task *TaskPayload) TaskCompletion {
	return r.runCommandTaskWithGit(ctx, preparedWorkspace{workDir: workDir, mode: "isolated_copy"}, task)
}

func (r *Runner) runCommandTaskWithGit(ctx context.Context, prep preparedWorkspace, task *TaskPayload) TaskCompletion {
	beforeSnap := snapshotDirHashes(prep.workDir)

	cmd := exec.Command("sh", "-c", task.Cmd)
	cmd.Dir = prep.workDir
	env := sanitizeChildEnv(os.Environ())
	for k, v := range task.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env

	stdoutStr, stderrStr, code, timedOut, cancelled, err := runCmdWithProcessGroup(ctx, cmd)
	if cancelled {
		if prep.mode == "git_worktree" && prep.headCommit != "" {
			r.discardUncommittedWorktree(prep)
		}
		return TaskCompletion{Status: "cancelled", Stdout: stdoutStr, Stderr: stderrStr}
	}
	if timedOut {
		if prep.mode == "git_worktree" && prep.headCommit != "" {
			r.discardUncommittedWorktree(prep)
		}
		return TaskCompletion{
			Status:       "failed",
			Stdout:       stdoutStr,
			Stderr:       stderrStr,
			ErrorMessage: "command execution timed out",
		}
	}
	if err != nil {
		if prep.mode == "git_worktree" && prep.headCommit != "" {
			r.discardUncommittedWorktree(prep)
		}
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &code,
			Stdout:       stdoutStr,
			Stderr:       stderrStr,
			ErrorMessage: fmt.Sprintf("command exited with code %d: %v", code, err),
		}
	}

	artifacts := collectOutputFileArtifacts(prep.workDir, task.OutputFiles, task.OutputFile)
	afterSnap := snapshotDirHashes(prep.workDir)
	changed := diffSnapshots(beforeSnap, afterSnap)

	comp := TaskCompletion{
		Status:         "succeeded",
		ExitCode:       &code,
		Stdout:         stdoutStr,
		Stderr:         stderrStr,
		OutputText:     stdoutStr,
		ChangedFiles:   changed,
		StepBaseCommit: prep.headCommit,
		HeadCommit:     prep.headCommit,
		Artifacts:      artifacts,
	}

	if prep.mode == "git_worktree" && len(changed) > 0 {
		if r.isCancelledBeforeCommit(ctx, task) {
			r.discardUncommittedWorktree(prep)
			return TaskCompletion{Status: "cancelled", Stdout: stdoutStr, Stderr: stderrStr}
		}
		commitSHA, diffStat, diffPatch, cErr := r.commitAuditedPaths(ctx, prep, task, changed)
		if cErr != nil {
			r.discardUncommittedWorktree(prep)
			comp.Status = "failed"
			comp.ErrorMessage = fmt.Sprintf("git commit step changes failed: %v", cErr)
			return comp
		}
		if commitSHA != "" {
			comp.CommitSHA = commitSHA
			comp.HeadCommit = commitSHA
			comp.DiffStat = diffStat
			comp.DiffPatch = diffPatch
		}
	}
	return comp
}

func (r *Runner) isCancelledBeforeCommit(ctx context.Context, task *TaskPayload) bool {
	if ctx.Err() != nil {
		return true
	}
	if r.ServerURL == "" || task.ID <= 0 {
		return false
	}
	checkCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := r.getTaskStatus(checkCtx, task.ID, task.LeaseID)
	return err == nil && st == "cancelled"
}

func (r *Runner) discardUncommittedWorktree(prep preparedWorkspace) {
	if prep.mode != "git_worktree" || prep.workDir == "" || prep.headCommit == "" {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if prep.realRepo != "" {
		mu := r.repoLock(prep.realRepo)
		mu.Lock()
		defer mu.Unlock()
	}
	_, _ = runGitCombined(cleanCtx, prep.workDir, "reset", "--hard", prep.headCommit)
	_, _ = runGitCombined(cleanCtx, prep.workDir, "clean", "-fd")
}

// commitAuditedPaths 严禁使用 git add -A，仅精准执行 git add -- <audited paths> 并提交（RFC 003 G3 / Spec 002 I3）。
func (r *Runner) commitAuditedPaths(ctx context.Context, prep preparedWorkspace, task *TaskPayload, auditedPaths []string) (string, string, string, error) {
	cleanPaths := make([]string, 0, len(auditedPaths))
	for _, p := range auditedPaths {
		cp, err := validateSafeRelPath(p)
		if err != nil {
			continue
		}
		if isInjectedOverlayPath(cp) {
			continue
		}
		cleanPaths = append(cleanPaths, cp)
	}
	if len(cleanPaths) == 0 {
		return "", "", "", nil
	}

	repoMu := r.repoLock(prep.realRepo)
	repoMu.Lock()
	defer repoMu.Unlock()

	addArgs := append([]string{"add", "--"}, cleanPaths...)
	if out, err := runGitCombined(ctx, prep.workDir, addArgs...); err != nil {
		return "", "", "", fmt.Errorf("git add -- failed: %s", sanitizeGitErrorText(out))
	}
	if _, qErr := runGitCommand(ctx, prep.workDir, "diff", "--cached", "--quiet"); qErr == nil {
		return "", "", "", nil
	}
	msg := fmt.Sprintf("forgeflow(run-%d): %s (r%d a%d)", task.RunID, task.StepKey, maxInt32(task.Revision, 1), maxInt32(task.Attempt, 1))
	if out, err := runGitCombined(ctx, prep.workDir,
		"-c", "user.name=forgeflow",
		"-c", "user.email=forgeflow@local",
		"commit", "-m", msg,
	); err != nil {
		return "", "", "", fmt.Errorf("git commit failed: %s", sanitizeGitErrorText(out))
	}
	headOut, err := runGitCommand(ctx, prep.workDir, "rev-parse", "HEAD")
	if err != nil {
		return "", "", "", fmt.Errorf("read HEAD after commit: %w", err)
	}
	newHead := strings.TrimSpace(headOut)

	diffBase := strings.TrimSpace(task.BaseCommit)
	if diffBase == "" {
		diffBase = prep.headCommit
	}
	diffStat, _ := runGitCommand(ctx, prep.workDir, "diff", "--stat", diffBase+".."+newHead)
	diffPatch := ""
	if pb, pErr := runGitRawBytes(ctx, prep.workDir, "diff", diffBase+".."+newHead); pErr == nil {
		if len(pb) > maxSummaryDiffBytes {
			diffPatch = string(pb[:maxSummaryDiffBytes])
		} else {
			diffPatch = string(pb)
		}
	}
	return newHead, diffStat, diffPatch, nil
}

func isInjectedOverlayPath(rel string) bool {
	lower := strings.ToLower(rel)
	return lower == "agents.md" ||
		strings.HasPrefix(lower, ".claude/skills/") ||
		strings.HasPrefix(lower, ".agents/skills/")
}

type (
	logFlushCtxKey  struct{}
	eventEmitCtxKey struct{}
)

// syncStreamBuf 是线程安全的有界流缓冲区：总保留内存上限 8 MiB，超限后丢弃后续字节并追加一次截断标记（RFC 003 G6）。
type syncStreamBuf struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	flushed   int
	truncated bool
}

func (b *syncStreamBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	origLen := len(p)
	if b.truncated {
		return origLen, nil
	}
	remain := maxStreamBufBytes - b.buf.Len()
	if remain <= 0 {
		b.truncated = true
		_, _ = b.buf.WriteString(truncatedStreamLabel)
		return origLen, nil
	}
	if len(p) <= remain {
		_, _ = b.buf.Write(p)
		return origLen, nil
	}
	_, _ = b.buf.Write(p[:remain])
	_, _ = b.buf.WriteString(truncatedStreamLabel)
	b.truncated = true
	return origLen, nil
}

func (b *syncStreamBuf) DrainUnflushed() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw := b.buf.Bytes()
	if len(raw) <= b.flushed {
		return ""
	}
	delta := string(raw[b.flushed:])
	b.flushed = len(raw)
	return delta
}

func (b *syncStreamBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func runCmdWithProcessGroup(ctx context.Context, cmd *exec.Cmd) (stdout, stderr string, exitCode int32, timedOut, cancelled bool, err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var outBuf, errBuf syncStreamBuf
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if startErr := cmd.Start(); startErr != nil {
		return "", startErr.Error(), 1, false, false, startErr
	}

	var flushStop chan struct{}
	var flushWG sync.WaitGroup
	if flusher, ok := ctx.Value(logFlushCtxKey{}).(func(string, string)); ok && flusher != nil {
		flushStop = make(chan struct{})
		flushWG.Add(1)
		go func() {
			defer flushWG.Done()
			ticker := time.NewTicker(1500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-flushStop:
					return
				case <-ticker.C:
					outChunk := outBuf.DrainUnflushed()
					errChunk := errBuf.DrainUnflushed()
					if outChunk != "" || errChunk != "" {
						flusher(outChunk, errChunk)
					}
				}
			}
		}()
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

	if flushStop != nil {
		close(flushStop)
		flushWG.Wait()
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

// OverlayState 记录本次任务按次注入到工作区的精确目录与文件变更，供任务结束后无损清理还原（Spec 003 I4 / B6）。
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
			return st, lErr
		}
	}
	return st, nil
}

// Cleanup 幂等清理所有本次注入新建的文件/空目录并还原被覆盖的原始文件。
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

// runCLIAgentTaskWithGit 严格遵循 RFC 003 G3 / Spec 003 I4 执行顺序：
// inject overlay -> capture baseline & .git metadata -> run CLI (with fallback within budget, stop on timeout) -> cleanup overlay -> audit & rollback on violation -> commit fence -> precise git add -- && commit。
func (r *Runner) runCLIAgentTaskWithGit(ctx context.Context, prep preparedWorkspace, task *TaskPayload) TaskCompletion {
	prof := task.AgentProfile
	if prof == nil {
		return TaskCompletion{Status: "failed", ErrorMessage: "missing materialized agent profile"}
	}
	workDir := prep.workDir

	emitEvent := func(evType string, payload map[string]any) {
		if fn, ok := ctx.Value(eventEmitCtxKey{}).(func(string, map[string]any)); ok && fn != nil {
			fn(evType, payload)
		}
	}

	// 1. 拼装输入文件上下文与完整提示词（缺失 input_file 立即显式失败，Spec 003 E3）。
	prompt, pErr := buildCLITaskPrompt(workDir, task)
	if pErr != nil {
		return TaskCompletion{Status: "failed", ErrorMessage: pErr.Error()}
	}
	sysPrompt := strings.TrimSpace(prof.SystemPrompt)

	// 2. 注入前备份工作区基线与 .git 元数据基线（RFC 003 G3 / Spec 003 I4）。
	overlay, err := InjectAgentOverlay(workDir, prof)
	defer overlay.Cleanup()
	if err != nil {
		return TaskCompletion{Status: "failed", ErrorMessage: fmt.Sprintf("inject agent overlay: %v", err)}
	}

	// 在清理 overlay 后对比的基线应基于注入前的真实文件，所以先记录 overlay 覆盖路径集合，
	// 并在注入后仅对非 overlay 路径做快照（overlay 清理后即精确恢复）。
	beforeSnap := snapshotDirHashesExcludingOverlay(workDir, overlay)
	beforeGitMeta := snapshotGitMetadata(ctx, workDir, prep.branchName)
	gitCfgPath, gitCfgOrig := backupCommonGitConfig(ctx, workDir)

	// 3. 按主 CLI + FallbackCLIs 顺序在剩余 timeout_sec 预算内尝试；若主 CLI 超时直接失败绝不叠加超时（Spec 003 B5 / E4）。
	candidates := make([]string, 0, 1+len(task.FallbackCLIs))
	seenCLI := make(map[string]bool)
	for _, ct := range append([]string{prof.CLIType}, task.FallbackCLIs...) {
		trimmed := strings.TrimSpace(ct)
		if trimmed == "" || seenCLI[trimmed] {
			continue
		}
		seenCLI[trimmed] = true
		candidates = append(candidates, trimmed)
	}

	var stdout, stderr string
	var exitCode int32
	var timedOut, cancelled bool
	var runErr error
	usedCLI := prof.CLIType

	emitEvent("status", map[string]any{"phase": "started", "cli_type": prof.CLIType, "permission_mode": prof.PermissionMode})

	for idx, candCLI := range candidates {
		if ctx.Err() != nil {
			if ctx.Err() == context.DeadlineExceeded {
				timedOut = true
			} else {
				cancelled = true
			}
			break
		}
		binPath := r.resolveCLIBinary(ctx, candCLI)
		if binPath == "" {
			runErr = fmt.Errorf("CLI runtime %q not found on worker", candCLI)
			exitCode = 1
			if idx < len(candidates)-1 {
				emitEvent("status", map[string]any{"phase": "fallback", "from": candCLI, "reason": "binary not found"})
			}
			continue
		}
		usedCLI = candCLI
		candProf := *prof
		candProf.CLIType = candCLI

		stdout, stderr, exitCode, timedOut, cancelled, runErr = invokeCLI(ctx, workDir, binPath, "", &candProf, sysPrompt, prompt)
		if cancelled || timedOut || runErr == nil || idx == len(candidates)-1 {
			break
		}
		emitEvent("status", map[string]any{"phase": "fallback", "from": candCLI, "exit_code": exitCode})
	}

	// 4. 先无痕清理 overlay，再做退出状态、事件提取与安全审计。
	overlay.Cleanup()

	if cancelled {
		r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
		return TaskCompletion{Status: "cancelled", Stdout: stdout, Stderr: stderr}
	}
	if timedOut {
		r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
		return TaskCompletion{
			Status:       "failed",
			Stdout:       stdout,
			Stderr:       stderr,
			ErrorMessage: "CLI execution timed out",
		}
	}
	if runErr != nil {
		r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &exitCode,
			Stdout:       stdout,
			Stderr:       stderr,
			ErrorMessage: fmt.Sprintf("CLI %s exited %d: %v", usedCLI, exitCode, runErr),
		}
	}

	// 5. 解析结构化 CLI 事件（thinking / tool_call / tool_result）并提取干净的最终文本输出（Spec 003 B7）。
	outputText, parsedEvents := parseStructuredCLIEvents(stdout)
	for _, ev := range parsedEvents {
		emitEvent(ev.EventType, ev.Payload)
	}

	// 6. 校验 .git/ 元数据完整性、符号链接逃逸与权限边界（Spec 003 I2/B3/B4/E3）。
	afterGitMeta := snapshotGitMetadata(ctx, workDir, prep.branchName)
	if gitDiffs := gitMetadataChanged(beforeGitMeta, afterGitMeta); len(gitDiffs) > 0 {
		r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &exitCode,
			Stdout:       stdout,
			Stderr:       stderr,
			ErrorMessage: fmt.Sprintf("agent tampered with .git metadata (%v); changes reverted", gitDiffs),
		}
	}

	if badSym := findSymlinkViolations(workDir); len(badSym) > 0 {
		r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &exitCode,
			Stdout:       stdout,
			Stderr:       stderr,
			ErrorMessage: fmt.Sprintf("agent created forbidden symlinks (%v); changes reverted", badSym),
		}
	}

	afterSnap := snapshotDirHashesExcludingOverlay(workDir, nil)
	changed := diffSnapshots(beforeSnap, afterSnap)

	if prof.PermissionMode == "readonly" && len(changed) > 0 {
		r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
		return TaskCompletion{
			Status:       "failed",
			ExitCode:     &exitCode,
			Stdout:       stdout,
			Stderr:       stderr,
			ChangedFiles: changed,
			ErrorMessage: fmt.Sprintf("readonly agent modified workspace files: %v", changed),
		}
	}

	if prof.PermissionMode == "write_paths" {
		if len(task.WritePaths) == 0 {
			r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
			return TaskCompletion{
				Status:       "failed",
				ExitCode:     &exitCode,
				Stdout:       stdout,
				Stderr:       stderr,
				ErrorMessage: "write_paths mode requires non-empty write_paths rules",
			}
		}
		var violated []string
		for _, f := range changed {
			if !utils.MatchWritePaths(f, task.WritePaths, utils.IsCaseInsensitiveFS()) {
				violated = append(violated, f)
			}
		}
		if len(violated) > 0 {
			r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
			return TaskCompletion{
				Status:       "failed",
				ExitCode:     &exitCode,
				Stdout:       stdout,
				Stderr:       stderr,
				ChangedFiles: changed,
				ErrorMessage: fmt.Sprintf("modified files %v violate write_paths rules %v; changes reverted", violated, task.WritePaths),
			}
		}
	}

	// 7. 收集或生成 output_file 归档产物（readonly 绝不写仓库磁盘，直接上传内存结果；write_paths 先验证命中规则）。
	artifacts := collectOutputFileArtifacts(workDir, task.OutputFiles, task.OutputFile)
	if strings.TrimSpace(task.OutputFile) != "" && len(artifacts) == 0 && strings.TrimSpace(outputText) != "" {
		outTarget, cleanOut, oErr := resolveSafeWorkPath(workDir, task.OutputFile, true)
		if oErr != nil {
			r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
			return TaskCompletion{
				Status:       "failed",
				ExitCode:     &exitCode,
				Stdout:       stdout,
				Stderr:       stderr,
				ErrorMessage: fmt.Sprintf("invalid output_file %q: %v", task.OutputFile, oErr),
			}
		}
		if prof.PermissionMode != "readonly" {
			if prof.PermissionMode == "write_paths" && !utils.MatchWritePaths(cleanOut, task.WritePaths, utils.IsCaseInsensitiveFS()) {
				r.revertWorkDirViolation(prep, workDir, beforeSnap, gitCfgPath, gitCfgOrig)
				return TaskCompletion{
					Status:       "failed",
					ExitCode:     &exitCode,
					Stdout:       stdout,
					Stderr:       stderr,
					ErrorMessage: fmt.Sprintf("output_file %q violates write_paths rules", cleanOut),
				}
			}
			if mkErr := os.MkdirAll(filepath.Dir(outTarget), 0o750); mkErr != nil {
				return TaskCompletion{Status: "failed", ExitCode: &exitCode, Stdout: stdout, Stderr: stderr, ErrorMessage: mkErr.Error()}
			}
			if wErr := os.WriteFile(outTarget, []byte(outputText), 0o600); wErr != nil {
				return TaskCompletion{Status: "failed", ExitCode: &exitCode, Stdout: stdout, Stderr: stderr, ErrorMessage: wErr.Error()}
			}
			if !containsString(changed, cleanOut) {
				changed = append(changed, cleanOut)
				sort.Strings(changed)
			}
		}
		artifacts = append(artifacts, ArtifactUpload{Path: cleanOut, Content: outputText})
	}

	if len(changed) > 0 {
		emitEvent("file_change", map[string]any{"files": changed})
	}

	comp := TaskCompletion{
		Status:         "succeeded",
		ExitCode:       &exitCode,
		Stdout:         stdout,
		Stderr:         stderr,
		OutputText:     outputText,
		ChangedFiles:   changed,
		StepBaseCommit: prep.headCommit,
		HeadCommit:     prep.headCommit,
		Artifacts:      artifacts,
	}

	// 8. 可写步骤在 git_worktree 模式下过 commit fence 后执行精准 git add -- <audited paths> && git commit（RFC 003 G3 / G4）。
	if prep.mode == "git_worktree" && prof.PermissionMode != "readonly" && len(changed) > 0 {
		if r.isCancelledBeforeCommit(ctx, task) {
			r.discardUncommittedWorktree(prep)
			return TaskCompletion{Status: "cancelled", Stdout: stdout, Stderr: stderr}
		}
		commitSHA, diffStat, diffPatch, cErr := r.commitAuditedPaths(ctx, prep, task, changed)
		if cErr != nil {
			r.discardUncommittedWorktree(prep)
			comp.Status = "failed"
			comp.ErrorMessage = fmt.Sprintf("git commit failed: %v", cErr)
			return comp
		}
		if commitSHA != "" {
			comp.CommitSHA = commitSHA
			comp.HeadCommit = commitSHA
			comp.DiffStat = diffStat
			comp.DiffPatch = diffPatch
		}
	}

	emitEvent("status", map[string]any{"phase": "succeeded", "commit_sha": comp.CommitSHA})
	return comp
}

func (r *Runner) revertWorkDirViolation(prep preparedWorkspace, workDir string, beforeSnap map[string]string, gitCfgPath string, gitCfgOrig []byte) {
	if gitCfgPath != "" && gitCfgOrig != nil {
		_ = os.WriteFile(gitCfgPath, gitCfgOrig, 0o644)
	}
	if prep.mode == "git_worktree" && prep.headCommit != "" {
		r.discardUncommittedWorktree(prep)
		return
	}
	// 非 Git 模式下至少删除本次新创建的越界文件，防止污染后续步骤。
	afterSnap := snapshotDirHashes(workDir)
	for rel := range afterSnap {
		if _, existed := beforeSnap[rel]; !existed {
			_ = os.Remove(filepath.Join(workDir, filepath.FromSlash(rel)))
		}
	}
}

type parsedCLIEvent struct {
	EventType string
	Payload   map[string]any
}

// parseStructuredCLIEvents 解析 claude/codex JSONL 事件流并抽取最终干净输出文本；非事件 JSON 或纯文本原样保留（Spec 003 B7）。
func parseStructuredCLIEvents(rawOut string) (string, []parsedCLIEvent) {
	trimmed := strings.TrimSpace(rawOut)
	if trimmed == "" {
		return rawOut, nil
	}
	var events []parsedCLIEvent
	var textParts []string
	sawEventEnvelope := false

	for _, rawLine := range strings.Split(trimmed, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil || obj == nil {
			continue
		}
		evType, _ := obj["type"].(string)
		switch evType {
		case "assistant":
			sawEventEnvelope = true
			if msg, ok := obj["message"].(map[string]any); ok {
				if blocks, ok := msg["content"].([]any); ok {
					for _, blk := range blocks {
						bMap, ok := blk.(map[string]any)
						if !ok {
							continue
						}
						bType, _ := bMap["type"].(string)
						switch bType {
						case "thinking":
							if t, _ := bMap["thinking"].(string); strings.TrimSpace(t) != "" {
								events = append(events, parsedCLIEvent{
									EventType: "thinking",
									Payload:   map[string]any{"text": t},
								})
							}
						case "tool_use":
							name, _ := bMap["name"].(string)
							events = append(events, parsedCLIEvent{
								EventType: "tool_call",
								Payload:   map[string]any{"name": name, "input": bMap["input"]},
							})
						case "tool_result":
							events = append(events, parsedCLIEvent{
								EventType: "tool_result",
								Payload:   map[string]any{"tool_use_id": bMap["tool_use_id"], "content": bMap["content"]},
							})
						case "text":
							if txt, _ := bMap["text"].(string); txt != "" {
								textParts = append(textParts, txt)
							}
						}
					}
				}
			}
		case "result":
			sawEventEnvelope = true
			if resTxt, _ := obj["result"].(string); resTxt != "" && len(textParts) == 0 {
				textParts = append(textParts, resTxt)
			}
		case "item.completed":
			sawEventEnvelope = true
			if item, ok := obj["item"].(map[string]any); ok {
				iType, _ := item["type"].(string)
				switch iType {
				case "reasoning":
					if t, _ := item["text"].(string); strings.TrimSpace(t) != "" {
						events = append(events, parsedCLIEvent{EventType: "thinking", Payload: map[string]any{"text": t}})
					}
				case "command_execution", "mcp_tool_call":
					events = append(events, parsedCLIEvent{EventType: "tool_call", Payload: item})
				case "agent_message":
					if t, _ := item["text"].(string); t != "" {
						textParts = append(textParts, t)
					}
				}
			}
		}
	}

	if sawEventEnvelope && len(textParts) > 0 {
		return strings.Join(textParts, "\n"), events
	}
	return rawOut, events
}

func (r *Runner) resolveCLIBinary(ctx context.Context, cliType string) string {
	runtimes := discovery.Discover(ctx)
	for _, rt := range runtimes {
		if rt.CLIType == cliType && rt.Available {
			return rt.BinaryPath
		}
	}
	if p, err := exec.LookPath(cliType); err == nil {
		return p
	}
	return ""
}

func invokeCLI(
	ctx context.Context,
	workDir, binPath, customCmd string,
	prof *AgentProfile,
	sysPrompt, prompt string,
) (string, string, int32, bool, bool, error) {
	var cmd *exec.Cmd
	switch {
	case customCmd != "":
		cmd = exec.Command("sh", "-c", customCmd)
		cmd.Stdin = strings.NewReader(prompt)
	case prof.CLIType == "claude":
		args := []string{"-p", prompt}
		if sysPrompt != "" {
			args = append(args, "--append-system-prompt", sysPrompt)
		}
		switch prof.PermissionMode {
		case "full_auto":
			args = append(args, "--dangerously-skip-permissions")
		case "readonly":
			args = append(args, "--permission-mode", "plan")
		}
		args = append(args, prof.ExtraArgs...)
		cmd = exec.Command(binPath, args...)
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
		cmd = exec.Command(binPath, args...)
	case prof.CLIType == "opencode":
		combined := prompt
		if sysPrompt != "" {
			combined = sysPrompt + "\n\n" + prompt
		}
		args := append([]string{"run", combined}, prof.ExtraArgs...)
		cmd = exec.Command(binPath, args...)
	default: // gemini
		combined := prompt
		if sysPrompt != "" {
			combined = sysPrompt + "\n\n" + prompt
		}
		args := append([]string{"-p", combined}, prof.ExtraArgs...)
		cmd = exec.Command(binPath, args...)
	}

	cmd.Dir = workDir
	cmd.Env = sanitizeChildEnv(os.Environ())
	return runCmdWithProcessGroup(ctx, cmd)
}

func buildCLITaskPrompt(workDir string, task *TaskPayload) (string, error) {
	var b strings.Builder
	if strings.TrimSpace(task.Prompt) != "" {
		b.WriteString(strings.TrimSpace(task.Prompt))
	} else {
		b.WriteString("请按照工作区中的 AGENTS.md 与 Skills 规范完成本次任务。")
	}
	for _, rel := range task.InputFiles {
		clean, err := validateSafeRelPath(rel)
		if err != nil {
			return "", fmt.Errorf("invalid input_file path %q: %w", rel, err)
		}
		// 优先读取 Run 上游已归档的 InlineInputFiles（不把归档产物写入可写 git worktree）。
		if inlineContent, ok := task.InlineInputFiles[clean]; ok {
			fmt.Fprintf(&b, "\n\n--- Input File: %s ---\n%s\n", clean, inlineContent)
			continue
		}
		full, _, err := resolveSafeWorkPath(workDir, clean, false)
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

// uploadLogsChunked 将任意大小的 stdout/stderr 按单批最大 512 KiB 切分上传，避免触发 413 丢日志（RFC 003 G6）。
func (r *Runner) uploadLogsChunked(ctx context.Context, taskID int64, stdout, stderr string) error {
	for stdout != "" || stderr != "" {
		budget := maxLogChunkBytes
		outPart := stdout
		if len(outPart) > budget {
			outPart = stdout[:budget]
		}
		stdout = stdout[len(outPart):]
		budget -= len(outPart)

		errPart := ""
		if budget > 0 && stderr != "" {
			errPart = stderr
			if len(errPart) > budget {
				errPart = stderr[:budget]
			}
			stderr = stderr[len(errPart):]
		}
		if err := r.uploadLogs(ctx, taskID, outPart, errPart); err != nil {
			return err
		}
	}
	return nil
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
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("upload logs HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func (r *Runner) uploadEvents(ctx context.Context, taskID int64, events []StepEventUpload) error {
	if len(events) == 0 {
		return nil
	}
	url := fmt.Sprintf("%s/api/v1/workers/%d/tasks/%d/events", strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID)
	body, _ := json.Marshal(map[string]any{"events": events})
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
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("upload events HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func (r *Runner) getTaskStatus(ctx context.Context, taskID int64, leaseID string) (string, error) {
	url := fmt.Sprintf("%s/api/v1/workers/%d/tasks/%d/status", strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID)
	if strings.TrimSpace(leaseID) != "" {
		url += "?lease_id=" + strings.TrimSpace(leaseID)
	}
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
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "cancelled", nil
	}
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
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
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
	return snapshotDirHashesExcludingOverlay(root, nil)
}

func snapshotDirHashesExcludingOverlay(root string, overlay *OverlayState) map[string]string {
	excluded := make(map[string]bool)
	if overlay != nil {
		for _, rec := range overlay.Files {
			if rel, err := filepath.Rel(overlay.WorkDir, rec.Path); err == nil {
				excluded[filepath.ToSlash(rel)] = true
			}
		}
	}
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
		slashRel := filepath.ToSlash(rel)
		if slashRel == ".git" || excluded[slashRel] {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		out[slashRel] = hex.EncodeToString(sum[:])
		return nil
	})
	return out
}

func findSymlinkViolations(root string) []string {
	realRoot, err := resolveRealPathBestEffort(root)
	if err != nil {
		return nil
	}
	var bad []string
	_ = filepath.WalkDir(realRoot, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			resolved, sErr := filepath.EvalSymlinks(p)
			if sErr != nil || !isWithinWorkRoot(realRoot, resolved) {
				if rel, rErr := filepath.Rel(realRoot, p); rErr == nil {
					bad = append(bad, filepath.ToSlash(rel))
				}
			}
		}
		return nil
	})
	return bad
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
	for rel := range before {
		if _, exists := after[rel]; !exists && !seen[rel] {
			changed = append(changed, rel)
		}
	}
	sort.Strings(changed)
	return changed
}

func sanitizePathToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "step"
	}
	return b.String()
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func maxInt32(a, b int32) int32 {
	if a > b {
		return a
	}
	return b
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
