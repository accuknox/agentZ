-- +goose Up
CREATE INDEX chat_sessions_running_idx ON chat_sessions(updated_at) WHERE status <> 'idle';

-- +goose Down
DROP INDEX chat_sessions_running_idx;
