-- name: CreateAssistant :one
INSERT INTO assistants (
    key,
    name,
    description,
    provider,
    model,
    base_url,
    api_key_encrypted,
    api_key_masked,
    api_key_env,
    temperature,
    max_tokens,
    system_prompt,
    created_by,
    workspace_path,
    spec_dir
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15
)
RETURNING id, key, name, description, provider, model, base_url, api_key_encrypted, api_key_masked, api_key_env, temperature, max_tokens, system_prompt, created_by, created_at, updated_at, workspace_path, spec_dir;

-- name: GetAssistantByID :one
SELECT id, key, name, description, provider, model, base_url, api_key_encrypted, api_key_masked, api_key_env, temperature, max_tokens, system_prompt, created_by, created_at, updated_at, workspace_path, spec_dir
FROM assistants
WHERE id = $1;

-- name: GetAssistantByKey :one
SELECT id, key, name, description, provider, model, base_url, api_key_encrypted, api_key_masked, api_key_env, temperature, max_tokens, system_prompt, created_by, created_at, updated_at, workspace_path, spec_dir
FROM assistants
WHERE key = $1;

-- name: UpdateAssistant :one
UPDATE assistants
SET
    name = $2,
    description = $3,
    provider = $4,
    model = $5,
    base_url = $6,
    api_key_encrypted = $7,
    api_key_masked = $8,
    api_key_env = $9,
    temperature = $10,
    max_tokens = $11,
    system_prompt = $12,
    workspace_path = $13,
    spec_dir = $14,
    updated_at = NOW()
WHERE id = $1
RETURNING id, key, name, description, provider, model, base_url, api_key_encrypted, api_key_masked, api_key_env, temperature, max_tokens, system_prompt, created_by, created_at, updated_at, workspace_path, spec_dir;

-- name: DeleteAssistant :execrows
DELETE FROM assistants
WHERE id = $1;

-- name: DeleteAssistantSkills :exec
DELETE FROM assistant_skills
WHERE assistant_id = $1;

-- name: InsertAssistantSkill :exec
INSERT INTO assistant_skills (assistant_id, skill_id, position)
VALUES ($1, $2, $3)
ON CONFLICT (assistant_id, skill_id) DO UPDATE SET position = EXCLUDED.position;

-- name: ListAssistantSkills :many
SELECT s.id, s.key, s.name, s.description, s.content, s.files, s.created_by, s.created_at, s.updated_at
FROM assistant_skills asks
JOIN skills s ON s.id = asks.skill_id
WHERE asks.assistant_id = $1
ORDER BY asks.position ASC, s.id ASC;

-- name: ListSkillsByAssistantIDs :many
SELECT asks.assistant_id, s.id, s.key, s.name, s.description, s.content
FROM assistant_skills asks
JOIN skills s ON s.id = asks.skill_id
WHERE asks.assistant_id = ANY($1::bigint[])
ORDER BY asks.assistant_id ASC, asks.position ASC, s.id ASC;

-- name: CreateAssistantSession :one
INSERT INTO assistant_sessions (
    assistant_id,
    title,
    created_by,
    worker_id,
    workspace_path,
    spec_dir
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING id, assistant_id, title, created_by, created_at, updated_at, worker_id, workspace_path, spec_dir, project_id, cli_session_id;

-- name: GetAssistantSessionByID :one
SELECT id, assistant_id, title, created_by, created_at, updated_at, worker_id, workspace_path, spec_dir, project_id, cli_session_id
FROM assistant_sessions
WHERE id = $1 AND assistant_id = $2;

-- name: GetAssistantSessionByIDForUpdate :one
SELECT id, assistant_id, title, created_by, created_at, updated_at, worker_id, workspace_path, spec_dir, project_id, cli_session_id
FROM assistant_sessions
WHERE id = $1 AND assistant_id = $2
FOR UPDATE;

-- name: ListAssistantSessions :many
SELECT id, assistant_id, title, created_by, created_at, updated_at, worker_id, workspace_path, spec_dir, project_id, cli_session_id
FROM assistant_sessions
WHERE assistant_id = $1
ORDER BY updated_at DESC, id DESC;

-- name: UpdateAssistantSession :one
UPDATE assistant_sessions
SET
    title = COALESCE(NULLIF($3, ''), title),
    worker_id = $4,
    workspace_path = $5,
    spec_dir = $6,
    updated_at = NOW()
WHERE id = $1 AND assistant_id = $2
RETURNING id, assistant_id, title, created_by, created_at, updated_at, worker_id, workspace_path, spec_dir, project_id, cli_session_id;

-- name: TouchAssistantSession :one
UPDATE assistant_sessions
SET
    title = COALESCE(NULLIF($2, ''), title),
    updated_at = NOW()
WHERE id = $1
RETURNING id, assistant_id, title, created_by, created_at, updated_at, worker_id, workspace_path, spec_dir, project_id, cli_session_id;

-- name: DeleteAssistantSession :execrows
DELETE FROM assistant_sessions
WHERE id = $1 AND assistant_id = $2;

-- name: CreateAssistantMessage :one
INSERT INTO assistant_messages (
    session_id,
    role,
    content,
    thinking,
    tool_calls
) VALUES (
    $1, $2, $3, $4, $5
)
RETURNING id, session_id, role, content, created_at, thinking, tool_calls;

-- name: ListAssistantMessages :many
SELECT id, session_id, role, content, created_at, thinking, tool_calls
FROM assistant_messages
WHERE session_id = $1
ORDER BY id ASC;
