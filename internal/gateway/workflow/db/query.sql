-- name: WorkflowCreate :one
INSERT INTO workflows(
  tenant_namespace,
  agent_name,
  workflow_name,
  title,
  summary,
  input_schema
)
VALUES (
  sqlc.arg(tenant_namespace),
  sqlc.arg(agent_name),
  sqlc.arg(workflow_name),
  sqlc.arg(title),
  sqlc.arg(summary),
  sqlc.narg(input_schema)::jsonb
)
ON CONFLICT (tenant_namespace, agent_name, workflow_name) DO UPDATE SET
 title=EXCLUDED.title, summary=EXCLUDED.summary, input_schema=EXCLUDED.input_schema, updated_at=now()
WHERE @replace_existing::boolean
RETURNING *;

-- name: WorkflowCreateNodes :exec
INSERT INTO workflow_nodes(
  tenant_namespace,
  agent_name,
  workflow_name,
  node_name,
  ordinal,
  instructions,
  goal,
  done_criteria
)
SELECT
  sqlc.arg(tenant_namespace)::text,
  sqlc.arg(agent_name)::text,
  sqlc.arg(workflow_name)::text,
  n.node_name,
  n.ordinal,
  n.instructions,
  n.goal,
  n.done_criteria
FROM jsonb_to_recordset(sqlc.arg(nodes)::jsonb) AS n(
  node_name text,
  ordinal int,
  instructions text,
  goal text,
  done_criteria text
);

-- name: WorkflowCreatePreferredTools :exec
INSERT INTO workflow_node_preferred_tools(
  tenant_namespace,
  agent_name,
  workflow_name,
  node_name,
  ordinal,
  tool_name
)
SELECT
  sqlc.arg(tenant_namespace)::text,
  sqlc.arg(agent_name)::text,
  sqlc.arg(workflow_name)::text,
  t.node_name,
  t.ordinal,
  t.tool_name
FROM jsonb_to_recordset(sqlc.arg(preferred_tools)::jsonb) AS t(
  node_name text,
  ordinal int,
  tool_name text
);

-- name: WorkflowCreatePreferredSkills :exec
INSERT INTO workflow_node_preferred_skills(
  tenant_namespace,
  agent_name,
  workflow_name,
  node_name,
  ordinal,
  skill_name
)
SELECT
  sqlc.arg(tenant_namespace)::text,
  sqlc.arg(agent_name)::text,
  sqlc.arg(workflow_name)::text,
  s.node_name,
  s.ordinal,
  s.skill_name
FROM jsonb_to_recordset(sqlc.arg(preferred_skills)::jsonb) AS s(
  node_name text,
  ordinal int,
  skill_name text
);

-- name: WorkflowCreateEdges :exec
INSERT INTO workflow_edges(
  tenant_namespace,
  agent_name,
  workflow_name,
  source_node_name,
  target_node_name,
  ordinal,
  branch_label,
  condition_summary
)
SELECT
  sqlc.arg(tenant_namespace)::text,
  sqlc.arg(agent_name)::text,
  sqlc.arg(workflow_name)::text,
  e.source_node_name,
  e.target_node_name,
  e.ordinal,
  e.branch_label,
  e.condition_summary
FROM jsonb_to_recordset(sqlc.arg(edges)::jsonb) AS e(
  source_node_name text,
  target_node_name text,
  ordinal int,
  branch_label text,
  condition_summary text
);

-- name: WorkflowGet :one
SELECT * FROM workflows
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = @workflow_name;

-- name: WorkflowListSummaries :many
SELECT agent_name, workflow_name, title, summary, lock_state, updated_at FROM workflows
WHERE tenant_namespace = @tenant_namespace AND agent_name = ANY(@agent_names::text[])
ORDER BY updated_at DESC, agent_name ASC, workflow_name ASC;

-- name: WorkflowLockAgent :one
SELECT agent_name FROM agents
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND deleting_at IS NULL
FOR UPDATE;

-- name: WorkflowLockDefinitions :many
SELECT agent_name, workflow_name, lock_state FROM workflows
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
  AND (COALESCE(cardinality(@workflow_names::text[]), 0) = 0 OR workflow_name = ANY(@workflow_names::text[]))
ORDER BY workflow_name
FOR UPDATE;

-- name: WorkflowSetLock :exec
UPDATE workflows SET lock_state = @lock_state
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = @workflow_name;

-- name: WorkflowDeleteMany :execrows
DELETE FROM workflows
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = ANY(@workflow_names::text[]);

-- name: WorkflowListNodes :many
SELECT
  tenant_namespace,
  agent_name,
  workflow_name,
  node_name,
  ordinal,
  instructions,
  goal,
  done_criteria,
  created_at,
  updated_at
FROM workflow_nodes
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND workflow_name = sqlc.arg(workflow_name)
ORDER BY ordinal ASC, node_name ASC;

-- name: WorkflowListPreferredTools :many
SELECT
  tenant_namespace,
  agent_name,
  workflow_name,
  node_name,
  ordinal,
  tool_name
FROM workflow_node_preferred_tools
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND workflow_name = sqlc.arg(workflow_name)
ORDER BY node_name ASC, ordinal ASC;

-- name: WorkflowListPreferredSkills :many
SELECT
  tenant_namespace,
  agent_name,
  workflow_name,
  node_name,
  ordinal,
  skill_name
FROM workflow_node_preferred_skills
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND workflow_name = sqlc.arg(workflow_name)
ORDER BY node_name ASC, ordinal ASC;

-- name: WorkflowListEdges :many
SELECT
  id,
  tenant_namespace,
  agent_name,
  workflow_name,
  source_node_name,
  target_node_name,
  ordinal,
  branch_label,
  condition_summary,
  created_at
FROM workflow_edges
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND workflow_name = sqlc.arg(workflow_name)
ORDER BY ordinal ASC, id ASC;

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

-- name: WorkflowClearNodes :exec
DELETE FROM workflow_nodes WHERE tenant_namespace= @tenant_namespace AND agent_name= @agent_name AND workflow_name= @workflow_name;

-- name: WorkflowPurgeAgentData :one
WITH evaluations AS (
  DELETE FROM workflow_run_evaluations d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM workflow_run_evaluations r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.workflow_name, r.created_at DESC LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), edges AS (
  DELETE FROM workflow_edges d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM workflow_edges r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.workflow_name, r.source_node_name LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), tools AS (
  DELETE FROM workflow_node_preferred_tools d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM workflow_node_preferred_tools r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.workflow_name, r.node_name, r.ordinal LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), skills AS (
  DELETE FROM workflow_node_preferred_skills d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM workflow_node_preferred_skills r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.workflow_name, r.node_name, r.ordinal LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
)
SELECT (EXISTS (SELECT FROM evaluations)
    OR EXISTS (SELECT FROM edges)
    OR EXISTS (SELECT FROM tools)
    OR EXISTS (SELECT FROM skills))::boolean;

-- name: WorkflowPurgeAgentNodes :execrows
DELETE FROM workflow_nodes d
WHERE d.ctid = ANY(ARRAY(
  SELECT r.ctid FROM workflow_nodes r
  WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
  ORDER BY r.workflow_name, r.node_name LIMIT @batch_size FOR UPDATE
));

-- name: WorkflowPurgeAgentDefinitions :execrows
DELETE FROM workflows d
WHERE d.ctid = ANY(ARRAY(
  SELECT r.ctid FROM workflows r
  WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
  ORDER BY r.workflow_name LIMIT @batch_size FOR UPDATE
));
