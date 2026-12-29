-- name: CreateRun :one
INSERT INTO workflow_runs (
    workflow_id,
    workflow_version,
    status,
    trigger_type,
    triggered_by,
    triggered_by_user_id,
    params,
    definition_snapshot,
    workspace_dir,
    outputs,
    worker_id,
    workspace_mode,
    project_id,
    project_key,
    project_name,
    repo_path,
    normalized_repo_path,
    spec_path,
    base_branch,
    branch_name,
    base_commit,
    head_commit,
    delivery_status
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23
)
RETURNING id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id, project_key, project_name, repo_path, normalized_repo_path, spec_path, base_branch, branch_name, base_commit, head_commit, delivery_status, merged_target_branch, merge_commit_sha, merged_at, merged_by, diff_stat, diff_patch, artifact_refs;

-- name: GetRunByID :one
SELECT id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id, project_key, project_name, repo_path, normalized_repo_path, spec_path, base_branch, branch_name, base_commit, head_commit, delivery_status, merged_target_branch, merge_commit_sha, merged_at, merged_by, diff_stat, diff_patch, artifact_refs
FROM workflow_runs
WHERE id = $1;

-- name: GetRunByIDForUpdate :one
SELECT id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id, project_key, project_name, repo_path, normalized_repo_path, spec_path, base_branch, branch_name, base_commit, head_commit, delivery_status, merged_target_branch, merge_commit_sha, merged_at, merged_by, diff_stat, diff_patch, artifact_refs
FROM workflow_runs
WHERE id = $1
FOR UPDATE;

-- name: CountActiveInPlaceRuns :one
SELECT COUNT(*)::bigint AS cnt
FROM workflow_runs
WHERE worker_id = $1
  AND normalized_repo_path = $2
  AND workspace_mode = 'in_place'
  AND status IN (1, 2, 3);

-- name: UpdateRunBranchName :exec
UPDATE workflow_runs
SET branch_name = $2
WHERE id = $1;

-- name: UpdateRunArtifactRefs :exec
UPDATE workflow_runs
SET artifact_refs = $2
WHERE id = $1;

-- name: UpdateRunGitProgress :exec
UPDATE workflow_runs
SET
    head_commit = $2,
    delivery_status = $3,
    diff_stat = $4,
    diff_patch = $5
WHERE id = $1;

-- name: UpdateRunDeliveryStatus :exec
UPDATE workflow_runs
SET delivery_status = $2
WHERE id = $1;

-- name: UpdateRunMergedDelivery :one
UPDATE workflow_runs
SET
    delivery_status = 'merged',
    merged_target_branch = $2,
    merge_commit_sha = $3,
    merged_at = $4,
    merged_by = $5
WHERE id = $1
RETURNING id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id, project_key, project_name, repo_path, normalized_repo_path, spec_path, base_branch, branch_name, base_commit, head_commit, delivery_status, merged_target_branch, merge_commit_sha, merged_at, merged_by, diff_stat, diff_patch, artifact_refs;

-- name: UpdateRunState :one
UPDATE workflow_runs
SET
    status = $2,
    outputs = $3,
    error_message = $4,
    started_at = COALESCE(started_at, $5),
    finished_at = COALESCE($6, finished_at)
WHERE id = $1
  AND status NOT IN (4, 5, 6)
RETURNING id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id, project_key, project_name, repo_path, normalized_repo_path, spec_path, base_branch, branch_name, base_commit, head_commit, delivery_status, merged_target_branch, merge_commit_sha, merged_at, merged_by, diff_stat, diff_patch, artifact_refs;

-- name: MarkOrphanStepRunsFailed :exec
UPDATE workflow_step_runs
SET
    status = 5,
    error_message = COALESCE(error_message, $1),
    finished_at = COALESCE(finished_at, NOW())
WHERE status = 2;

-- name: MarkOrphanRunsFailed :exec
UPDATE workflow_runs
SET
    status = 5,
    error_message = COALESCE(error_message, $1),
    finished_at = COALESCE(finished_at, NOW())
WHERE status IN (1, 2);

