-- 0009_assistant_session_workspace.sql: 会话级绑定执行节点与代码仓库/目录路径（Spec 006 B4/B6）

ALTER TABLE assistant_sessions
    ADD COLUMN IF NOT EXISTS worker_id      BIGINT NULL REFERENCES workers(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS workspace_path TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS spec_dir       TEXT   NOT NULL DEFAULT 'docs/specs';
