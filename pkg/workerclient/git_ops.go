package workerclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/richard667/forgeflow/utils"
)

const (
	maxLiveGitDiffBytes = 16 << 20
	maxSummaryDiffBytes = 2 << 20
)

var urlCredentialPattern = regexp.MustCompile(`(https?://)([^/@\s]+)@`)

func (r *Runner) repoLock(realRepo string) *sync.Mutex {
	r.repoLocksMu.Lock()
	defer r.repoLocksMu.Unlock()
	if r.repoLocks == nil {
		r.repoLocks = make(map[string]*sync.Mutex)
	}
	mu, ok := r.repoLocks[realRepo]
	if !ok {
		mu = &sync.Mutex{}
		r.repoLocks[realRepo] = mu
	}
	return mu
}

func (r *Runner) ensureWorkRoot() string {
	wr := strings.TrimSpace(r.WorkRoot)
	if wr == "" {
		wr = filepath.Join(os.TempDir(), "forgeflow-worker-runs")
	}
	_ = os.MkdirAll(wr, 0o755)
	return wr
}

func runGitCombined(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = sanitizeChildEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runGitRawBytes(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = sanitizeChildEnv(os.Environ())
	return cmd.Output()
}

func sanitizeGitErrorText(raw string) string {
	s := urlCredentialPattern.ReplaceAllString(raw, "${1}***@")
	s = strings.TrimSpace(s)
	if len(s) > 1024 {
		s = s[:1024] + "..."
	}
	return s
}

// handleGitResolveBase 校验目录为合法 Git 仓库并解析锁定 base_branch 的 base_commit，同时校验可选 spec_path 不为软链（Spec 002 B4/B14）。
func (r *Runner) handleGitResolveBase(ctx context.Context, rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		BaseBranch         string `json:"base_branch"`
		SpecPath           string `json:"spec_path"`
		SpecDir            string `json:"spec_dir"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid git_resolve_base payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	branch := strings.TrimSpace(p.BaseBranch)
	if branch == "" || utils.ValidateGitRefName(branch) != nil {
		return controlFail("invalid_param", fmt.Sprintf("invalid base_branch %q", p.BaseBranch))
	}

	out, err := runGitCommand(ctx, realRepo, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		return controlFail("invalid_param", fmt.Sprintf("directory %q is not a git repository", realRepo))
	}

	shaOut, err := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil || strings.TrimSpace(shaOut) == "" {
		return controlFail("invalid_param", fmt.Sprintf("base_branch %q does not exist in repository", branch))
	}
	baseCommit := strings.TrimSpace(shaOut)

	// 若提供 spec_path，逐段 Lstat 校验源目录中若存在该路径则绝非符号链接。
	if sp := strings.TrimSpace(p.SpecPath); sp != "" {
		cleanSP, spErr := utils.ValidateSafeMarkdownRelPath(sp)
		if spErr != nil {
			return controlFail("invalid_param", spErr.Error())
		}
		if err := verifyNoSymlinkSegments(realRepo, cleanSP); err != nil {
			return controlFail("invalid_param", fmt.Sprintf("invalid spec_path %q: %v", cleanSP, err))
		}
	}

	return controlSuccess(map[string]any{
		"is_git_repo": true,
		"base_commit": baseCommit,
	})
}

func verifyNoSymlinkSegments(rootDir, relPath string) error {
	cur := rootDir
	for _, seg := range strings.Split(relPath, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return fmt.Errorf("path traversal forbidden")
		}
		next := filepath.Join(cur, seg)
		info, err := os.Lstat(next)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink segment %q is forbidden", seg)
		}
		cur = next
	}
	return nil
}

// handleGitDiff 读取 base_commit..refs/heads/<branch_name> 实时 Diff（超 16 MiB 返回 payload_too_large 且保留 diff_stat，Spec 002 B15）。
func (r *Runner) handleGitDiff(ctx context.Context, rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		BranchName         string `json:"branch_name"`
		BaseCommit         string `json:"base_commit"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid git_diff payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	branch := strings.TrimSpace(p.BranchName)
	baseCommit := strings.TrimSpace(p.BaseCommit)
	if branch == "" || utils.ValidateGitRefName(branch) != nil {
		return controlFail("invalid_param", "invalid branch_name")
	}
	if baseCommit == "" || utils.ValidateGitRefName(baseCommit) != nil {
		return controlFail("invalid_param", "invalid base_commit")
	}

	headOut, hErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if hErr != nil {
		// 分支尚未创建（尚无任何可写或初始 spec 提交）时返回空 diff。
		return controlSuccess(map[string]any{
			"head_commit": baseCommit,
			"diff_stat":   "",
			"diff_patch":  "",
			"truncated":   false,
		})
	}
	headCommit := strings.TrimSpace(headOut)
	revRange := baseCommit + ".." + headCommit

	diffStat, _ := runGitCommand(ctx, realRepo, "diff", "--stat", revRange)
	patchBytes, pErr := runGitRawBytes(ctx, realRepo, "diff", revRange)
	if pErr != nil {
		return controlFail("bad_gateway", "git diff failed: "+sanitizeGitErrorText(pErr.Error()))
	}
	if len(patchBytes) > maxLiveGitDiffBytes {
		return controlFailWithData("payload_too_large", "git diff exceeds 16 MiB limit", map[string]any{
			"diff_stat": diffStat,
		})
	}
	return controlSuccess(map[string]any{
		"head_commit": headCommit,
		"diff_stat":   diffStat,
		"diff_patch":  string(patchBytes),
		"truncated":   false,
	})
}

// handleGitPush 将 Run 命名分支推送至远端仓库（force 时使用 --force-with-lease，脱敏错误消息，Spec 002 B15）。
func (r *Runner) handleGitPush(ctx context.Context, rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		BranchName         string `json:"branch_name"`
		Remote             string `json:"remote"`
		Force              bool   `json:"force"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid git_push payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	branch := strings.TrimSpace(p.BranchName)
	remote := strings.TrimSpace(p.Remote)
	if remote == "" {
		remote = "origin"
	}
	if branch == "" || utils.ValidateGitRefName(branch) != nil {
		return controlFail("invalid_param", "invalid branch_name")
	}
	if err := utils.ValidateGitRemoteName(remote); err != nil {
		return controlFail("invalid_param", err.Error())
	}

	if _, rErr := runGitCommand(ctx, realRepo, "remote", "get-url", "--", remote); rErr != nil {
		return controlFail("invalid_param", fmt.Sprintf("git remote %q does not exist", remote))
	}
	if _, bErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}"); bErr != nil {
		return controlFail("invalid_param", fmt.Sprintf("branch %q does not exist locally", branch))
	}

	args := []string{"push"}
	if p.Force {
		args = append(args, "--force-with-lease")
	}
	args = append(args, "--", remote, "refs/heads/"+branch+":refs/heads/"+branch)

	out, pushErr := runGitCombined(ctx, realRepo, args...)
	if pushErr != nil {
		return controlFail("bad_gateway", "git push failed: "+sanitizeGitErrorText(out+" "+pushErr.Error()))
	}
	return controlSuccess(map[string]any{
		"branch_name": branch,
		"remote":      remote,
	})
}

type worktreeEntry struct {
	path   string
	branch string // e.g. "refs/heads/main"
}

func listGitWorktrees(ctx context.Context, realRepo string) ([]worktreeEntry, error) {
	out, err := runGitCommand(ctx, realRepo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var entries []worktreeEntry
	var cur *worktreeEntry
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			if cur != nil {
				entries = append(entries, *cur)
				cur = nil
			}
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			if cur != nil {
				entries = append(entries, *cur)
			}
			wtPath := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			if resolved, rErr := resolveRealPathBestEffort(wtPath); rErr == nil {
				wtPath = resolved
			}
			cur = &worktreeEntry{path: wtPath}
		} else if cur != nil && strings.HasPrefix(line, "branch ") {
			cur.branch = strings.TrimSpace(strings.TrimPrefix(line, "branch "))
		}
	}
	if cur != nil {
		entries = append(entries, *cur)
	}
	return entries, nil
}

// handleGitMerge 通过 detached 临时集成 Worktree 执行安全 Merge，绝不污染或静默覆盖用户主工作区（RFC 003 G5 / Spec 002 B15）。
func (r *Runner) handleGitMerge(ctx context.Context, rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath        string `json:"normalized_repo_path"`
		RunID                     int64  `json:"run_id"`
		BranchName                string `json:"branch_name"`
		TargetBranch              string `json:"target_branch"`
		Strategy                  string `json:"strategy"`
		ReplaceIdenticalUntracked bool   `json:"replace_identical_untracked"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid git_merge payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	branch := strings.TrimSpace(p.BranchName)
	targetBranch := strings.TrimSpace(p.TargetBranch)
	strategy := strings.TrimSpace(p.Strategy)
	if strategy == "" {
		strategy = "merge"
	}
	if branch == "" || utils.ValidateGitRefName(branch) != nil || targetBranch == "" || utils.ValidateGitRefName(targetBranch) != nil {
		return controlFail("invalid_param", "invalid branch_name or target_branch")
	}
	if branch == targetBranch {
		return controlFail("invalid_param", "target_branch must not equal branch_name")
	}
	if strategy != "merge" && strategy != "ff_only" {
		return controlFail("invalid_param", fmt.Sprintf("invalid merge strategy %q", strategy))
	}

	targetRef := "refs/heads/" + targetBranch
	workRoot := r.ensureWorkRoot()
	tmpDir := filepath.Join(workRoot, fmt.Sprintf("merge-tmp-run-%d-%d", p.RunID, time.Now().UnixNano()))

	repoMu := r.repoLock(realRepo)
	repoMu.Lock()
	oldTargetOut, err := runGitCommand(ctx, realRepo, "rev-parse", "--verify", targetRef+"^{commit}")
	if err != nil || strings.TrimSpace(oldTargetOut) == "" {
		repoMu.Unlock()
		return controlFail("invalid_param", fmt.Sprintf("target_branch %q does not exist", targetBranch))
	}
	oldTarget := strings.TrimSpace(oldTargetOut)

	runHeadOut, err := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil || strings.TrimSpace(runHeadOut) == "" {
		repoMu.Unlock()
		return controlFail("invalid_param", fmt.Sprintf("run branch %q does not exist", branch))
	}
	runHead := strings.TrimSpace(runHeadOut)

	_ = os.RemoveAll(tmpDir)
	if out, wErr := runGitCombined(ctx, realRepo, "worktree", "add", "--detach", tmpDir, oldTarget); wErr != nil {
		repoMu.Unlock()
		return controlFail("bad_gateway", "create detached integration worktree failed: "+sanitizeGitErrorText(out))
	}
	repoMu.Unlock()

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		repoMu.Lock()
		_, _ = runGitCombined(cleanCtx, realRepo, "worktree", "remove", "--force", tmpDir)
		_ = os.RemoveAll(tmpDir)
		_, _ = runGitCombined(cleanCtx, realRepo, "worktree", "prune")
		repoMu.Unlock()
	}()

	// 2. 在 detached 临时集成 Worktree 中执行合并，冲突必 merge --abort。
	var mergeOut string
	var mergeErr error
	if strategy == "ff_only" {
		mergeOut, mergeErr = runGitCombined(ctx, tmpDir, "merge", "--ff-only", runHead)
		if mergeErr != nil {
			return controlFailWithData("conflict", "target branch cannot fast-forward to run branch: "+sanitizeGitErrorText(mergeOut), map[string]any{
				"reason": "not_fast_forward",
			})
		}
	} else {
		msg := fmt.Sprintf("Merge branch '%s' into %s", branch, targetBranch)
		mergeOut, mergeErr = runGitCombined(ctx, tmpDir,
			"-c", "user.name=forgeflow",
			"-c", "user.email=forgeflow@local",
			"merge", "--no-ff", "-m", msg, runHead,
		)
		if mergeErr != nil {
			confOut, _ := runGitCommand(ctx, tmpDir, "diff", "--name-only", "--diff-filter=U")
			confFiles := splitNonEmptyLines(confOut)
			_, _ = runGitCombined(ctx, tmpDir, "merge", "--abort")
			return controlFailWithData("conflict", "git merge conflicted: "+sanitizeGitErrorText(mergeOut), map[string]any{
				"reason":           "merge_conflict",
				"conflicted_files": confFiles,
			})
		}
	}

	newSHAOut, err := runGitCommand(ctx, tmpDir, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(newSHAOut) == "" {
		return controlFail("bad_gateway", "failed to resolve merged commit SHA")
	}
	newSHA := strings.TrimSpace(newSHAOut)

	// 3. 在仓库短锁下依据 git worktree list --porcelain 分类安全推进 target_branch。
	repoMu.Lock()
	defer repoMu.Unlock()

	worktrees, wtErr := listGitWorktrees(ctx, realRepo)
	if wtErr != nil {
		return controlFail("bad_gateway", "inspect git worktrees failed: "+wtErr.Error())
	}

	checkedOutPath := ""
	for _, wt := range worktrees {
		if wt.branch == targetRef {
			checkedOutPath = wt.path
			break
		}
	}

	switch {
	case checkedOutPath == "":
		// 未被任何 Worktree 检出：git update-ref CAS 原子推进。
		if out, uErr := runGitCombined(ctx, realRepo, "update-ref", targetRef, newSHA, oldTarget); uErr != nil {
			return controlFailWithData("conflict", "target branch moved concurrently: "+sanitizeGitErrorText(out), map[string]any{
				"reason": "target_moved",
			})
		}
		return controlSuccess(map[string]any{"merge_commit_sha": newSHA})

	case checkedOutPath != realRepo:
		// 被其他非主 Worktree 检出：绝不静默 update-ref 造成脱节。
		return controlFailWithData("conflict", fmt.Sprintf("target branch %q is currently checked out in another worktree", targetBranch), map[string]any{
			"reason": "target_checked_out_elsewhere",
		})

	default:
		// 正被主工作区检出：校验 HEAD 未漂移、工作区无修改改动、处理同名 untracked 阻挡文件后 merge --ff-only。
		curMainHead, hErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "HEAD")
		if hErr != nil || strings.TrimSpace(curMainHead) != oldTarget {
			return controlFailWithData("conflict", "target branch moved concurrently in main worktree", map[string]any{
				"reason": "target_moved",
			})
		}

		dirtyOut, _ := runGitCommand(ctx, realRepo, "status", "--porcelain", "-uno")
		if strings.TrimSpace(dirtyOut) != "" {
			blocking := parsePorcelainPaths(dirtyOut)
			return controlFailWithData("conflict", "main worktree has uncommitted tracked modifications", map[string]any{
				"reason":         "worktree_dirty",
				"blocking_files": blocking,
			})
		}

		diffNamesOut, _ := runGitCommand(ctx, realRepo, "diff", "--name-only", oldTarget, newSHA)
		diffNames := splitNonEmptyLines(diffNamesOut)
		untrackedOut, _ := runGitCommand(ctx, realRepo, "ls-files", "--others", "--exclude-standard")
		untrackedList := splitNonEmptyLines(untrackedOut)

		blockingUntracked := intersectRelPaths(diffNames, untrackedList, utils.IsCaseInsensitiveFS())
		if len(blockingUntracked) > 0 {
			if !p.ReplaceIdenticalUntracked {
				return controlFailWithData("conflict", "main worktree has untracked files colliding with merged branch", map[string]any{
					"reason":         "untracked_blocking_files",
					"blocking_files": blockingUntracked,
				})
			}
			// 校验每一个同名 untracked 文件均为常规文件且字节与 newSHA 目标树完全一致。
			for _, rel := range blockingUntracked {
				full := filepath.Join(realRepo, filepath.FromSlash(rel))
				info, lErr := os.Lstat(full)
				if lErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
					return controlFailWithData("conflict", fmt.Sprintf("untracked blocking file %q is not a regular file", rel), map[string]any{
						"reason":         "untracked_blocking_files",
						"blocking_files": blockingUntracked,
					})
				}
				localBytes, rdErr := os.ReadFile(full)
				if rdErr != nil {
					return controlFailWithData("conflict", fmt.Sprintf("read untracked blocking file %q failed", rel), map[string]any{
						"reason":         "untracked_blocking_files",
						"blocking_files": blockingUntracked,
					})
				}
				treeBytes, sErr := runGitRawBytes(ctx, realRepo, "show", newSHA+":"+rel)
				if sErr != nil || !bytes.Equal(localBytes, treeBytes) {
					return controlFailWithData("conflict", fmt.Sprintf("untracked blocking file %q differs from merged branch content", rel), map[string]any{
						"reason":         "untracked_blocking_files",
						"blocking_files": blockingUntracked,
					})
				}
			}

			// 先备份至 <work_root>/merge-backups/run-<id>-<ts>/ 再移出原文件，快进失败则立即还原。
			backupDir := filepath.Join(workRoot, "merge-backups", fmt.Sprintf("run-%d-%d", p.RunID, time.Now().UnixNano()))
			if mkErr := os.MkdirAll(backupDir, 0o750); mkErr != nil {
				return controlFail("internal", "create merge backup dir failed: "+mkErr.Error())
			}
			type movedFile struct {
				orig   string
				backup string
			}
			moved := make([]movedFile, 0, len(blockingUntracked))
			restoreAll := func() {
				for _, m := range moved {
					_ = os.MkdirAll(filepath.Dir(m.orig), 0o755)
					_ = os.Rename(m.backup, m.orig)
				}
				_ = os.RemoveAll(backupDir)
			}
			for _, rel := range blockingUntracked {
				orig := filepath.Join(realRepo, filepath.FromSlash(rel))
				bak := filepath.Join(backupDir, filepath.FromSlash(rel))
				if mkErr := os.MkdirAll(filepath.Dir(bak), 0o750); mkErr != nil {
					restoreAll()
					return controlFail("internal", "mkdir merge backup subdir failed: "+mkErr.Error())
				}
				if rErr := os.Rename(orig, bak); rErr != nil {
					restoreAll()
					return controlFail("internal", "backup untracked file failed: "+rErr.Error())
				}
				moved = append(moved, movedFile{orig: orig, backup: bak})
			}

			if out, ffErr := runGitCombined(ctx, realRepo, "merge", "--ff-only", newSHA); ffErr != nil {
				restoreAll()
				return controlFailWithData("conflict", "main worktree fast-forward failed: "+sanitizeGitErrorText(out), map[string]any{
					"reason":         "worktree_dirty",
					"blocking_files": blockingUntracked,
				})
			}
			_ = os.RemoveAll(backupDir)
			return controlSuccess(map[string]any{"merge_commit_sha": newSHA})
		}

		if out, ffErr := runGitCombined(ctx, realRepo, "merge", "--ff-only", newSHA); ffErr != nil {
			return controlFailWithData("conflict", "main worktree fast-forward failed: "+sanitizeGitErrorText(out), map[string]any{
				"reason": "worktree_dirty",
			})
		}
		return controlSuccess(map[string]any{"merge_commit_sha": newSHA})
	}
}

