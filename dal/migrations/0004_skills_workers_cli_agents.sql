-- 0004_skills_workers_cli_agents.sql: Skill 管理库、Worker 节点与 CLI 发现、独立 CLI Agent 重构（Spec 004 & Spec 005）

CREATE TABLE IF NOT EXISTS skills (
    id          BIGSERIAL    PRIMARY KEY,
    key         TEXT         NOT NULL UNIQUE,
    name        TEXT         NOT NULL,
    description TEXT         NOT NULL DEFAULT '',
    content     TEXT         NOT NULL,
    files       JSONB        NOT NULL DEFAULT '[]'::jsonb,
    created_by  TEXT         NOT NULL,
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_skills_created_at_id
    ON skills (created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS workers (
    id                BIGSERIAL    PRIMARY KEY,
    name              TEXT         NOT NULL,
    token_hash        TEXT         NOT NULL,
    is_builtin        BOOLEAN      NOT NULL DEFAULT FALSE,
    revoked           BOOLEAN      NOT NULL DEFAULT FALSE,
    labels            JSONB        NOT NULL DEFAULT '[]'::jsonb,
    host_info         JSONB        NOT NULL DEFAULT '{}'::jsonb,
    work_root         TEXT         NOT NULL DEFAULT '',
    runtimes          JSONB        NOT NULL DEFAULT '[]'::jsonb,
    last_heartbeat_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    created_by        TEXT         NOT NULL DEFAULT 'system',
    created_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_workers_created_at_id
    ON workers (created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS worker_enroll_tokens (
    id             BIGSERIAL    PRIMARY KEY,
    token_hash     TEXT         NOT NULL UNIQUE,
    note           TEXT         NOT NULL DEFAULT '',
    labels         JSONB        NOT NULL DEFAULT '[]'::jsonb,
    expires_at     TIMESTAMPTZ  NOT NULL,
    used_at        TIMESTAMPTZ,
    used_worker_id BIGINT       REFERENCES workers(id) ON DELETE SET NULL,
    created_by     TEXT         NOT NULL,
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- 保留旧版 LLM Agent 表数据（如从 37354f0 升级），再创建新版 CLI Agent 表（R02 兼容升级）
DROP TABLE IF EXISTS agent_skills CASCADE;
ALTER INDEX IF EXISTS idx_agents_created_at_id RENAME TO idx_legacy_llm_agents_created_at_id;
ALTER INDEX IF EXISTS idx_agents_role_type RENAME TO idx_legacy_llm_agents_role_type;
ALTER TABLE IF EXISTS agents RENAME TO legacy_llm_agents;

CREATE TABLE agents (
    id              BIGSERIAL    PRIMARY KEY,
    key             TEXT         NOT NULL UNIQUE,
    name            TEXT         NOT NULL,
    description     TEXT         NOT NULL DEFAULT '',
    binding_mode    TEXT         NOT NULL DEFAULT 'dynamic', -- pinned | dynamic
    worker_id       BIGINT       REFERENCES workers(id) ON DELETE SET NULL,
    cli_type        TEXT         NOT NULL,                   -- claude | codex | opencode | gemini | custom
    node_labels     JSONB        NOT NULL DEFAULT '[]'::jsonb,
    agents_md       TEXT         NOT NULL DEFAULT '',
    system_prompt   TEXT         NOT NULL DEFAULT '',
    permission_mode TEXT         NOT NULL DEFAULT 'write_paths', -- readonly | write_paths | full_auto
    extra_args      JSONB        NOT NULL DEFAULT '[]'::jsonb,
    created_by      TEXT         NOT NULL,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_agents_created_at_id
    ON agents (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_agents_cli_type
    ON agents (cli_type);

CREATE INDEX IF NOT EXISTS idx_agents_worker_id
    ON agents (worker_id);

CREATE TABLE IF NOT EXISTS agent_skills (
    agent_id  BIGINT  NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    skill_id  BIGINT  NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    position  INT     NOT NULL DEFAULT 0,
    PRIMARY KEY (agent_id, skill_id)
);
