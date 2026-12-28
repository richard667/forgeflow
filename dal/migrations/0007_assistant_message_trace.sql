-- 0007_assistant_message_trace.sql: 为 AI 小助手对话消息持久化思考过程与工具调用轨迹（Spec 006 B4/B5）

ALTER TABLE assistant_messages
    ADD COLUMN IF NOT EXISTS thinking   TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS tool_calls JSONB NOT NULL DEFAULT '[]'::jsonb;
