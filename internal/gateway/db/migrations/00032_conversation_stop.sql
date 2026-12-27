-- +goose Up
ALTER TABLE chat_input_sessions
  ADD COLUMN stop_through BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN stop_actor TEXT NOT NULL DEFAULT '',
  ADD COLUMN stop_agent_uid TEXT NOT NULL DEFAULT '',
  ADD COLUMN stop_generation BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN stopped_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE chat_input_sessions
  DROP COLUMN stop_through, DROP COLUMN stop_actor, DROP COLUMN stop_agent_uid,
  DROP COLUMN stop_generation, DROP COLUMN stopped_at;