// handleGitDiscard 清理 Run 的临时 Worktree 目录并删除本地分支 forgeflow/run-<id>（幂等，Spec 002 B15）。
func (r *Runner) handleGitDiscard(ctx context.Context, rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		RunID              int64  `json:"run_id"`
		BranchName         string `json:"branch_name"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid git_discard payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	branch := strings.TrimSpace(p.BranchName)
	if branch == "" || utils.ValidateGitRefName(branch) != nil {
		return controlFail("invalid_param", "invalid branch_name")
	}

	wtDir := filepath.Join(r.ensureWorkRoot(), fmt.Sprintf("run-%d-wt", p.RunID))
	repoMu := r.repoLock(realRepo)
	repoMu.Lock()
	defer repoMu.Unlock()

	_, _ = runGitCombined(ctx, realRepo, "worktree", "remove", "--force", wtDir)
	_ = os.RemoveAll(wtDir)
	_, _ = runGitCombined(ctx, realRepo, "worktree", "prune")
	if _, checkErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}"); checkErr == nil {
		if out, dErr := runGitCombined(ctx, realRepo, "branch", "-D", "--", branch); dErr != nil {
			return controlFail("bad_gateway", "delete run branch failed: "+sanitizeGitErrorText(out))
		}
	}

	r.runDirsMu.Lock()
	delete(r.runDirs, p.RunID)
	r.runDirsMu.Unlock()

	return controlSuccess(map[string]any{"discarded": true})
}

// handleWorktreeReset 供 approval decision="retry" 两阶段回滚调用：将 forgeflow/run-<id> 回退至 target_commit 并校验 HEAD（RFC 003 G4 / Spec 002 B11）。
func (r *Runner) handleWorktreeReset(ctx context.Context, rawPayload json.RawMessage) ControlTaskCompletion {
	var p struct {
		NormalizedRepoPath string `json:"normalized_repo_path"`
		RunID              int64  `json:"run_id"`
		BranchName         string `json:"branch_name"`
		TargetCommit       string `json:"target_commit"`
		BaseCommit         string `json:"base_commit"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid worktree_reset payload")
	}
	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	branch := strings.TrimSpace(p.BranchName)
	targetCommit := strings.TrimSpace(p.TargetCommit)
	if branch == "" || utils.ValidateGitRefName(branch) != nil || targetCommit == "" || utils.ValidateGitRefName(targetCommit) != nil {
		return controlFail("invalid_param", "invalid branch_name or target_commit")
	}

	repoMu := r.repoLock(realRepo)
	repoMu.Lock()
	defer repoMu.Unlock()

	wtDir := filepath.Join(r.ensureWorkRoot(), fmt.Sprintf("run-%d-wt", p.RunID))
	if err := ensureNamedBranchWorktreeLocked(ctx, realRepo, wtDir, branch, targetCommit); err != nil {
		return controlFail("bad_gateway", "attach worktree for reset failed: "+err.Error())
	}
	if out, rErr := runGitCombined(ctx, wtDir, "reset", "--hard", targetCommit); rErr != nil {
		return controlFail("bad_gateway", "git reset --hard failed: "+sanitizeGitErrorText(out))
	}
	_, _ = runGitCombined(ctx, wtDir, "clean", "-fd")

	headOut, hErr := runGitCommand(ctx, wtDir, "rev-parse", "HEAD")
	if hErr != nil {
		return controlFail("bad_gateway", "verify HEAD after reset failed: "+hErr.Error())
	}
	headCommit := strings.TrimSpace(headOut)
	if headCommit != targetCommit {
		return controlFail("bad_gateway", fmt.Sprintf("HEAD after reset (%s) != target_commit (%s)", headCommit, targetCommit))
	}

	diffStat, diffPatch := "", ""
	if base := strings.TrimSpace(p.BaseCommit); base != "" && base != headCommit {
		diffStat, _ = runGitCommand(ctx, wtDir, "diff", "--stat", base+".."+headCommit)
		if pb, pErr := runGitRawBytes(ctx, wtDir, "diff", base+".."+headCommit); pErr == nil {
			if len(pb) > maxSummaryDiffBytes {
				diffPatch = string(pb[:maxSummaryDiffBytes])
			} else {
				diffPatch = string(pb)
			}
		}
	}

	r.runDirsMu.Lock()
	if r.runDirs == nil {
		r.runDirs = make(map[int64]runDirEntry)
	}
	r.runDirs[p.RunID] = runDirEntry{
		path:       wtDir,
		basePath:   realRepo,
		mode:       "git_worktree",
		branchName: branch,
		lastUsed:   time.Now(),
	}
	r.runDirsMu.Unlock()

	return controlSuccess(map[string]any{
		"head_commit": headCommit,
		"diff_stat":   diffStat,
		"diff_patch":  diffPatch,
	})
}

