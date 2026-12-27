-- +goose Up
-- Schedules of workspaces on customer clusters. Their clusters own and run
-- them. Each row keeps the summary its cluster last confirmed, without inputs,
-- and the pause or deletion the cluster has yet to apply. A deleted schedule's
-- row stays to identify results that arrive after it.
CREATE TABLE workflow_schedules (
  id UUID PRIMARY KEY,
  organization_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  installation_id UUID NOT NULL,
  agent_name TEXT NOT NULL,
  workflow_name TEXT NOT NULL,
  name TEXT NOT NULL,
  kubernetes_uid TEXT NOT NULL DEFAULT '',
  observation JSONB NOT NULL,
  observed_at TIMESTAMPTZ NOT NULL,
  restriction TEXT NOT NULL DEFAULT '' CHECK (restriction IN ('', 'suspend', 'delete')),
  restriction_sequence BIGINT NOT NULL DEFAULT 0,
  restricted_by TEXT NOT NULL DEFAULT '',
  restricted_at TIMESTAMPTZ,
  deleted_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX workflow_schedules_name_idx ON workflow_schedules(workspace_id, name) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX workflow_schedules_uid_idx ON workflow_schedules(workspace_id, kubernetes_uid) WHERE kubernetes_uid <> '';
CREATE INDEX workflow_schedules_restricted_idx ON workflow_schedules(workspace_id, agent_name)
WHERE restriction <> '' AND deleted_at IS NULL;

-- +goose Down
DROP TABLE workflow_schedules;
