-- +goose Up
ALTER TABLE workflow_run_evaluations
  ADD COLUMN run_uids jsonb NOT NULL DEFAULT '{}',
  ADD COLUMN issued text[] NOT NULL DEFAULT '{}',
  ADD COLUMN cancel_requested boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE workflow_run_evaluations
  DROP COLUMN run_uids,
  DROP COLUMN issued,
  DROP COLUMN cancel_requested;
