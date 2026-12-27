-- +goose Up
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

-- +goose Down
DROP TABLE cluster_connections;
