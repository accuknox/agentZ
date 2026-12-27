CREATE UNIQUE INDEX dashboard_workspace_identity_idx
ON workspaces(id, organization_id, namespace);

CREATE TABLE dashboards (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_namespace TEXT NOT NULL,
  organization_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  name TEXT NOT NULL CHECK (
    length(name) <= 63 AND
    name ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'
  ),
  title TEXT NOT NULL CHECK (length(title) BETWEEN 1 AND 80),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_namespace, workspace_id, agent_name, name),
  UNIQUE (tenant_namespace, id),
  FOREIGN KEY (tenant_namespace, agent_name)
    REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE,
  CONSTRAINT dashboards_workspace_fk
    FOREIGN KEY (workspace_id, organization_id, tenant_namespace)
    REFERENCES workspaces(id, organization_id, namespace) ON DELETE RESTRICT
);

CREATE INDEX dashboards_workspace_created_idx
ON dashboards(tenant_namespace, workspace_id, created_at DESC, id DESC);

CREATE TABLE dashboard_widgets (
  revision UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  dashboard_id UUID NOT NULL,
  tenant_namespace TEXT NOT NULL,
  position INTEGER NOT NULL CHECK (position >= 0),
  name TEXT NOT NULL CHECK (
    length(name) <= 63 AND
    name ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'
  ),
  title TEXT NOT NULL CHECK (length(title) BETWEEN 1 AND 80),
  kind TEXT NOT NULL CHECK (kind IN (
    'line', 'pie', 'bar', 'horizontal_grouped_bar', 'area', 'step',
    'funnel', 'horizontal_funnel', 'sankey', 'table', 'scatter', 'gauge'
  )),
  mode TEXT NOT NULL CHECK (mode IN ('temporal', 'latest')),
  width TEXT NOT NULL CHECK (width IN ('full', 'half', 'third')),
  definition JSONB NOT NULL CHECK (jsonb_typeof(definition) = 'object'),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (dashboard_id, name),
  UNIQUE (dashboard_id, position),
  UNIQUE (tenant_namespace, revision),
  FOREIGN KEY (tenant_namespace, dashboard_id)
    REFERENCES dashboards(tenant_namespace, id) ON DELETE CASCADE
);

CREATE INDEX dashboard_widgets_dashboard_idx
ON dashboard_widgets(tenant_namespace, dashboard_id, position);

CREATE TABLE dashboard_temporal_records (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_namespace TEXT NOT NULL,
  widget_revision UUID NOT NULL,
  recorded_at TIMESTAMPTZ NOT NULL,
  payload JSONB NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
  byte_size INTEGER NOT NULL CHECK (byte_size > 0),
  FOREIGN KEY (tenant_namespace, widget_revision)
    REFERENCES dashboard_widgets(tenant_namespace, revision) ON DELETE CASCADE
);

CREATE INDEX dashboard_temporal_query_idx
ON dashboard_temporal_records(tenant_namespace, widget_revision, recorded_at, id);

CREATE INDEX dashboard_temporal_records_recorded_idx
ON dashboard_temporal_records(recorded_at, id);

CREATE TABLE dashboard_latest_records (
  tenant_namespace TEXT NOT NULL,
  widget_revision UUID NOT NULL,
  received_at TIMESTAMPTZ NOT NULL,
  ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
  payload JSONB NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
  byte_size INTEGER NOT NULL CHECK (byte_size > 0),
  PRIMARY KEY (widget_revision, ordinal),
  FOREIGN KEY (tenant_namespace, widget_revision)
    REFERENCES dashboard_widgets(tenant_namespace, revision) ON DELETE CASCADE
);

CREATE INDEX dashboard_latest_query_idx
ON dashboard_latest_records(tenant_namespace, widget_revision, ordinal);

CREATE TABLE dashboard_tenant_usage (
  tenant_namespace TEXT PRIMARY KEY,
  temporal_records BIGINT NOT NULL DEFAULT 0 CHECK (temporal_records >= 0),
  temporal_bytes BIGINT NOT NULL DEFAULT 0 CHECK (temporal_bytes >= 0),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE dashboard_agent_usage (
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  latest_bytes BIGINT NOT NULL DEFAULT 0 CHECK (latest_bytes >= 0),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_namespace, agent_name),
  FOREIGN KEY (tenant_namespace, agent_name)
    REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);

