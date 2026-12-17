-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS dashboard_temporal_records_recorded_idx;
CREATE INDEX CONCURRENTLY dashboard_temporal_records_recorded_idx ON dashboard_temporal_records (recorded_at, id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS dashboard_temporal_records_recorded_idx;
