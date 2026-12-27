-- +goose Up
-- workflow_revisions keeps what was submitted for a workflow on a customer
-- cluster. configuration_changes records whether the cluster made it active.
CREATE TABLE workflow_revisions (
  operation_id UUID PRIMARY KEY REFERENCES configuration_changes(operation_id) ON DELETE CASCADE,
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  workflow_name TEXT NOT NULL,
  definition JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (tenant_namespace, agent_name) REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);
CREATE INDEX workflow_revisions_workflow_idx ON workflow_revisions(tenant_namespace, agent_name, workflow_name);

-- latest_id is the newest publication or deletion. active_id is the last one
-- the cluster confirmed, and active_etag what the next must replace.
CREATE TABLE workflow_publications (
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  workflow_name TEXT NOT NULL,
  latest_id UUID NOT NULL REFERENCES configuration_changes(operation_id),
  active_id UUID,
  active_etag TEXT NOT NULL DEFAULT '',
  active_at TIMESTAMPTZ,
  PRIMARY KEY (tenant_namespace, agent_name, workflow_name),
  FOREIGN KEY (tenant_namespace, agent_name) REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);

-- Each row is what a cluster last reported about one run.
CREATE TABLE workflow_runs (
  installation_id UUID NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
  run_uid TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  workflow_name TEXT NOT NULL,
  run_name TEXT NOT NULL,
  schedule_uid TEXT NOT NULL DEFAULT '',
  detail JSONB NOT NULL,
  delivery JSONB,
  created_at TIMESTAMPTZ NOT NULL,
  observed_at TIMESTAMPTZ NOT NULL,
  -- A stop the cluster has not confirmed yet.
  cancel_requested_by TEXT,
  delete_requested BOOLEAN NOT NULL DEFAULT false,
  PRIMARY KEY (installation_id, run_uid),
  FOREIGN KEY (tenant_namespace, agent_name) REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);
CREATE INDEX workflow_runs_workflow_idx ON workflow_runs(tenant_namespace, agent_name, workflow_name, created_at DESC);

-- +goose Down
DROP TABLE workflow_runs;
DROP TABLE workflow_publications;
DROP TABLE workflow_revisions;
