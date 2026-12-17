-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS observer_app_operations_run_id_idx;
CREATE INDEX CONCURRENTLY observer_app_operations_run_id_idx
  ON observer_app_operations (run_id, start_time, id) WHERE run_id IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS observer_app_operations_run_id_idx;
