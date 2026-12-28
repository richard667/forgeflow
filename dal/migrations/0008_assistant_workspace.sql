-- +goose Up
-- Spec 006 B1/B6: AI 小助手绑定代码仓库/本地目录与 Spec 输出子目录
ALTER TABLE assistants
    ADD COLUMN IF NOT EXISTS workspace_path TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS spec_dir       TEXT NOT NULL DEFAULT 'docs/specs';

-- +goose Down
ALTER TABLE assistants
    DROP COLUMN IF EXISTS spec_dir,
    DROP COLUMN IF EXISTS workspace_path;