-- name: CreateStepRun :one
INSERT INTO workflow_step_runs (
    run_id,
    step_key,
    status,
    output,
    step_type,
    revision,
    attempt,
    show_git_diff,
    review_files
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, approved_by_user_id, approved_by, approval_comment, base_commit, commit_sha, show_git_diff, review_files, retry_feedback;

-- name: GetStepRun :one
SELECT id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, approved_by_user_id, approved_by, approval_comment, base_commit, commit_sha, show_git_diff, review_files, retry_feedback
FROM workflow_step_runs
WHERE run_id = $1 AND step_key = $2;

-- name: ListStepRunsByRunID :many
SELECT id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, approved_by_user_id, approved_by, approval_comment, base_commit, commit_sha, show_git_diff, review_files, retry_feedback
FROM workflow_step_runs
WHERE run_id = $1
ORDER BY id ASC;

-- name: UpdateStepRunApproval :one
UPDATE workflow_step_runs
SET
    status = $3,
    revision = $4,
    attempt = $5,
    exit_code = $6,
    output = $7,
    error_message = $8,
    started_at = $9,
    finished_at = $10,
    approved_by_user_id = $11,
    approved_by = $12,
    approval_comment = $13
WHERE run_id = $1 AND step_key = $2
RETURNING id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, approved_by_user_id, approved_by, approval_comment, base_commit, commit_sha, show_git_diff, review_files, retry_feedback;

-- name: UpdateStepRunReviewContext :one
UPDATE workflow_step_runs
SET
    status = $3,
    attempt = $5,
    base_commit = $6,
    show_git_diff = $7,
    review_files = $8,
    started_at = $9,
    finished_at = NULL
WHERE workflow_step_runs.run_id = $1
  AND workflow_step_runs.step_key = $2
  AND workflow_step_runs.revision = $4
  AND EXISTS (
      SELECT 1 FROM workflow_runs r
      WHERE r.id = workflow_step_runs.run_id
        AND r.status NOT IN (4, 5, 6)
  )
RETURNING workflow_step_runs.id, workflow_step_runs.run_id, workflow_step_runs.step_key, workflow_step_runs.status, workflow_step_runs.output, workflow_step_runs.error_message, workflow_step_runs.started_at, workflow_step_runs.finished_at, workflow_step_runs.created_at, workflow_step_runs.step_type, workflow_step_runs.revision, workflow_step_runs.attempt, workflow_step_runs.exit_code, workflow_step_runs.approved_by_user_id, workflow_step_runs.approved_by, workflow_step_runs.approval_comment, workflow_step_runs.base_commit, workflow_step_runs.commit_sha, workflow_step_runs.show_git_diff, workflow_step_runs.review_files, workflow_step_runs.retry_feedback;

-- name: UpdateStepRunStateIfActive :one
UPDATE workflow_step_runs
SET
    status = $3,
    attempt = $5,
    exit_code = $6,
    output = $7,
    error_message = $8,
    base_commit = CASE WHEN sqlc.arg(base_commit)::text <> '' THEN sqlc.arg(base_commit)::text ELSE workflow_step_runs.base_commit END,
    commit_sha = CASE WHEN sqlc.arg(commit_sha)::text <> '' THEN sqlc.arg(commit_sha)::text ELSE workflow_step_runs.commit_sha END,
    started_at = $9,
    finished_at = $10
WHERE workflow_step_runs.run_id = $1
  AND workflow_step_runs.step_key = $2
  AND workflow_step_runs.revision = $4
  AND EXISTS (
      SELECT 1 FROM workflow_runs r
      WHERE r.id = workflow_step_runs.run_id
        AND r.status NOT IN (4, 5, 6)
  )
RETURNING workflow_step_runs.id, workflow_step_runs.run_id, workflow_step_runs.step_key, workflow_step_runs.status, workflow_step_runs.output, workflow_step_runs.error_message, workflow_step_runs.started_at, workflow_step_runs.finished_at, workflow_step_runs.created_at, workflow_step_runs.step_type, workflow_step_runs.revision, workflow_step_runs.attempt, workflow_step_runs.exit_code, workflow_step_runs.approved_by_user_id, workflow_step_runs.approved_by, workflow_step_runs.approval_comment, workflow_step_runs.base_commit, workflow_step_runs.commit_sha, workflow_step_runs.show_git_diff, workflow_step_runs.review_files, workflow_step_runs.retry_feedback;

-- name: CompareAndSwapStepStatus :one
UPDATE workflow_step_runs
SET status = $3
WHERE run_id = $1 AND step_key = $2 AND status = $4
RETURNING id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, approved_by_user_id, approved_by, approval_comment, base_commit, commit_sha, show_git_diff, review_files, retry_feedback;

-- name: ResetStepRunForRevision :exec
UPDATE workflow_step_runs
SET
    status = $3,
    revision = $4,
    attempt = 0,
    exit_code = NULL,
    output = '{}'::jsonb,
    error_message = NULL,
    base_commit = '',
    commit_sha = '',
    approved_by_user_id = NULL,
    approved_by = '',
    approval_comment = '',
    retry_feedback = $5,
    started_at = NULL,
    finished_at = NULL
WHERE run_id = $1 AND step_key = $2;

-- name: CancelIncompleteStepRuns :exec
UPDATE workflow_step_runs
SET
    status = 6,
    finished_at = COALESCE(finished_at, NOW())
WHERE run_id = $1 AND status IN (1, 2, 3);

-- name: UpsertStepAttempt :one
INSERT INTO workflow_step_attempts (
    run_id,
    step_key,
    revision,
    attempt,
    status,
    stdout,
    stderr,
    exit_code,
    artifacts,
    outputs,
    error_message,
    started_at,
    finished_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
)
ON CONFLICT (run_id, step_key, revision, attempt) DO UPDATE SET
    status = EXCLUDED.status,
    stdout = EXCLUDED.stdout,
    stderr = EXCLUDED.stderr,
    exit_code = EXCLUDED.exit_code,
    artifacts = EXCLUDED.artifacts,
    outputs = EXCLUDED.outputs,
    error_message = EXCLUDED.error_message,
    finished_at = EXCLUDED.finished_at
RETURNING id, run_id, step_key, revision, attempt, status, stdout, stderr, exit_code, artifacts, outputs, error_message, started_at, finished_at, created_at;

-- name: AppendStepAttemptLogs :exec
INSERT INTO workflow_step_attempts (
    run_id,
    step_key,
    revision,
    attempt,
    status,
    stdout,
    stderr,
    artifacts,
    outputs,
    started_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, '[]'::jsonb, '{}'::jsonb, $8
)
ON CONFLICT (run_id, step_key, revision, attempt) DO UPDATE SET
    stdout = workflow_step_attempts.stdout || EXCLUDED.stdout,
    stderr = workflow_step_attempts.stderr || EXCLUDED.stderr;

-- name: GetLatestStepAttempt :one
SELECT id, run_id, step_key, revision, attempt, status, stdout, stderr, exit_code, artifacts, outputs, error_message, started_at, finished_at, created_at
FROM workflow_step_attempts
WHERE run_id = $1 AND step_key = $2
ORDER BY revision DESC, attempt DESC
LIMIT 1;

-- name: GetLatestStepAttemptByRevision :one
SELECT id, run_id, step_key, revision, attempt, status, stdout, stderr, exit_code, artifacts, outputs, error_message, started_at, finished_at, created_at
FROM workflow_step_attempts
WHERE run_id = $1 AND step_key = $2 AND revision = $3
ORDER BY attempt DESC
LIMIT 1;

-- name: GetStepAttemptByRevisionAndAttempt :one
SELECT id, run_id, step_key, revision, attempt, status, stdout, stderr, exit_code, artifacts, outputs, error_message, started_at, finished_at, created_at
FROM workflow_step_attempts
WHERE run_id = $1 AND step_key = $2 AND revision = $3 AND attempt = $4;

-- name: ListStepAttempts :many
SELECT id, run_id, step_key, revision, attempt, status, stdout, stderr, exit_code, artifacts, outputs, error_message, started_at, finished_at, created_at
FROM workflow_step_attempts
WHERE run_id = $1 AND step_key = $2
ORDER BY revision ASC, attempt ASC;

-- name: InsertStepEvent :exec
INSERT INTO workflow_step_events (
    task_id,
    run_id,
    step_key,
    revision,
    attempt,
    seq,
    event_type,
    payload
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8
)
ON CONFLICT (task_id, seq) DO NOTHING;

-- name: ListStepEvents :many
SELECT id, task_id, run_id, step_key, revision, attempt, seq, event_type, payload, created_at
FROM workflow_step_events
WHERE run_id = $1
  AND step_key = $2
  AND revision = $3
  AND attempt = $4
  AND seq > $5
ORDER BY seq ASC;

-- name: GetLatestStepEventCoord :one
SELECT revision, attempt
FROM workflow_step_events
WHERE run_id = $1 AND step_key = $2
ORDER BY revision DESC, attempt DESC, seq DESC
LIMIT 1;
