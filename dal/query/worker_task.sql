-- name: CreateWorkerTask :one
INSERT INTO worker_tasks (
    worker_id,
    run_id,
    step_run_id,
    step_key,
    task_type,
    status,
    payload,
    revision,
    attempt
)
SELECT
    w.id, $2, $3, $4, $5, 'queued', $6, $7, $8
FROM workers w
WHERE w.id = $1
  AND w.revoked = FALSE
RETURNING id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at, revision, attempt, lease_id, leased_at, lease_expires_at;

-- name: CountActiveWorkerStepLeases :one
SELECT COUNT(*)::bigint AS cnt
FROM worker_tasks
WHERE worker_id = $1
  AND status = 'running'
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at > NOW();

-- name: CountActiveWorkerStepLeasesByWorkerIDs :many
SELECT worker_id, COUNT(*)::bigint AS cnt
FROM worker_tasks
WHERE worker_id = ANY($1::bigint[])
  AND status = 'running'
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at > NOW()
GROUP BY worker_id;

-- name: ClaimNextWorkerTask :one
UPDATE worker_tasks
SET
    status = 'running',
    lease_id = $2,
    leased_at = NOW(),
    lease_expires_at = $3,
    updated_at = NOW()
WHERE id = (
    SELECT wt.id
    FROM worker_tasks wt
    JOIN workflow_runs r ON r.id = wt.run_id
    JOIN workflow_step_runs sr ON sr.id = wt.step_run_id
    JOIN workers w ON w.id = wt.worker_id
    WHERE wt.worker_id = $1
      AND wt.status = 'queued'
      AND w.revoked = FALSE
      AND r.status IN (1, 2, 3, 7)
      AND sr.status IN (1, 2, 7)
      AND sr.revision = wt.revision
    ORDER BY wt.id ASC
    LIMIT 1
    FOR UPDATE OF wt SKIP LOCKED
)
RETURNING id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at, revision, attempt, lease_id, leased_at, lease_expires_at;

-- name: RenewWorkerTaskLease :execrows
UPDATE worker_tasks
SET
    lease_expires_at = $3,
    updated_at = NOW()
WHERE id = $1
  AND worker_id = $2
  AND status = 'running'
  AND ($4 = '' OR lease_id = $4);

-- name: ReapExpiredWorkerTaskLeases :many
UPDATE worker_tasks
SET
    status = 'failed',
    result = $1,
    updated_at = NOW()
WHERE status = 'running'
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at < NOW()
RETURNING id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at, revision, attempt, lease_id, leased_at, lease_expires_at;

-- name: GetWorkerTaskByID :one
SELECT id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at, revision, attempt, lease_id, leased_at, lease_expires_at
FROM worker_tasks
WHERE id = $1 AND worker_id = $2;

-- name: GetWorkerTaskByIDForUpdate :one
SELECT id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at, revision, attempt, lease_id, leased_at, lease_expires_at
FROM worker_tasks
WHERE id = $1 AND worker_id = $2
FOR UPDATE;

-- name: AppendWorkerTaskLogs :one
UPDATE worker_tasks
SET
    stdout = stdout || $3,
    stderr = stderr || $4,
    updated_at = NOW()
WHERE worker_tasks.id = $1
  AND worker_tasks.worker_id = $2
  AND worker_tasks.status IN ('queued', 'running')
  AND EXISTS (
      SELECT 1 FROM workflow_step_runs sr
      WHERE sr.id = worker_tasks.step_run_id
        AND sr.revision = worker_tasks.revision
  )
RETURNING worker_tasks.id, worker_tasks.worker_id, worker_tasks.run_id, worker_tasks.step_run_id, worker_tasks.step_key, worker_tasks.revision, worker_tasks.attempt;

-- name: CompleteWorkerTask :one
UPDATE worker_tasks
SET
    status = $3,
    result = $4,
    updated_at = NOW()
WHERE worker_tasks.id = $1
  AND worker_tasks.worker_id = $2
  AND worker_tasks.status IN ('queued', 'running')
  AND worker_tasks.lease_id = $5
  AND (worker_tasks.lease_expires_at IS NULL OR worker_tasks.lease_expires_at >= NOW())
  AND EXISTS (
      SELECT 1 FROM workflow_runs r
      WHERE r.id = worker_tasks.run_id
        AND r.status IN (1, 2, 3, 7)
  )
  AND EXISTS (
      SELECT 1 FROM workflow_step_runs sr
      WHERE sr.id = worker_tasks.step_run_id
        AND sr.revision = worker_tasks.revision
  )
RETURNING worker_tasks.id, worker_tasks.worker_id, worker_tasks.run_id, worker_tasks.step_run_id, worker_tasks.step_key, worker_tasks.task_type, worker_tasks.status, worker_tasks.payload, worker_tasks.stdout, worker_tasks.stderr, worker_tasks.result, worker_tasks.created_at, worker_tasks.updated_at, worker_tasks.revision, worker_tasks.attempt, worker_tasks.lease_id, worker_tasks.leased_at, worker_tasks.lease_expires_at;

-- name: CancelWorkerTask :exec
UPDATE worker_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE id = $1 AND status IN ('queued', 'running');

-- name: CancelWorkerTasksByRunID :exec
UPDATE worker_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE run_id = $1 AND status IN ('queued', 'running');

-- name: CancelWorkerTasksByRunAndStepKeys :exec
UPDATE worker_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE run_id = $1
  AND step_key = ANY($2::text[])
  AND status IN ('queued', 'running');

-- name: CancelWorkerTasksByWorkerID :exec
UPDATE worker_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE worker_id = $1 AND status IN ('queued', 'running');

-- name: CancelOrphanWorkerTasks :exec
UPDATE worker_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE status IN ('queued', 'running');
