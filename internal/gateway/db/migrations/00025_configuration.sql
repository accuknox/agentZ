-- +goose Up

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

-- +goose Down
DROP TABLE configuration_changes;
