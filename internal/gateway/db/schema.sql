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
