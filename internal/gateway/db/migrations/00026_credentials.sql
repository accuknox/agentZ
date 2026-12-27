-- +goose Up
CREATE TYPE credential_state AS ENUM (
  'reserved', 'queued', 'accepted', 'active', 'replaced', 'closing', 'closed', 'removing', 'removed'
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

-- +goose Down
DROP TABLE credential_operations;
DROP TABLE recipient_keys;
DROP TYPE credential_purpose;
DROP TYPE credential_problem;
DROP TYPE credential_state;
