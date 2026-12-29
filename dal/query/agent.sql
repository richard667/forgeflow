-- name: CreateAgent :one
INSERT INTO agents (
    key,
    name,
    description,
    binding_mode,
    worker_id,
    cli_type,
    node_labels,
    agents_md,
    system_prompt,
    permission_mode,
    extra_args,
    created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
)
RETURNING id, key, name, description, binding_mode, worker_id, cli_type, node_labels, agents_md, system_prompt, permission_mode, extra_args, created_by, created_at, updated_at;

-- name: GetAgentByID :one
SELECT id, key, name, description, binding_mode, worker_id, cli_type, node_labels, agents_md, system_prompt, permission_mode, extra_args, created_by, created_at, updated_at
FROM agents
WHERE id = $1;

-- name: GetAgentByKey :one
SELECT id, key, name, description, binding_mode, worker_id, cli_type, node_labels, agents_md, system_prompt, permission_mode, extra_args, created_by, created_at, updated_at
FROM agents
WHERE key = $1;

-- name: UpdateAgent :one
UPDATE agents
SET
    name = $2,
    description = $3,
    binding_mode = $4,
    worker_id = $5,
    cli_type = $6,
    node_labels = $7,
    agents_md = $8,
    system_prompt = $9,
    permission_mode = $10,
    extra_args = $11,
    updated_at = NOW()
WHERE id = $1
RETURNING id, key, name, description, binding_mode, worker_id, cli_type, node_labels, agents_md, system_prompt, permission_mode, extra_args, created_by, created_at, updated_at;

-- name: DeleteAgent :execrows
DELETE FROM agents
WHERE id = $1;

-- name: DeleteAgentSkills :exec
DELETE FROM agent_skills
WHERE agent_id = $1;

-- name: InsertAgentSkill :exec
INSERT INTO agent_skills (agent_id, skill_id, position)
VALUES ($1, $2, $3)
ON CONFLICT (agent_id, skill_id) DO UPDATE SET position = EXCLUDED.position;

-- name: ListAgentSkills :many
SELECT s.id, s.key, s.name, s.description, s.content, s.files, s.created_by, s.created_at, s.updated_at
FROM agent_skills ags
JOIN skills s ON s.id = ags.skill_id
WHERE ags.agent_id = $1
ORDER BY ags.position ASC, s.id ASC;

-- name: ListSkillsByAgentIDs :many
SELECT ags.agent_id, s.id, s.key, s.name, s.description, s.content, s.files
FROM agent_skills ags
JOIN skills s ON s.id = ags.skill_id
WHERE ags.agent_id = ANY($1::bigint[])
ORDER BY ags.agent_id ASC, ags.position ASC, s.id ASC;
