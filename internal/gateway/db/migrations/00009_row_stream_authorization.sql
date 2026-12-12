-- +goose Up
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
DROP TRIGGER sessions_stream_authorization_truncate ON sessions;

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
