-- RFC 002 / Spec 006: 收敛 AI 小助手为全局单实例（assistant_config id=1）+ 按团队成员 owner_user_id 隔离的多会话仓库级对话（CLI spec_only 护栏 + 可选精简 llm_api）。

DROP TABLE IF EXISTS assistant_messages CASCADE;
DROP TABLE IF EXISTS assistant_sessions CASCADE;
DROP TABLE IF EXISTS assistant_skills CASCADE;
DROP TABLE IF EXISTS assistants CASCADE;

CREATE TABLE assistant_config (
    id                SMALLINT PRIMARY KEY CHECK (id = 1),
    mode              TEXT NOT NULL DEFAULT 'cli' CHECK (mode IN ('cli', 'llm_api')),
    name              TEXT NOT NULL DEFAULT 'forgeflow 需求小助手',
    cli_type          TEXT NOT NULL DEFAULT 'claude',
    extra_args        JSONB NOT NULL DEFAULT '[]'::jsonb,
    provider          TEXT NOT NULL DEFAULT 'openai_compatible',
    base_url          TEXT NOT NULL DEFAULT '',
    model             TEXT NOT NULL DEFAULT '',
    api_key_encrypted TEXT NOT NULL DEFAULT '',
    api_key_masked    TEXT NOT NULL DEFAULT '',
    api_key_env       TEXT NOT NULL DEFAULT '',
    system_prompt     TEXT NOT NULL DEFAULT '',
    temperature       DOUBLE PRECISION,
    max_tokens        INT,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE assistant_config_skills (
    config_id SMALLINT NOT NULL REFERENCES assistant_config(id) ON DELETE CASCADE,
    skill_id  BIGINT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    position  INT NOT NULL DEFAULT 0,
    PRIMARY KEY (config_id, skill_id)
);

CREATE TABLE assistant_sessions (
    id             BIGSERIAL PRIMARY KEY,
    owner_user_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    project_id     BIGINT REFERENCES projects(id) ON DELETE SET NULL,
    spec_dir       TEXT NOT NULL DEFAULT '',
    title          TEXT NOT NULL DEFAULT '新对话',
    cli_session_id TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_assistant_sessions_owner_updated
    ON assistant_sessions (owner_user_id, updated_at DESC, id DESC);
CREATE INDEX idx_assistant_sessions_project
    ON assistant_sessions (project_id)
    WHERE project_id IS NOT NULL;

CREATE TABLE assistant_messages (
    id            BIGSERIAL PRIMARY KEY,
    session_id    BIGINT NOT NULL REFERENCES assistant_sessions(id) ON DELETE CASCADE,
    role          TEXT NOT NULL,
    content       TEXT NOT NULL,
    thinking      TEXT NOT NULL DEFAULT '',
    tool_calls    JSONB NOT NULL DEFAULT '[]'::jsonb,
    written_specs JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_assistant_messages_session
    ON assistant_messages (session_id, id ASC);
