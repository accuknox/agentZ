-- +goose Up
ALTER TYPE chat_input_origin ADD VALUE IF NOT EXISTS 'step_result';

ALTER TABLE chat_inputs
  ADD COLUMN workflow_name TEXT,
  ADD COLUMN workflow_run_name TEXT,
  ADD COLUMN stopped BOOLEAN NOT NULL DEFAULT false,
  DROP CONSTRAINT chat_inputs_background_ck,
  DROP COLUMN part_id,
  ADD CONSTRAINT chat_inputs_background_ck CHECK (
    (origin = 'user' AND source_id IS NULL AND completed_at IS NULL AND outcome IS NULL)
    OR (origin <> 'user' AND source_id IS NOT NULL)
  );

CREATE TYPE chat_step_delivery_state AS ENUM ('receiving', 'received', 'continued', 'suppressed');
CREATE TABLE chat_step_deliveries (
  run_uid TEXT NOT NULL,
  step_id TEXT NOT NULL,
  input_id UUID NOT NULL REFERENCES chat_inputs(id) ON DELETE CASCADE,
  state chat_step_delivery_state NOT NULL,
  message_id TEXT NOT NULL DEFAULT '',
  call_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (run_uid, step_id),
  CHECK (state NOT IN ('receiving', 'received') OR message_id <> '' AND call_id <> '')
);
CREATE INDEX chat_step_deliveries_input_idx ON chat_step_deliveries(input_id);

ALTER TABLE chat_session_participants DROP COLUMN first_messaged_at;

CREATE INDEX chat_sessions_running_idx ON chat_sessions(updated_at) WHERE status <> 'idle';

-- +goose StatementBegin
CREATE FUNCTION notify_gateway_session_revocation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' OR NEW.expires_at < OLD.expires_at
      OR NEW.user_id <> OLD.user_id OR NEW.id <> OLD.id THEN
    PERFORM pg_notify('agentz_stream_authorization',
      'session:' || encode(sha256(convert_to(OLD.id, 'UTF8')), 'hex'));
  END IF;
  RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER gateway_session_revocation
AFTER DELETE OR UPDATE OF expires_at, user_id, id ON sessions
FOR EACH ROW EXECUTE FUNCTION notify_gateway_session_revocation();

CREATE TRIGGER sessions_stream_authorization_truncate
AFTER TRUNCATE ON sessions
FOR EACH STATEMENT EXECUTE FUNCTION notify_stream_authorization();

-- Statement triggers fire for UPDATEs that match no rows, and every
-- notification drops every live stream, so notify only for changed rows.
-- Updates to workspaces and apikeys notify only when columns that authorize
-- access change; the rest are routine writes such as usage counters.
-- +goose StatementBegin
DO $$
DECLARE
  watched record;
  columns text;
BEGIN
  FOR watched IN SELECT * FROM (VALUES
    ('members', NULL),
    ('member_roles', NULL),
    ('team_roles', NULL),
    ('team_members', NULL),
    ('role_scopes', NULL),
    ('permission_grants', NULL),
    ('agent_owners', NULL),
    ('agent_shares', NULL),
    ('agent_share_grants', NULL),
    ('workspaces', 'id, organization_id, namespace, state, deleted_at'),
    ('api_key_scopes', NULL),
    ('api_key_targets', NULL),
    ('apikeys', 'id, reference_id, config_id, key, enabled, expires_at')
  ) AS t(name, authorizing)
  LOOP
    EXECUTE format('DROP TRIGGER %I ON %I', watched.name || '_stream_authorization', watched.name);
    EXECUTE format(
      'CREATE TRIGGER %I AFTER INSERT OR DELETE ON %I '
        'FOR EACH ROW EXECUTE FUNCTION notify_stream_authorization()',
      watched.name || '_stream_authorization', watched.name);
    columns := COALESCE(watched.authorizing, '*');
    EXECUTE format(
      'CREATE TRIGGER %I AFTER UPDATE ON %I FOR EACH ROW '
        'WHEN ((%s) IS DISTINCT FROM (%s)) EXECUTE FUNCTION notify_stream_authorization()',
      watched.name || '_stream_authorization_update', watched.name,
      regexp_replace(columns, '([a-z_*]+)', 'OLD.\1', 'g'),
      regexp_replace(columns, '([a-z_*]+)', 'NEW.\1', 'g'));
    EXECUTE format(
      'CREATE TRIGGER %I AFTER TRUNCATE ON %I '
        'FOR EACH STATEMENT EXECUTE FUNCTION notify_stream_authorization()',
      watched.name || '_stream_authorization_truncate', watched.name);
  END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
DECLARE
  watched text;
BEGIN
  FOREACH watched IN ARRAY ARRAY[
    'members', 'member_roles', 'team_roles', 'team_members', 'role_scopes',
    'permission_grants', 'agent_owners', 'agent_shares', 'agent_share_grants',
    'workspaces', 'api_key_scopes', 'api_key_targets', 'apikeys'
  ]
  LOOP
    EXECUTE format('DROP TRIGGER %I ON %I', watched || '_stream_authorization', watched);
    EXECUTE format('DROP TRIGGER %I ON %I', watched || '_stream_authorization_update', watched);
    EXECUTE format('DROP TRIGGER %I ON %I', watched || '_stream_authorization_truncate', watched);
    EXECUTE format(
      'CREATE TRIGGER %I AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON %I '
        'FOR EACH STATEMENT EXECUTE FUNCTION notify_stream_authorization()',
      watched || '_stream_authorization', watched);
  END LOOP;
END;
$$;
-- +goose StatementEnd

DROP TRIGGER sessions_stream_authorization_truncate ON sessions;
DROP TRIGGER gateway_session_revocation ON sessions;
DROP FUNCTION notify_gateway_session_revocation();

DROP INDEX chat_sessions_running_idx;

ALTER TABLE chat_session_participants
  ADD COLUMN first_messaged_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now();

DROP TABLE chat_step_deliveries;
DROP TYPE chat_step_delivery_state;

ALTER TABLE chat_inputs ADD COLUMN part_id TEXT;
UPDATE chat_inputs SET part_id = 'prt_' || replace(gen_random_uuid()::text, '-', '') WHERE origin <> 'user';
ALTER TABLE chat_inputs
  DROP CONSTRAINT chat_inputs_background_ck,
  ADD CONSTRAINT chat_inputs_background_ck CHECK (
    (origin = 'user' AND source_id IS NULL AND part_id IS NULL
      AND completed_at IS NULL AND outcome IS NULL)
    OR (origin <> 'user' AND source_id IS NOT NULL AND part_id IS NOT NULL)
  ),
  DROP COLUMN stopped,
  DROP COLUMN workflow_name,
  DROP COLUMN workflow_run_name;
