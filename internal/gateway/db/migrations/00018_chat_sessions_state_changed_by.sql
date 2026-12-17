-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_state_changed_by_idx;
CREATE INDEX CONCURRENTLY chat_sessions_state_changed_by_idx ON chat_sessions(state_changed_by)
WHERE state_changed_by IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_state_changed_by_idx;
