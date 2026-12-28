-- 0001_init.sql: forgeflow 核心表结构（研发流程模板、执行实例、阶段执行记录）

CREATE TABLE IF NOT EXISTS workflows (
    id          BIGSERIAL PRIMARY KEY,
    key         TEXT        NOT NULL UNIQUE,
    name        TEXT        NOT NULL,
    description TEXT        NOT NULL DEFAULT '',
    status      SMALLINT    NOT NULL DEFAULT 1, -- 1: draft, 2: active, 3: archived
    definition  JSONB       NOT NULL DEFAULT '{}'::jsonb,
    version     INT         NOT NULL DEFAULT 1,
    created_by  TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_workflows_created_at_id
    ON workflows (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_workflows_status_created_at_id
    ON workflows (status, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS workflow_runs (
    id               BIGSERIAL PRIMARY KEY,
    workflow_id      BIGINT      NOT NULL REFERENCES workflows(id),
    workflow_version INT         NOT NULL,
    status           SMALLINT    NOT NULL DEFAULT 1, -- 1: pending, 2: running, 3: waiting_approval, 4: succeeded, 5: failed, 6: cancelled
    trigger_type     SMALLINT    NOT NULL DEFAULT 1, -- 1: manual, 2: webhook, 3: schedule
    triggered_by     TEXT        NOT NULL,
    params           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    started_at       TIMESTAMPTZ,
    finished_at      TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_workflow_runs_workflow_id_created_at
    ON workflow_runs (workflow_id, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS workflow_step_runs (
    id            BIGSERIAL PRIMARY KEY,
    run_id        BIGINT      NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    step_key      TEXT        NOT NULL,
    status        SMALLINT    NOT NULL DEFAULT 1,
    output        JSONB       NOT NULL DEFAULT '{}'::jsonb,
    error_message TEXT,
    started_at    TIMESTAMPTZ,
    finished_at   TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (run_id, step_key)
);
