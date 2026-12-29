-- 0012_users_and_operator_attribution.sql: 小团队轻量多用户体系与操作人归属（RFC 004 / Spec 001 / Spec 002）

CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL   PRIMARY KEY,
    username      TEXT        NOT NULL UNIQUE,
    display_name  TEXT        NOT NULL,
    password_hash TEXT        NOT NULL,
    role          TEXT        NOT NULL CHECK (role IN ('admin', 'member')),
    disabled      BOOLEAN     NOT NULL DEFAULT FALSE,
    token_version BIGINT      NOT NULL DEFAULT 1,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_users_created_at_id
    ON users (created_at DESC, id DESC);

ALTER TABLE workflow_runs
    ADD COLUMN IF NOT EXISTS triggered_by_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE workflow_step_runs
    ADD COLUMN IF NOT EXISTS approved_by_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS approved_by         TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS approval_comment    TEXT NOT NULL DEFAULT '';
