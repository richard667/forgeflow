-- name: CreateWorkerEnrollToken :one
INSERT INTO worker_enroll_tokens (
    token_hash,
    note,
    labels,
    expires_at,
    created_by
) VALUES (
    $1, $2, $3, $4, $5
)
RETURNING id, token_hash, note, labels, expires_at, used_at, used_worker_id, created_by, created_at;

-- name: GetWorkerEnrollTokenByHash :one
SELECT id, token_hash, note, labels, expires_at, used_at, used_worker_id, created_by, created_at
FROM worker_enroll_tokens
WHERE token_hash = $1;

-- name: ConsumeWorkerEnrollToken :execrows
UPDATE worker_enroll_tokens
SET used_at = NOW(), used_worker_id = $2
WHERE id = $1 AND used_at IS NULL AND expires_at > NOW();

-- name: CreateWorker :one
INSERT INTO workers (
    name,
    token_hash,
    is_builtin,
    revoked,
    labels,
    host_info,
    work_root,
    runtimes,
    last_heartbeat_at,
    created_by,
    allowed_roots,
    max_concurrency
) VALUES (
    $1, $2, $3, FALSE, $4, $5, $6, $7, NOW(), $8, $9, $10
)
RETURNING id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency;

-- name: GetWorkerByID :one
SELECT id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency
FROM workers
WHERE id = $1;

-- name: GetWorkerByIDForUpdate :one
SELECT id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency
FROM workers
WHERE id = $1
FOR UPDATE;

-- name: ListWorkersByIDs :many
SELECT id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency
FROM workers
WHERE id = ANY($1::bigint[]);

-- name: GetBuiltinWorker :one
SELECT id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency
FROM workers
WHERE is_builtin = TRUE
ORDER BY id ASC
LIMIT 1;

-- name: UpdateWorkerHeartbeat :one
UPDATE workers
SET
    labels = $2,
    host_info = $3,
    work_root = $4,
    runtimes = $5,
    allowed_roots = $6,
    max_concurrency = $7,
    last_heartbeat_at = NOW(),
    updated_at = NOW()
WHERE id = $1 AND revoked = FALSE
RETURNING id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency;

-- name: UpdateBuiltinWorkerCredential :one
UPDATE workers
SET
    name = $2,
    token_hash = $3,
    revoked = FALSE,
    labels = $4,
    host_info = $5,
    work_root = $6,
    runtimes = $7,
    allowed_roots = $8,
    max_concurrency = $9,
    last_heartbeat_at = NOW(),
    updated_at = NOW()
WHERE id = $1
RETURNING id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency;

-- name: RevokeWorker :one
UPDATE workers
SET
    revoked = TRUE,
    updated_at = NOW()
WHERE id = $1
RETURNING id, name, token_hash, is_builtin, revoked, labels, host_info, work_root, runtimes, last_heartbeat_at, created_by, created_at, updated_at, allowed_roots, max_concurrency;

-- name: CountWorkerReferences :one
SELECT
    (SELECT COUNT(*)::bigint FROM projects p WHERE p.worker_id = $1) AS project_count,
    (SELECT COUNT(*)::bigint FROM workflows w WHERE w.worker_id = $1) AS workflow_count,
    (SELECT COUNT(*)::bigint FROM agents a WHERE a.pinned_worker_id = $1) AS agent_count,
    (SELECT COUNT(*)::bigint FROM workflow_runs wr WHERE wr.worker_id = $1 AND wr.status IN (1, 2, 3, 7)) AS active_run_count,
    (SELECT COUNT(*)::bigint FROM assistant_sessions s WHERE s.worker_id = $1) AS session_count;

-- name: DeleteWorker :execrows
DELETE FROM workers
WHERE id = $1;
