-- name: CreateProject :one
INSERT INTO projects (
    key,
    name,
    description,
    worker_id,
    repo_path,
    normalized_repo_path,
    default_branch,
    spec_dir,
    workspace_mode,
    created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING id, key, name, description, worker_id, repo_path, normalized_repo_path, default_branch, spec_dir, workspace_mode, created_by, created_at, updated_at;

-- name: GetProjectByID :one
SELECT id, key, name, description, worker_id, repo_path, normalized_repo_path, default_branch, spec_dir, workspace_mode, created_by, created_at, updated_at
FROM projects
WHERE id = $1;

-- name: GetProjectByIDForUpdate :one
SELECT id, key, name, description, worker_id, repo_path, normalized_repo_path, default_branch, spec_dir, workspace_mode, created_by, created_at, updated_at
FROM projects
WHERE id = $1
FOR UPDATE;

-- name: GetProjectByKey :one
SELECT id, key, name, description, worker_id, repo_path, normalized_repo_path, default_branch, spec_dir, workspace_mode, created_by, created_at, updated_at
FROM projects
WHERE key = $1;

-- name: UpdateProject :one
UPDATE projects
SET
    name = $2,
    description = $3,
    worker_id = $4,
    repo_path = $5,
    normalized_repo_path = $6,
    default_branch = $7,
    spec_dir = $8,
    workspace_mode = $9,
    updated_at = NOW()
WHERE id = $1
RETURNING id, key, name, description, worker_id, repo_path, normalized_repo_path, default_branch, spec_dir, workspace_mode, created_by, created_at, updated_at;

-- name: CountActiveProjectRuns :one
SELECT COUNT(*)::bigint AS cnt
FROM workflow_runs
WHERE project_id = $1
  AND status IN (1, 2, 3, 7);

-- name: ClearAssistantSessionsByProjectID :exec
UPDATE assistant_sessions
SET
    project_id = NULL,
    cli_session_id = '',
    spec_dir = '',
    updated_at = NOW()
WHERE project_id = $1;

-- name: DeleteProject :execrows
DELETE FROM projects
WHERE id = $1;
