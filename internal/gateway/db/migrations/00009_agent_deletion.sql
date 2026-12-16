-- +goose Up
ALTER TABLE agents
  ADD COLUMN kubernetes_uid TEXT NOT NULL DEFAULT '',
  ADD COLUMN deleting_at TIMESTAMPTZ,
  ADD COLUMN deletion_job_id BIGINT;

-- +goose Down
ALTER TABLE agents
  DROP COLUMN deletion_job_id,
  DROP COLUMN deleting_at,
  DROP COLUMN kubernetes_uid;
