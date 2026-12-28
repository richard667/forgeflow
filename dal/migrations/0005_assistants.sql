-- 0005_assistants.sql: 平台独立 AI 小助手（加密托管 API Key）及多会话独立聊天表（Spec 006）

CREATE TABLE IF NOT EXISTS assistants (
    id                BIGSERIAL         PRIMARY KEY,
    key               TEXT              NOT NULL UNIQUE,
    name              TEXT              NOT NULL,
    description       TEXT              NOT NULL DEFAULT '',
    provider          TEXT              NOT NULL, -- openai_compatible | anthropic | huggingface
    model             TEXT              NOT NULL,
    base_url          TEXT              NOT NULL DEFAULT '',
    api_key_encrypted TEXT              NOT NULL DEFAULT '',
    api_key_masked    TEXT              NOT NULL DEFAULT '',
    api_key_env       TEXT              NOT NULL DEFAULT '',
    temperature       DOUBLE PRECISION,
    max_tokens        INT,
    system_prompt     TEXT              NOT NULL DEFAULT '',
    created_by        TEXT              NOT NULL,
    created_at        TIMESTAMPTZ       NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ       NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_assistants_created_at_id
    ON assistants (created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS assistant_skills (
    assistant_id BIGINT  NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    skill_id     BIGINT  NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    position     INT     NOT NULL DEFAULT 0,
    PRIMARY KEY (assistant_id, skill_id)
);

CREATE TABLE IF NOT EXISTS assistant_sessions (
    id           BIGSERIAL    PRIMARY KEY,
    assistant_id BIGINT       NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    title        TEXT         NOT NULL DEFAULT '新对话',
    created_by   TEXT         NOT NULL,
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_assistant_sessions_lookup
    ON assistant_sessions (assistant_id, updated_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS assistant_messages (
    id         BIGSERIAL    PRIMARY KEY,
    session_id BIGINT       NOT NULL REFERENCES assistant_sessions(id) ON DELETE CASCADE,
    role       TEXT         NOT NULL, -- user | assistant
    content    TEXT         NOT NULL,
    created_at TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_assistant_messages_session_id
    ON assistant_messages (session_id, id ASC);

-- R02 兼容升级：将 0004 保留的旧版 LLM Agent 档案无损迁移至 assistants 表
INSERT INTO assistants (
    key, name, description, provider, model, base_url, api_key_env,
    temperature, max_tokens, system_prompt, created_by, created_at, updated_at
)
SELECT
    key, name, description, provider, model, base_url, api_key_env,
    temperature, max_tokens, system_prompt, created_by, created_at, updated_at
FROM legacy_llm_agents
ON CONFLICT (key) DO NOTHING;
