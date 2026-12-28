-- 0002_execution_and_ai.sql: 扩展执行实例快照、步骤尝试日志与多轮需求对话表（向后兼容 0001_init.sql）

ALTER TABLE workflow_runs
    ADD COLUMN IF NOT EXISTS definition_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS workspace_dir       TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS outputs             JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS error_message       TEXT;

ALTER TABLE workflow_step_runs
    ADD COLUMN IF NOT EXISTS step_type TEXT NOT NULL DEFAULT 'command',
    ADD COLUMN IF NOT EXISTS revision  INT  NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS attempt   INT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS exit_code INT;

CREATE TABLE IF NOT EXISTS workflow_step_attempts (
    id            BIGSERIAL   PRIMARY KEY,
    run_id        BIGINT      NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    step_key      TEXT        NOT NULL,
    revision      INT         NOT NULL DEFAULT 1,
    attempt       INT         NOT NULL DEFAULT 1,
    status        SMALLINT    NOT NULL DEFAULT 2,
    stdout        TEXT        NOT NULL DEFAULT '',
    stderr        TEXT        NOT NULL DEFAULT '',
    exit_code     INT,
    artifacts     JSONB       NOT NULL DEFAULT '[]'::jsonb,
    outputs       JSONB       NOT NULL DEFAULT '{}'::jsonb,
    error_message TEXT,
    started_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at   TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (run_id, step_key, revision, attempt)
);

CREATE INDEX IF NOT EXISTS idx_workflow_step_attempts_run_step
    ON workflow_step_attempts (run_id, step_key, revision DESC, attempt DESC);

CREATE TABLE IF NOT EXISTS workflow_chat_messages (
    id                BIGSERIAL   PRIMARY KEY,
    run_id            BIGINT      NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    step_key          TEXT        NOT NULL,
    revision          INT         NOT NULL DEFAULT 1,
    turn              INT         NOT NULL,
    role              TEXT        NOT NULL,
    content           TEXT        NOT NULL,
    ready_to_complete BOOLEAN     NOT NULL DEFAULT FALSE,
    draft_spec        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_workflow_chat_messages_run_step
    ON workflow_chat_messages (run_id, step_key, id ASC);
