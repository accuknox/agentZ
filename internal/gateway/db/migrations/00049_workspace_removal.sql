-- +goose Up
CREATE TABLE workspace_removals (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id),
  installation_id UUID,
  namespace TEXT NOT NULL,
  uid TEXT NOT NULL,
  evidence JSONB NOT NULL,
  phase TEXT NOT NULL DEFAULT 'requested',
  problem TEXT NOT NULL DEFAULT ''
);

-- Both organization retirement and individual deletion hold the workspace
-- lock here, before revoking memberships. Never copy a credential or input.
-- +goose StatementBegin
CREATE FUNCTION freeze_workspace_removal() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO workspace_removals(workspace_id, installation_id, namespace, uid, evidence)
  SELECT OLD.id, OLD.installation_id, OLD.namespace, coalesce(OLD.worker_uid, ''), jsonb_build_object(
    'agents', (SELECT jsonb_agg(jsonb_build_object('name', a.agent_name, 'uid', a.kubernetes_uid,
        'resource_id', a.resource_id, 'created_at', a.created_at, 'owner', o.owner_user_id))
      FROM agents a LEFT JOIN agent_owners o ON o.workspace_id = OLD.id AND o.agent_name = a.agent_name
      WHERE a.tenant_namespace = OLD.namespace),
    'grants', (SELECT jsonb_agg(g) FROM permission_grants g WHERE workspace_id = OLD.id),
    'shares', (SELECT jsonb_agg(to_jsonb(s) || jsonb_build_object('capability', g.capability))
      FROM agent_shares s LEFT JOIN agent_share_grants g ON g.share_id = s.id WHERE s.workspace_id = OLD.id),
    'keys', (SELECT jsonb_agg(api_key_id) FROM api_key_scopes WHERE workspace_id = OLD.id AND revoked_at IS NULL),
    'inherited', (SELECT jsonb_agg(r) FROM workspace_inherited_resources r WHERE workspace_id = OLD.id),
    'resources', (SELECT jsonb_agg(c) FROM (
      SELECT DISTINCT ON (kind, name) kind, name, uid, resource_id, operation_id, outcome, action, digest
      FROM configuration_changes WHERE workspace_id = OLD.id AND organization_id = OLD.organization_id
        AND outcome <> 'rejected' ORDER BY kind, name, sequence DESC
    ) c WHERE outcome <> 'deleted'),
    'credentials', (SELECT jsonb_agg(jsonb_build_object('id', id, 'resource_id', resource_id,
        'uid', resource_uid, 'state', state)) FROM credential_operations
      WHERE workspace_id = OLD.id AND state NOT IN ('closed', 'removed', 'replaced')),
    'schedules', (SELECT jsonb_agg(jsonb_build_object('name', name, 'uid', kubernetes_uid, 'resource_id', id))
      FROM workflow_schedules WHERE workspace_id = OLD.id AND deleted_at IS NULL),
    'runs', (SELECT jsonb_agg(jsonb_build_object('name', run_name, 'uid', run_uid))
      FROM workflow_runs WHERE tenant_namespace = OLD.namespace AND delivery_status IS NULL),
    'inputs', (SELECT jsonb_agg(id) FROM chat_inputs WHERE workspace_id = OLD.id AND
      (state IN ('queued', 'sending', 'failed') OR (origin <> 'user' AND completed_at IS NULL)))
  );
  DELETE FROM provider_authorizations WHERE workspace_id = OLD.id;
  DELETE FROM download_tickets WHERE workspace_id = OLD.id;
  PERFORM pg_notify('agentz_stream_authorization', '');
  RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER workspace_removal AFTER UPDATE OF deleted_at ON workspaces
  FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL)
  EXECUTE FUNCTION freeze_workspace_removal();

-- Serialize reservations already authorized by an earlier request with the freeze.
-- +goose StatementBegin
CREATE FUNCTION require_live_workspace() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.workspace_id IS NOT NULL AND NEW.workspace_id <> '' THEN
    PERFORM FROM workspaces WHERE id = NEW.workspace_id AND organization_id = NEW.organization_id
      AND deleted_at IS NULL FOR SHARE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'workspace unavailable' USING ERRCODE = '23503', CONSTRAINT = 'reservation_live_workspace';
    END IF;
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER live_configuration BEFORE INSERT ON configuration_changes
  FOR EACH ROW EXECUTE FUNCTION require_live_workspace();
CREATE TRIGGER live_credential BEFORE INSERT ON credential_operations
  FOR EACH ROW EXECUTE FUNCTION require_live_workspace();
CREATE TRIGGER live_authorization BEFORE INSERT ON provider_authorizations
  FOR EACH ROW EXECUTE FUNCTION require_live_workspace();
CREATE TRIGGER live_schedule BEFORE INSERT ON workflow_schedules
  FOR EACH ROW EXECUTE FUNCTION require_live_workspace();

-- +goose Down
DROP TRIGGER live_schedule ON workflow_schedules;
DROP TRIGGER live_authorization ON provider_authorizations;
DROP TRIGGER live_credential ON credential_operations;
DROP TRIGGER live_configuration ON configuration_changes;
DROP FUNCTION require_live_workspace();
DROP TRIGGER workspace_removal ON workspaces;
DROP FUNCTION freeze_workspace_removal();
DROP TABLE workspace_removals;
