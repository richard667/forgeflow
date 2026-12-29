-- name: CreateWorkerControlTask :one
INSERT INTO worker_control_tasks (
    worker_id,
    project_id,
    kind,
    payload,
    status
)
SELECT
    w.id, $2, $3, $4, 'queued'
FROM workers w
WHERE w.id = $1
  AND w.revoked = FALSE
RETURNING id, worker_id, project_id, kind, payload, status, lease_id, leased_at, lease_expires_at, result, error_message, created_at, updated_at;

-- name: CountActiveWorkerControlLeases :one
SELECT COUNT(*)::bigint AS cnt
FROM worker_control_tasks
WHERE worker_id = $1
  AND status = 'running'
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at > NOW();

-- name: CountActiveWorkerShortControlLeases :one
SELECT COUNT(*)::bigint AS cnt
FROM worker_control_tasks
WHERE worker_id = $1
  AND kind <> 'assistant_turn'
  AND status = 'running'
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at > NOW();

-- name: CountActiveWorkerAssistantTurnLeases :one
SELECT COUNT(*)::bigint AS cnt
FROM worker_control_tasks
WHERE worker_id = $1
  AND kind = 'assistant_turn'
  AND status = 'running'
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at > NOW();

-- name: ClaimNextWorkerControlTask :one
UPDATE worker_control_tasks
SET
    status = 'running',
    lease_id = $2,
    leased_at = NOW(),
    lease_expires_at = $3,
    updated_at = NOW()
WHERE id = (
    SELECT ct.id
    FROM worker_control_tasks ct
    JOIN workers w ON w.id = ct.worker_id
    WHERE ct.worker_id = $1
      AND ct.status = 'queued'
      AND w.revoked = FALSE
      AND (
          (ct.kind <> 'assistant_turn' AND $4::boolean)
          OR (
              ct.kind = 'assistant_turn'
              AND $5::boolean
              AND NOT EXISTS (
                  SELECT 1
                  FROM worker_control_tasks running_at
                  WHERE running_at.worker_id = ct.worker_id
                    AND running_at.kind = 'assistant_turn'
                    AND running_at.status = 'running'
                    AND running_at.lease_expires_at IS NOT NULL
                    AND running_at.lease_expires_at > NOW()
                    AND running_at.payload->>'normalized_repo_path' = ct.payload->>'normalized_repo_path'
              )
          )
      )
    ORDER BY ct.id ASC
    LIMIT 1
    FOR UPDATE OF ct SKIP LOCKED
)
RETURNING id, worker_id, project_id, kind, payload, status, lease_id, leased_at, lease_expires_at, result, error_message, created_at, updated_at;

-- name: GetWorkerControlTaskByID :one
SELECT id, worker_id, project_id, kind, payload, status, lease_id, leased_at, lease_expires_at, result, error_message, created_at, updated_at
FROM worker_control_tasks
WHERE id = $1 AND worker_id = $2;

-- name: GetWorkerControlTaskByIDForUpdate :one
SELECT id, worker_id, project_id, kind, payload, status, lease_id, leased_at, lease_expires_at, result, error_message, created_at, updated_at
FROM worker_control_tasks
WHERE id = $1 AND worker_id = $2
FOR UPDATE;

-- name: RenewWorkerControlTaskLease :execrows
UPDATE worker_control_tasks
SET
    lease_expires_at = $3,
    updated_at = NOW()
WHERE id = $1
  AND worker_id = $2
  AND status = 'running'
  AND ($4 = '' OR lease_id = $4);

-- name: CompleteWorkerControlTask :one
UPDATE worker_control_tasks
SET
    status = $3,
    result = $4,
    error_message = $5,
    updated_at = NOW()
WHERE id = $1
  AND worker_id = $2
  AND status IN ('queued', 'running')
  AND lease_id = $6
  AND (lease_expires_at IS NULL OR lease_expires_at >= NOW())
RETURNING id, worker_id, project_id, kind, payload, status, lease_id, leased_at, lease_expires_at, result, error_message, created_at, updated_at;

-- name: CancelWorkerControlTask :exec
UPDATE worker_control_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE id = $1 AND status IN ('queued', 'running');

-- name: CancelWorkerControlTasksByWorkerID :exec
UPDATE worker_control_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE worker_id = $1 AND status IN ('queued', 'running');

-- name: CancelOrphanWorkerControlTasks :exec
UPDATE worker_control_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE status IN ('queued', 'running');

-- name: ReapExpiredWorkerControlTaskLeases :many
UPDATE worker_control_tasks
SET
    status = 'failed',
    error_message = 'worker lease expired',
    updated_at = NOW()
WHERE status = 'running'
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at < NOW()
RETURNING id, worker_id, project_id, kind, payload, status, lease_id, leased_at, lease_expires_at, result, error_message, created_at, updated_at;

-- name: CountActiveProjectControlTasks :one
SELECT COUNT(*)::bigint AS cnt
FROM worker_control_tasks
WHERE project_id = $1
  AND status IN ('queued', 'running');

-- name: CountActiveInPlaceAssistantTurns :one
SELECT COUNT(*)::bigint AS cnt
FROM worker_control_tasks
WHERE worker_id = $1
  AND kind = 'assistant_turn'
  AND status IN ('queued', 'running')
  AND payload->>'normalized_repo_path' = sqlc.arg(normalized_repo_path)::text;

-- name: CancelControlTasksBySessionID :exec
UPDATE worker_control_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE kind = 'assistant_turn'
  AND status IN ('queued', 'running')
  AND payload->>'session_id' = sqlc.arg(session_id)::text;

-- name: CancelControlTasksByOwnerUserID :exec
UPDATE worker_control_tasks
SET status = 'cancelled', updated_at = NOW()
WHERE kind = 'assistant_turn'
  AND status IN ('queued', 'running')
  AND payload->>'owner_user_id' = sqlc.arg(owner_user_id)::text;
