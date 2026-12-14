-- +goose Up
-- An evaluation older than its Agent's row belonged to a deleted Agent of the same name.
DELETE FROM workflow_run_evaluations e
WHERE NOT EXISTS (
  SELECT 1 FROM agents a
  WHERE a.tenant_namespace = e.tenant_namespace
    AND a.agent_name = e.agent_name
    AND a.created_at <= e.created_at
);
ALTER TABLE workflow_run_evaluations
  ADD CONSTRAINT workflow_run_evaluations_agent_fkey
  FOREIGN KEY (tenant_namespace, agent_name)
  REFERENCES agents(tenant_namespace, agent_name)
  ON DELETE CASCADE;

-- +goose Down
ALTER TABLE workflow_run_evaluations DROP CONSTRAINT workflow_run_evaluations_agent_fkey;
