-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS dashboard_query_windows_start_idx;
CREATE INDEX CONCURRENTLY dashboard_query_windows_start_idx ON dashboard_query_windows (window_start);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS dashboard_query_windows_start_idx;
