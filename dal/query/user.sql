-- name: CreateUser :one
INSERT INTO users (
    username,
    display_name,
    password_hash,
    role,
    disabled,
    token_version
) VALUES (
    $1, $2, $3, $4, $5, 1
)
RETURNING id, username, display_name, password_hash, role, disabled, token_version, created_at, updated_at;

-- name: CreateSeedAdminIfMissing :exec
INSERT INTO users (
    username,
    display_name,
    password_hash,
    role,
    disabled,
    token_version
) VALUES (
    $1, $2, $3, 'admin', FALSE, 1
)
ON CONFLICT (username) DO NOTHING;

-- name: GetUserByID :one
SELECT id, username, display_name, password_hash, role, disabled, token_version, created_at, updated_at
FROM users
WHERE id = $1;

-- name: GetUserByIDForUpdate :one
SELECT id, username, display_name, password_hash, role, disabled, token_version, created_at, updated_at
FROM users
WHERE id = $1
FOR UPDATE;

-- name: GetUserByUsername :one
SELECT id, username, display_name, password_hash, role, disabled, token_version, created_at, updated_at
FROM users
WHERE username = $1;

-- name: ListUsers :many
SELECT id, username, display_name, password_hash, role, disabled, token_version, created_at, updated_at
FROM users
ORDER BY created_at DESC, id DESC;

-- name: CountUsers :one
SELECT COUNT(*)::bigint AS cnt
FROM users;

-- name: ListActiveAdminsForUpdate :many
SELECT id
FROM users
WHERE role = 'admin' AND disabled = FALSE
FOR UPDATE;

-- name: UpdateUser :one
UPDATE users
SET
    display_name = $2,
    role = $3,
    disabled = $4,
    password_hash = $5,
    token_version = $6,
    updated_at = NOW()
WHERE id = $1
RETURNING id, username, display_name, password_hash, role, disabled, token_version, created_at, updated_at;

-- name: UpdateUserPassword :one
UPDATE users
SET
    password_hash = $2,
    token_version = token_version + 1,
    updated_at = NOW()
WHERE id = $1
RETURNING id, username, display_name, password_hash, role, disabled, token_version, created_at, updated_at;

-- name: DeleteUser :execrows
DELETE FROM users
WHERE id = $1;
