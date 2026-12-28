-- name: CreateSkill :one
INSERT INTO skills (
    key,
    name,
    description,
    content,
    files,
    created_by
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING id, key, name, description, content, files, created_by, created_at, updated_at;

-- name: GetSkillByID :one
SELECT id, key, name, description, content, files, created_by, created_at, updated_at
FROM skills
WHERE id = $1;

-- name: GetSkillByKey :one
SELECT id, key, name, description, content, files, created_by, created_at, updated_at
FROM skills
WHERE key = $1;

-- name: ListSkillsByKeys :many
SELECT id, key, name, description, content, files, created_by, created_at, updated_at
FROM skills
WHERE key = ANY($1::text[]);

-- name: UpdateSkill :one
UPDATE skills
SET
    name = $2,
    description = $3,
    content = $4,
    files = $5,
    updated_at = NOW()
WHERE id = $1
RETURNING id, key, name, description, content, files, created_by, created_at, updated_at;

-- name: DeleteSkill :execrows
DELETE FROM skills
WHERE id = $1;