func ensureNamedBranchWorktreeLocked(ctx context.Context, realRepo, wtDir, branchName, fallbackBase string) error {
	// 检查 wtDir 是否已合法挂载在同一分支上。
	if info, err := os.Stat(wtDir); err == nil && info.IsDir() {
		if curBr, bErr := runGitCommand(ctx, wtDir, "symbolic-ref", "--short", "-q", "HEAD"); bErr == nil && strings.TrimSpace(curBr) == branchName {
			return nil
		}
		_, _ = runGitCombined(ctx, realRepo, "worktree", "remove", "--force", wtDir)
		_ = os.RemoveAll(wtDir)
	}
	_, _ = runGitCombined(ctx, realRepo, "worktree", "prune")

	// 若分支已存在，直接 attach 到 wtDir；否则基于 fallbackBase 创建命名分支。
	if _, checkErr := runGitCommand(ctx, realRepo, "rev-parse", "--verify", "refs/heads/"+branchName+"^{commit}"); checkErr == nil {
		if out, err := runGitCombined(ctx, realRepo, "worktree", "add", wtDir, branchName); err != nil {
			return fmt.Errorf("worktree add existing branch %q: %s", branchName, sanitizeGitErrorText(out))
		}
		return nil
	}
	if out, err := runGitCombined(ctx, realRepo, "worktree", "add", "-b", branchName, wtDir, fallbackBase); err != nil {
		return fmt.Errorf("worktree add -b %q from %q: %s", branchName, fallbackBase, sanitizeGitErrorText(out))
	}
	return nil
}

