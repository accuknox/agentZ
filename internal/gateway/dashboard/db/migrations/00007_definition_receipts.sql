-- +goose Up
-- Receipts must survive a definition's deletion, including same-name recreation.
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

-- +goose Down
DROP TABLE dashboard_definition_receipts;
