-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_parent_idx;
CREATE INDEX CONCURRENTLY chat_sessions_parent_idx ON chat_sessions(workspace_id, agent_name, parent_session_id)
WHERE parent_session_id IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_parent_idx;
