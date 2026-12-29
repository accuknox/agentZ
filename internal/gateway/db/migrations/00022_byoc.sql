-- +goose Up
CREATE SEQUENCE chat_dispatch_id;
ALTER TABLE chat_inputs
  ADD COLUMN agent_uid TEXT NOT NULL DEFAULT '',
  ADD COLUMN request_hash BYTEA NOT NULL DEFAULT '',
  ADD COLUMN dispatch_id BIGINT NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX chat_inputs_sending_idx ON chat_inputs(workspace_id, agent_name, session_id)
WHERE (state = 'sending' OR state = 'failed' AND message_id <> '') AND completed_at IS NULL;
CREATE INDEX chat_inputs_dispatch_idx ON chat_inputs(workspace_id)
WHERE completed_at IS NULL AND (
  state IN ('queued', 'sending')
  OR (state = 'failed' AND message_id <> '')
  OR (origin <> 'user' AND state IN ('failed', 'delivered'))
);

CREATE TYPE cluster_enrollment_retirement AS ENUM ('replaced', 'disconnected', 'cluster_in_use', 'wrong_cluster');

-- A worker may connect while its enrollment is confirmed and not retired.
CREATE TABLE cluster_enrollments (
  id UUID PRIMARY KEY,
  installation_id UUID NOT NULL REFERENCES installations(id),
  created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  expires_at TIMESTAMPTZ NOT NULL,
  confirmed_at TIMESTAMPTZ,
  retired_at TIMESTAMPTZ,
  retirement cluster_enrollment_retirement,
  CHECK ((retired_at IS NULL) = (retirement IS NULL))
);
CREATE UNIQUE INDEX cluster_enrollments_current_idx ON cluster_enrollments(installation_id)
WHERE retired_at IS NULL;
CREATE INDEX cluster_enrollments_latest_idx ON cluster_enrollments(installation_id, created_at DESC);

CREATE TABLE cluster_connections (
  installation_id UUID PRIMARY KEY REFERENCES installations(id) ON DELETE CASCADE,
  enrollment_id UUID NOT NULL REFERENCES cluster_enrollments(id) ON DELETE CASCADE,
  generation BIGINT NOT NULL,
  connector_id UUID NOT NULL,
  gateway_id UUID NOT NULL,
  gateway_addr TEXT NOT NULL,
  worker_version TEXT NOT NULL,
  protocol_min BIGINT NOT NULL,
  protocol_max BIGINT NOT NULL,
  last_contact_at TIMESTAMPTZ NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL,
  report_sequence BIGINT NOT NULL DEFAULT 0,
  ready BOOLEAN NOT NULL DEFAULT false,
  status JSONB,
  capacity JSONB
);

CREATE TABLE configuration_changes (
  sequence BIGSERIAL NOT NULL,
  operation_id UUID PRIMARY KEY,
  organization_id TEXT NOT NULL,
  installation_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  owner_uid TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  resource_id TEXT NOT NULL,
  action TEXT NOT NULL CHECK (action IN ('create', 'edit', 'delete')),
  digest TEXT NOT NULL,
  uid TEXT NOT NULL,
  generation BIGINT NOT NULL,
  predecessor TEXT NOT NULL,
  outcome TEXT NOT NULL DEFAULT 'pending' CHECK (outcome IN ('pending', 'saved', 'rejected', 'deleted')),
  revision TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT '',
  confirmed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  retry_at TIMESTAMPTZ NOT NULL DEFAULT now() + interval '1 minute'
);
CREATE UNIQUE INDEX configuration_pending ON configuration_changes(organization_id, installation_id, workspace_id, kind, name)
WHERE outcome = 'pending';
CREATE INDEX configuration_due ON configuration_changes(kind, retry_at) WHERE outcome = 'pending';
CREATE INDEX configuration_history ON configuration_changes(organization_id, installation_id, workspace_id, kind, name, sequence DESC)
WHERE outcome IN ('saved', 'deleted');

CREATE TYPE credential_state AS ENUM (
  'reserved', 'queued', 'accepted', 'active', 'replaced', 'closing', 'closed', 'removing', 'removed', 'abandoned'
);
CREATE TYPE credential_problem AS ENUM (
  'invalid_envelope', 'invalid_credential', 'key_unavailable', 'resource_gone', 'conflict', 'access_withdrawn'
);
CREATE TYPE credential_purpose AS ENUM ('create', 'replace');

-- A cluster's public encryption keys, named by RFC 7638 thumbprint. The
-- private keys never leave the cluster.
CREATE TABLE recipient_keys (
  id TEXT PRIMARY KEY,
  installation_id UUID NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
  public_key JSONB NOT NULL,
  proven_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  approved_at TIMESTAMPTZ,
  approved_by TEXT,
  retired_at TIMESTAMPTZ,
  CHECK ((approved_at IS NULL) = (approved_by IS NULL))
);
CREATE UNIQUE INDEX recipient_keys_active_idx ON recipient_keys(installation_id)
WHERE approved_at IS NOT NULL AND retired_at IS NULL;
CREATE UNIQUE INDEX recipient_keys_pending_idx ON recipient_keys(installation_id)
WHERE approved_at IS NULL AND retired_at IS NULL;

