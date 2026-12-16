-- +goose Up
-- Revocation removes ownership immediately. Only deleting the agent should
-- cascade to its dashboards, after the worker has drained their records.
CREATE UNIQUE INDEX dashboard_workspace_identity_idx
ON workspaces(id, organization_id, namespace);

ALTER TABLE dashboards
  DROP CONSTRAINT dashboards_workspace_id_agent_name_organization_id_fkey,
  ADD CONSTRAINT dashboards_workspace_fk
    FOREIGN KEY (workspace_id, organization_id, tenant_namespace)
    REFERENCES workspaces(id, organization_id, namespace) ON DELETE RESTRICT;

-- +goose Down
ALTER TABLE dashboards
  DROP CONSTRAINT dashboards_workspace_fk,
  ADD FOREIGN KEY (workspace_id, agent_name, organization_id)
    REFERENCES agent_owners(workspace_id, agent_name, organization_id) ON DELETE CASCADE;

DROP INDEX dashboard_workspace_identity_idx;
