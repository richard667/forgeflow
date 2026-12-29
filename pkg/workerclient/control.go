package workerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/richard667/forgeflow/utils"
)

const (
	maxSpecReadBytes  = 16 << 20
	maxSpecWriteBytes = 2 << 20
)

// ControlTaskPayload 表示 Worker 从 control 通道领取的控制任务对象（Spec 002 B14 / Spec 007）。
type ControlTaskPayload struct {
	ID        int64           `json:"id"`
	WorkerID  int64           `json:"worker_id"`
	ProjectID *int64          `json:"project_id,omitempty"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	Status    string          `json:"status"`
	LeaseID   string          `json:"lease_id"`
}

// ControlTaskCompletion 表示上报给 Server 的控制任务终态载荷。
type ControlTaskCompletion struct {
	Status       string          `json:"status"`
	LeaseID      string          `json:"lease_id"`
	Result       json.RawMessage `json:"result,omitempty"`
	ErrorMessage string          `json:"error_message,omitempty"`
}

type controlErrorResult struct {
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
}

func (r *Runner) runControlPollWorker(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		task, err := r.pollControlOnce(ctx)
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
		r.executeAndReportControlTask(ctx, task)
	}
}

func (r *Runner) pollControlOnce(ctx context.Context) (*ControlTaskPayload, error) {
	url := fmt.Sprintf("%s/api/v1/workers/%d/poll", strings.TrimRight(r.ServerURL, "/"), r.WorkerID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(`{"channel":"control","timeout_sec":10}`)))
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
		return nil, fmt.Errorf("poll control HTTP %d: %s", resp.StatusCode, string(body))
	}
	var parsed struct {
		Data struct {
			ControlTask *ControlTaskPayload `json:"control_task"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	return parsed.Data.ControlTask, nil
}

func (r *Runner) executeAndReportControlTask(parentCtx context.Context, task *ControlTaskPayload) {
	execCtx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	// 独立后台协程每 25s 续租并检测取消，确保长耗时控制任务不因主执行阻塞导致租约过期。
	var leaseWG sync.WaitGroup
	leaseWG.Add(1)
	defer func() {
		cancel()
		leaseWG.Wait()
	}()
	go func() {
		defer leaseWG.Done()
		pollEvery := 25 * time.Second
		if task.Kind == "assistant_turn" {
			pollEvery = 1500 * time.Millisecond
		}
		ticker := time.NewTicker(pollEvery)
		defer ticker.Stop()
		for {
			select {
			case <-execCtx.Done():
				return
			case <-ticker.C:
				if cancelled, err := r.renewControlTaskLease(execCtx, task.ID, task.LeaseID); err == nil && cancelled {
					cancel()
					return
				}
			}
		}
	}()

	comp := r.ExecuteControlTask(execCtx, task)
	comp.LeaseID = task.LeaseID
	cancel()
	leaseWG.Wait()

	reportCtx, reportCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer reportCancel()
	if err := r.reportControlCompletion(reportCtx, task.ID, comp); err != nil {
		log.Printf("worker %d report control task %d completion failed: %v", r.WorkerID, task.ID, err)
	}
}

