-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_agent_running_idx;
CREATE INDEX CONCURRENTLY chat_sessions_agent_running_idx ON chat_sessions(workspace_id, agent_name)
WHERE status <> 'idle';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_sessions_agent_running_idx;
