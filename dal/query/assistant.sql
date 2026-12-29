-- name: InsertDefaultAssistantConfigIfMissing :exec
INSERT INTO assistant_config (
    id,
    mode,
    name,
    cli_type,
    extra_args,
    provider,
    base_url,
    model,
    api_key_encrypted,
    api_key_masked,
    api_key_env,
    system_prompt
) VALUES (
    1,
    'cli',
    $1,
    'claude',
    '[]'::jsonb,
    'openai_compatible',
    '',
    '',
    '',
    '',
    '',
    $2
)
ON CONFLICT (id) DO NOTHING;

-- name: GetAssistantConfig :one
SELECT id, mode, name, cli_type, extra_args, provider, base_url, model, api_key_encrypted, api_key_masked, api_key_env, system_prompt, temperature, max_tokens, updated_at
FROM assistant_config
WHERE id = 1;

-- name: UpdateAssistantConfig :one
UPDATE assistant_config
SET
    mode = $1,
    name = $2,
    cli_type = $3,
    extra_args = $4,
    provider = $5,
    base_url = $6,
    model = $7,
    api_key_encrypted = $8,
    api_key_masked = $9,
    api_key_env = $10,
    system_prompt = $11,
    temperature = $12,
    max_tokens = $13,
    updated_at = NOW()
WHERE id = 1
RETURNING id, mode, name, cli_type, extra_args, provider, base_url, model, api_key_encrypted, api_key_masked, api_key_env, system_prompt, temperature, max_tokens, updated_at;

-- name: DeleteAssistantConfigSkills :exec
DELETE FROM assistant_config_skills
WHERE config_id = 1;

-- name: InsertAssistantConfigSkill :exec
INSERT INTO assistant_config_skills (config_id, skill_id, position)
VALUES (1, $1, $2)
ON CONFLICT (config_id, skill_id) DO UPDATE SET position = EXCLUDED.position;

-- name: ListAssistantConfigSkills :many
SELECT s.id, s.key, s.name, s.description, s.content, s.files, s.created_by, s.created_at, s.updated_at
FROM assistant_config_skills acs
JOIN skills s ON s.id = acs.skill_id
WHERE acs.config_id = 1
ORDER BY acs.position ASC, s.id ASC;

-- name: CreateAssistantSession :one
INSERT INTO assistant_sessions (
    owner_user_id,
    project_id,
    spec_dir,
    title,
    cli_session_id
) VALUES (
    $1, $2, $3, $4, ''
)
RETURNING id, owner_user_id, project_id, spec_dir, title, cli_session_id, created_at, updated_at;

-- name: GetAssistantSessionByIDAndOwner :one
SELECT id, owner_user_id, project_id, spec_dir, title, cli_session_id, created_at, updated_at
FROM assistant_sessions
WHERE id = $1 AND owner_user_id = $2;

-- name: GetAssistantSessionByIDAndOwnerForUpdate :one
SELECT id, owner_user_id, project_id, spec_dir, title, cli_session_id, created_at, updated_at
FROM assistant_sessions
WHERE id = $1 AND owner_user_id = $2
FOR UPDATE;

-- name: ListAssistantSessionsByOwner :many
SELECT id, owner_user_id, project_id, spec_dir, title, cli_session_id, created_at, updated_at
FROM assistant_sessions
WHERE owner_user_id = $1
ORDER BY updated_at DESC, id DESC;

-- name: UpdateAssistantSessionByOwner :one
UPDATE assistant_sessions
SET
    title = $3,
    project_id = $4,
    spec_dir = $5,
    cli_session_id = $6,
    updated_at = NOW()
WHERE id = $1 AND owner_user_id = $2
RETURNING id, owner_user_id, project_id, spec_dir, title, cli_session_id, created_at, updated_at;

-- name: TouchAssistantSessionAfterTurn :one
UPDATE assistant_sessions
SET
    title = COALESCE(NULLIF($2, ''), title),
    cli_session_id = $3,
    updated_at = NOW()
WHERE id = $1
RETURNING id, owner_user_id, project_id, spec_dir, title, cli_session_id, created_at, updated_at;

-- name: DeleteAssistantSessionByOwner :execrows
DELETE FROM assistant_sessions
WHERE id = $1 AND owner_user_id = $2;

-- name: CreateAssistantMessage :one
INSERT INTO assistant_messages (
    session_id,
    role,
    content,
    thinking,
    tool_calls,
    written_specs
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING id, session_id, role, content, thinking, tool_calls, written_specs, created_at;

-- name: ListAssistantMessages :many
SELECT id, session_id, role, content, thinking, tool_calls, written_specs, created_at
FROM assistant_messages
WHERE session_id = $1
ORDER BY id ASC;
