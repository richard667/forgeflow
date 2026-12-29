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
    workspace_mode
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
)
RETURNING id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id;

-- name: GetRunByID :one
SELECT id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id
FROM workflow_runs
WHERE id = $1;

-- name: GetRunByIDForUpdate :one
SELECT id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id
FROM workflow_runs
WHERE id = $1
FOR UPDATE;

-- name: CountActiveInPlaceRuns :one
SELECT COUNT(*)::bigint AS cnt
FROM workflow_runs
WHERE worker_id = $1
  AND workspace_dir = $2
  AND workspace_mode = 'in_place'
  AND status IN (1, 2, 3, 7);

-- name: UpdateRunWorkspace :exec
UPDATE workflow_runs
SET workspace_dir = $2
WHERE id = $1;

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
RETURNING id, workflow_id, workflow_version, status, trigger_type, triggered_by, params, started_at, finished_at, created_at, definition_snapshot, workspace_dir, outputs, error_message, worker_id, workspace_mode, triggered_by_user_id, project_id;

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
    attempt
) VALUES (
    $1, $2, $3, $4, $5, $6, $7
)
RETURNING id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, cli_session_id, approved_by_user_id, approved_by, approval_comment;

-- name: GetStepRun :one
SELECT id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, cli_session_id, approved_by_user_id, approved_by, approval_comment
FROM workflow_step_runs
WHERE run_id = $1 AND step_key = $2;

-- name: ListStepRunsByRunID :many
SELECT id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, cli_session_id, approved_by_user_id, approved_by, approval_comment
FROM workflow_step_runs
WHERE run_id = $1
ORDER BY id ASC;

-- name: UpdateStepRunCLISessionID :exec
UPDATE workflow_step_runs
SET cli_session_id = $3
WHERE run_id = $1 AND step_key = $2;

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
RETURNING id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, cli_session_id, approved_by_user_id, approved_by, approval_comment;

-- name: UpdateStepRunState :one
UPDATE workflow_step_runs
SET
    status = $3,
    revision = $4,
    attempt = $5,
    exit_code = $6,
    output = $7,
    error_message = $8,
    started_at = $9,
    finished_at = $10
WHERE run_id = $1 AND step_key = $2
RETURNING id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, cli_session_id, approved_by_user_id, approved_by, approval_comment;

-- name: UpdateStepRunStateIfActive :one
UPDATE workflow_step_runs
SET
    status = $3,
    attempt = $5,
    exit_code = $6,
    output = $7,
    error_message = $8,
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
RETURNING workflow_step_runs.id, workflow_step_runs.run_id, workflow_step_runs.step_key, workflow_step_runs.status, workflow_step_runs.output, workflow_step_runs.error_message, workflow_step_runs.started_at, workflow_step_runs.finished_at, workflow_step_runs.created_at, workflow_step_runs.step_type, workflow_step_runs.revision, workflow_step_runs.attempt, workflow_step_runs.exit_code, workflow_step_runs.cli_session_id, workflow_step_runs.approved_by_user_id, workflow_step_runs.approved_by, workflow_step_runs.approval_comment;

-- name: CompareAndSwapStepStatus :one
UPDATE workflow_step_runs
SET status = $3
WHERE run_id = $1 AND step_key = $2 AND status = $4
RETURNING id, run_id, step_key, status, output, error_message, started_at, finished_at, created_at, step_type, revision, attempt, exit_code, cli_session_id, approved_by_user_id, approved_by, approval_comment;

-- name: ResetStepRunForRevision :exec
UPDATE workflow_step_runs
SET
    status = $3,
    revision = $4,
    attempt = 0,
    exit_code = NULL,
    output = '{}'::jsonb,
    error_message = NULL,
    started_at = NULL,
    finished_at = NULL
WHERE run_id = $1 AND step_key = $2;

-- name: CancelIncompleteStepRuns :exec
UPDATE workflow_step_runs
SET
    status = 6,
    finished_at = COALESCE(finished_at, NOW())
WHERE run_id = $1 AND status IN (1, 2, 3, 7);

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

-- name: CreateChatMessage :one
INSERT INTO workflow_chat_messages (
    run_id,
    step_key,
    revision,
    turn,
    role,
    content,
    ready_to_complete,
    draft_spec
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8
)
RETURNING id, run_id, step_key, revision, turn, role, content, ready_to_complete, draft_spec, created_at;

-- name: ListChatMessages :many
SELECT id, run_id, step_key, revision, turn, role, content, ready_to_complete, draft_spec, created_at
FROM workflow_chat_messages
WHERE run_id = $1 AND step_key = $2
ORDER BY id ASC;

-- name: GetLatestDraftSpec :one
SELECT draft_spec
FROM workflow_chat_messages
WHERE run_id = $1 AND step_key = $2 AND revision = $3 AND draft_spec IS NOT NULL AND draft_spec <> ''
ORDER BY id DESC
LIMIT 1;

-- name: GetLatestAssistantChatMessage :one
SELECT id, run_id, step_key, revision, turn, role, content, ready_to_complete, draft_spec, created_at
FROM workflow_chat_messages
WHERE run_id = $1 AND step_key = $2 AND revision = $3 AND role = 'assistant'
ORDER BY id DESC
LIMIT 1;

-- name: GetMaxChatTurn :one
SELECT COALESCE(MAX(turn), 0)::int AS max_turn
FROM workflow_chat_messages
WHERE run_id = $1 AND step_key = $2;
