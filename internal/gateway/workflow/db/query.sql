-- name: WorkflowInputSchema :one
SELECT input_schema FROM workflow_publications
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = @workflow_name
  AND active_id IS NOT NULL;

-- name: WorkflowLockAgent :one
SELECT agent_name FROM agents
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND deleting_at IS NULL
FOR UPDATE;

-- name: WorkflowLockDefinitions :many
SELECT p.agent_name, p.workflow_name, p.lock_state, p.active_etag, (c.outcome = 'pending')::boolean AS publishing
FROM workflow_publications p JOIN configuration_changes c ON c.operation_id = p.latest_id
WHERE p.tenant_namespace = @tenant_namespace AND p.agent_name = @agent_name AND p.active_id IS NOT NULL
  AND (COALESCE(cardinality(@workflow_names::text[]), 0) = 0 OR p.workflow_name = ANY(@workflow_names::text[]))
ORDER BY p.workflow_name
FOR UPDATE OF p;

-- name: WorkflowSetLock :exec
UPDATE workflow_publications SET lock_state = @lock_state
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = @workflow_name;

-- name: RunEvaluationCreate :one
INSERT INTO workflow_run_evaluations (id, tenant_namespace, workspace_id, organization_id, owner_id, agent_name, workflow_name, request, result)
SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9
WHERE EXISTS (
  SELECT FROM agents a WHERE a.tenant_namespace=$2 AND a.agent_name=$6 AND a.kubernetes_uid=$10 AND a.deleting_at IS NULL
  FOR KEY SHARE
)
ON CONFLICT (id) DO NOTHING RETURNING *;

-- name: RunEvaluationGet :one
SELECT e.*, a.kubernetes_uid AS agent_uid
FROM workflow_run_evaluations e JOIN agents a USING (tenant_namespace, agent_name)
WHERE e.id=$1 AND e.tenant_namespace=$2 AND e.agent_name=$3 AND e.workflow_name=$4 AND NOT e.delete_requested;

-- name: RunEvaluationView :one
SELECT state,
  jsonb_set(result, '{executions}',
    (SELECT jsonb_agg(CASE WHEN e->>'run_name' = sqlc.arg(transcript_run)::text
      THEN e ELSE e - ARRAY['transcript', 'run'] END)
     FROM jsonb_array_elements(result->'executions') AS e))::jsonb AS result
FROM workflow_run_evaluations
WHERE id=sqlc.arg(id) AND tenant_namespace=sqlc.arg(tenant_namespace)
  AND agent_name=sqlc.arg(agent_name) AND workflow_name=sqlc.arg(workflow_name)
  AND NOT delete_requested;

-- name: RunEvaluationList :many
SELECT (result - ARRAY['workflow', 'request', 'executions'] || jsonb_build_object('judge', result->'request'->'judge', 'state', state, 'executions',
  (SELECT jsonb_agg(e - ARRAY['transcript', 'run']) FROM jsonb_array_elements(result->'executions') AS e)))::jsonb AS summary
FROM workflow_run_evaluations WHERE tenant_namespace=$1 AND agent_name=$2 AND workflow_name=$3 AND NOT delete_requested
ORDER BY created_at DESC LIMIT 50;

-- name: RunEvaluationClaim :one
UPDATE workflow_run_evaluations SET
  lease_token=sqlc.arg(lease_token),
  lease_until=now()+interval '3 minutes'
WHERE id=(
  SELECT e.id FROM workflow_run_evaluations e
  WHERE (e.state IN ('queued','running') OR e.delete_requested)
    AND e.lease_until < now()
    AND EXISTS (
      SELECT FROM agents a WHERE a.tenant_namespace=e.tenant_namespace AND a.agent_name=e.agent_name AND a.deleting_at IS NULL
    )
    AND e.delete_requested=sqlc.arg(cleanup)::boolean
  ORDER BY e.lease_until FOR UPDATE SKIP LOCKED LIMIT 1
) RETURNING sqlc.embed(workflow_run_evaluations), (
  SELECT a.kubernetes_uid FROM agents a
  WHERE a.tenant_namespace=workflow_run_evaluations.tenant_namespace AND a.agent_name=workflow_run_evaluations.agent_name
)::text AS agent_uid;

-- name: RunEvaluationSave :execrows
UPDATE workflow_run_evaluations SET
  result=sqlc.arg(result),
  run_uids=sqlc.arg(run_uids),
  cancel_requested=sqlc.arg(cancel_requested),
  state=sqlc.arg(state),
  updated_at=now(),
  lease_until=now()+interval '5 seconds',
  lease_token=''
WHERE id=sqlc.arg(id) AND lease_token=sqlc.arg(lease_token) AND NOT delete_requested;

-- name: RunEvaluationIssue :execrows
UPDATE workflow_run_evaluations SET issued=array_append(issued, @effect::text)
WHERE id = @id AND lease_token = @lease_token AND lease_until > now()
  AND NOT delete_requested AND NOT cancel_requested AND NOT @effect::text = ANY(issued);

-- name: RunEvaluationUndelivered :exec
UPDATE workflow_run_evaluations SET issued=array_remove(issued, @effect::text)
WHERE id = @id AND lease_token = @lease_token;

-- name: RunEvaluationRequestDeletion :exec
UPDATE workflow_run_evaluations SET delete_requested=true, updated_at=now()
WHERE id=$1 AND tenant_namespace=$2 AND agent_name=$3 AND workflow_name=$4
  AND NOT delete_requested;

-- name: RunEvaluationDelete :execrows
DELETE FROM workflow_run_evaluations
WHERE id=$1 AND lease_token=$2 AND delete_requested;

-- name: RunEvaluationRelease :exec
UPDATE workflow_run_evaluations
SET lease_token='', lease_until=now()+interval '5 seconds'
WHERE id=$1 AND lease_token=$2;

-- name: RunEvaluationRetryJudge :execrows
UPDATE workflow_run_evaluations SET result=$5, state='queued', judge_key=gen_random_uuid(), issued='{}', lease_until=now(), updated_at=now()
WHERE id=$1 AND tenant_namespace=$2 AND agent_name=$3 AND workflow_name=$4 AND state='completed' AND updated_at=$6 AND NOT delete_requested;

-- name: WorkflowPurgeAgentData :one
WITH evaluations AS (
  DELETE FROM workflow_run_evaluations d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM workflow_run_evaluations r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.workflow_name, r.created_at DESC LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
)
SELECT EXISTS (SELECT FROM evaluations)::boolean;
