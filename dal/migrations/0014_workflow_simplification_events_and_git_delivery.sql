-- 0014_workflow_simplification_events_and_git_delivery.sql: RFC 003 / Spec 001 / Spec 002 / Spec 003
-- 1. 纯流程 Workflow 模板瘦身：移除模板级 worker_id / workspace_path / workspace_mode（保留 default_project_id）
-- 2. Run 不可变 Project 快照、Git Branch-First 交付字段、原子版本产物指针 artifact_refs 与新 in_place 唯一索引
-- 3. StepRun 新增 base_commit / commit_sha / show_git_diff / review_files / retry_feedback，移除 cli_session_id
-- 4. 新增结构化观测事件表 workflow_step_events（按 (task_id, seq) 幂等去重）
-- 5. 删除已废弃的 workflow_chat_messages 表

ALTER TABLE workflows
    DROP COLUMN IF EXISTS worker_id,
    DROP COLUMN IF EXISTS workspace_path,
    DROP COLUMN IF EXISTS workspace_mode;

CREATE INDEX IF NOT EXISTS idx_workflows_default_project_id
    ON workflows (default_project_id);

ALTER TABLE workflow_runs
    ADD COLUMN IF NOT EXISTS project_key          TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS project_name         TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS repo_path            TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS normalized_repo_path TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS spec_path            TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS base_branch          TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS branch_name          TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS base_commit          TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS head_commit          TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS delivery_status      TEXT        NOT NULL DEFAULT 'none',
    ADD COLUMN IF NOT EXISTS merged_target_branch TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS merge_commit_sha     TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS merged_at            TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS merged_by            TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS diff_stat            TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS diff_patch           TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS artifact_refs        JSONB       NOT NULL DEFAULT '{}'::jsonb;

DROP INDEX IF EXISTS uq_workflow_runs_active_in_place;

CREATE UNIQUE INDEX IF NOT EXISTS uq_workflow_runs_active_in_place
    ON workflow_runs (worker_id, normalized_repo_path)
    WHERE worker_id IS NOT NULL
      AND workspace_mode = 'in_place'
      AND normalized_repo_path <> ''
      AND status IN (1, 2, 3);

CREATE INDEX IF NOT EXISTS idx_workflow_runs_project_spec
    ON workflow_runs (project_id, spec_path);

ALTER TABLE workflow_step_runs
    DROP COLUMN IF EXISTS cli_session_id,
    ADD COLUMN IF NOT EXISTS base_commit    TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS commit_sha     TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS show_git_diff  BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS review_files   JSONB   NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS retry_feedback TEXT    NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS workflow_step_events (
    id         BIGSERIAL   PRIMARY KEY,
    task_id    BIGINT      NOT NULL REFERENCES worker_tasks(id) ON DELETE CASCADE,
    run_id     BIGINT      NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    step_key   TEXT        NOT NULL,
    revision   INT         NOT NULL DEFAULT 1,
    attempt    INT         NOT NULL DEFAULT 1,
    seq        BIGINT      NOT NULL,
    event_type TEXT        NOT NULL,
    payload    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_workflow_step_events_task_seq UNIQUE (task_id, seq),
    CONSTRAINT uq_workflow_step_events_run_step_seq UNIQUE (run_id, step_key, revision, attempt, seq)
);

CREATE INDEX IF NOT EXISTS idx_workflow_step_events_lookup
    ON workflow_step_events (run_id, step_key, revision, attempt, seq ASC);

DROP TABLE IF EXISTS workflow_chat_messages;
