-- 0008_assistant_workspace.sql: AI 小助手绑定代码仓库/本地目录与 Spec 输出子目录（Spec 006 B1/B6）

ALTER TABLE assistants
    ADD COLUMN IF NOT EXISTS workspace_path TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS spec_dir       TEXT NOT NULL DEFAULT 'docs/specs';
