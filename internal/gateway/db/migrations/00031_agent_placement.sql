-- +goose Up
-- resource_id identifies an agent from its reservation on. An agent that has
-- one but no kubernetes_uid is still being created. observation is the summary
-- its target last confirmed, without instructions, environment or tools.
ALTER TABLE agents
  ADD COLUMN resource_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN observation JSONB,
  ADD COLUMN observed_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE agents
  DROP COLUMN observed_at,
  DROP COLUMN observation,
  DROP COLUMN resource_id;
