-- 0003_agents.sql: 独立 Agent 管理表（支持在工作流中按 key 重复引用）

CREATE TABLE IF NOT EXISTS agents (
    id                    BIGSERIAL        PRIMARY KEY,
    key                   TEXT             NOT NULL UNIQUE,
    name                  TEXT             NOT NULL,
    description           TEXT             NOT NULL DEFAULT '',
    role_type             TEXT             NOT NULL DEFAULT 'agent', -- agent | chat | both
    provider              TEXT             NOT NULL,
    model                 TEXT             NOT NULL,
    base_url              TEXT             NOT NULL DEFAULT '',
    api_key_env           TEXT             NOT NULL DEFAULT '',
    temperature           DOUBLE PRECISION,
    max_tokens            INT,
    system_prompt         TEXT             NOT NULL,
    default_output_format TEXT             NOT NULL DEFAULT 'text',  -- text | json
    created_by            TEXT             NOT NULL,
    created_at            TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ      NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_agents_created_at_id
    ON agents (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_agents_role_type
    ON agents (role_type);
