-- name: CreateAgent :one
INSERT INTO agents (
    key,
    name,
    description,
    role_type,
    provider,
    model,
    base_url,
    api_key_env,
    temperature,
    max_tokens,
    system_prompt,
    default_output_format,
    created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
)
RETURNING id, key, name, description, role_type, provider, model, base_url, api_key_env, temperature, max_tokens, system_prompt, default_output_format, created_by, created_at, updated_at;

-- name: GetAgentByID :one
SELECT id, key, name, description, role_type, provider, model, base_url, api_key_env, temperature, max_tokens, system_prompt, default_output_format, created_by, created_at, updated_at
FROM agents
WHERE id = $1;

-- name: GetAgentByKey :one
SELECT id, key, name, description, role_type, provider, model, base_url, api_key_env, temperature, max_tokens, system_prompt, default_output_format, created_by, created_at, updated_at
FROM agents
WHERE key = $1;

-- name: UpdateAgent :one
UPDATE agents
SET
    name = $2,
    description = $3,
    role_type = $4,
    provider = $5,
    model = $6,
    base_url = $7,
    api_key_env = $8,
    temperature = $9,
    max_tokens = $10,
    system_prompt = $11,
    default_output_format = $12,
    updated_at = NOW()
WHERE id = $1
RETURNING id, key, name, description, role_type, provider, model, base_url, api_key_env, temperature, max_tokens, system_prompt, default_output_format, created_by, created_at, updated_at;

-- name: DeleteAgent :execrows
DELETE FROM agents
WHERE id = $1;