// snapshotGitMetadata 采集当前工作区 .git 关键元数据（HEAD、index、common config/hooks/info、当前分支 ref 及 .git 文件本身），用于审计 CLI 是否篡改 Git 内部状态（Spec 003 B4）。
func snapshotGitMetadata(ctx context.Context, workDir, branchName string) map[string]string {
	out := make(map[string]string)
	// 记录工作区顶层 .git 文件本身内容（防止替换 gitdir 指向）
	dotGit := filepath.Join(workDir, ".git")
	if info, err := os.Lstat(dotGit); err == nil && info.Mode().IsRegular() {
		if data, rErr := os.ReadFile(dotGit); rErr == nil {
			sum := sha256.Sum256(data)
			out[".git-file"] = hex.EncodeToString(sum[:])
		}
	}

	gitDirOut, err := runGitCommand(ctx, workDir, "rev-parse", "--git-dir")
	if err != nil {
		return out
	}
	gitDir := strings.TrimSpace(gitDirOut)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(workDir, gitDir)
	}
	commonDirOut, err := runGitCommand(ctx, workDir, "rev-parse", "--git-common-dir")
	commonDir := gitDir
	if err == nil && strings.TrimSpace(commonDirOut) != "" {
		cd := strings.TrimSpace(commonDirOut)
		if !filepath.IsAbs(cd) {
			cd = filepath.Join(workDir, cd)
		}
		commonDir = cd
	}

	hashFile := func(key, filePath string) {
		data, rErr := os.ReadFile(filePath)
		if rErr != nil {
			return
		}
		sum := sha256.Sum256(data)
		out[key] = hex.EncodeToString(sum[:])
	}
	hashDir := func(prefix, dirPath string) {
		_ = filepath.WalkDir(dirPath, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() {
				return nil
			}
			rel, rErr := filepath.Rel(dirPath, p)
			if rErr != nil {
				return nil
			}
			hashFile(prefix+"/"+filepath.ToSlash(rel), p)
			return nil
		})
	}

	hashFile("gitdir/HEAD", filepath.Join(gitDir, "HEAD"))
	hashFile("gitdir/index", filepath.Join(gitDir, "index"))
	hashFile("common/config", filepath.Join(commonDir, "config"))
	hashDir("common/hooks", filepath.Join(commonDir, "hooks"))
	hashDir("common/info", filepath.Join(commonDir, "info"))
	if strings.TrimSpace(branchName) != "" {
		hashFile("common/refs/heads/"+branchName, filepath.Join(commonDir, "refs", "heads", filepath.FromSlash(branchName)))
	}
	return out
}

