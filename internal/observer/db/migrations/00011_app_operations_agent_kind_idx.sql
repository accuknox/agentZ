-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS observer_app_operations_agent_kind_idx;
CREATE INDEX CONCURRENTLY observer_app_operations_agent_kind_idx
  ON observer_app_operations (organization_id, workspace_id, client_id) WHERE agent_kind <> '';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS observer_app_operations_agent_kind_idx;
