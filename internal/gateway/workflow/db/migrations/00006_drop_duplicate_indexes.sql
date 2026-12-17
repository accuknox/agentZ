-- +goose NO TRANSACTION
-- +goose Up
-- Both duplicate their table's primary key.
DROP INDEX CONCURRENTLY IF EXISTS workflow_node_preferred_tools_node_idx;
DROP INDEX CONCURRENTLY IF EXISTS workflow_node_preferred_skills_node_idx;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS workflow_node_preferred_tools_node_idx;
CREATE INDEX CONCURRENTLY workflow_node_preferred_tools_node_idx
  ON workflow_node_preferred_tools (tenant_namespace, agent_name, workflow_name, node_name, ordinal);
DROP INDEX CONCURRENTLY IF EXISTS workflow_node_preferred_skills_node_idx;
CREATE INDEX CONCURRENTLY workflow_node_preferred_skills_node_idx
  ON workflow_node_preferred_skills (tenant_namespace, agent_name, workflow_name, node_name, ordinal);
