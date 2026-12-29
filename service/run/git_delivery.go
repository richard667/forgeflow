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
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	workersvc "github.com/richard667/forgeflow/service/worker"
	"github.com/richard667/forgeflow/utils"
)

const (
	maxStoredDiffPatchBytes = 2 << 20
	gitControlTimeout       = 120 * time.Second
)

// RunDiffResult 表示 GET /api/v1/runs/:id/diff 返回的实时 Git Diff 视图（Spec 002 B15）。
type RunDiffResult struct {
	BranchName     string `json:"branch_name"`
	BaseBranch     string `json:"base_branch"`
	BaseCommit     string `json:"base_commit"`
	HeadCommit     string `json:"head_commit"`
	DeliveryStatus string `json:"delivery_status"`
	DiffStat       string `json:"diff_stat"`
	DiffPatch      string `json:"diff_patch"`
	Truncated      bool   `json:"truncated"`
}

// PushRunInput 定义 POST /api/v1/runs/:id/git/push 的入参。
type PushRunInput struct {
	Remote string
	Force  bool
}

// PushRunResult 表示 POST /api/v1/runs/:id/git/push 的响应。
type PushRunResult struct {
	BranchName     string `json:"branch_name"`
	Remote         string `json:"remote"`
	DeliveryStatus string `json:"delivery_status"`
	HeadCommit     string `json:"head_commit"`
}

// MergeRunInput 定义 POST /api/v1/runs/:id/git/merge 的入参。
type MergeRunInput struct {
	TargetBranch              string
	Strategy                  string
	ReplaceIdenticalUntracked bool
	MergedBy                  string
}

