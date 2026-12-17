-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS coding_operations_project_idx;
CREATE INDEX CONCURRENTLY coding_operations_project_idx ON coding_operations(project_id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS coding_operations_project_idx;
