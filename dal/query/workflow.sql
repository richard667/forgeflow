-- name: CreateWorkflow :one
INSERT INTO workflows (
    key,
    name,
    description,
    status,
    definition,
    worker_id,
    workspace_path,
    workspace_mode,
    created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING id, key, name, description, status, definition, version, created_by, created_at, updated_at, worker_id, workspace_path, workspace_mode, default_project_id;

-- name: GetWorkflowByID :one
SELECT id, key, name, description, status, definition, version, created_by, created_at, updated_at, worker_id, workspace_path, workspace_mode, default_project_id
FROM workflows
WHERE id = $1;

-- name: GetWorkflowByKey :one
SELECT id, key, name, description, status, definition, version, created_by, created_at, updated_at, worker_id, workspace_path, workspace_mode, default_project_id
FROM workflows
WHERE key = $1;

-- name: UpdateWorkflow :one
UPDATE workflows
SET
    name = $2,
    description = $3,
    status = $4,
    definition = $5,
    worker_id = $6,
    workspace_path = $7,
    workspace_mode = $8,
    version = version + 1,
    updated_at = NOW()
WHERE id = $1
RETURNING id, key, name, description, status, definition, version, created_by, created_at, updated_at, worker_id, workspace_path, workspace_mode, default_project_id;

-- name: UpdateWorkflowIfVersion :one
UPDATE workflows
SET
    name = $2,
    description = $3,
    status = $4,
    definition = $5,
    worker_id = $6,
    workspace_path = $7,
    workspace_mode = $8,
    version = version + 1,
    updated_at = NOW()
WHERE id = $1
  AND version = $9
RETURNING id, key, name, description, status, definition, version, created_by, created_at, updated_at, worker_id, workspace_path, workspace_mode, default_project_id;

-- name: DeleteWorkflow :execrows
DELETE FROM workflows
WHERE id = $1;