func gitMetadataChanged(before, after map[string]string) []string {
	var diffs []string
	for k, v := range before {
		if after[k] != v {
			diffs = append(diffs, k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			diffs = append(diffs, k)
		}
	}
	sort.Strings(diffs)
	return diffs
}

// backupCommonGitConfig 在执行 CLI 前备份 common/config 以便在发生 .git 篡改时精确还原。
func backupCommonGitConfig(ctx context.Context, workDir string) (string, []byte) {
	cdOut, err := runGitCommand(ctx, workDir, "rev-parse", "--git-common-dir")
	if err != nil || strings.TrimSpace(cdOut) == "" {
		return "", nil
	}
	cd := strings.TrimSpace(cdOut)
	if !filepath.IsAbs(cd) {
		cd = filepath.Join(workDir, cd)
	}
	cfgPath := filepath.Join(cd, "config")
	data, rErr := os.ReadFile(cfgPath)
	if rErr != nil {
		return "", nil
	}
	return cfgPath, data
}

func splitNonEmptyLines(raw string) []string {
	out := make([]string, 0)
	for _, line := range strings.Split(raw, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parsePorcelainPaths(raw string) []string {
	out := make([]string, 0)
	for _, line := range strings.Split(raw, "\n") {
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if idx := strings.Index(p, " -> "); idx >= 0 {
			p = strings.TrimSpace(p[idx+4:])
		}
		p = strings.Trim(p, `"`)
		if p != "" {
			out = append(out, filepath.ToSlash(p))
		}
	}
	sort.Strings(out)
	return out
}

func intersectRelPaths(a, b []string, caseInsensitive bool) []string {
	norm := func(s string) string {
		c := path.Clean(filepath.ToSlash(strings.TrimSpace(s)))
		if caseInsensitive {
			return strings.ToLower(c)
		}
		return c
	}
	bSet := make(map[string]bool, len(b))
	for _, item := range b {
		bSet[norm(item)] = true
	}
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, item := range a {
		k := norm(item)
		if bSet[k] && !seen[k] {
			seen[k] = true
			out = append(out, path.Clean(filepath.ToSlash(strings.TrimSpace(item))))
		}
	}
	sort.Strings(out)
	return out
}
