-- +goose Up
-- Judge sessions are named after this secret, so no other user of the agent
-- can create one first. Filling it in place avoids rewriting transcripts.
ALTER TABLE workflow_run_evaluations ADD COLUMN judge_key UUID;
ALTER TABLE workflow_run_evaluations ALTER COLUMN judge_key SET DEFAULT gen_random_uuid();
-- Upgrades stop every gateway first, so no lease is still held.
UPDATE workflow_run_evaluations
SET judge_key=gen_random_uuid(), lease_token='', lease_until=least(lease_until, now());
ALTER TABLE workflow_run_evaluations ALTER COLUMN judge_key SET NOT NULL;
-- Deletion replaced cancellation. Finish any cancel still in flight.
UPDATE workflow_run_evaluations
SET state='cancelled', result=jsonb_set(result, '{state}', '"cancelled"')
WHERE cancel_requested AND state IN ('queued', 'running');
ALTER TABLE workflow_run_evaluations DROP COLUMN cancel_requested;

-- +goose Down
ALTER TABLE workflow_run_evaluations
  ADD COLUMN cancel_requested BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE workflow_run_evaluations DROP COLUMN judge_key;
