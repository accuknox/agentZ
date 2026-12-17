-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS coding_operations_created_idx;
CREATE INDEX CONCURRENTLY coding_operations_created_idx ON coding_operations(created_at);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS coding_operations_created_idx;
