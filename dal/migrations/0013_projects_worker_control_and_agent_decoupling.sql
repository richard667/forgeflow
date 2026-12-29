-- 0013_projects_worker_control_and_agent_decoupling.sql: RFC 001 / Spec 004 / Spec 007
-- 1. Worker 目录安全围栏 allowed_roots 与服务端并发上限 max_concurrency
-- 2. Worker 步骤任务 Lease 租约字段（worker_tasks）与独立高优先级控制通道表（worker_control_tasks）
-- 3. 一等资源 Project 代码仓库资产表（projects）
-- 4. 跨节点可复用 CLI Agent 模型重构（agents.pinned_worker_id，移除 binding_mode / worker_id / node_labels）
-- 5. 为 workflows / workflow_runs / assistant_sessions 预置外键关联列（ON DELETE SET NULL）

ALTER TABLE workers
    ADD COLUMN IF NOT EXISTS allowed_roots   JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS max_concurrency INT   NOT NULL DEFAULT 4;

ALTER TABLE worker_tasks
    ADD COLUMN IF NOT EXISTS lease_id         TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS leased_at        TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS lease_expires_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_worker_tasks_worker_status_lease
    ON worker_tasks (worker_id, status, lease_expires_at);

CREATE TABLE IF NOT EXISTS projects (
    id                   BIGSERIAL   PRIMARY KEY,
    key                  TEXT        NOT NULL UNIQUE,
    name                 TEXT        NOT NULL,
    description          TEXT        NOT NULL DEFAULT '',
    worker_id            BIGINT      NOT NULL REFERENCES workers(id) ON DELETE RESTRICT,
    repo_path            TEXT        NOT NULL,
    normalized_repo_path TEXT        NOT NULL,
    default_branch       TEXT        NOT NULL DEFAULT '',
    spec_dir             TEXT        NOT NULL DEFAULT 'docs/specs',
    workspace_mode       TEXT        NOT NULL DEFAULT 'git_worktree',
    created_by           TEXT        NOT NULL DEFAULT '',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_projects_worker_normalized_repo UNIQUE (worker_id, normalized_repo_path)
);

CREATE INDEX IF NOT EXISTS idx_projects_created_at_id
    ON projects (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_projects_worker_id
    ON projects (worker_id);

CREATE TABLE IF NOT EXISTS worker_control_tasks (
    id               BIGSERIAL   PRIMARY KEY,
    worker_id        BIGINT      NOT NULL REFERENCES workers(id) ON DELETE CASCADE,
    project_id       BIGINT      REFERENCES projects(id) ON DELETE SET NULL,
    kind             TEXT        NOT NULL,
    payload          JSONB       NOT NULL DEFAULT '{}'::jsonb,
    status           TEXT        NOT NULL DEFAULT 'queued',
    lease_id         TEXT        NOT NULL DEFAULT '',
    leased_at        TIMESTAMPTZ,
    lease_expires_at TIMESTAMPTZ,
    result           JSONB,
    error_message    TEXT        NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_worker_control_tasks_worker_status_id
    ON worker_control_tasks (worker_id, status, id);

CREATE INDEX IF NOT EXISTS idx_worker_control_tasks_status_lease
    ON worker_control_tasks (status, lease_expires_at);

CREATE INDEX IF NOT EXISTS idx_worker_control_tasks_project_status
    ON worker_control_tasks (project_id, status);

ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS pinned_worker_id BIGINT REFERENCES workers(id) ON DELETE RESTRICT;

DROP INDEX IF EXISTS idx_agents_worker_id;

ALTER TABLE agents
    DROP COLUMN IF EXISTS binding_mode,
    DROP COLUMN IF EXISTS worker_id,
    DROP COLUMN IF EXISTS node_labels;

CREATE INDEX IF NOT EXISTS idx_agents_pinned_worker_id
    ON agents (pinned_worker_id);

ALTER TABLE workflows
    ADD COLUMN IF NOT EXISTS default_project_id BIGINT REFERENCES projects(id) ON DELETE SET NULL;

ALTER TABLE workflow_runs
    ADD COLUMN IF NOT EXISTS project_id BIGINT REFERENCES projects(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_workflow_runs_project_status
    ON workflow_runs (project_id, status);

ALTER TABLE assistant_sessions
    ADD COLUMN IF NOT EXISTS project_id     BIGINT REFERENCES projects(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS cli_session_id TEXT   NOT NULL DEFAULT '';
