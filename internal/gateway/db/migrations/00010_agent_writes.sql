-- +goose Up
-- These tables use workspace IDs, so their foreign keys cannot lock the
-- namespace-scoped agent. Serialize admitted writes with the deletion mark.
-- +goose StatementBegin
CREATE FUNCTION require_active_agent() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM 1 FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
  WHERE w.id = NEW.workspace_id AND a.agent_name = NEW.agent_name
    AND a.deleting_at IS NULL
  FOR KEY SHARE OF a;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'agent is unavailable' USING ERRCODE = 'foreign_key_violation';
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER chat_session_agent BEFORE INSERT OR UPDATE OF locked ON chat_sessions
FOR EACH ROW EXECUTE FUNCTION require_active_agent();

CREATE TRIGGER chat_input_agent BEFORE INSERT ON chat_inputs
FOR EACH ROW EXECUTE FUNCTION require_active_agent();

CREATE TRIGGER chat_participant_agent BEFORE INSERT ON chat_session_participants
FOR EACH ROW EXECUTE FUNCTION require_active_agent();

CREATE TRIGGER share_agent BEFORE INSERT ON agent_shares
FOR EACH ROW EXECUTE FUNCTION require_active_agent();

-- +goose Down
DROP TRIGGER share_agent ON agent_shares;
DROP TRIGGER chat_participant_agent ON chat_session_participants;
DROP TRIGGER chat_input_agent ON chat_inputs;
DROP TRIGGER chat_session_agent ON chat_sessions;
DROP FUNCTION require_active_agent();
