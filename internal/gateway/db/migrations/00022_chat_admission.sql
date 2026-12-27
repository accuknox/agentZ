-- +goose Up
CREATE SEQUENCE chat_dispatch_id;
ALTER TABLE chat_inputs
  ADD COLUMN agent_uid TEXT NOT NULL DEFAULT '',
  ADD COLUMN request_hash BYTEA NOT NULL DEFAULT '',
  ADD COLUMN dispatch_id BIGINT NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX chat_inputs_sending_idx ON chat_inputs(workspace_id, agent_name, session_id)
WHERE (state = 'sending' OR state = 'failed' AND message_id <> '') AND completed_at IS NULL;

-- +goose Down
DROP INDEX chat_inputs_sending_idx;
ALTER TABLE chat_inputs DROP COLUMN agent_uid, DROP COLUMN request_hash, DROP COLUMN dispatch_id;
DROP SEQUENCE chat_dispatch_id;