-- Each row is one credential revision for a customer cluster. problem stops
-- delivery until a person acts. Settled rows keep their receipt.
CREATE TABLE credential_operations (
  id UUID PRIMARY KEY,
  installation_id UUID NOT NULL REFERENCES installations(id),
  organization_id TEXT NOT NULL,
  workspace_id TEXT REFERENCES workspaces(id),
  kind TEXT NOT NULL,
  resource_id UUID NOT NULL,
  resource_name TEXT NOT NULL,
  resource_uid TEXT NOT NULL DEFAULT '',
  agent_name TEXT NOT NULL DEFAULT '',
  agent_uid TEXT NOT NULL DEFAULT '',
  configuration BYTEA NOT NULL,
  actor_id TEXT NOT NULL,
  purpose credential_purpose NOT NULL,
  expected_revision UUID,
  key_id TEXT NOT NULL REFERENCES recipient_keys(id),
  state credential_state NOT NULL DEFAULT 'reserved',
  problem credential_problem,
  descriptor BYTEA,
  envelope BYTEA,
  envelope_sha256 TEXT NOT NULL DEFAULT '',
  receipt JSONB,
  created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  submitted_at TIMESTAMPTZ,
  accepted_at TIMESTAMPTZ,
  activated_at TIMESTAMPTZ,
  settled_at TIMESTAMPTZ,
  CHECK ((purpose = 'replace') = (expected_revision IS NOT NULL)),
  CHECK (state NOT IN ('queued', 'accepted', 'active', 'replaced', 'removing') OR descriptor IS NOT NULL),
  CHECK (state <> 'queued' OR envelope IS NOT NULL),
  CHECK (envelope IS NULL OR state IN ('queued', 'closing')),
  CHECK (state NOT IN ('accepted', 'active', 'replaced', 'removing') OR receipt IS NOT NULL)
);
CREATE UNIQUE INDEX credential_operations_unresolved_idx ON credential_operations(resource_id)
WHERE state IN ('reserved', 'queued', 'accepted', 'closing');
CREATE UNIQUE INDEX credential_operations_active_idx ON credential_operations(resource_id)
WHERE state IN ('active', 'removing');
-- The first revision holds the name until its resource is removed.
CREATE UNIQUE INDEX credential_operations_name_idx ON credential_operations(
  installation_id, organization_id, coalesce(workspace_id, ''), kind, agent_uid, lower(resource_name)
) WHERE purpose = 'create' AND state NOT IN ('closed', 'removed');
CREATE INDEX credential_operations_current_idx ON credential_operations(
  installation_id, kind, coalesce(workspace_id, ''), agent_uid
) WHERE state IN ('queued', 'accepted', 'active', 'closing', 'removing');
CREATE INDEX credential_operations_resource_idx ON credential_operations(resource_id);
CREATE INDEX credential_operations_queued_idx ON credential_operations(installation_id, key_id)
WHERE envelope IS NOT NULL;

