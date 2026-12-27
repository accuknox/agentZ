-- +goose Up

-- Web and identity cascades can both delete a registration. Queue cleanup
-- with the original workspace UID before that binding can disappear.
-- +goose StatementBegin
CREATE FUNCTION observer_retire_external_agent() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO river_job(kind, queue, max_attempts, args)
  SELECT 'purge_external_agent', 'clusters', 25, jsonb_build_object(
    'installation_id', installation_id, 'organization_id', organization_id,
    'workspace_id', id, 'workspace_uid', worker_uid, 'client_id', OLD.client_id
  )
  FROM workspaces WHERE id = OLD.workspace_id AND organization_id = OLD.organization_id
    AND installation_id IS NOT NULL AND worker_uid IS NOT NULL AND deleted_at IS NULL;
  RETURN OLD;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER observer_retire_external_agent AFTER DELETE ON external_agents
  FOR EACH ROW WHEN (OLD.kind <> 'microsoft-copilot-studio')
  EXECUTE FUNCTION observer_retire_external_agent();

-- Different model responses can legitimately reuse a tool call ID, even
-- within a turn. Studio alone uses the tool identity for callback retries.
DROP INDEX observer_app_operations_tool_idx;
CREATE UNIQUE INDEX observer_app_operations_tool_idx
  ON observer_app_operations (organization_id, workspace_id, client_id, user_id, session_id, turn_id, tool_call_id)
  WHERE resource_kind = 'tool' AND agent_kind = 'microsoft-copilot-studio';

-- +goose Down
DROP INDEX observer_app_operations_tool_idx;
CREATE UNIQUE INDEX observer_app_operations_tool_idx
  ON observer_app_operations (organization_id, workspace_id, client_id, user_id, session_id, turn_id, tool_call_id)
  WHERE resource_kind = 'tool' AND session_id <> '' AND turn_id <> '';
DROP TRIGGER observer_retire_external_agent ON external_agents;
DROP FUNCTION observer_retire_external_agent();