func (r *Runner) renewControlTaskLease(ctx context.Context, taskID int64, leaseID string) (bool, error) {
	url := fmt.Sprintf("%s/api/v1/workers/%d/control-tasks/%d/status?lease_id=%s",
		strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID, leaseID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+r.WorkerToken)
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return true, nil
	}
	raw, _ := io.ReadAll(resp.Body)
	var parsed struct {
		Data struct {
			Status    string `json:"status"`
			Cancelled bool   `json:"cancelled"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false, err
	}
	return parsed.Data.Cancelled || parsed.Data.Status == "cancelled", nil
}

func (r *Runner) reportControlCompletion(ctx context.Context, taskID int64, comp ControlTaskCompletion) error {
	url := fmt.Sprintf("%s/api/v1/workers/%d/control-tasks/%d/complete",
		strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID)
	body, _ := json.Marshal(comp)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*200) * time.Millisecond)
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
		lastErr = fmt.Errorf("control complete HTTP %d: %s", resp.StatusCode, string(raw))
		if resp.StatusCode < 500 {
			return lastErr
		}
	}
	return lastErr
}

// ExecuteControlTask 执行各类控制通道任务（文件系统 Spec 代理与 Git 交付闭环控制任务，Spec 002 B14 / Spec 007）。
func (r *Runner) ExecuteControlTask(ctx context.Context, task *ControlTaskPayload) ControlTaskCompletion {
	switch task.Kind {
	case "fs_resolve_repo":
		return r.handleFSResolveRepo(task.Payload)
	case "fs_list_specs":
		return r.handleFSListSpecs(task.Payload)
	case "fs_read_spec":
		return r.handleFSReadSpec(task.Payload)
	case "fs_write_spec":
		return r.handleFSWriteSpec(task.Payload)
	case "git_info":
		return r.handleGitInfo(ctx, task.Payload)
	case "git_resolve_base":
		return r.handleGitResolveBase(ctx, task.Payload)
	case "git_diff":
		return r.handleGitDiff(ctx, task.Payload)
	case "git_push":
		return r.handleGitPush(ctx, task.Payload)
	case "git_merge":
		return r.handleGitMerge(ctx, task.Payload)
	case "git_discard":
		return r.handleGitDiscard(ctx, task.Payload)
	case "worktree_reset":
		return r.handleWorktreeReset(ctx, task.Payload)
	case "assistant_turn":
		return r.handleAssistantTurn(ctx, task.ID, task.Payload)
	default:
		return controlFail("invalid_param", fmt.Sprintf("unsupported control task kind: %q", task.Kind))
	}
}

func controlSuccess(v any) ControlTaskCompletion {
	raw, _ := json.Marshal(v)
	return ControlTaskCompletion{
		Status: "succeeded",
		Result: json.RawMessage(raw),
	}
}

func controlFail(code, msg string) ControlTaskCompletion {
	raw, _ := json.Marshal(controlErrorResult{ErrorCode: code, Message: msg})
	return ControlTaskCompletion{
		Status:       "failed",
		Result:       json.RawMessage(raw),
		ErrorMessage: msg,
	}
}

func controlFailWithData(code, msg string, extra map[string]any) ControlTaskCompletion {
	obj := make(map[string]any, len(extra)+2)
	for k, v := range extra {
		obj[k] = v
	}
	obj["error_code"] = code
	obj["message"] = msg
	raw, _ := json.Marshal(obj)
	return ControlTaskCompletion{
		Status:       "failed",
		Result:       json.RawMessage(raw),
		ErrorMessage: msg,
	}
}

func (r *Runner) resolvedAllowedRoots() []string {
	out := make([]string, 0, len(r.AllowedRoots))
	for _, root := range r.AllowedRoots {
		cleaned, err := utils.ValidateCanonicalNonRootPOSIXDir(root)
		if err != nil {
			continue
		}
		if realPath, evalErr := filepath.EvalSymlinks(cleaned); evalErr == nil {
			if normReal, nErr := utils.ValidateCanonicalNonRootPOSIXDir(realPath); nErr == nil {
				out = append(out, normReal)
				continue
			}
		}
		out = append(out, cleaned)
	}
	return out
}

func (r *Runner) verifyRepoInAllowedRoots(rawRepoPath string) (string, error) {
	cleaned, err := utils.ValidateCanonicalNonRootPOSIXDir(rawRepoPath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(cleaned)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("repository directory %q does not exist or is not a directory", cleaned)
	}
	realPath, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve repository realpath: %w", err)
	}
	normReal, err := utils.ValidateCanonicalNonRootPOSIXDir(realPath)
	if err != nil {
		return "", fmt.Errorf("resolved repository path invalid: %w", err)
	}
	if !utils.IsPathWithinAnyRoot(normReal, r.resolvedAllowedRoots()) {
		return "", fmt.Errorf("repository path %q is outside worker allowed_roots", normReal)
	}
	return normReal, nil
}

func (r *Runner) handleFSResolveRepo(rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		RepoPath string `json:"repo_path"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid fs_resolve_repo payload")
	}
	cleaned, err := utils.ValidateCanonicalNonRootPOSIXDir(p.RepoPath)
	if err != nil {
		return controlSuccess(map[string]any{
			"normalized_repo_path": "",
			"in_allowed_roots":     false,
			"exists_dir":           false,
		})
	}
	info, err := os.Stat(cleaned)
	if err != nil || !info.IsDir() {
		return controlSuccess(map[string]any{
			"normalized_repo_path": "",
			"in_allowed_roots":     false,
			"exists_dir":           false,
		})
	}
	realPath, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return controlSuccess(map[string]any{
			"normalized_repo_path": "",
			"in_allowed_roots":     false,
			"exists_dir":           false,
		})
	}
	normReal, err := utils.ValidateCanonicalNonRootPOSIXDir(realPath)
	if err != nil {
		return controlSuccess(map[string]any{
			"normalized_repo_path": "",
			"in_allowed_roots":     false,
			"exists_dir":           false,
		})
	}
	inBounds := utils.IsPathWithinAnyRoot(normReal, r.resolvedAllowedRoots())
	return controlSuccess(map[string]any{
		"normalized_repo_path": normReal,
		"in_allowed_roots":     inBounds,
		"exists_dir":           true,
	})
}

