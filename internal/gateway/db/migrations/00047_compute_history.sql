-- +goose Up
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

-- +goose Down
DROP TABLE agent_compute;
