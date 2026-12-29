-- +goose Up
-- F08 / R55: 为 worker_tasks 绑定步骤 revision 与 attempt（强制 >= 1），杜绝零值覆盖与跨修订/重试日志污染。
ALTER TABLE worker_tasks
    ADD COLUMN IF NOT EXISTS revision INT NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS attempt INT NOT NULL DEFAULT 1;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chk_worker_tasks_revision_pos') THEN
        ALTER TABLE worker_tasks ADD CONSTRAINT chk_worker_tasks_revision_pos CHECK (revision >= 1);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chk_worker_tasks_attempt_pos') THEN
        ALTER TABLE worker_tasks ADD CONSTRAINT chk_worker_tasks_attempt_pos CHECK (attempt >= 1);
    END IF;
END $$;
