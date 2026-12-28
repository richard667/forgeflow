-- 0010_p0_hardening.sql: 修复 0008/0009 历史缺列（R01）及 in_place 原地执行硬并发互斥索引（R06）

ALTER TABLE assistants
    ADD COLUMN IF NOT EXISTS workspace_path TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS spec_dir       TEXT NOT NULL DEFAULT 'docs/specs';

ALTER TABLE assistant_sessions
    ADD COLUMN IF NOT EXISTS worker_id      BIGINT NULL REFERENCES workers(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS workspace_path TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS spec_dir       TEXT   NOT NULL DEFAULT 'docs/specs';

-- R06: 同一 (worker_id, workspace_dir) 仅允许一个非终态 in_place Run（1=pending, 2=running, 3=waiting_approval, 7=waiting_input）
CREATE UNIQUE INDEX IF NOT EXISTS uq_workflow_runs_active_in_place
    ON workflow_runs (worker_id, workspace_dir)
    WHERE worker_id IS NOT NULL
      AND workspace_mode = 'in_place'
      AND workspace_dir <> ''
      AND status IN (1, 2, 3, 7);
