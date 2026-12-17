-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_cleanup_idx;
CREATE INDEX CONCURRENTLY chat_sessions_cleanup_idx ON chat_sessions(workspace_id, agent_name, session_id)
WHERE parent_session_id IS NULL AND cleanup_completed_at IS NULL AND (deleting OR pending_title IS NOT NULL);
DROP INDEX CONCURRENTLY IF EXISTS chat_input_sessions_stopping_idx;
CREATE INDEX CONCURRENTLY chat_input_sessions_stopping_idx ON chat_input_sessions(workspace_id, agent_name, session_id)
WHERE stopping;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_input_sessions_stopping_idx;
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_cleanup_idx;