-- Each row binds one provider sign-in to the browser session that started it
-- and to one exact resource and target. It never holds a code or a token.
CREATE TABLE provider_authorizations (
  id UUID PRIMARY KEY,
  -- Set once the provider can send a callback.
  state_sha256 BYTEA UNIQUE,
  organization_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  installation_id UUID REFERENCES installations(id) ON DELETE CASCADE,
  actor_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  browser_session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  resource_name TEXT NOT NULL,
  -- The exact custody descriptor. Its operation is this row's ID.
  intent BYTEA NOT NULL,
  -- Public settings that finish the save.
  request JSONB NOT NULL,
  -- Set before the callback's code is relayed, so it is relayed once.
  answered_at TIMESTAMPTZ,
  expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX provider_authorizations_expiry_idx ON provider_authorizations(expires_at);
CREATE INDEX provider_authorizations_session_idx ON provider_authorizations(browser_session_id);

-- resource_id identifies an agent from its reservation on. An agent that has
-- one but no kubernetes_uid is still being created. observation is the summary
-- its target last confirmed, without instructions, environment or tools.
ALTER TABLE agents
  ADD COLUMN resource_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN observation JSONB,
  ADD COLUMN observed_at TIMESTAMPTZ;

ALTER TABLE chat_input_sessions
  ADD COLUMN stop_through BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN stop_actor TEXT NOT NULL DEFAULT '',
  ADD COLUMN stop_agent_uid TEXT NOT NULL DEFAULT '',
  ADD COLUMN stop_generation BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN stopped_at TIMESTAMPTZ;

-- A browser cannot send its bearer token when it navigates to a download.
-- file is the runtimepb.StepFile the user was allowed to read. Tickets live
-- for an hour, so they skip the WAL.
CREATE UNLOGGED TABLE download_tickets (
  ticket_hash BYTEA PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  browser_session_id TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  file BYTEA NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);

-- workflow_revisions stores immutable graphs. configuration_changes records publication outcomes.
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
  workflow_name TEXT NOT NULL CHECK (length(workflow_name) <= 32 AND workflow_name ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'),
  lock_state JSONB NOT NULL DEFAULT '{"locked":false,"version":0}' CHECK (jsonb_typeof(lock_state) = 'object'),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  title TEXT,
  summary TEXT,
  input_schema JSONB,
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
  delivery_status TEXT CHECK (delivery_status IN ('Enqueued', 'Undeliverable', 'Quiet')),
  PRIMARY KEY (installation_id, run_uid),
  FOREIGN KEY (tenant_namespace, agent_name) REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);
CREATE INDEX workflow_runs_workflow_idx ON workflow_runs(tenant_namespace, agent_name, workflow_name, created_at DESC);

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

-- Acknowledgments can be lost even after an agent and its history are purged.
CREATE TABLE workflow_result_receipts (
  installation_id UUID NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
  run_uid TEXT NOT NULL,
  digest BYTEA NOT NULL,
  outcome TEXT NOT NULL CHECK (outcome IN ('Enqueued', 'Undeliverable', 'Quiet')),
  PRIMARY KEY (installation_id, run_uid)
);

-- A lost provider reply cannot safely be obtained by sending the request again.
CREATE TABLE delegated_requests (
  grant_id TEXT NOT NULL REFERENCES delegation_grants(id) ON DELETE CASCADE,
  key_hash BYTEA NOT NULL,
  PRIMARY KEY (grant_id, key_hash)
);

-- The usage a customer cluster last reported, shown while it cannot be read.
-- It belongs to one incarnation of an agent and goes with its row.
CREATE TABLE agent_compute (
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  span TEXT NOT NULL CHECK (span IN ('1h', '6h', '12h', '24h')),
  kubernetes_uid TEXT NOT NULL,
  observed_at TIMESTAMPTZ NOT NULL,
  points JSONB NOT NULL,
  PRIMARY KEY (tenant_namespace, agent_name, span),
  FOREIGN KEY (tenant_namespace, agent_name) REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);

-- The end of an installation: confirmed by its cluster, which deletes the
-- installation, or given up without that confirmation. It can never be both,
-- and neither is undone.
CREATE TABLE installation_removals (
  installation_id UUID PRIMARY KEY REFERENCES installations(id),
  requested_by TEXT NOT NULL,
  requested_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  -- What the installation owned when it was frozen, without any credential.
  evidence JSONB NOT NULL,
  problem TEXT NOT NULL DEFAULT '',
  abandoned_at TIMESTAMPTZ,
  abandoned_by TEXT,
  CHECK ((abandoned_at IS NULL) = (abandoned_by IS NULL))
);

CREATE TABLE organization_removals (
  organization_id TEXT PRIMARY KEY REFERENCES organizations(id),
  requested_by TEXT NOT NULL,
  requested_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  evidence JSONB NOT NULL,
  problem TEXT NOT NULL DEFAULT '',
  completed_at TIMESTAMPTZ
);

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

-- Retiring an installation locks its row FOR UPDATE, so a reservation either
-- commits before the freeze and is part of it, or sees the removal here.
-- +goose StatementBegin
CREATE FUNCTION require_live_workspace() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  target UUID := nullif(to_jsonb(NEW)->>'installation_id', '')::uuid;
BEGIN
  IF NEW.workspace_id IS NOT NULL AND NEW.workspace_id <> '' THEN
    PERFORM FROM workspaces WHERE id = NEW.workspace_id AND organization_id = NEW.organization_id
      AND deleted_at IS NULL FOR SHARE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'workspace unavailable' USING ERRCODE = '23503', CONSTRAINT = 'reservation_live_workspace';
    END IF;
  END IF;
  IF target IS NOT NULL THEN
    PERFORM FROM installations WHERE id = target FOR KEY SHARE;
    PERFORM FROM installation_removals WHERE installation_id = target;
    IF FOUND THEN
      RAISE EXCEPTION 'installation unavailable' USING ERRCODE = '23503', CONSTRAINT = 'reservation_live_installation';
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
DROP TABLE workspace_removals, organization_removals, installation_removals, agent_compute, delegated_requests,
  workflow_result_receipts, workflow_schedules, workflow_runs, workflow_publications, workflow_revisions,
  download_tickets, provider_authorizations, credential_operations, recipient_keys, configuration_changes,
  cluster_connections, cluster_enrollments;
DROP TYPE credential_purpose, credential_problem, credential_state, cluster_enrollment_retirement;
ALTER TABLE chat_input_sessions
  DROP COLUMN stop_through, DROP COLUMN stop_actor, DROP COLUMN stop_agent_uid,
  DROP COLUMN stop_generation, DROP COLUMN stopped_at;
ALTER TABLE agents DROP COLUMN observed_at, DROP COLUMN observation, DROP COLUMN resource_id;
DROP INDEX chat_inputs_dispatch_idx, chat_inputs_sending_idx;
ALTER TABLE chat_inputs DROP COLUMN agent_uid, DROP COLUMN request_hash, DROP COLUMN dispatch_id;
DROP SEQUENCE chat_dispatch_id;
