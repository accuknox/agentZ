-- +goose Up
-- A claim charged the in-flight attempt before doing any work. Resume that
-- attempt after its lease expires, without forgiving earlier failures.
WITH outstanding AS (
  SELECT id, organization_id, created_at, updated_at, last_error,
         GREATEST(next_attempt_at, lease_expires_at) AS due,
         CASE WHEN state = 'running' THEN attempts - 1 ELSE attempts END AS spent,
         state = 'failed' AS failed
  FROM legacy_cleanup_jobs
  WHERE state <> 'succeeded'
), jobs AS (
  INSERT INTO river_job (kind, queue, args, created_at, scheduled_at, attempt, max_attempts, state, finalized_at, errors)
  SELECT 'cleanup_request', 'cleanup',
         jsonb_build_object('organization_id', organization_id, 'request_id', id),
         created_at, due, spent, 8,
         CASE WHEN failed OR spent >= 8 THEN 'discarded'
              WHEN due > now() THEN 'scheduled'
              ELSE 'available'
         END::river_job_state,
         CASE WHEN failed OR spent >= 8 THEN updated_at END,
         CASE WHEN last_error IS NOT NULL THEN
           ARRAY[jsonb_build_object('at', updated_at, 'attempt', spent, 'error', last_error)]
         END
  FROM outstanding
  RETURNING id, args
)
INSERT INTO cleanup_requests (id, organization_id, workspace_id, operation, target_type, target_id, payload, job_id, created_at, completed_at)
SELECT c.id, c.organization_id, c.workspace_id, c.operation, c.target_type, c.target_id,
       c.payload, j.id, c.created_at,
       CASE WHEN c.state = 'succeeded' THEN COALESCE(c.completed_at, c.updated_at) END
FROM legacy_cleanup_jobs c
LEFT JOIN jobs j ON j.args->>'request_id' = c.id AND j.args->>'organization_id' = c.organization_id;

DROP TABLE legacy_cleanup_jobs;
DROP TYPE cleanup_state;
