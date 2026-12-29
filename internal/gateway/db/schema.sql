CREATE TABLE agents(
  tenant_namespace TEXT NOT NULL
    CHECK (tenant_namespace <> ''),
  agent_name TEXT NOT NULL
    CHECK (
      length(agent_name) <= 32 AND
      agent_name ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'
    ),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  kubernetes_uid TEXT NOT NULL DEFAULT '',
  deleting_at TIMESTAMPTZ,
  deletion_job_id BIGINT,
  resource_id TEXT NOT NULL DEFAULT '',
  observation JSONB,
  observed_at TIMESTAMPTZ,
  PRIMARY KEY(tenant_namespace, agent_name)
);

CREATE INDEX agents_tenant_created_idx
ON agents(tenant_namespace, created_at, agent_name);

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TYPE chat_session_kind AS ENUM('chat', 'workflow_run');
CREATE TYPE chat_session_status AS ENUM('idle', 'busy', 'retry');
CREATE TYPE chat_session_group_by AS ENUM('none', 'agent', 'status', 'date', 'project');

CREATE TABLE chat_sessions (
  pinned boolean NOT NULL DEFAULT false,
  locked boolean NOT NULL DEFAULT false,
  state_version bigint NOT NULL DEFAULT 0,
  state_changed_by text REFERENCES users(id) ON DELETE SET NULL,
  state_changed_at timestamptz,
  workspace_id TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  session_id TEXT NOT NULL,
  parent_session_id TEXT,
  title TEXT NOT NULL,
  pending_title TEXT,
  archived_at TIMESTAMPTZ,
  snoozed_until TIMESTAMPTZ,
  resumed_at TIMESTAMPTZ,
  woke_at TIMESTAMPTZ,
  kind chat_session_kind NOT NULL DEFAULT 'chat',
  status chat_session_status NOT NULL DEFAULT 'idle',
  source_created_at TIMESTAMP WITH TIME ZONE NOT NULL,
  source_updated_at TIMESTAMP WITH TIME ZONE NOT NULL,
  created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now(),
  updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now(),
  deleting BOOLEAN NOT NULL DEFAULT false,
  cleanup_completed_at TIMESTAMPTZ,
  generation BIGINT NOT NULL DEFAULT 0,
  CONSTRAINT chat_sessions_workspace_id_agent_name_session_id_pk
    PRIMARY KEY(workspace_id, agent_name, session_id),
  CONSTRAINT chat_sessions_workspace_id_workspaces_id_fk
    FOREIGN KEY(workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
  CONSTRAINT chat_sessions_agent_name_ck
    CHECK (NULLIF(BTRIM(agent_name), '') IS NOT NULL),
  CONSTRAINT chat_sessions_session_id_ck
    CHECK (NULLIF(BTRIM(session_id), '') IS NOT NULL),
  CONSTRAINT chat_sessions_title_ck
    CHECK (NULLIF(BTRIM(title), '') IS NOT NULL)
);

CREATE INDEX chat_sessions_inbox_idx
ON chat_sessions(
  workspace_id,
  source_updated_at DESC NULLS LAST,
  agent_name,
  session_id
);

CREATE INDEX chat_sessions_agent_inbox_idx
ON chat_sessions(
  workspace_id,
  agent_name,
  source_updated_at DESC NULLS LAST,
  session_id
);

CREATE INDEX chat_sessions_status_inbox_idx
ON chat_sessions(
  workspace_id,
  status,
  source_updated_at DESC NULLS LAST,
  agent_name,
  session_id
);

CREATE INDEX chat_sessions_title_trgm_idx
ON chat_sessions USING GIN(title gin_trgm_ops);

CREATE INDEX chat_sessions_running_idx ON chat_sessions(updated_at) WHERE status <> 'idle';

CREATE TABLE chat_session_participants (
  workspace_id TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  session_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  last_messaged_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now(),
  CONSTRAINT chat_session_participants_workspace_id_agent_name_session_id_user_id_pk
    PRIMARY KEY(workspace_id, agent_name, session_id, user_id),
  CONSTRAINT chat_session_participants_user_id_users_id_fk
    FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
  CONSTRAINT chat_session_participants_session_fk
    FOREIGN KEY(workspace_id, agent_name, session_id)
    REFERENCES chat_sessions(workspace_id, agent_name, session_id)
    ON DELETE CASCADE
);

CREATE INDEX chat_session_participants_user_idx
ON chat_session_participants(workspace_id, user_id);

CREATE TABLE workspace_chat_preferences (
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  agent_name TEXT,
  participant_user_ids TEXT[] NOT NULL DEFAULT '{}'::text[],
  include_workflow_runs BOOLEAN NOT NULL DEFAULT false,
  last_agent_name TEXT,
  created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now(),
  updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now(),
  group_by chat_session_group_by NOT NULL DEFAULT 'none',
  CONSTRAINT workspace_chat_preferences_workspace_id_user_id_pk
    PRIMARY KEY(workspace_id, user_id),
  CONSTRAINT workspace_chat_preferences_workspace_id_workspaces_id_fk
    FOREIGN KEY(workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
  CONSTRAINT workspace_chat_preferences_user_id_users_id_fk
    FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
  CONSTRAINT workspace_chat_preferences_agent_name_ck
    CHECK (agent_name IS NULL OR NULLIF(BTRIM(agent_name), '') IS NOT NULL),
  CONSTRAINT workspace_chat_preferences_last_agent_name_ck
    CHECK (
      last_agent_name IS NULL OR NULLIF(BTRIM(last_agent_name), '') IS NOT NULL
    )
);

CREATE TABLE coding_operations (
    id text PRIMARY KEY,
    workspace_id text NOT NULL REFERENCES workspaces(id),
    organization_id text NOT NULL REFERENCES organizations(id),
    owner_id text NOT NULL REFERENCES users(id),
    project_id text NOT NULL REFERENCES coding_projects(id) ON DELETE CASCADE,
    worktree_id text NOT NULL,
    request jsonb NOT NULL,
    result jsonb NOT NULL,
    lease_token text NOT NULL DEFAULT '',
    lease_until timestamptz NOT NULL DEFAULT 'epoch',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX coding_operations_actor_idx ON coding_operations(workspace_id, owner_id, created_at DESC);
CREATE INDEX coding_operations_queue_idx ON coding_operations((result->>'state'), created_at);
CREATE UNIQUE INDEX coding_operations_running_project_idx ON coding_operations(project_id)
WHERE result->>'state' = 'running';
CREATE INDEX coding_operations_project_idx ON coding_operations(project_id);
CREATE INDEX coding_operations_created_idx ON coding_operations(created_at);
CREATE TABLE coding_snapshots (
    project_id text NOT NULL REFERENCES coding_projects(id) ON DELETE CASCADE,
    agent_name text NOT NULL,
    worktree_id text NOT NULL DEFAULT '',
    result jsonb NOT NULL DEFAULT '{}',
    demand_until timestamptz NOT NULL DEFAULT 'epoch',
    next_refresh timestamptz NOT NULL DEFAULT now(),
    github_retry_after timestamptz NOT NULL DEFAULT 'epoch',
    next_remote timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz NOT NULL DEFAULT 'epoch',
    failures integer NOT NULL DEFAULT 0,
    generation bigint NOT NULL DEFAULT 0,
    remote_refs text NOT NULL DEFAULT '',
    PRIMARY KEY(project_id, agent_name, worktree_id)
);

CREATE TABLE chat_inputs (
  id UUID PRIMARY KEY,
  sequence BIGINT GENERATED ALWAYS AS IDENTITY UNIQUE,
  workspace_id TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  session_id TEXT NOT NULL,
  organization_id TEXT NOT NULL,
  author_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  author_name TEXT NOT NULL,
  directory TEXT NOT NULL,
  resume BOOLEAN NOT NULL DEFAULT false,
  content JSONB NOT NULL,
  delivery TEXT NOT NULL CHECK (delivery IN ('steer', 'queue')),
  state TEXT NOT NULL DEFAULT 'queued'
    CHECK (state IN ('queued', 'sending', 'delivered', 'failed', 'recovered', 'removed')),
  revision BIGINT NOT NULL DEFAULT 1,
  message_id TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, agent_name, session_id)
    REFERENCES chat_sessions(workspace_id, agent_name, session_id) ON DELETE CASCADE
);
CREATE INDEX chat_inputs_pending_idx ON chat_inputs(state, sequence);
CREATE INDEX chat_inputs_session_idx ON chat_inputs(workspace_id, agent_name, session_id);
CREATE TABLE chat_input_sessions (
  workspace_id TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  session_id TEXT NOT NULL,
  stopping BOOLEAN NOT NULL DEFAULT false,
  PRIMARY KEY (workspace_id, agent_name, session_id),
  FOREIGN KEY (workspace_id, agent_name, session_id)
    REFERENCES chat_sessions(workspace_id, agent_name, session_id) ON DELETE CASCADE
);
CREATE INDEX chat_input_sessions_stopping_idx ON chat_input_sessions(workspace_id, agent_name, session_id)
WHERE stopping;

CREATE INDEX chat_sessions_cleanup_idx ON chat_sessions(workspace_id, agent_name, session_id)
WHERE parent_session_id IS NULL AND cleanup_completed_at IS NULL AND (deleting OR pending_title IS NOT NULL);

CREATE INDEX chat_sessions_wake_idx ON chat_sessions(snoozed_until)
WHERE snoozed_until IS NOT NULL;

CREATE INDEX chat_sessions_active_idx ON chat_sessions(
  workspace_id, source_updated_at DESC NULLS LAST, agent_name, session_id
) WHERE archived_at IS NULL AND parent_session_id IS NULL;

CREATE INDEX chat_sessions_shelves_idx ON chat_sessions(workspace_id, agent_name)
WHERE parent_session_id IS NULL
  AND (archived_at IS NOT NULL OR snoozed_until IS NOT NULL);

CREATE INDEX chat_sessions_expiry_idx ON chat_sessions(
  workspace_id, agent_name, GREATEST(source_updated_at, resumed_at)
) INCLUDE (session_id)
WHERE archived_at IS NULL AND parent_session_id IS NULL
  AND snoozed_until IS NULL AND status = 'idle';


CREATE TYPE chat_input_origin AS ENUM ('user', 'workflow_result', 'step_result');
CREATE TYPE chat_background_outcome AS ENUM ('quiet', 'update', 'failed', 'canceled');
ALTER TABLE chat_inputs
  ADD COLUMN origin chat_input_origin NOT NULL DEFAULT 'user',
  ADD COLUMN source_id TEXT,
  ADD COLUMN generation BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN completed_at TIMESTAMPTZ,
  ADD COLUMN outcome chat_background_outcome,
  ADD COLUMN workflow_name TEXT,
  ADD COLUMN workflow_run_name TEXT,
  ADD CONSTRAINT chat_inputs_background_ck CHECK (
    (origin = 'user' AND source_id IS NULL AND completed_at IS NULL AND outcome IS NULL)
    OR (origin <> 'user' AND source_id IS NOT NULL)
  ),
  ADD CONSTRAINT chat_inputs_completion_ck CHECK (
    (completed_at IS NULL) = (outcome IS NULL)
  );
CREATE UNIQUE INDEX chat_inputs_source_idx
ON chat_inputs(workspace_id, agent_name, session_id, origin, source_id)
WHERE origin <> 'user';

ALTER TABLE chat_inputs ADD COLUMN stopped BOOLEAN NOT NULL DEFAULT false;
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

CREATE INDEX chat_inputs_pending_head_idx ON chat_inputs(workspace_id, agent_name, session_id)
WHERE (state IN ('queued', 'sending', 'failed') AND (origin = 'user' OR completed_at IS NULL))
  OR (origin <> 'user' AND state = 'delivered' AND completed_at IS NULL);
CREATE INDEX chat_inputs_author_idx ON chat_inputs(author_id);
CREATE INDEX chat_sessions_agent_running_idx ON chat_sessions(workspace_id, agent_name)
WHERE status <> 'idle';
CREATE INDEX chat_sessions_parent_idx ON chat_sessions(workspace_id, agent_name, parent_session_id)
WHERE parent_session_id IS NOT NULL;
CREATE INDEX chat_sessions_state_changed_by_idx ON chat_sessions(state_changed_by)
WHERE state_changed_by IS NOT NULL;
CREATE INDEX chat_session_participants_user_id_idx ON chat_session_participants(user_id);
CREATE UNLOGGED TABLE opencode_tickets (
  ticket_hash BYTEA PRIMARY KEY,
  api_key_id TEXT NOT NULL REFERENCES apikeys(id) ON DELETE CASCADE,
  agent_name TEXT NOT NULL,
  connect_route TEXT NOT NULL,
  pty_id TEXT NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);
CREATE SEQUENCE chat_dispatch_id;
ALTER TABLE chat_inputs
  ADD COLUMN agent_uid TEXT NOT NULL DEFAULT '',
  ADD COLUMN request_hash BYTEA NOT NULL DEFAULT '',
  ADD COLUMN dispatch_id BIGINT NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX chat_inputs_sending_idx ON chat_inputs(workspace_id, agent_name, session_id)
WHERE (state = 'sending' OR state = 'failed' AND message_id <> '') AND completed_at IS NULL;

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
  'reserved', 'queued', 'accepted', 'active', 'replaced', 'closing', 'closed', 'removing', 'removed',
  'abandoned'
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
ALTER TABLE chat_input_sessions
  ADD COLUMN stop_through BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN stop_actor TEXT NOT NULL DEFAULT '',
  ADD COLUMN stop_agent_uid TEXT NOT NULL DEFAULT '',
  ADD COLUMN stop_generation BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN stopped_at TIMESTAMPTZ;

CREATE UNLOGGED TABLE download_tickets (
  ticket_hash BYTEA PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  browser_session_id TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  file BYTEA NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);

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
  delivery_status TEXT CHECK (delivery_status IN ('Enqueued', 'Undeliverable', 'Quiet')),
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
CREATE TABLE workspace_removals (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id),
  installation_id UUID,
  namespace TEXT NOT NULL,
  uid TEXT NOT NULL,
  evidence JSONB NOT NULL,
  phase TEXT NOT NULL DEFAULT 'requested',
  problem TEXT NOT NULL DEFAULT ''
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

CREATE INDEX chat_inputs_dispatch_idx ON chat_inputs(workspace_id)
WHERE completed_at IS NULL AND (
  state IN ('queued', 'sending')
  OR (state = 'failed' AND message_id <> '')
  OR (origin <> 'user' AND state IN ('failed', 'delivered'))
);