// MergeRunResult 表示 POST /api/v1/runs/:id/git/merge 的响应。
type MergeRunResult struct {
	BranchName     string     `json:"branch_name"`
	TargetBranch   string     `json:"target_branch"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	MergedAt       *time.Time `json:"merged_at,omitempty"`
	MergedBy       string     `json:"merged_by"`
	DeliveryStatus string     `json:"delivery_status"`
}

// DiscardRunResult 表示 POST /api/v1/runs/:id/git/discard 的响应。
type DiscardRunResult struct {
	BranchName     string `json:"branch_name"`
	DeliveryStatus string `json:"delivery_status"`
}

type worktreeResetResult struct {
	HeadCommit string `json:"head_commit"`
	DiffStat   string `json:"diff_stat"`
	DiffPatch  string `json:"diff_patch"`
}

func (s *runService) resolveGitBaseOnWorker(
	ctx context.Context,
	workerID, projectID int64,
	normalizedRepoPath, baseBranch, specPath, specDir string,
) (string, error) {
	if s.workerSvc == nil {
		return "", errcode.ServiceUnavailable("worker service not initialized", nil)
	}
	pid := projectID
	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  workerID,
		ProjectID: &pid,
		Kind:      workersvc.ControlKindGitResolveBase,
		Payload: map[string]any{
			"normalized_repo_path": normalizedRepoPath,
			"base_branch":          baseBranch,
			"spec_path":            specPath,
			"spec_dir":             specDir,
		},
	})
	if err != nil {
		return "", err
	}
	if comp.Status != "succeeded" {
		return "", mapGitControlFailure(comp)
	}
	var parsed struct {
		IsGitRepo  bool   `json:"is_git_repo"`
		BaseCommit string `json:"base_commit"`
	}
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return "", fmt.Errorf("decode git_resolve_base result: %w", err)
	}
	if !parsed.IsGitRepo || strings.TrimSpace(parsed.BaseCommit) == "" {
		return "", errcode.InvalidParam(fmt.Sprintf("repository %q is not a valid git repository or base_branch %q does not exist", normalizedRepoPath, baseBranch))
	}
	return strings.TrimSpace(parsed.BaseCommit), nil
}

func (s *runService) resetWorktreeOnWorker(
	ctx context.Context,
	workerID int64,
	projectID *int64,
	normalizedRepoPath string,
	runID int64,
	branchName, targetCommit, baseCommit string,
) (worktreeResetResult, error) {
	if s.workerSvc == nil {
		return worktreeResetResult{}, errcode.ServiceUnavailable("worker service not initialized", nil)
	}
	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  workerID,
		ProjectID: projectID,
		Kind:      workersvc.ControlKindWorktreeReset,
		Timeout:   gitControlTimeout,
		Payload: map[string]any{
			"normalized_repo_path": normalizedRepoPath,
			"run_id":               runID,
			"branch_name":          branchName,
			"target_commit":        targetCommit,
			"base_commit":          baseCommit,
		},
	})
	if err != nil {
		return worktreeResetResult{}, err
	}
	if comp.Status != "succeeded" {
		return worktreeResetResult{}, mapGitControlFailure(comp)
	}
	var parsed worktreeResetResult
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return worktreeResetResult{}, fmt.Errorf("decode worktree_reset result: %w", err)
	}
	return parsed, nil
}

// GetRunDiff 读取 git_worktree Run 分支相对 base_commit 的实时 Git Diff（Spec 002 B15 / E1 / E3 / E4 / E6）。
func (s *runService) GetRunDiff(ctx context.Context, runID int64) (RunDiffResult, error) {
	runRow, err := s.loadGitWorktreeRun(ctx, runID)
	if err != nil {
		return RunDiffResult{}, err
	}
	if runRow.DeliveryStatus == consts.DeliveryStatusDiscarded {
		return RunDiffResult{}, errcode.Conflict("run branch has already been discarded")
	}
	if runRow.WorkerID == nil || *runRow.WorkerID <= 0 {
		return RunDiffResult{}, errcode.InvalidParam("run has no associated worker")
	}

	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  *runRow.WorkerID,
		ProjectID: runRow.ProjectID,
		Kind:      workersvc.ControlKindGitDiff,
		Timeout:   gitControlTimeout,
		Payload: map[string]any{
			"normalized_repo_path": runRow.NormalizedRepoPath,
			"branch_name":          runRow.BranchName,
			"base_commit":          runRow.BaseCommit,
		},
	})
	if err != nil {
		return RunDiffResult{}, err
	}
	if comp.Status != "succeeded" {
		return RunDiffResult{}, mapGitControlFailure(comp)
	}
	var parsed struct {
		HeadCommit string `json:"head_commit"`
		DiffStat   string `json:"diff_stat"`
		DiffPatch  string `json:"diff_patch"`
		Truncated  bool   `json:"truncated"`
	}
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return RunDiffResult{}, fmt.Errorf("decode git_diff result: %w", err)
	}
	headCommit := strings.TrimSpace(parsed.HeadCommit)
	if headCommit == "" {
		headCommit = runRow.HeadCommit
	}
	return RunDiffResult{
		BranchName:     runRow.BranchName,
		BaseBranch:     runRow.BaseBranch,
		BaseCommit:     runRow.BaseCommit,
		HeadCommit:     headCommit,
		DeliveryStatus: runRow.DeliveryStatus,
		DiffStat:       parsed.DiffStat,
		DiffPatch:      parsed.DiffPatch,
		Truncated:      parsed.Truncated,
	}, nil
}

// PushRunBranch 将终态 git_worktree Run 的命名分支推送至远端仓库（Spec 002 B15 / E1 / E4 / E6）。
func (s *runService) PushRunBranch(ctx context.Context, runID int64, in PushRunInput) (PushRunResult, error) {
	remote := strings.TrimSpace(in.Remote)
	if remote == "" {
		remote = "origin"
	}
	if err := utils.ValidateGitRemoteName(remote); err != nil {
		return PushRunResult{}, errcode.InvalidParam(err.Error())
	}

	runRow, err := s.loadGitWorktreeRun(ctx, runID)
	if err != nil {
		return PushRunResult{}, err
	}
	if !consts.RunStatus(runRow.Status).IsTerminal() {
		return PushRunResult{}, errcode.Conflict("cannot push branch while run is still active")
	}
	switch runRow.DeliveryStatus {
	case consts.DeliveryStatusNone, "":
		return PushRunResult{}, errcode.InvalidParam("run has no commits ahead of base_commit to push")
	case consts.DeliveryStatusDiscarded:
		return PushRunResult{}, errcode.Conflict("run branch has already been discarded")
	case consts.DeliveryStatusPending, consts.DeliveryStatusPushed, consts.DeliveryStatusMerged:
	default:
		return PushRunResult{}, errcode.Conflict(fmt.Sprintf("unsupported delivery_status %q for push", runRow.DeliveryStatus))
	}
	if runRow.WorkerID == nil || *runRow.WorkerID <= 0 {
		return PushRunResult{}, errcode.InvalidParam("run has no associated worker")
	}

	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  *runRow.WorkerID,
		ProjectID: runRow.ProjectID,
		Kind:      workersvc.ControlKindGitPush,
		Timeout:   gitControlTimeout,
		Payload: map[string]any{
			"normalized_repo_path": runRow.NormalizedRepoPath,
			"branch_name":          runRow.BranchName,
			"remote":               remote,
			"force":                in.Force,
		},
	})
	if err != nil {
		return PushRunResult{}, err
	}
	if comp.Status != "succeeded" {
		return PushRunResult{}, mapGitControlFailure(comp)
	}

	finalDelivery := runRow.DeliveryStatus
	if err := dal.WithTx(ctx, func(q gen.Querier) error {
		locked, lErr := q.GetRunByIDForUpdate(ctx, runRow.ID)
		if lErr != nil {
			return lErr
		}
		if locked.DeliveryStatus == consts.DeliveryStatusDiscarded {
			return errcode.Conflict("run branch was concurrently discarded")
		}
		if locked.DeliveryStatus == consts.DeliveryStatusMerged {
			finalDelivery = consts.DeliveryStatusMerged
			return nil
		}
		finalDelivery = consts.DeliveryStatusPushed
		return q.UpdateRunDeliveryStatus(ctx, gen.UpdateRunDeliveryStatusParams{
			ID:             runRow.ID,
			DeliveryStatus: consts.DeliveryStatusPushed,
		})
	}); err != nil {
		return PushRunResult{}, err
	}

	return PushRunResult{
		BranchName:     runRow.BranchName,
		Remote:         remote,
		DeliveryStatus: finalDelivery,
		HeadCommit:     runRow.HeadCommit,
	}, nil
}

// MergeRunBranch 经 detached 临时集成 Worktree 将 succeeded 的 Run 分支安全合并至目标分支（Spec 002 B15 / RFC 003 G5）。
func (s *runService) MergeRunBranch(ctx context.Context, runID int64, in MergeRunInput) (MergeRunResult, error) {
	runRow, err := s.loadGitWorktreeRun(ctx, runID)
	if err != nil {
		return MergeRunResult{}, err
	}
	if consts.RunStatus(runRow.Status) != consts.RunStatusSucceeded {
		return MergeRunResult{}, errcode.Conflict("only succeeded runs can be merged")
	}
	targetBranch := strings.TrimSpace(in.TargetBranch)
	if targetBranch == "" {
		targetBranch = strings.TrimSpace(runRow.BaseBranch)
	}
	if targetBranch == "" {
		return MergeRunResult{}, errcode.InvalidParam("target_branch is required")
	}
	if err := utils.ValidateGitRefName(targetBranch); err != nil {
		return MergeRunResult{}, errcode.InvalidParam("invalid target_branch: " + err.Error())
	}
	if targetBranch == runRow.BranchName {
		return MergeRunResult{}, errcode.InvalidParam("target_branch must not equal run branch_name")
	}
	strategy := strings.TrimSpace(in.Strategy)
	if strategy == "" {
		strategy = "merge"
	}
	if strategy != "merge" && strategy != "ff_only" {
		return MergeRunResult{}, errcode.InvalidParam(fmt.Sprintf("invalid merge strategy %q (must be 'merge' or 'ff_only')", strategy))
	}

	switch runRow.DeliveryStatus {
	case consts.DeliveryStatusNone, "":
		return MergeRunResult{}, errcode.InvalidParam("run has no commits ahead of base_commit to merge")
	case consts.DeliveryStatusDiscarded:
		return MergeRunResult{}, errcode.Conflict("run branch has already been discarded")
	case consts.DeliveryStatusMerged:
		// 同目标重复 merge 幂等 200，异目标返回 409（Spec 002 B15 / RFC 003）。
		if runRow.MergedTargetBranch == targetBranch {
			return MergeRunResult{
				BranchName:     runRow.BranchName,
				TargetBranch:   runRow.MergedTargetBranch,
				MergeCommitSHA: runRow.MergeCommitSha,
				MergedAt:       runRow.MergedAt,
				MergedBy:       runRow.MergedBy,
				DeliveryStatus: consts.DeliveryStatusMerged,
			}, nil
		}
		return MergeRunResult{}, errcode.Conflict(fmt.Sprintf("run already merged into %q; cannot merge into different branch %q", runRow.MergedTargetBranch, targetBranch))
	case consts.DeliveryStatusPending, consts.DeliveryStatusPushed:
	default:
		return MergeRunResult{}, errcode.Conflict(fmt.Sprintf("unsupported delivery_status %q for merge", runRow.DeliveryStatus))
	}
	if runRow.WorkerID == nil || *runRow.WorkerID <= 0 {
		return MergeRunResult{}, errcode.InvalidParam("run has no associated worker")
	}

	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  *runRow.WorkerID,
		ProjectID: runRow.ProjectID,
		Kind:      workersvc.ControlKindGitMerge,
		Timeout:   gitControlTimeout,
		Payload: map[string]any{
			"normalized_repo_path":        runRow.NormalizedRepoPath,
			"run_id":                      runRow.ID,
			"branch_name":                 runRow.BranchName,
			"target_branch":               targetBranch,
			"strategy":                    strategy,
			"replace_identical_untracked": in.ReplaceIdenticalUntracked,
		},
	})
	if err != nil {
		return MergeRunResult{}, err
	}
	if comp.Status != "succeeded" {
		return MergeRunResult{}, mapGitControlFailure(comp)
	}

	var parsed struct {
		MergeCommitSHA string `json:"merge_commit_sha"`
	}
	if err := json.Unmarshal(comp.Result, &parsed); err != nil {
		return MergeRunResult{}, fmt.Errorf("decode git_merge result: %w", err)
	}
	now := time.Now().UTC()
	var updated gen.WorkflowRun
	if err := dal.WithTx(ctx, func(q gen.Querier) error {
		locked, lErr := q.GetRunByIDForUpdate(ctx, runRow.ID)
		if lErr != nil {
			return lErr
		}
		if locked.DeliveryStatus == consts.DeliveryStatusDiscarded {
			return errcode.Conflict("run branch was concurrently discarded")
		}
		var uErr error
		updated, uErr = q.UpdateRunMergedDelivery(ctx, gen.UpdateRunMergedDeliveryParams{
			ID:                 runRow.ID,
			MergedTargetBranch: targetBranch,
			MergeCommitSha:     strings.TrimSpace(parsed.MergeCommitSHA),
			MergedAt:           &now,
			MergedBy:           in.MergedBy,
		})
		return uErr
	}); err != nil {
		return MergeRunResult{}, err
	}

	return MergeRunResult{
		BranchName:     updated.BranchName,
		TargetBranch:   updated.MergedTargetBranch,
		MergeCommitSHA: updated.MergeCommitSha,
		MergedAt:       updated.MergedAt,
		MergedBy:       updated.MergedBy,
		DeliveryStatus: updated.DeliveryStatus,
	}, nil
}

// DiscardRunBranch 清理终态 git_worktree Run 的临时 Worktree 与本地分支 forgeflow/run-<id>（幂等 200，Spec 002 B15）。
func (s *runService) DiscardRunBranch(ctx context.Context, runID int64) (DiscardRunResult, error) {
	runRow, err := s.loadGitWorktreeRun(ctx, runID)
	if err != nil {
		return DiscardRunResult{}, err
	}
	if !consts.RunStatus(runRow.Status).IsTerminal() {
		return DiscardRunResult{}, errcode.Conflict("cannot discard branch while run is still active")
	}
	if runRow.DeliveryStatus == consts.DeliveryStatusDiscarded {
		return DiscardRunResult{
			BranchName:     runRow.BranchName,
			DeliveryStatus: consts.DeliveryStatusDiscarded,
		}, nil
	}
	if runRow.WorkerID == nil || *runRow.WorkerID <= 0 {
		return DiscardRunResult{}, errcode.InvalidParam("run has no associated worker")
	}

	comp, err := s.workerSvc.DispatchControlTask(ctx, workersvc.DispatchControlTaskInput{
		WorkerID:  *runRow.WorkerID,
		ProjectID: runRow.ProjectID,
		Kind:      workersvc.ControlKindGitDiscard,
		Timeout:   gitControlTimeout,
		Payload: map[string]any{
			"normalized_repo_path": runRow.NormalizedRepoPath,
			"run_id":               runRow.ID,
			"branch_name":          runRow.BranchName,
		},
	})
	if err != nil {
		return DiscardRunResult{}, err
	}
	if comp.Status != "succeeded" {
		return DiscardRunResult{}, mapGitControlFailure(comp)
	}

	if err := dal.WithTx(ctx, func(q gen.Querier) error {
		if _, lErr := q.GetRunByIDForUpdate(ctx, runRow.ID); lErr != nil {
			return lErr
		}
		return q.UpdateRunDeliveryStatus(ctx, gen.UpdateRunDeliveryStatusParams{
			ID:             runRow.ID,
			DeliveryStatus: consts.DeliveryStatusDiscarded,
		})
	}); err != nil {
		return DiscardRunResult{}, err
	}

	return DiscardRunResult{
		BranchName:     runRow.BranchName,
		DeliveryStatus: consts.DeliveryStatusDiscarded,
	}, nil
}

func (s *runService) loadGitWorktreeRun(ctx context.Context, runID int64) (gen.WorkflowRun, error) {
	if runID <= 0 {
		return gen.WorkflowRun{}, errcode.InvalidParam("invalid run id")
	}
	runRow, err := dal.Get().GetRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return gen.WorkflowRun{}, errcode.NotFound("run not found")
		}
		return gen.WorkflowRun{}, fmt.Errorf("get run %d: %w", runID, err)
	}
	if runRow.WorkspaceMode != "git_worktree" {
		return gen.WorkflowRun{}, errcode.InvalidParam("git delivery operations are only supported for git_worktree runs")
	}
	return runRow, nil
}

func mapGitControlFailure(comp workersvc.ControlTaskCompletion) error {
	var parsed struct {
		ErrorCode       string   `json:"error_code"`
		Message         string   `json:"message"`
		Reason          string   `json:"reason,omitempty"`
		ConflictedFiles []string `json:"conflicted_files,omitempty"`
		BlockingFiles   []string `json:"blocking_files,omitempty"`
		DiffStat        string   `json:"diff_stat,omitempty"`
	}
	if len(comp.Result) > 0 {
		_ = json.Unmarshal(comp.Result, &parsed)
	}
	msg := strings.TrimSpace(parsed.Message)
	if msg == "" {
		msg = strings.TrimSpace(comp.ErrorMessage)
	}
	if msg == "" {
		msg = "worker git control operation failed"
	}
	switch parsed.ErrorCode {
	case "invalid_param":
		return errcode.InvalidParam(msg)
	case "not_found":
		return errcode.NotFound(msg)
	case "payload_too_large":
		if parsed.DiffStat != "" {
			return errcode.PayloadTooLargeWithData(msg, map[string]any{"diff_stat": parsed.DiffStat})
		}
		return errcode.PayloadTooLarge(msg)
	case "conflict":
		if parsed.Reason != "" {
			data := map[string]any{"reason": parsed.Reason}
			if len(parsed.ConflictedFiles) > 0 {
				data["conflicted_files"] = parsed.ConflictedFiles
			}
			if len(parsed.BlockingFiles) > 0 {
				data["blocking_files"] = parsed.BlockingFiles
			}
			return errcode.ConflictWithData(msg, data)
		}
		return errcode.Conflict(msg)
	case "bad_gateway":
		return errcode.BadGateway(msg, nil)
	default:
		return errcode.BadGateway(msg, nil)
	}
}
