-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS chat_inputs_pending_head_idx;
CREATE INDEX CONCURRENTLY chat_inputs_pending_head_idx ON chat_inputs(workspace_id, agent_name, session_id)
WHERE (state IN ('queued', 'sending', 'failed') AND (origin = 'user' OR completed_at IS NULL))
  OR (origin <> 'user' AND state = 'delivered' AND completed_at IS NULL);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_inputs_pending_head_idx;
