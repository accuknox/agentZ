-- +goose NO TRANSACTION
-- +goose Up
-- observer_traces_session_started_trace_idx covers the same prefix.
DROP INDEX CONCURRENTLY IF EXISTS observer_traces_session_started_idx;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS observer_traces_session_started_idx;
CREATE INDEX CONCURRENTLY observer_traces_session_started_idx
  ON observer_traces (tenant_namespace, agent_name, started_at DESC);