func (r *Runner) handleFSListSpecs(rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		SpecDir            string `json:"spec_dir"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid fs_list_specs payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	specDir, err := utils.ValidateSafeRelativeDir(p.SpecDir)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	specRoot, exists, err := resolveSafeSubdir(realRepo, specDir, false)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	type specEntry struct {
		Path      string `json:"path"`
		SizeBytes int64  `json:"size_bytes"`
		UpdatedAt string `json:"updated_at"`
	}
	if !exists {
		return controlSuccess(map[string]any{"items": []specEntry{}})
	}

	items := make([]specEntry, 0)
	err = filepath.WalkDir(specRoot, func(curPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		// 跳过所有符号链接（包含逃逸与悬空软链），杜绝越界枚举（Spec 007 B4）
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, rErr := filepath.Rel(specRoot, curPath)
		if rErr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if !strings.HasSuffix(strings.ToLower(slashRel), ".md") {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		items = append(items, specEntry{
			Path:      slashRel,
			SizeBytes: info.Size(),
			UpdatedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
		return nil
	})
	if err != nil {
		return controlFail("internal", fmt.Sprintf("walk specs dir: %v", err))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return controlSuccess(map[string]any{"items": items})
}

func (r *Runner) handleFSReadSpec(rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		SpecDir            string `json:"spec_dir"`
		Path               string `json:"path"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid fs_read_spec payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	specDir, err := utils.ValidateSafeRelativeDir(p.SpecDir)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	relFile, err := utils.ValidateSafeMarkdownRelPath(p.Path)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}

	specRoot, exists, err := resolveSafeSubdir(realRepo, specDir, false)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	if !exists {
		return controlFail("not_found", "spec file not found")
	}

	// 逐段 Lstat 校验直至最终文件，严禁符号链接逃逸（Spec 007 I3 / B5）
	parentRel := filepath.Dir(filepath.FromSlash(relFile))
	targetDir := specRoot
	if parentRel != "." && parentRel != "" {
		var dirExists bool
		targetDir, dirExists, err = resolveSafeSubdir(specRoot, filepath.ToSlash(parentRel), false)
		if err != nil {
			return controlFail("invalid_param", err.Error())
		}
		if !dirExists {
			return controlFail("not_found", "spec file not found")
		}
	}
	targetFile := filepath.Join(targetDir, filepath.Base(filepath.FromSlash(relFile)))
	linfo, lerr := os.Lstat(targetFile)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return controlFail("not_found", "spec file not found")
		}
		return controlFail("invalid_param", fmt.Sprintf("stat spec file: %v", lerr))
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return controlFail("invalid_param", "symlink spec files are not permitted")
	}
	if linfo.IsDir() {
		return controlFail("invalid_param", "spec path points to a directory")
	}

	// 打开前 O_NOFOLLOW 防 TOCTOU 软链替换攻击
	fd, openErr := syscall.Open(targetFile, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if openErr != nil {
		if errors.Is(openErr, syscall.ENOENT) {
			return controlFail("not_found", "spec file not found")
		}
		if errors.Is(openErr, syscall.ELOOP) {
			return controlFail("invalid_param", "symlink escape detected while opening spec file")
		}
		return controlFail("invalid_param", fmt.Sprintf("open spec file: %v", openErr))
	}
	f := os.NewFile(uintptr(fd), targetFile)
	defer func() { _ = f.Close() }()

	st, stErr := f.Stat()
	if stErr != nil {
		return controlFail("internal", fmt.Sprintf("fstat spec file: %v", stErr))
	}
	if !st.Mode().IsRegular() {
		return controlFail("invalid_param", "spec path is not a regular file")
	}
	if st.Size() > maxSpecReadBytes {
		return controlFail("payload_too_large", "spec file exceeds 16 MiB limit")
	}
	data, rdErr := io.ReadAll(io.LimitReader(f, maxSpecReadBytes+1))
	if rdErr != nil {
		return controlFail("internal", fmt.Sprintf("read spec file: %v", rdErr))
	}
	if len(data) > maxSpecReadBytes {
		return controlFail("payload_too_large", "spec file exceeds 16 MiB limit")
	}
	return controlSuccess(map[string]any{
		"content": string(data),
		"bytes":   len(data),
	})
}