CREATE TABLE dashboard_publish_windows (
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  window_kind TEXT NOT NULL CHECK (window_kind IN ('minute', 'day')),
  window_start TIMESTAMPTZ NOT NULL,
  calls BIGINT NOT NULL DEFAULT 0 CHECK (calls >= 0),
  records BIGINT NOT NULL DEFAULT 0 CHECK (records >= 0),
  bytes BIGINT NOT NULL DEFAULT 0 CHECK (bytes >= 0),
  PRIMARY KEY (tenant_namespace, agent_name, window_kind, window_start)
);

CREATE INDEX dashboard_publish_windows_start_idx
ON dashboard_publish_windows(window_start);

CREATE TABLE dashboard_query_windows (
  tenant_namespace TEXT NOT NULL,
  subject_id TEXT NOT NULL,
  window_kind TEXT NOT NULL CHECK (window_kind IN ('minute', 'hour')),
  window_start TIMESTAMPTZ NOT NULL,
  calls BIGINT NOT NULL DEFAULT 0 CHECK (calls >= 0),
  cells BIGINT NOT NULL DEFAULT 0 CHECK (cells >= 0),
  PRIMARY KEY (tenant_namespace, subject_id, window_kind, window_start)
);

CREATE INDEX dashboard_query_windows_start_idx
ON dashboard_query_windows(window_start);

CREATE TABLE dashboard_query_leases (
  token UUID PRIMARY KEY,
  tenant_namespace TEXT NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX dashboard_query_leases_expiry_idx
ON dashboard_query_leases(tenant_namespace, expires_at);

CREATE TABLE dashboard_publish_idempotency (
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  request_hash BYTEA NOT NULL,
  received_at TIMESTAMPTZ NOT NULL,
  accepted_records INTEGER NOT NULL CHECK (accepted_records > 0),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_namespace, agent_name, idempotency_key)
);

CREATE INDEX dashboard_publish_idempotency_expiry_idx
ON dashboard_publish_idempotency(created_at);

CREATE FUNCTION dashboard_account_deleted_data()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  -- Retention can remove records between a count and the foreign key cascade.
  WITH removed AS (
    DELETE FROM dashboard_temporal_records t
    USING dashboard_widgets w
    WHERE (w.tenant_namespace, w.dashboard_id) = (OLD.tenant_namespace, OLD.id)
      AND (t.tenant_namespace, t.widget_revision) = (w.tenant_namespace, w.revision)
    RETURNING t.byte_size
  ), totals AS (
    SELECT count(*) AS records, sum(byte_size) AS bytes FROM removed
  )
  UPDATE dashboard_tenant_usage u
  SET temporal_records = u.temporal_records - totals.records,
      temporal_bytes = u.temporal_bytes - totals.bytes,
      updated_at = now()
  FROM totals
  WHERE u.tenant_namespace = OLD.tenant_namespace AND totals.records > 0;

  WITH totals AS (
    SELECT sum(l.byte_size) AS bytes
    FROM dashboard_latest_records l
    JOIN dashboard_widgets w ON (w.tenant_namespace, w.revision) = (l.tenant_namespace, l.widget_revision)
    WHERE (w.tenant_namespace, w.dashboard_id) = (OLD.tenant_namespace, OLD.id)
  )
  UPDATE dashboard_agent_usage u
  SET latest_bytes = greatest(0, u.latest_bytes - totals.bytes),
      updated_at = now()
  FROM totals
  WHERE (u.tenant_namespace, u.agent_name) = (OLD.tenant_namespace, OLD.agent_name)
    AND totals.bytes IS NOT NULL
    -- Deleting the agent cascades to its usage row as well.
    AND EXISTS (SELECT FROM agents WHERE (tenant_namespace, agent_name) = (OLD.tenant_namespace, OLD.agent_name));

  RETURN OLD;
END;
$$;

CREATE TRIGGER dashboard_account_deleted_data
BEFORE DELETE ON dashboards
FOR EACH ROW
EXECUTE FUNCTION dashboard_account_deleted_data();

CREATE TABLE dashboard_definition_receipts (
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  request_hash BYTEA NOT NULL,
  revision UUID NOT NULL,
  PRIMARY KEY (tenant_namespace, agent_name, idempotency_key),
  FOREIGN KEY (tenant_namespace, agent_name)
    REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);
