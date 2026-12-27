-- +goose Up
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

-- +goose Down
DROP TABLE cluster_enrollments;
DROP TYPE cluster_enrollment_retirement;
