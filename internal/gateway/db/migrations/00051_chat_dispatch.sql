-- +goose NO TRANSACTION
-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS chat_inputs_dispatch_idx;
CREATE INDEX CONCURRENTLY chat_inputs_dispatch_idx ON chat_inputs(workspace_id)
WHERE completed_at IS NULL AND (
  state IN ('queued', 'sending')
  OR (state = 'failed' AND message_id <> '')
  OR (origin <> 'user' AND state IN ('failed', 'delivered'))
);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_inputs_dispatch_idx;
