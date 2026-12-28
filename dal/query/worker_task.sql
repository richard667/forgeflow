-- name: CreateWorkerTask :one
INSERT INTO worker_tasks (
    worker_id,
    run_id,
    step_run_id,
    step_key,
    task_type,
    status,
    payload
) VALUES (
    $1, $2, $3, $4, $5, 'queued', $6
)
RETURNING id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at;

-- name: ClaimNextWorkerTask :one
UPDATE worker_tasks
SET status = 'running', updated_at = NOW()
WHERE id = (
    SELECT wt.id
    FROM worker_tasks wt
    WHERE wt.worker_id = $1 AND wt.status = 'queued'
    ORDER BY wt.id ASC
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at;

-- name: GetWorkerTaskByID :one
SELECT id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at
FROM worker_tasks
WHERE id = $1 AND worker_id = $2;

-- name: AppendWorkerTaskLogs :one
UPDATE worker_tasks
SET
    stdout = stdout || $3,
    stderr = stderr || $4,
    updated_at = NOW()
WHERE id = $1 AND worker_id = $2
RETURNING id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at;

-- name: CompleteWorkerTask :one
UPDATE worker_tasks
SET
    status = $3,
    result = $4,
    updated_at = NOW()
WHERE id = $1 AND worker_id = $2 AND status IN ('queued', 'running')
RETURNING id, worker_id, run_id, step_run_id, step_key, task_type, status, payload, stdout, stderr, result, created_at, updated_at;

-- name: CancelWorkerTask :exec
UPDATE worker_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE id = $1 AND status IN ('queued', 'running');

-- name: CancelWorkerTasksByRunID :exec
UPDATE worker_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE run_id = $1 AND status IN ('queued', 'running');