func (r *Runner) handleFSWriteSpec(rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		SpecDir            string `json:"spec_dir"`
		Path               string `json:"path"`
		Content            string `json:"content"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid fs_write_spec payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	specDir, err := utils.ValidateSafeRelativeDir(p.SpecDir)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	relFile, err := utils.ValidateSafeMarkdownRelPath(p.Path)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	if len(p.Content) > maxSpecWriteBytes {
		return controlFail("payload_too_large", "spec content exceeds 2 MiB limit")
	}

	specRoot, _, err := resolveSafeSubdir(realRepo, specDir, true)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	parentRel := filepath.Dir(filepath.FromSlash(relFile))
	targetDir := specRoot
	if parentRel != "." && parentRel != "" {
		targetDir, _, err = resolveSafeSubdir(specRoot, filepath.ToSlash(parentRel), true)
		if err != nil {
			return controlFail("invalid_param", err.Error())
		}
	}
	targetFile := filepath.Join(targetDir, filepath.Base(filepath.FromSlash(relFile)))
	if linfo, lerr := os.Lstat(targetFile); lerr == nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			return controlFail("invalid_param", "refusing to overwrite symlink spec target")
		}
		if linfo.IsDir() {
			return controlFail("invalid_param", "spec target path is a directory")
		}
	}

	// 临时文件 + fsync + 原子 rename 落盘（Spec 007 B6）
	tmpFile, err := os.CreateTemp(targetDir, ".ff-spec-*.tmp")
	if err != nil {
		return controlFail("internal", fmt.Sprintf("create temp spec file: %v", err))
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.WriteString(p.Content); err != nil {
		_ = tmpFile.Close()
		return controlFail("internal", fmt.Sprintf("write temp spec file: %v", err))
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return controlFail("internal", fmt.Sprintf("sync temp spec file: %v", err))
	}
	if err := tmpFile.Close(); err != nil {
		return controlFail("internal", fmt.Sprintf("close temp spec file: %v", err))
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return controlFail("internal", fmt.Sprintf("chmod temp spec file: %v", err))
	}
	if err := os.Rename(tmpPath, targetFile); err != nil {
		return controlFail("internal", fmt.Sprintf("atomic rename spec file: %v", err))
	}
	cleanupTmp = false

	return controlSuccess(map[string]any{
		"relative_path": specDir + "/" + relFile,
		"bytes_written": len(p.Content),
	})
}

func (r *Runner) handleGitInfo(ctx context.Context, rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid git_info payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}

	out, err := runGitCommand(ctx, realRepo, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		return controlSuccess(map[string]any{
			"is_git_repo":    false,
			"detached":       false,
			"current_branch": "",
			"branches":       []string{},
			"is_clean":       false,
			"head_commit":    "",
		})
	}

	branchOut, branchErr := runGitCommand(ctx, realRepo, "symbolic-ref", "--short", "-q", "HEAD")
	detached := branchErr != nil
	currentBranch := ""
	if !detached {
		currentBranch = strings.TrimSpace(branchOut)
	}

	branchesOut, _ := runGitCommand(ctx, realRepo, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	branches := make([]string, 0)
	for _, line := range strings.Split(branchesOut, "\n") {
		if b := strings.TrimSpace(line); b != "" {
			branches = append(branches, b)
		}
	}
	sort.Strings(branches)

	statusOut, statusErr := runGitCommand(ctx, realRepo, "status", "--porcelain")
	isClean := statusErr == nil && strings.TrimSpace(statusOut) == ""

	headOut, headErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "-q", "HEAD")
	headCommit := ""
	if headErr == nil {
		headCommit = strings.TrimSpace(headOut)
	}

	return controlSuccess(map[string]any{
		"is_git_repo":    true,
		"detached":       detached,
		"current_branch": currentBranch,
		"branches":       branches,
		"is_clean":       isClean,
		"head_commit":    headCommit,
	})
}

func runGitCommand(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = sanitizeChildEnv(os.Environ())
	out, err := cmd.Output()
	return string(out), err
}

// resolveSafeSubdir 逐段检查并可选创建 baseDir 下的相对子目录，严禁经过任何指向 baseDir 外的符号链接。
func resolveSafeSubdir(baseDir, relDir string, createMissing bool) (string, bool, error) {
	realBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return "", false, fmt.Errorf("resolve base dir: %w", err)
	}
	cur := realBase
	for _, seg := range strings.Split(relDir, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", false, fmt.Errorf("path traversal segment '..' forbidden")
		}
		next := filepath.Join(cur, seg)
		info, lerr := os.Lstat(next)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				if !createMissing {
					return "", false, nil
				}
				if mkErr := os.Mkdir(next, 0o755); mkErr != nil {
					return "", false, fmt.Errorf("mkdir %q: %w", seg, mkErr)
				}
				cur = next
				continue
			}
			return "", false, fmt.Errorf("stat %q: %w", seg, lerr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("symlink directory segment %q is forbidden", seg)
		}
		if !info.IsDir() {
			return "", false, fmt.Errorf("path segment %q is not a directory", seg)
		}
		cur = next
	}
	if !utils.IsPathWithinRoot(cur, realBase) {
		return "", false, fmt.Errorf("resolved directory escaped base boundary")
	}
	return cur, true, nil
}
