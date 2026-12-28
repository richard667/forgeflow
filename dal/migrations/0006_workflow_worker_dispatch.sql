-- 0006_workflow_worker_dispatch.sql: Workflow 绑定 Worker/工作目录策略、Run 亲和与 Worker 长轮询任务表（Spec 001 B9, Spec 002 B14/B15, Spec 003 B11/B12）

ALTER TABLE workflows
    ADD COLUMN IF NOT EXISTS worker_id      BIGINT REFERENCES workers(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS workspace_path TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS workspace_mode TEXT   NOT NULL DEFAULT 'isolated_copy';

ALTER TABLE workflow_runs
    ADD COLUMN IF NOT EXISTS worker_id      BIGINT REFERENCES workers(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS workspace_mode TEXT   NOT NULL DEFAULT 'isolated_copy';

ALTER TABLE workflow_step_runs
    ADD COLUMN IF NOT EXISTS cli_session_id TEXT   NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS worker_tasks (
    id          BIGSERIAL    PRIMARY KEY,
    worker_id   BIGINT       NOT NULL REFERENCES workers(id) ON DELETE CASCADE,
    run_id      BIGINT       NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    step_run_id BIGINT       NOT NULL REFERENCES workflow_step_runs(id) ON DELETE CASCADE,
    step_key    TEXT         NOT NULL,
    task_type   TEXT         NOT NULL, -- command | agent | harness | chat_turn
    status      TEXT         NOT NULL DEFAULT 'queued', -- queued | running | succeeded | failed | cancelled
    payload     JSONB        NOT NULL DEFAULT '{}'::jsonb,
    stdout      TEXT         NOT NULL DEFAULT '',
    stderr      TEXT         NOT NULL DEFAULT '',
    result      JSONB        NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_worker_tasks_poll
    ON worker_tasks (worker_id, status, id ASC);

CREATE INDEX IF NOT EXISTS idx_worker_tasks_run_id
    ON worker_tasks (run_id);
