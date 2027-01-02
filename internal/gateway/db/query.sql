-- name: GatewayAgentExists :one
SELECT EXISTS(
  SELECT 1
  FROM agents
  WHERE tenant_namespace = $1
    AND agent_name = $2
    AND deleting_at IS NULL
);

-- name: GatewayListGuardrailEventSources :many
WITH retained AS (
  SELECT DISTINCT workspace_id, agent_name, client_id
  FROM observer_guardrail_events
  WHERE organization_id = sqlc.arg(organization_id) AND expires_at > now()
    AND (sqlc.arg(workspace_id)::text = '' OR workspace_id = sqlc.arg(workspace_id))
), sources AS (
  SELECT workspace_id, agent_name, ''::text AS client_id
  FROM retained WHERE agent_name <> ''
  UNION
  SELECT ''::text, ''::text, client_id
  FROM retained WHERE client_id <> ''
)
SELECT sources.workspace_id, sources.agent_name, sources.client_id,
  COALESCE(NULLIF(sources.agent_name, ''), NULLIF(app.name, ''), sources.client_id)::text AS source_name,
  COALESCE(external.kind::text, '')::text AS agent_kind,
  COALESCE(external.user_id, '')::text AS user_id,
  COALESCE(owner.name, '')::text AS user_name,
  COALESCE(owner.email, '')::text AS user_email,
  owner.image AS user_image
FROM sources
LEFT JOIN oauth_clients app ON app.client_id = sources.client_id
LEFT JOIN external_agents external ON external.client_id = sources.client_id
  AND external.organization_id = sqlc.arg(organization_id)
  AND (sqlc.arg(workspace_id)::text = '' OR external.workspace_id = sqlc.arg(workspace_id))
LEFT JOIN users owner ON owner.id = external.user_id
ORDER BY sources.workspace_id, sources.agent_name, source_name, sources.client_id;

-- name: GatewayListGuardrailEvents :many
SELECT sqlc.embed(event), coalesce(app.name, '')::text AS subject_name
FROM observer_guardrail_events event
LEFT JOIN oauth_clients app ON app.client_id = event.client_id
WHERE event.organization_id = sqlc.arg(organization_id)
  AND (sqlc.arg(workspace_id)::text = '' OR event.workspace_id = sqlc.arg(workspace_id))
  AND event.occurred_at >= sqlc.arg(started_after)::timestamptz
  AND event.occurred_at < sqlc.arg(started_before)::timestamptz
  AND event.expires_at > now()
  AND (sqlc.arg(agent_name)::text = '' OR event.agent_name = sqlc.arg(agent_name))
  AND (sqlc.arg(client_id)::text = '' OR event.client_id = sqlc.arg(client_id))
  AND (sqlc.arg(action)::text = '' OR event.action = sqlc.arg(action))
  AND (sqlc.arg(phase)::text = '' OR event.phase = sqlc.arg(phase))
  AND (sqlc.arg(trace_id)::text = '' OR event.trace_id = decode(sqlc.arg(trace_id), 'hex'))
  AND (sqlc.arg(session_id)::text = '' OR event.session_id = sqlc.arg(session_id))
  AND (sqlc.arg(cursor_id)::text = '' OR (event.occurred_at, event.id) < (sqlc.arg(cursor_at), sqlc.arg(cursor_id)))
ORDER BY event.occurred_at DESC, event.id DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayGetGuardrailEventChart :many
WITH counts AS (
  SELECT floor(extract(epoch FROM (occurred_at - sqlc.arg(started_after)::timestamptz))
    / sqlc.arg(bucket_seconds)::integer)::integer AS bucket, count(*)::bigint AS count
  FROM observer_guardrail_events
  WHERE organization_id = sqlc.arg(organization_id)
    AND (sqlc.arg(workspace_id)::text = '' OR workspace_id = sqlc.arg(workspace_id))
    AND occurred_at >= sqlc.arg(started_after)::timestamptz
    AND occurred_at < sqlc.arg(started_before)::timestamptz
    AND expires_at > now()
    AND (sqlc.arg(agent_name)::text = '' OR agent_name = sqlc.arg(agent_name))
    AND (sqlc.arg(client_id)::text = '' OR client_id = sqlc.arg(client_id))
    AND (sqlc.arg(action)::text = '' OR action = sqlc.arg(action))
    AND (sqlc.arg(phase)::text = '' OR phase = sqlc.arg(phase))
    AND (sqlc.arg(trace_id)::text = '' OR trace_id = decode(sqlc.arg(trace_id), 'hex'))
    AND (sqlc.arg(session_id)::text = '' OR session_id = sqlc.arg(session_id))
  GROUP BY bucket
)
SELECT (sqlc.arg(started_after)::timestamptz
  + make_interval(secs => series.bucket * sqlc.arg(bucket_seconds)::integer))::timestamptz AS time,
  coalesce(counts.count, 0)::bigint AS count
FROM generate_series(0, ceil(extract(epoch FROM (
  sqlc.arg(started_before)::timestamptz - sqlc.arg(started_after)::timestamptz))
  / sqlc.arg(bucket_seconds)::integer)::integer - 1) AS series(bucket)
LEFT JOIN counts USING (bucket)
ORDER BY series.bucket;

-- name: GatewayGetGuardrailEvent :one
SELECT sqlc.embed(event), coalesce(app.name, '')::text AS subject_name
FROM observer_guardrail_events event
LEFT JOIN oauth_clients app ON app.client_id = event.client_id
WHERE event.id = sqlc.arg(id)
  AND event.organization_id = sqlc.arg(organization_id)
  AND (sqlc.arg(workspace_id)::text = '' OR event.workspace_id = sqlc.arg(workspace_id))
  AND event.expires_at > now();

-- name: GatewayGetGuardrailRequest :one
SELECT request.body
FROM observer_guardrail_requests request
JOIN observer_guardrail_events event USING (trace_id, span_id)
WHERE event.id = sqlc.arg(id)
  AND event.organization_id = sqlc.arg(organization_id)
  AND (sqlc.arg(workspace_id)::text = '' OR event.workspace_id = sqlc.arg(workspace_id))
  AND event.expires_at > now() AND request.expires_at > now();

-- name: GatewayListExternalAgentGuardrails :many
SELECT access.client_id, access.policies FROM guardrail_client_access access
JOIN external_agents agent ON agent.client_id = access.client_id
  AND agent.organization_id = access.organization_id
  AND agent.workspace_id = access.workspace_id
WHERE access.organization_id = sqlc.arg(organization_id)
  AND access.workspace_id = sqlc.arg(workspace_id)
UNION ALL
SELECT integration.id, integration.policies
FROM copilot_studio_integrations integration
WHERE integration.organization_id = sqlc.arg(organization_id)
  AND integration.workspace_id = sqlc.arg(workspace_id)
ORDER BY client_id;

-- name: GatewayListOrganizationClientGuardrails :many
SELECT access.workspace_id, access.policies FROM guardrail_client_access access
JOIN external_agents agent ON agent.client_id = access.client_id
  AND agent.organization_id = access.organization_id
  AND agent.workspace_id = access.workspace_id
JOIN workspaces ON workspaces.id = access.workspace_id
  AND workspaces.organization_id = access.organization_id
WHERE access.organization_id = sqlc.arg(organization_id)
  AND workspaces.deleted_at IS NULL
  AND coalesce(workspaces.installation_id::text, '') = @installation_id::text
UNION ALL
SELECT integration.workspace_id, integration.policies
FROM copilot_studio_integrations integration
JOIN workspaces ON workspaces.id = integration.workspace_id
  AND workspaces.organization_id = integration.organization_id
WHERE integration.organization_id = sqlc.arg(organization_id)
  AND workspaces.deleted_at IS NULL
  AND coalesce(workspaces.installation_id::text, '') = @installation_id::text
UNION ALL
SELECT '', app.policies FROM application_guardrails app
JOIN oauth_clients client ON client.client_id = app.client_id
WHERE client.reference_id = sqlc.arg(organization_id)
  AND coalesce(app.installation_id::text, '') = @installation_id::text
ORDER BY workspace_id;

-- name: GatewayGetAPIKeyByHash :one
SELECT id, reference_id, name, expires_at
FROM apikeys
WHERE key = sqlc.arg(key)
  AND config_id = sqlc.arg(config_id)
  AND enabled = true
  AND (
    expires_at IS NULL
    OR expires_at > sqlc.arg(now_at)
  );

-- name: GatewayCreateAgent :one
INSERT INTO agents(tenant_namespace, agent_name, resource_id, observation, observed_at)
SELECT @tenant_namespace, @agent_name, @resource_id, @observation, now()
FROM (SELECT 1) AS reservation
LEFT JOIN workspaces w ON w.namespace = @tenant_namespace
LEFT JOIN LATERAL (SELECT pg_notify('agentz_cluster_health', w.installation_id::text || '/dependencies')
                   WHERE w.installation_id IS NOT NULL) AS notified ON true
RETURNING *;

-- name: GatewayBindAgent :one
-- Confirms a saved agent. Only its own reservation can bind it.
UPDATE agents SET kubernetes_uid = @uid::text, updated_at = now(), observation = @observation, observed_at = now()
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
  AND resource_id = @resource_id AND kubernetes_uid IN ('', @uid::text) AND deleting_at IS NULL
RETURNING *;

-- name: GatewayLockAgentQuota :one
-- Serialize reservations without blocking organization foreign keys in
-- transactions that already hold the workspace lock.
SELECT id FROM organizations WHERE id = @organization_id FOR NO KEY UPDATE;

-- name: GatewayAgentSlots :one
-- Every row holds a slot, from its reservation until its removal is confirmed.
SELECT count(a.agent_name)::bigint AS used,
  COALESCE((
    SELECT (c.capacity->'agents'->'slots'->>'limit')::bigint
    FROM cluster_connections c WHERE c.installation_id = @installation_id
  ), 0)::bigint AS slot_limit
FROM workspaces w JOIN agents a ON a.tenant_namespace = w.namespace
WHERE w.installation_id = @installation_id;

-- name: GatewayReleaseAgent :exec
-- Undoes a reservation whose agent was refused before it became active.
WITH released AS (
  DELETE FROM agents a
  WHERE a.tenant_namespace = sqlc.arg(tenant_namespace) AND a.agent_name = sqlc.arg(agent_name)
    AND resource_id = sqlc.arg(resource_id) AND kubernetes_uid = '' AND deleting_at IS NULL
  RETURNING a.agent_name, (SELECT pg_notify('agentz_cluster_health', w.installation_id::text || '/dependencies') FROM workspaces w WHERE w.namespace = a.tenant_namespace AND w.installation_id IS NOT NULL)
)
DELETE FROM agent_owners o USING released
WHERE o.organization_id = sqlc.arg(organization_id) AND o.workspace_id = sqlc.arg(workspace_id) AND o.agent_name = released.agent_name;

-- name: GatewayObserveAgents :exec
-- An older read never replaces a newer one. An unchanged agent is confirmed
-- twice a minute at most.
UPDATE agents a SET observation = o.observation::jsonb, observed_at = sqlc.arg(observed_at)::timestamptz
FROM (
  SELECT unnest(sqlc.arg(uids)::text[]) AS uid, unnest(sqlc.arg(observations)::text[]) AS observation
) o
WHERE a.tenant_namespace = sqlc.arg(tenant_namespace) AND a.kubernetes_uid = o.uid
  AND (a.observed_at IS NULL OR a.observed_at < sqlc.arg(observed_at)::timestamptz)
  AND (a.observation IS DISTINCT FROM o.observation::jsonb OR a.observed_at < sqlc.arg(observed_at)::timestamptz - interval '30 seconds');

-- name: GatewayRejectAgentChanges :exec
UPDATE configuration_changes SET outcome = 'rejected', confirmed_at = clock_timestamp()
WHERE organization_id = @organization_id AND workspace_id = @workspace_id
  AND kind = 'Agent' AND name = @name AND outcome = 'pending'
RETURNING pg_notify('agentz_cluster_health', installation_id::text || '/dependencies');

-- name: GatewayGetNamespaceWorkspace :one
SELECT * FROM workspaces WHERE namespace = @namespace;

-- name: GatewayPlacedAgentWorkspaces :many
SELECT * FROM workspaces w
WHERE w.installation_id IS NOT NULL AND w.deleted_at IS NULL AND w.state = 'ready' AND w.worker_uid IS NOT NULL
  AND EXISTS (SELECT 1 FROM agents a WHERE a.tenant_namespace = w.namespace AND a.deleting_at IS NULL)
ORDER BY w.id;

-- name: GatewayGetAgentForDeletion :one
SELECT * FROM agents WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name;

-- name: GatewayLockAgentDeletion :one
SELECT sqlc.embed(a), w.id AS workspace_id, w.organization_id, w.installation_id
FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
WHERE a.tenant_namespace = @tenant_namespace AND a.agent_name = @agent_name
  AND a.created_at = @created_at
FOR UPDATE OF a;

-- name: GatewayMarkAgentDeleting :exec
WITH marked AS (
  UPDATE agents SET deleting_at = coalesce(deleting_at, now()),
    kubernetes_uid = @uid, deletion_job_id = @job_id::bigint
  WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
  RETURNING agent_name
)
SELECT pg_notify('agentz_stream_authorization', '') FROM marked;

-- name: GatewayOverdueAgentDeletions :many
SELECT tenant_namespace, agent_name, deletion_job_id, deleting_at FROM agents
WHERE deleting_at < now() - interval '15 minutes';

-- name: GatewayNotifyChatSessionPolicy :exec
SELECT pg_notify('agentz_chat_sessions', '');

-- name: GatewayAgentNamespaces :many
SELECT DISTINCT a.tenant_namespace FROM agents a
WHERE NOT EXISTS (
  SELECT 1 FROM workspaces w WHERE w.namespace = a.tenant_namespace AND w.installation_id IS NOT NULL
);

-- name: GatewayLockAgentRow :one
SELECT agent_name FROM agents
WHERE tenant_namespace = $1 AND agent_name = $2
FOR UPDATE;

-- name: GatewayDeleteAgent :exec
DELETE FROM agents
WHERE tenant_namespace = $1
  AND agent_name = $2
RETURNING (SELECT pg_notify('agentz_cluster_health', w.installation_id::text || '/dependencies') FROM workspaces w WHERE w.namespace = agents.tenant_namespace AND w.installation_id IS NOT NULL);

-- name: GatewaySetPurgeLockTimeout :exec
SET LOCAL lock_timeout = '250ms';

-- name: GatewayGetDeletingAgent :one
SELECT * FROM agents
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
  AND deletion_job_id = @job_id::bigint AND deleting_at IS NOT NULL;

-- name: GatewayLockPurgeAgent :one
SELECT coalesce(w.id, '')::text AS workspace_id, coalesce(w.organization_id, '')::text AS organization_id
FROM agents a LEFT JOIN workspaces w ON w.namespace = a.tenant_namespace
WHERE a.tenant_namespace = @tenant_namespace AND a.agent_name = @agent_name
  AND a.deletion_job_id = @job_id::bigint AND a.deleting_at IS NOT NULL
FOR NO KEY UPDATE OF a;

-- name: GatewayLockPurgeTraces :many
SELECT trace_id, started_at FROM observer_traces
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
  AND (started_at, trace_id) < (coalesce(sqlc.narg(before_time)::timestamptz, 'infinity'), @before_trace::bytea)
ORDER BY started_at DESC, trace_id DESC
LIMIT @batch_size FOR UPDATE;

-- name: GatewayPurgeTraceChildren :one
WITH spans AS (
  DELETE FROM observer_trace_spans sp
  USING (
    SELECT s.id, s.start_time FROM observer_trace_spans s
    WHERE s.tenant_namespace = @tenant_namespace AND s.agent_name = @agent_name
      AND s.trace_id = ANY(@traces::bytea[])
    LIMIT @batch_size FOR UPDATE
  ) batch
  WHERE (sp.id, sp.start_time) = (batch.id, batch.start_time)
  RETURNING 1
), sessions AS (
  DELETE FROM observer_trace_sessions
  WHERE ctid = ANY(ARRAY(
    SELECT s.ctid FROM observer_trace_sessions s
    WHERE s.trace_id = ANY(@traces::bytea[])
      AND s.tenant_namespace = @tenant_namespace AND s.agent_name = @agent_name
    LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
)
SELECT (EXISTS (SELECT FROM spans) OR EXISTS (SELECT FROM sessions))::boolean;

-- name: GatewayPurgeTraces :execrows
DELETE FROM observer_traces t
WHERE t.tenant_namespace = @tenant_namespace AND t.agent_name = @agent_name
  AND t.trace_id = ANY(@traces::bytea[])
  AND NOT EXISTS (SELECT FROM observer_trace_spans s WHERE s.trace_id = t.trace_id)
  AND NOT EXISTS (SELECT FROM observer_trace_sessions s WHERE s.trace_id = t.trace_id);

-- name: GatewayHasAgentTraces :one
SELECT (EXISTS (SELECT FROM observer_traces t WHERE t.tenant_namespace = @tenant_namespace AND t.agent_name = @agent_name)
    OR EXISTS (SELECT FROM observer_trace_spans t WHERE t.tenant_namespace = @tenant_namespace AND t.agent_name = @agent_name)
    OR EXISTS (SELECT FROM observer_trace_sessions t WHERE t.tenant_namespace = @tenant_namespace AND t.agent_name = @agent_name))::boolean;

-- name: GatewayPurgeAgentEvents :one
WITH process AS (
  DELETE FROM observer_process_events d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM observer_process_events r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.event_time DESC, r.id DESC LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), file AS (
  DELETE FROM observer_file_events d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM observer_file_events r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.event_time DESC, r.id DESC LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), network AS (
  DELETE FROM observer_network_events d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM observer_network_events r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.event_time DESC, r.id DESC LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), invocations AS (
  DELETE FROM observer_mcp_tool_invocations d
  USING (
    SELECT r.id, r.start_time FROM observer_mcp_tool_invocations r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.start_time DESC LIMIT @batch_size FOR UPDATE
  ) batch
  WHERE (d.id, d.start_time) = (batch.id, batch.start_time)
  RETURNING 1
), last_called AS (
  DELETE FROM observer_mcp_tool_last_called d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM observer_mcp_tool_last_called r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    ORDER BY r.mcp_connection_name, r.tool_name LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
)
SELECT (EXISTS (SELECT FROM process)
    OR EXISTS (SELECT FROM file)
    OR EXISTS (SELECT FROM network)
    OR EXISTS (SELECT FROM invocations)
    OR EXISTS (SELECT FROM last_called))::boolean;

-- name: GatewayPurgeStepDeliveries :execrows
DELETE FROM chat_step_deliveries d
WHERE d.ctid = ANY(ARRAY(
  SELECT step.ctid FROM chat_inputs i JOIN chat_step_deliveries step ON step.input_id = i.id
  WHERE i.workspace_id = @workspace_id AND i.agent_name = @agent_name
  LIMIT @batch_size FOR UPDATE OF step
));

-- name: GatewayPurgeAgentChatData :one
WITH inputs AS (
  DELETE FROM chat_inputs d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM chat_inputs r
    WHERE r.workspace_id = @workspace_id AND r.agent_name = @agent_name
    ORDER BY r.session_id LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), participants AS (
  DELETE FROM chat_session_participants d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM chat_session_participants r
    WHERE r.workspace_id = @workspace_id AND r.agent_name = @agent_name
    ORDER BY r.session_id, r.user_id LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
), shares AS (
  DELETE FROM agent_shares d
  WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM agent_shares r
    WHERE r.workspace_id = @workspace_id AND r.agent_name = @agent_name
    LIMIT @batch_size FOR UPDATE
  ))
  RETURNING 1
)
SELECT (EXISTS (SELECT FROM inputs)
    OR EXISTS (SELECT FROM participants)
    OR EXISTS (SELECT FROM shares))::boolean;

-- name: GatewayListCleanupAgents :many
SELECT agent_name, kubernetes_uid, created_at, (deleting_at IS NOT NULL)::boolean AS deleting
FROM agents WHERE tenant_namespace = $1
ORDER BY agent_name;

-- name: GatewayDeleteSessionTraces :execrows
DELETE FROM observer_traces ot
WHERE ot.tenant_namespace = sqlc.arg(tenant_namespace)
  AND ot.agent_name = sqlc.arg(agent_name)
  AND ot.trace_id IN (
    SELECT ots.trace_id
    FROM observer_trace_sessions ots
    WHERE ots.tenant_namespace = sqlc.arg(tenant_namespace)
      AND ots.agent_name = sqlc.arg(agent_name)
      AND ots.session_id = sqlc.arg(session_id)
  );

-- name: GatewayUpsertChatSession :exec
WITH changed AS (
INSERT INTO chat_sessions(
  workspace_id,
  agent_name,
  session_id,
  parent_session_id,
  title,
  kind,
  status,
  source_created_at,
  source_updated_at
)
VALUES (
  sqlc.arg(workspace_id),
  sqlc.arg(agent_name),
  sqlc.arg(session_id),
  sqlc.narg(parent_session_id),
  sqlc.arg(title),
  sqlc.arg(kind),
  sqlc.arg(status),
  sqlc.arg(source_created_at),
  sqlc.arg(source_updated_at)
)
ON CONFLICT (workspace_id, agent_name, session_id) DO UPDATE SET
  -- Gateway participant activity can be newer than OpenCode's session time,
  -- and generated titles do not advance that time.
  parent_session_id = EXCLUDED.parent_session_id,
  -- A rename the Agent has not received yet outlives the Agent's old title.
  title = COALESCE(chat_sessions.pending_title, EXCLUDED.title),
  kind = chat_sessions.kind,
  status = chat_sessions.status,
  source_created_at = EXCLUDED.source_created_at,
  source_updated_at = GREATEST(
    chat_sessions.source_updated_at,
    EXCLUDED.source_updated_at
  ),
  updated_at = NOW()
WHERE NOT chat_sessions.deleting AND ROW(
  chat_sessions.parent_session_id,
  chat_sessions.title,
  chat_sessions.source_created_at,
  chat_sessions.source_updated_at
) IS DISTINCT FROM ROW(
  EXCLUDED.parent_session_id,
  COALESCE(chat_sessions.pending_title, EXCLUDED.title),
  EXCLUDED.source_created_at,
  GREATEST(chat_sessions.source_updated_at, EXCLUDED.source_updated_at)
)
RETURNING workspace_id, agent_name, session_id
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id;

-- name: GatewaySyncAgentChatSessionStatuses :exec
WITH RECURSIVE scoped(session_id) AS (
  SELECT thread.session_id
  FROM coding_threads thread
  JOIN coding_worktrees tree ON tree.workspace_id = thread.workspace_id
    AND tree.agent_name = thread.agent_name AND tree.id = thread.worktree_id
  WHERE thread.workspace_id = sqlc.arg(workspace_id)
    AND thread.agent_name = sqlc.arg(agent_name)
    AND tree.directory = sqlc.narg(coding_directory)::text
  UNION
  SELECT child.session_id
  FROM chat_sessions child
  JOIN scoped parent ON parent.session_id = child.parent_session_id
  WHERE child.workspace_id = sqlc.arg(workspace_id)
    AND child.agent_name = sqlc.arg(agent_name)
), changed AS (
UPDATE chat_sessions
SET
  -- Completion starts inactivity even when the native timestamp stays old.
  resumed_at = NOW(),
  status = (CASE
    WHEN session_id = ANY(sqlc.arg(retry_session_ids)::text[]) THEN 'retry'
    WHEN session_id = ANY(sqlc.arg(busy_session_ids)::text[]) THEN 'busy'
    ELSE 'idle'
  END)::chat_session_status,
  updated_at = NOW()
WHERE chat_sessions.workspace_id = sqlc.arg(workspace_id)
  AND chat_sessions.agent_name = sqlc.arg(agent_name)
  AND (sqlc.narg(coding_directory)::text IS NULL
    OR chat_sessions.session_id IN (SELECT scoped.session_id FROM scoped))
  AND (status <> 'idle' OR session_id = ANY(sqlc.arg(retry_session_ids)::text[])
    OR session_id = ANY(sqlc.arg(busy_session_ids)::text[]))
  AND status IS DISTINCT FROM (CASE
    WHEN session_id = ANY(sqlc.arg(retry_session_ids)::text[]) THEN 'retry'
    WHEN session_id = ANY(sqlc.arg(busy_session_ids)::text[]) THEN 'busy'
    ELSE 'idle'
  END)::chat_session_status
RETURNING chat_sessions.workspace_id, chat_sessions.agent_name,
  chat_sessions.session_id, chat_sessions.parent_session_id
), ancestors(session_id) AS (
  SELECT parent_session_id FROM changed WHERE parent_session_id IS NOT NULL
  UNION
  SELECT parent.parent_session_id FROM chat_sessions parent
  JOIN ancestors child ON child.session_id = parent.session_id
  WHERE parent.workspace_id = sqlc.arg(workspace_id)
    AND parent.agent_name = sqlc.arg(agent_name)
    AND parent.parent_session_id IS NOT NULL
), touched AS (
  -- A child's completion starts inactivity for the entire conversation.
  UPDATE chat_sessions SET resumed_at = NOW()
  WHERE workspace_id = sqlc.arg(workspace_id) AND agent_name = sqlc.arg(agent_name)
    AND session_id IN (SELECT session_id FROM ancestors)
    AND session_id NOT IN (SELECT session_id FROM changed)
  RETURNING workspace_id, agent_name, session_id
), notifications AS (
  SELECT workspace_id, agent_name, session_id FROM changed
  UNION ALL
  SELECT workspace_id, agent_name, session_id FROM touched
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM notifications changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id
GROUP BY changed.workspace_id, project.owner_id;

-- name: GatewayUnconfirmedRunningAgents :many
-- Agents with a turn the mirror has shown running since before stale_before.
SELECT s.workspace_id, s.agent_name, w.namespace, w.organization_id, w.installation_id, w.worker_uid,
  array_agg(s.session_id ORDER BY s.updated_at)::text[] AS sessions
FROM chat_sessions s JOIN workspaces w ON w.id = s.workspace_id
JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = s.agent_name
WHERE a.deleting_at IS NULL AND NOT s.deleting AND s.status <> 'idle' AND s.updated_at < @stale_before
GROUP BY s.workspace_id, s.agent_name, w.namespace, w.organization_id, w.installation_id, w.worker_uid;

-- name: GatewayMarkChatSessionBusy :exec
-- A turn the gateway starts shows in the mirror without a status reader, so
-- GatewayAgentActivity always names its checkout.
WITH changed AS (
UPDATE chat_sessions SET status = 'busy', updated_at = NOW()
WHERE chat_sessions.workspace_id = @workspace_id AND chat_sessions.agent_name = @agent_name
  AND chat_sessions.session_id = @session_id AND chat_sessions.status = 'idle'
RETURNING chat_sessions.workspace_id, chat_sessions.agent_name, chat_sessions.session_id
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id;

-- name: GatewayTouchChatSessionParticipant :exec
WITH participant AS (
INSERT INTO chat_session_participants(
  workspace_id,
  agent_name,
  session_id,
  user_id,
  last_messaged_at
)
VALUES (
  sqlc.arg(workspace_id),
  sqlc.arg(agent_name),
  sqlc.arg(session_id),
  sqlc.arg(user_id),
  sqlc.arg(messaged_at)
)
ON CONFLICT (workspace_id, agent_name, session_id, user_id) DO UPDATE SET
  last_messaged_at = GREATEST(
    chat_session_participants.last_messaged_at,
    EXCLUDED.last_messaged_at
  )
RETURNING 1
), changed AS (
UPDATE chat_sessions AS sessions
SET
  archived_at = NULL,
  snoozed_until = NULL,
  source_updated_at = GREATEST(sessions.source_updated_at, sqlc.arg(messaged_at)),
  updated_at = NOW()
WHERE sessions.workspace_id = sqlc.arg(workspace_id)
  AND sessions.agent_name = sqlc.arg(agent_name)
  AND sessions.session_id = sqlc.arg(session_id)
  AND EXISTS (SELECT 1 FROM participant)
RETURNING sessions.workspace_id, sessions.agent_name, sessions.session_id
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id;

-- name: GatewayDeleteChatSession :exec
WITH RECURSIVE descendants(session_id) AS (
  SELECT sqlc.narg(session_id)::text
  UNION
  SELECT child.session_id FROM chat_sessions child
  JOIN descendants parent ON child.parent_session_id = parent.session_id
  WHERE child.workspace_id = @workspace_id AND child.agent_name = @agent_name
), deleted_threads AS (
  DELETE FROM coding_threads
  WHERE workspace_id = @workspace_id AND agent_name = @agent_name
    AND session_id IN (SELECT session_id FROM descendants)
), deleted_traces AS (
  DELETE FROM observer_traces ot
  WHERE ot.tenant_namespace = @tenant_namespace
    AND ot.agent_name = @agent_name AND ot.trace_id IN (
      SELECT trace_id FROM observer_trace_sessions
      WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
        AND session_id IN (SELECT session_id FROM descendants)
    )
), changed AS (
  DELETE FROM chat_sessions
  WHERE workspace_id = @workspace_id AND agent_name = @agent_name
    AND session_id IN (SELECT session_id FROM descendants) AND NOT deleting
  RETURNING workspace_id, agent_name, session_id
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id;

-- name: GatewayDeleteAgentChatSessions :execrows
WITH changed AS (
DELETE FROM chat_sessions
WHERE chat_sessions.workspace_id = @workspace_id AND chat_sessions.agent_name = @agent_name
  AND chat_sessions.session_id = ANY(ARRAY(
    SELECT s.session_id FROM chat_sessions s
    WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name
    ORDER BY s.session_id LIMIT @batch_size FOR UPDATE
  ))
RETURNING chat_sessions.workspace_id, chat_sessions.agent_name, chat_sessions.session_id
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id
GROUP BY changed.workspace_id, project.owner_id;

-- name: GatewayClearAgentChatPreferences :exec
UPDATE workspace_chat_preferences
SET
  agent_name = CASE
    WHEN agent_name = sqlc.arg(agent_name)::text THEN NULL
    ELSE agent_name
  END,
  last_agent_name = CASE
    WHEN last_agent_name = sqlc.arg(agent_name)::text THEN NULL
    ELSE last_agent_name
  END,
  updated_at = NOW()
WHERE workspace_id = sqlc.arg(workspace_id)
  AND (
    agent_name = sqlc.arg(agent_name)::text
    OR last_agent_name = sqlc.arg(agent_name)::text
  );

-- name: GatewayListChatSessions :many
SELECT
  project.id AS project_id,
  sessions.workspace_id,
  sessions.agent_name,
  sessions.session_id,
  sessions.title,
  sessions.pinned, sessions.locked, sessions.state_version,
  (viewer.user_id IS NOT NULL)::boolean AS is_participant,
  sessions.archived_at,
  sessions.snoozed_until,
  sessions.woke_at,
  sessions.kind,
  sessions.status,
  sessions.source_created_at,
  sessions.source_updated_at,
  COALESCE((
    SELECT jsonb_agg(
      jsonb_build_object(
        'id', users.id,
        'name', users.name,
        'email', users.email,
        'image', users.image
      )
      ORDER BY participants.last_messaged_at DESC, users.id
    )
    FROM chat_session_participants AS participants
    JOIN users ON users.id = participants.user_id
    WHERE participants.workspace_id = sessions.workspace_id
      AND participants.agent_name = sessions.agent_name
      AND participants.session_id = sessions.session_id
  ), '[]'::jsonb)::text AS participants_json
FROM chat_sessions AS sessions
LEFT JOIN chat_session_participants viewer ON viewer.workspace_id = sessions.workspace_id
  AND viewer.agent_name = sessions.agent_name AND viewer.session_id = sessions.session_id
  AND viewer.user_id = @viewer_id
LEFT JOIN coding_threads AS coding ON coding.workspace_id = sessions.workspace_id
  AND coding.agent_name = sessions.agent_name AND coding.session_id = sessions.session_id
LEFT JOIN coding_worktrees AS tree ON tree.id = coding.worktree_id
LEFT JOIN coding_projects AS project ON project.id = tree.project_id
WHERE (sqlc.narg(project_id)::text IS NULL OR project.id = sqlc.narg(project_id))
  AND sessions.workspace_id = sqlc.arg(workspace_id)
  AND sessions.agent_name = ANY(sqlc.arg(agent_names)::text[])
  AND sessions.parent_session_id IS NULL
  AND CASE WHEN sqlc.arg(shelf)::text = 'pinned' THEN (sessions.pinned OR (sessions.locked AND viewer.user_id IS NOT NULL))
    ELSE NOT (sessions.pinned OR (sessions.locked AND viewer.user_id IS NOT NULL)) AND CASE sqlc.arg(shelf)::text
      WHEN 'archived' THEN sessions.archived_at IS NOT NULL
      WHEN 'snoozed' THEN sessions.snoozed_until > now()
      ELSE sessions.archived_at IS NULL
        AND (sessions.snoozed_until IS NULL OR sessions.snoozed_until <= now())
    END
  END
  AND (sqlc.narg(owner_id)::text IS NULL OR project.owner_id = sqlc.narg(owner_id))
  AND NOT sessions.deleting AND project.deleting IS NOT TRUE

  AND (
    sqlc.arg(include_workflow_runs)::boolean
    OR sessions.kind <> 'workflow_run'
  )
  AND (
    sqlc.narg(agent_name)::text IS NULL
    OR sessions.agent_name = sqlc.narg(agent_name)::text
  )
  AND (
    NOT sqlc.arg(search_set)::boolean
    OR sessions.title ILIKE
      '%' || REPLACE(REPLACE(REPLACE(sqlc.arg(search)::text, '\', '\\'), '%', '\%'), '_', '\_') || '%'
      ESCAPE '\'
  )
  AND (
    sqlc.narg(group_agent_name)::text IS NULL
    OR sessions.agent_name = sqlc.narg(group_agent_name)::text
  )
  AND (
    sqlc.narg(group_status)::chat_session_status IS NULL
    OR sessions.status = sqlc.narg(group_status)::chat_session_status
  )
  AND (
    sqlc.narg(group_since)::timestamptz IS NULL
    OR sessions.source_updated_at >= sqlc.narg(group_since)::timestamptz
  )
  AND (
    sqlc.narg(group_before)::timestamptz IS NULL
    OR sessions.source_updated_at < sqlc.narg(group_before)::timestamptz
  )
  AND (
    cardinality(sqlc.arg(participant_user_ids)::text[]) = 0
    OR (
      SELECT COUNT(DISTINCT participants.user_id)
      FROM chat_session_participants AS participants
      WHERE participants.workspace_id = sessions.workspace_id
        AND participants.agent_name = sessions.agent_name
        AND participants.session_id = sessions.session_id
        AND participants.user_id = ANY(sqlc.arg(participant_user_ids)::text[])
    ) = cardinality(sqlc.arg(participant_user_ids)::text[])
  )
  AND sessions.source_updated_at <= sqlc.arg(cursor_updated_at)
  AND (
    NOT sqlc.arg(cursor_set)::boolean
    OR sessions.source_updated_at < sqlc.arg(cursor_updated_at)
    OR (
      sessions.source_updated_at = sqlc.arg(cursor_updated_at)
      AND sessions.agent_name > sqlc.arg(cursor_agent_name)
    )
    OR (
      sessions.source_updated_at = sqlc.arg(cursor_updated_at)
      AND sessions.agent_name = sqlc.arg(cursor_agent_name)
      AND sessions.session_id > sqlc.arg(cursor_session_id)
    )
  )
ORDER BY
  sessions.source_updated_at DESC NULLS LAST,
  sessions.agent_name ASC,
  sessions.session_id ASC
LIMIT sqlc.arg(page_size);

-- name: GatewayListChatSessionDateGroups :many
SELECT CASE
  WHEN sessions.source_updated_at >= sqlc.arg(today_start)::timestamptz THEN 'today'
  WHEN sessions.source_updated_at >= sqlc.arg(yesterday_start)::timestamptz THEN 'yesterday'
  WHEN sessions.source_updated_at >= sqlc.arg(previous_week_start)::timestamptz
    THEN 'previous_7_days'
  ELSE 'older'
END::text AS group_value
FROM chat_sessions AS sessions
LEFT JOIN chat_session_participants viewer ON viewer.workspace_id = sessions.workspace_id
  AND viewer.agent_name = sessions.agent_name AND viewer.session_id = sessions.session_id
  AND viewer.user_id = @viewer_id
LEFT JOIN coding_threads AS coding ON coding.workspace_id = sessions.workspace_id
  AND coding.agent_name = sessions.agent_name AND coding.session_id = sessions.session_id
LEFT JOIN coding_worktrees AS tree ON tree.id = coding.worktree_id
LEFT JOIN coding_projects AS project ON project.id = tree.project_id
WHERE sessions.workspace_id = sqlc.arg(workspace_id)
  AND sessions.agent_name = ANY(sqlc.arg(agent_names)::text[])
  AND sessions.parent_session_id IS NULL
  AND CASE WHEN sqlc.arg(shelf)::text = 'pinned' THEN (sessions.pinned OR (sessions.locked AND viewer.user_id IS NOT NULL))
    ELSE NOT (sessions.pinned OR (sessions.locked AND viewer.user_id IS NOT NULL)) AND CASE sqlc.arg(shelf)::text
      WHEN 'archived' THEN sessions.archived_at IS NOT NULL
      WHEN 'snoozed' THEN sessions.snoozed_until > now()
      ELSE sessions.archived_at IS NULL
        AND (sessions.snoozed_until IS NULL OR sessions.snoozed_until <= now())
    END
  END
  AND (sqlc.narg(owner_id)::text IS NULL OR project.owner_id = sqlc.narg(owner_id))
  AND NOT sessions.deleting AND project.deleting IS NOT TRUE

  AND (
    sqlc.arg(include_workflow_runs)::boolean
    OR sessions.kind <> 'workflow_run'
  )
  AND (
    cardinality(sqlc.arg(participant_user_ids)::text[]) = 0
    OR (
      SELECT COUNT(DISTINCT participants.user_id)
      FROM chat_session_participants AS participants
      WHERE participants.workspace_id = sessions.workspace_id
        AND participants.agent_name = sessions.agent_name
        AND participants.session_id = sessions.session_id
        AND participants.user_id = ANY(sqlc.arg(participant_user_ids)::text[])
    ) = cardinality(sqlc.arg(participant_user_ids)::text[])
  )
GROUP BY group_value
ORDER BY MAX(sessions.source_updated_at) DESC;

-- name: GatewaySearchGroupedChatSessions :many
WITH filtered_sessions AS (
  SELECT
    sessions.workspace_id,
    sessions.agent_name,
    sessions.session_id,
    sessions.parent_session_id,
    sessions.title,
  sessions.pinned, sessions.locked, sessions.state_version,
  (viewer.user_id IS NOT NULL)::boolean AS is_participant,
    sessions.archived_at,
    sessions.snoozed_until,
    sessions.woke_at,
    sessions.kind,
    sessions.status,
      sessions.source_created_at,
    sessions.source_updated_at,
    (CASE sqlc.arg(group_by)::text
      WHEN 'agent' THEN sessions.agent_name
      WHEN 'status' THEN sessions.status::text
      WHEN 'date' THEN CASE
        WHEN sessions.source_updated_at >= sqlc.arg(today_start)::timestamptz THEN 'today'
        WHEN sessions.source_updated_at >= sqlc.arg(yesterday_start)::timestamptz THEN 'yesterday'
        WHEN sessions.source_updated_at >= sqlc.arg(previous_week_start)::timestamptz
          THEN 'previous_7_days'
        ELSE 'older'
      END
    END)::text AS group_value
  FROM chat_sessions AS sessions
LEFT JOIN chat_session_participants viewer ON viewer.workspace_id = sessions.workspace_id
  AND viewer.agent_name = sessions.agent_name AND viewer.session_id = sessions.session_id
  AND viewer.user_id = @viewer_id
LEFT JOIN coding_threads AS coding ON coding.workspace_id = sessions.workspace_id
  AND coding.agent_name = sessions.agent_name AND coding.session_id = sessions.session_id
LEFT JOIN coding_worktrees AS tree ON tree.id = coding.worktree_id
LEFT JOIN coding_projects AS project ON project.id = tree.project_id
  WHERE sessions.workspace_id = sqlc.arg(workspace_id)
    AND sessions.agent_name = ANY(sqlc.arg(agent_names)::text[])
    AND sessions.parent_session_id IS NULL
  AND CASE WHEN sqlc.arg(shelf)::text = 'pinned' THEN (sessions.pinned OR (sessions.locked AND viewer.user_id IS NOT NULL))
    ELSE NOT (sessions.pinned OR (sessions.locked AND viewer.user_id IS NOT NULL)) AND CASE sqlc.arg(shelf)::text
      WHEN 'archived' THEN sessions.archived_at IS NOT NULL
      WHEN 'snoozed' THEN sessions.snoozed_until > now()
      ELSE sessions.archived_at IS NULL
        AND (sessions.snoozed_until IS NULL OR sessions.snoozed_until <= now())
    END
  END
  AND (sqlc.narg(owner_id)::text IS NULL OR project.owner_id = sqlc.narg(owner_id))
  AND NOT sessions.deleting AND project.deleting IS NOT TRUE

    AND (
      sqlc.arg(include_workflow_runs)::boolean
      OR sessions.kind <> 'workflow_run'
    )
    AND (
      sqlc.narg(agent_name)::text IS NULL
      OR sessions.agent_name = sqlc.narg(agent_name)::text
    )
    AND sessions.title ILIKE
      '%' || REPLACE(REPLACE(REPLACE(sqlc.arg(search)::text, '\', '\\'), '%', '\%'), '_', '\_') || '%'
      ESCAPE '\'
    AND (
      cardinality(sqlc.arg(participant_user_ids)::text[]) = 0
      OR (
        SELECT COUNT(DISTINCT participants.user_id)
        FROM chat_session_participants AS participants
        WHERE participants.workspace_id = sessions.workspace_id
          AND participants.agent_name = sessions.agent_name
          AND participants.session_id = sessions.session_id
          AND participants.user_id = ANY(sqlc.arg(participant_user_ids)::text[])
      ) = cardinality(sqlc.arg(participant_user_ids)::text[])
    )
), group_values AS (
  SELECT DISTINCT group_value
  FROM filtered_sessions
)
SELECT
  sessions.workspace_id,
  sessions.agent_name,
  sessions.session_id,
  sessions.title,
  sessions.pinned, sessions.locked, sessions.state_version,
  sessions.is_participant,
  sessions.archived_at,
  sessions.snoozed_until,
  sessions.woke_at,
  sessions.kind,
  sessions.status,
  sessions.source_created_at,
  sessions.source_updated_at,
  sessions.group_value,
  COALESCE((
    SELECT jsonb_agg(
      jsonb_build_object(
        'id', users.id,
        'name', users.name,
        'email', users.email,
        'image', users.image
      )
      ORDER BY participants.last_messaged_at DESC, users.id
    )
    FROM chat_session_participants AS participants
    JOIN users ON users.id = participants.user_id
    WHERE participants.workspace_id = sessions.workspace_id
      AND participants.agent_name = sessions.agent_name
      AND participants.session_id = sessions.session_id
  ), '[]'::jsonb)::text AS participants_json
FROM group_values
CROSS JOIN LATERAL (
  SELECT filtered_sessions.*
  FROM filtered_sessions
  WHERE filtered_sessions.group_value = group_values.group_value
  ORDER BY
    filtered_sessions.source_updated_at DESC NULLS LAST,
    filtered_sessions.agent_name ASC,
    filtered_sessions.session_id ASC
  LIMIT sqlc.arg(page_size)
) AS sessions
ORDER BY
  CASE
    WHEN sqlc.arg(group_by)::text = 'status' THEN CASE sessions.group_value
      WHEN 'busy' THEN 0
      WHEN 'retry' THEN 1
      ELSE 2
    END
    WHEN sqlc.arg(group_by)::text = 'date' THEN CASE sessions.group_value
      WHEN 'today' THEN 0
      WHEN 'yesterday' THEN 1
      WHEN 'previous_7_days' THEN 2
      ELSE 3
    END
    ELSE 0
  END,
  sessions.group_value,
  sessions.source_updated_at DESC NULLS LAST,
  sessions.agent_name ASC,
  sessions.session_id ASC;

-- name: GatewayGetChatSessionGroup :one
SELECT sessions.status, sessions.source_updated_at, project.id AS project_id
FROM chat_sessions AS sessions
LEFT JOIN coding_threads AS coding ON coding.workspace_id = sessions.workspace_id
  AND coding.agent_name = sessions.agent_name AND coding.session_id = sessions.session_id
LEFT JOIN coding_worktrees AS tree ON tree.id = coding.worktree_id
LEFT JOIN coding_projects AS project ON project.id = tree.project_id
WHERE sessions.workspace_id = sqlc.arg(workspace_id)
  AND sessions.agent_name = sqlc.arg(agent_name)
  AND sessions.session_id = sqlc.arg(session_id)
  AND sessions.parent_session_id IS NULL
  AND (sqlc.narg(owner_id)::text IS NULL OR project.owner_id = sqlc.narg(owner_id))
  AND NOT sessions.deleting AND project.deleting IS NOT TRUE
;

-- name: GatewayCountChatSessionShelves :one
SELECT
  count(*) FILTER (WHERE sessions.archived_at IS NOT NULL) AS archived,
  count(*) FILTER (WHERE sessions.snoozed_until > now()) AS snoozed
FROM chat_sessions AS sessions
LEFT JOIN chat_session_participants viewer ON viewer.workspace_id = sessions.workspace_id
  AND viewer.agent_name = sessions.agent_name AND viewer.session_id = sessions.session_id
  AND viewer.user_id = @viewer_id
LEFT JOIN coding_threads AS coding ON coding.workspace_id = sessions.workspace_id
  AND coding.agent_name = sessions.agent_name AND coding.session_id = sessions.session_id
LEFT JOIN coding_worktrees AS tree ON tree.id = coding.worktree_id
LEFT JOIN coding_projects AS project ON project.id = tree.project_id
WHERE sessions.workspace_id = sqlc.arg(workspace_id)
  AND sessions.agent_name = ANY(sqlc.arg(agent_names)::text[])
  AND sessions.parent_session_id IS NULL
  AND NOT (sessions.pinned OR (sessions.locked AND viewer.user_id IS NOT NULL))
  AND NOT sessions.deleting AND project.deleting IS NOT TRUE
  AND (sessions.archived_at IS NOT NULL OR sessions.snoozed_until > now())
  AND (sqlc.narg(owner_id)::text IS NULL OR project.owner_id = sqlc.narg(owner_id))
  AND (
    sqlc.arg(include_workflow_runs)::boolean
    OR sessions.kind <> 'workflow_run'
  )
  AND (
    NOT sqlc.arg(search_set)::boolean
    OR sessions.title ILIKE
      '%' || REPLACE(REPLACE(REPLACE(sqlc.arg(search)::text, '\', '\\'), '%', '\%'), '_', '\_') || '%'
      ESCAPE '\'
  )
  AND (
    cardinality(sqlc.arg(participant_user_ids)::text[]) = 0
    OR (
      SELECT COUNT(DISTINCT participants.user_id)
      FROM chat_session_participants AS participants
      WHERE participants.workspace_id = sessions.workspace_id
        AND participants.agent_name = sessions.agent_name
        AND participants.session_id = sessions.session_id
        AND participants.user_id = ANY(sqlc.arg(participant_user_ids)::text[])
    ) = cardinality(sqlc.arg(participant_user_ids)::text[])
  );

-- name: GatewayListChatSessionFilterUsers :many
-- Without an owner, skip through the distinct participants and probe each one.
-- With an owner, start from that owner's projects.
WITH RECURSIVE participant_users(user_id) AS (
  SELECT min(first.user_id) FROM chat_session_participants AS first
  WHERE first.workspace_id = sqlc.arg(workspace_id) AND sqlc.narg(owner_id)::text IS NULL
  UNION ALL
  SELECT (
    SELECT min(next.user_id) FROM chat_session_participants AS next
    WHERE next.workspace_id = sqlc.arg(workspace_id) AND next.user_id > participant_users.user_id
  )
  FROM participant_users
  WHERE participant_users.user_id IS NOT NULL
), sessions AS NOT MATERIALIZED (
  SELECT workspace_id, agent_name, session_id
  FROM chat_sessions
  WHERE workspace_id = sqlc.arg(workspace_id)
    AND agent_name = ANY(sqlc.arg(agent_names)::text[])
    AND parent_session_id IS NULL
    AND NOT deleting
    AND (sqlc.arg(include_workflow_runs)::boolean OR kind <> 'workflow_run')
), filter_users(user_id) AS (
  SELECT participant_users.user_id
  FROM participant_users
  WHERE EXISTS (
    SELECT 1
    FROM chat_session_participants AS participants
    JOIN sessions
      ON sessions.workspace_id = participants.workspace_id
      AND sessions.agent_name = participants.agent_name
      AND sessions.session_id = participants.session_id
    WHERE participants.workspace_id = sqlc.arg(workspace_id)
      AND participants.user_id = participant_users.user_id
      AND NOT EXISTS (
        SELECT 1
        FROM coding_threads AS coding
        JOIN coding_worktrees AS tree ON tree.id = coding.worktree_id
        JOIN coding_projects AS project ON project.id = tree.project_id
        WHERE coding.workspace_id = sessions.workspace_id
          AND coding.agent_name = sessions.agent_name AND coding.session_id = sessions.session_id
          AND project.deleting
      )
  )
  UNION
  SELECT participants.user_id
  FROM coding_projects AS project
  JOIN coding_worktrees AS tree ON tree.workspace_id = project.workspace_id AND tree.project_id = project.id
  JOIN coding_threads AS coding ON coding.workspace_id = tree.workspace_id
    AND coding.agent_name = tree.agent_name AND coding.worktree_id = tree.id
  JOIN sessions ON sessions.workspace_id = coding.workspace_id
    AND sessions.agent_name = coding.agent_name AND sessions.session_id = coding.session_id
  JOIN chat_session_participants AS participants ON participants.workspace_id = sessions.workspace_id
    AND participants.agent_name = sessions.agent_name AND participants.session_id = sessions.session_id
  WHERE project.workspace_id = sqlc.arg(workspace_id)
    AND project.owner_id = sqlc.narg(owner_id)
    AND NOT project.deleting
)
SELECT users.id, users.name, users.email, users.image
FROM filter_users
JOIN users ON users.id = filter_users.user_id
ORDER BY users.name, users.email, users.id;

-- name: GatewayListenChatSessions :exec
LISTEN agentz_chat_sessions;

-- name: GatewayListenStreamAuthorization :exec
LISTEN agentz_stream_authorization;

-- name: GatewayGetWorkspaceChatPreference :one
SELECT *
FROM workspace_chat_preferences
WHERE workspace_id = sqlc.arg(workspace_id)
  AND user_id = sqlc.arg(user_id);

-- name: GatewayUpsertWorkspaceChatPreference :one
INSERT INTO workspace_chat_preferences(
  workspace_id,
  user_id,
  agent_name,
  participant_user_ids,
  include_workflow_runs,
  group_by,
  last_agent_name
)
VALUES (
  sqlc.arg(workspace_id),
  sqlc.arg(user_id),
  (SELECT a.agent_name FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
   WHERE w.id = sqlc.arg(workspace_id) AND a.agent_name = sqlc.narg(agent_name) AND a.deleting_at IS NULL
   FOR KEY SHARE OF a),
  sqlc.arg(participant_user_ids),
  sqlc.arg(include_workflow_runs),
  sqlc.arg(group_by),
  (SELECT a.agent_name FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
   WHERE w.id = sqlc.arg(workspace_id) AND a.agent_name = sqlc.narg(last_agent_name) AND a.deleting_at IS NULL
   FOR KEY SHARE OF a)
)
ON CONFLICT (workspace_id, user_id) DO UPDATE SET
  agent_name = EXCLUDED.agent_name,
  participant_user_ids = EXCLUDED.participant_user_ids,
  include_workflow_runs = EXCLUDED.include_workflow_runs,
  group_by = EXCLUDED.group_by,
  last_agent_name = EXCLUDED.last_agent_name,
  updated_at = NOW()
RETURNING *;

-- name: GatewayListAgentsByName :many
SELECT *
FROM agents
WHERE tenant_namespace = $1
  AND deleting_at IS NULL
  AND agent_name = ANY($2::text[])
ORDER BY
  CASE WHEN sqlc.arg(sort_by)::text = 'name'
    AND NOT sqlc.arg(sort_desc)::boolean THEN agent_name END ASC,
  CASE WHEN sqlc.arg(sort_by)::text = 'name'
    AND sqlc.arg(sort_desc)::boolean THEN agent_name END DESC,
  CASE WHEN sqlc.arg(sort_by)::text = 'created_at'
    AND NOT sqlc.arg(sort_desc)::boolean THEN created_at END ASC,
  CASE WHEN sqlc.arg(sort_by)::text = 'created_at'
    AND sqlc.arg(sort_desc)::boolean THEN created_at END DESC,
  CASE WHEN sqlc.arg(sort_desc)::boolean THEN agent_name END DESC,
  agent_name ASC
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: GatewayListTraceSessions :many
-- A conversation's trace includes its subagents, whose spans join the
-- parent's trace under their own session IDs. Pages follow the session's own
-- start, which is the trace's start unless the session is a subagent.
SELECT
  t.trace_id,
  ots.session_id,
  t.agent_name,
  t.root_span_id,
  ots.started_at AS session_started_at,
  t.started_at,
  t.ended_at,
  t.duration_ns,
  t.span_count,
  t.error_count,
  t.tool_count,
  t.model_count,
  t.input_tokens,
  t.output_tokens,
  t.cached_input_tokens,
  t.cached_write_tokens,
  t.cost_usd,
  t.status_code,
  t.updated_at
FROM observer_trace_sessions ots
JOIN observer_traces t ON t.trace_id = ots.trace_id
WHERE ots.tenant_namespace = sqlc.arg(tenant_namespace)
  AND ots.agent_name = sqlc.arg(agent_name)
  AND ots.session_id = sqlc.arg(session_id)
  AND ots.started_at >= sqlc.arg(started_after)
  AND ots.started_at <= sqlc.arg(started_before)
  AND (
    NOT sqlc.arg(cursor_set)::bool
    OR (ots.started_at, ots.trace_id) < (sqlc.arg(cursor_started_at)::timestamptz, sqlc.arg(cursor_trace_id)::bytea)
  )
ORDER BY ots.started_at DESC, ots.trace_id DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayGetMCPGraph :many
WITH range_rows AS (
  SELECT
    inv.agent_name,
    inv.mcp_connection_name,
    inv.tool_name,
    AVG(CAST(inv.duration_ns AS DOUBLE PRECISION) / 1000000.0) AS avg_latency_ms,
    COUNT(*) FILTER (WHERE NOT inv.failed)::BIGINT AS success_count,
    COUNT(*) FILTER (WHERE inv.failed)::BIGINT AS failed_count,
    MAX(inv.start_time)::timestamptz AS last_called_at
  FROM observer_mcp_tool_invocations inv
  WHERE inv.tenant_namespace = sqlc.arg(tenant_namespace)
    AND inv.agent_name = sqlc.arg(agent_name)
    AND (sqlc.arg(session_id)::text = '' OR inv.trace_id IN (
      SELECT ots.trace_id FROM observer_trace_sessions ots
      WHERE ots.tenant_namespace = sqlc.arg(tenant_namespace)
        AND ots.agent_name = sqlc.arg(agent_name)
        AND ots.session_id = sqlc.arg(session_id)
    ))
    AND inv.start_time >= sqlc.arg(start_time_after)
    AND inv.start_time < sqlc.arg(start_time_before)
  GROUP BY
    inv.agent_name,
    inv.mcp_connection_name,
    inv.tool_name
)
SELECT
  range_rows.agent_name,
  range_rows.mcp_connection_name,
  range_rows.tool_name,
  range_rows.avg_latency_ms,
  range_rows.success_count,
  range_rows.failed_count,
  range_rows.last_called_at
FROM range_rows
ORDER BY
  range_rows.mcp_connection_name ASC,
  range_rows.tool_name ASC;

-- name: GatewayListSpans :many
WITH prompt AS (
  SELECT first.id FROM observer_trace_spans first
  WHERE sqlc.arg(include_recording)::bool
    AND first.tenant_namespace = sqlc.arg(tenant_namespace)
    AND first.agent_name = sqlc.arg(agent_name)
    AND first.session_id = sqlc.arg(session_id)
    AND first.trace_id = sqlc.arg(trace_id)
    AND first.span_class = 'llm'
  ORDER BY first.start_time, first.id
  LIMIT 1
)
SELECT
  sp.id,
  sp.agent_name,
  sp.session_id,
  sp.trace_id,
  sp.span_id,
  sp.parent_span_id,
  sp.start_time,
  sp.end_time,
  sp.duration_ns,
  sp.name,
  sp.span_class,
  sp.operation_name,
  sp.kind,
  sp.status_code,
  sp.error_type,
  sp.error_message,
  sp.model,
  sp.tool_name,
  sp.input_tokens,
  sp.output_tokens,
  sp.cached_input_tokens,
  sp.cached_write_tokens,
  sp.cost_usd,
  sp.llm_finish_reason,
  sp.ingested_at,
  sp.installation_id,
  sp.detail_expires_at,
  COALESCE(sp.id = (SELECT id FROM prompt), false)::bool AS records_prompt,
  CASE WHEN sp.id = (SELECT id FROM prompt)
    THEN COALESCE(p.input_messages, 'null'::jsonb)::text
    ELSE 'null' END::text AS input_messages,
  CASE WHEN sqlc.arg(include_recording)::bool
    THEN COALESCE(p.output_messages, 'null'::jsonb)::text
    ELSE 'null' END::text AS output_messages,
  CASE WHEN sqlc.arg(include_recording)::bool
    THEN COALESCE(p.tool_arguments, 'null'::jsonb)::text
    ELSE 'null' END::text AS tool_arguments,
  CASE WHEN sqlc.arg(include_recording)::bool
    THEN COALESCE(p.tool_result, 'null'::jsonb)::text
    ELSE 'null' END::text AS tool_result
FROM observer_trace_spans sp
LEFT JOIN observer_trace_span_payloads p
  ON sqlc.arg(include_recording)::bool
  AND p.trace_id = sp.trace_id
  AND p.span_id = sp.span_id
  AND p.start_time = sp.start_time
WHERE sp.tenant_namespace = sqlc.arg(tenant_namespace)
  AND sp.agent_name = sqlc.arg(agent_name)
  AND sp.trace_id = sqlc.arg(trace_id)
  AND EXISTS (
    SELECT 1 FROM observer_trace_sessions ots
    WHERE ots.trace_id = sqlc.arg(trace_id)
      AND ots.session_id = sqlc.arg(session_id)
      AND ots.tenant_namespace = sqlc.arg(tenant_namespace)
      AND ots.agent_name = sqlc.arg(agent_name)
  )
  -- A recording is the conversation itself; subagents report through its
  -- task tool.
  AND (NOT sqlc.arg(include_recording)::bool OR sp.session_id = sqlc.arg(session_id))
  AND (
    NOT sqlc.arg(cursor_set)::bool
    OR sp.start_time > sqlc.arg(cursor_start_time)
    OR (
      sp.start_time = sqlc.arg(cursor_start_time)
      AND sp.id > sqlc.arg(cursor_id)
    )
  )
ORDER BY sp.start_time ASC, sp.id ASC
LIMIT sqlc.arg(page_size);

-- name: GatewayGetSpanDetail :one
WITH span_row AS (
  SELECT
    id,
    agent_name,
    session_id,
    trace_id,
    span_id,
    parent_span_id,
    start_time,
    end_time,
    duration_ns,
    name,
    span_class,
    operation_name,
    kind,
    status_code,
    error_type,
    error_message,
    model,
    tool_name,
    input_tokens,
    output_tokens,
    cached_input_tokens,
    cached_write_tokens,
    cost_usd,
    llm_finish_reason,
    ingested_at,
    installation_id,
    detail_expires_at
  FROM observer_trace_spans sp
  WHERE sp.tenant_namespace = sqlc.arg(tenant_namespace)
    AND sp.agent_name = sqlc.arg(agent_name)
    AND sp.trace_id = sqlc.arg(trace_id)
    AND sp.span_id = sqlc.arg(span_id)
    AND EXISTS (
      SELECT 1 FROM observer_trace_sessions ots
      WHERE ots.trace_id = sqlc.arg(trace_id)
        AND ots.session_id = sqlc.arg(session_id)
        AND ots.tenant_namespace = sqlc.arg(tenant_namespace)
        AND ots.agent_name = sqlc.arg(agent_name)
    )
  ORDER BY sp.start_time ASC, sp.id ASC
  LIMIT 1
)
SELECT
  s.id,
  s.agent_name,
  s.session_id,
  s.trace_id,
  s.span_id,
  s.parent_span_id,
  s.start_time,
  s.end_time,
  s.duration_ns,
  s.name,
  s.span_class,
  s.operation_name,
  s.kind,
  s.status_code,
  s.error_type,
  s.error_message,
  s.model,
  s.tool_name,
  s.input_tokens,
  s.output_tokens,
  s.cached_input_tokens,
  s.cached_write_tokens,
  s.cost_usd,
  s.llm_finish_reason,
  s.ingested_at,
  s.installation_id,
  s.detail_expires_at,
  COALESCE(p.input_messages, 'null'::jsonb) AS input_messages,
  COALESCE(p.output_messages, 'null'::jsonb) AS output_messages,
  COALESCE(p.tool_arguments, 'null'::jsonb) AS tool_arguments,
  COALESCE(p.tool_result, 'null'::jsonb) AS tool_result
FROM span_row s
LEFT JOIN observer_trace_span_payloads p
  ON p.trace_id = s.trace_id
  AND p.span_id = s.span_id
  AND p.start_time = s.start_time;

-- name: GatewayListObserverGaps :many
SELECT started_at, ended_at, dropped,
  (SUM(dropped) OVER ())::bigint AS total
FROM observer_gaps
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND kind = sqlc.arg(kind)
  AND ended_at >= sqlc.arg(event_time_after)
  AND started_at <= sqlc.arg(event_time_before)
ORDER BY ended_at DESC
LIMIT 5;

-- name: GatewayGetLastObservation :one
SELECT captured_at::timestamptz FROM observer_sources
WHERE installation_id = sqlc.arg(installation_id) AND captured_at IS NOT NULL
ORDER BY captured_at DESC
LIMIT 1;

-- name: GatewayListProcessEvents :many
SELECT
  id,
  agent_name,
  event_time,
  ingested_at,
  process,
  parent_process,
  command_invocation,
  action
FROM observer_process_events
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND event_time >= sqlc.arg(event_time_after)
  AND event_time <= sqlc.arg(event_time_before)
  AND (
    sqlc.arg(action)::text = ''
    OR action = sqlc.arg(action)
  )
  AND (event_time, id)
    < (COALESCE(sqlc.narg(cursor_event_time)::timestamptz, 'infinity'), sqlc.arg(cursor_id)::bigint)
ORDER BY event_time DESC, id DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayListFileEvents :many
SELECT
  id,
  agent_name,
  event_time,
  ingested_at,
  file_path_accessed,
  process,
  command_invocation,
  action
FROM observer_file_events
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND event_time >= sqlc.arg(event_time_after)
  AND event_time <= sqlc.arg(event_time_before)
  AND (
    sqlc.arg(action)::text = ''
    OR action = sqlc.arg(action)
  )
  AND (event_time, id)
    < (COALESCE(sqlc.narg(cursor_event_time)::timestamptz, 'infinity'), sqlc.arg(cursor_id)::bigint)
ORDER BY event_time DESC, id DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayListProcessEventsAggregated :many
SELECT
  agent_name,
  MAX(event_time)::timestamptz AS last_seen,
  process,
  parent_process,
  command_invocation,
  action,
  COUNT(*) AS occurrences
FROM observer_process_events
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND event_time >= sqlc.arg(event_time_after)
  AND event_time <= sqlc.arg(event_time_before)
  AND (
    sqlc.arg(action)::text = ''
    OR action = sqlc.arg(action)
  )
GROUP BY agent_name, process, parent_process, command_invocation, action
HAVING (
  NOT sqlc.arg(cursor_set)::bool
  OR MAX(event_time) < sqlc.arg(cursor_event_time)
)
ORDER BY MAX(event_time) DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayLockOrganization :one
SELECT id, name, slug
FROM organizations
WHERE id = sqlc.arg(organization_id)
FOR UPDATE;

-- name: GatewayFindInstallation :one
SELECT id FROM installations WHERE id = @id AND organization_id = @organization_id AND deleted_at IS NULL;

-- name: GatewaySetClusterPlacement :exec
UPDATE installations SET placement_enabled = @placement_enabled
WHERE id = @id AND organization_id = @organization_id
RETURNING pg_notify('agentz_cluster_health', id::text);

-- name: GatewayBindWorkerWorkspace :execrows
UPDATE workspaces SET worker_uid = @worker_uid
WHERE id = @id AND organization_id = @organization_id AND installation_id = @installation_id
  AND worker_uid IS NULL;

-- name: GatewayCreateWorkspace :exec
INSERT INTO workspaces(
  id,
  organization_id,
  name,
  slug,
  namespace,
  installation_id,
  creation_digest,
  type,
  state,
  provisioning_attempt
)
VALUES (
  sqlc.arg(id),
  sqlc.arg(organization_id),
  sqlc.arg(name),
  sqlc.arg(slug),
  sqlc.arg(namespace),
  sqlc.narg(installation_id),
  sqlc.narg(creation_digest),
  sqlc.arg(type),
  'provisioning',
  1
)
RETURNING CASE WHEN installation_id IS NOT NULL THEN pg_notify('agentz_cluster_health', installation_id::text || '/dependencies') END;

-- name: GatewayGetWorkspace :one
SELECT workspaces.*
FROM workspaces
WHERE id = sqlc.arg(id)
  AND organization_id = sqlc.arg(organization_id);

-- name: GatewayLockActiveWorkspace :one
SELECT id
FROM workspaces
WHERE id = sqlc.arg(id)
  AND organization_id = sqlc.arg(organization_id)
  AND deleted_at IS NULL
FOR UPDATE;

-- name: GatewayListWorkspaceInheritedResources :many
SELECT resource, resource_name
FROM workspace_inherited_resources
WHERE workspace_id = sqlc.arg(workspace_id)
  AND organization_id = sqlc.arg(organization_id)
  AND selected
ORDER BY resource, resource_name;

-- name: GatewayInsertWorkspaceInheritedResources :execrows
INSERT INTO workspace_inherited_resources(
  workspace_id,
  organization_id,
  resource,
  resource_name,
  applied
)
SELECT
  sqlc.arg(workspace_id),
  sqlc.arg(organization_id),
  sqlc.arg(resource),
  selected.resource_name,
  sqlc.arg(applied)
FROM unnest(sqlc.arg(resource_names)::text[]) AS selected(resource_name)
ON CONFLICT DO NOTHING;

-- name: GatewayDeleteWorkspaceInheritedResources :execrows
DELETE FROM workspace_inherited_resources
WHERE workspace_id = sqlc.arg(workspace_id)
  AND organization_id = sqlc.arg(organization_id)
  AND resource = sqlc.arg(resource);

-- name: GatewayListPendingInheritance :many
SELECT resource, resource_name, selected
FROM workspace_inherited_resources
WHERE workspace_id = sqlc.arg(workspace_id)
  AND organization_id = sqlc.arg(organization_id)
  AND selected <> applied
ORDER BY resource, resource_name;

-- name: GatewayNextInheritanceRevision :one
UPDATE workspaces
SET inheritance_revision = inheritance_revision + 1
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id) AND deleted_at IS NULL
RETURNING inheritance_revision;

-- name: GatewayStageInheritance :execrows
-- A row stays while the cluster may still use the resource. Counts the resources
-- the new selection drops.
WITH added AS (
  INSERT INTO workspace_inherited_resources(workspace_id, organization_id, resource, resource_name, applied)
  SELECT sqlc.arg(workspace_id), sqlc.arg(organization_id), sqlc.arg(resource), wanted.resource_name, false
  FROM unnest(sqlc.arg(resource_names)::text[]) AS wanted(resource_name)
  ON CONFLICT DO NOTHING
)
UPDATE workspace_inherited_resources AS inherited SET selected = false
WHERE inherited.workspace_id = sqlc.arg(workspace_id)
  AND inherited.organization_id = sqlc.arg(organization_id)
  AND inherited.resource = sqlc.arg(resource)
  AND inherited.resource_name <> ALL(sqlc.arg(resource_names)::text[]);

-- name: GatewaySettleInheritance :execrows
-- Make both flags agree with the cluster's answer, unless a later change replaced it.
WITH settled AS (
  SELECT inherited.workspace_id, inherited.resource, inherited.resource_name,
    CASE WHEN sqlc.arg(accepted)::boolean THEN inherited.selected ELSE inherited.applied END AS kept
  FROM workspace_inherited_resources AS inherited
  JOIN workspaces ON workspaces.id = inherited.workspace_id
    AND workspaces.organization_id = inherited.organization_id
  WHERE inherited.workspace_id = sqlc.arg(workspace_id)
    AND inherited.organization_id = sqlc.arg(organization_id)
    AND inherited.selected <> inherited.applied
    AND workspaces.inheritance_revision = sqlc.arg(revision)
), removed AS (
  DELETE FROM workspace_inherited_resources AS inherited USING settled
  WHERE NOT settled.kept
    AND inherited.workspace_id = settled.workspace_id
    AND inherited.resource = settled.resource
    AND inherited.resource_name = settled.resource_name
  RETURNING 1
), kept AS (
  UPDATE workspace_inherited_resources AS inherited SET selected = true, applied = true
  FROM settled
  WHERE settled.kept
    AND inherited.workspace_id = settled.workspace_id
    AND inherited.resource = settled.resource
    AND inherited.resource_name = settled.resource_name
  RETURNING 1
)
SELECT 1 FROM removed UNION ALL SELECT 1 FROM kept;

-- name: GatewayPendingOrganizationDeletes :many
SELECT name FROM configuration_changes
WHERE organization_id = sqlc.arg(organization_id)
  AND installation_id = sqlc.arg(installation_id)
  AND workspace_id = ''
  AND kind = sqlc.arg(kind)
  AND name = ANY(sqlc.arg(names)::text[])
  AND action = 'delete'
  AND outcome = 'pending'
ORDER BY name;

-- name: GatewayPendingConsumer :one
SELECT EXISTS (
  SELECT FROM configuration_changes
  WHERE organization_id = sqlc.arg(organization_id)
    AND installation_id = sqlc.arg(installation_id)
    AND workspace_id = sqlc.arg(workspace_id)
    AND kind = ANY(sqlc.arg(kinds)::text[])
    AND action <> 'delete'
    AND outcome = 'pending'
);

-- name: GatewayListWorkspacesSelectingOrganizationResource :many
-- A workspace retains its references until its target confirms removal.
SELECT workspaces.*
FROM workspace_inherited_resources
JOIN workspaces
  ON workspaces.id = workspace_inherited_resources.workspace_id
  AND workspaces.organization_id = workspace_inherited_resources.organization_id
WHERE workspace_inherited_resources.organization_id = sqlc.arg(organization_id)
  AND workspace_inherited_resources.resource = sqlc.arg(resource)
  AND workspace_inherited_resources.resource_name = sqlc.arg(resource_name)
  AND workspaces.installation_id IS NOT DISTINCT FROM sqlc.narg(installation_id)::uuid
ORDER BY workspaces.name, workspaces.id;

-- name: GatewayListProvisioningWorkspaces :many
SELECT workspaces.*
FROM workspaces
WHERE state = 'provisioning'
  AND installation_id IS NULL
  AND deleted_at IS NULL
ORDER BY created_at, id;

-- name: GatewayListAccessibleWorkspaces :many
WITH actor_roles AS (
  SELECT DISTINCT role_scopes.*
  FROM member_role_assignments
  JOIN role_scopes
    ON role_scopes.role_id = member_role_assignments.role_id
    AND role_scopes.organization_id = member_role_assignments.organization_id
  JOIN members
    ON members.id = member_role_assignments.member_id
    AND members.organization_id = member_role_assignments.organization_id
  WHERE member_role_assignments.user_id = sqlc.arg(user_id)
    AND member_role_assignments.organization_id = sqlc.arg(organization_id)
    AND members.user_id = sqlc.arg(user_id)
    AND members.organization_id = sqlc.arg(organization_id)
    AND members.disabled_at IS NULL
)
SELECT
  sqlc.embed(workspaces),
  COALESCE(installations.name, 'Hosted')::text AS placement,
  (
    SELECT COUNT(DISTINCT workspace_admins.member_id)
    FROM member_role_assignments AS workspace_admins
    JOIN members AS workspace_admin_members
      ON workspace_admin_members.id = workspace_admins.member_id
      AND workspace_admin_members.organization_id = workspace_admins.organization_id
      AND workspace_admin_members.disabled_at IS NULL
    WHERE workspace_admins.organization_id = workspaces.organization_id
      -- A scalar role ID reaches each arm of the assignment view as an index condition.
      AND workspace_admins.role_id = (
        SELECT workspace_admin_role.role_id
        FROM role_scopes AS workspace_admin_role
        WHERE workspace_admin_role.organization_id = workspaces.organization_id
          AND workspace_admin_role.workspace_id = workspaces.id
          AND workspace_admin_role.system_role = 'workspace_admin'
          AND workspace_admin_role.immutable
      )
  ) AS workspace_admin_count,
  EXISTS (
    SELECT 1
    FROM actor_roles
    WHERE actor_roles.immutable
      AND (
        (
          actor_roles.system_role = 'superadmin'
          AND actor_roles.workspace_id IS NULL
        ) OR (
          actor_roles.system_role = 'workspace_admin'
          AND actor_roles.workspace_id = workspaces.id
        )
      )
  ) AS can_administer
FROM workspaces
LEFT JOIN installations ON installations.id = workspaces.installation_id
  AND installations.organization_id = workspaces.organization_id
WHERE workspaces.organization_id = sqlc.arg(organization_id)
  AND (sqlc.narg(selected_id)::text IS NULL OR workspaces.id = sqlc.narg(selected_id))
  AND workspaces.deleted_at IS NULL
  AND EXISTS (
    SELECT 1
    FROM actor_roles
    WHERE (
        actor_roles.immutable
        AND actor_roles.system_role = 'superadmin'
        AND actor_roles.workspace_id IS NULL
      ) OR (
        actor_roles.immutable
        AND actor_roles.system_role = 'workspace_admin'
        AND actor_roles.workspace_id = workspaces.id
      ) OR EXISTS (
        SELECT 1
        FROM permission_grants
        WHERE permission_grants.role_id = actor_roles.role_id
          AND permission_grants.organization_id = actor_roles.organization_id
          AND permission_grants.workspace_id = workspaces.id
      )
  )
  AND (workspaces.name, workspaces.id) > (sqlc.arg(cursor_name)::text, sqlc.arg(cursor_id)::text)
ORDER BY workspaces.name, workspaces.id
LIMIT sqlc.arg(page_size);

-- name: GatewayRetryWorkspaceProvisioning :execrows
UPDATE workspaces
SET
  state = 'provisioning',
  provisioning_attempt = provisioning_attempt + 1,
  failure_reason = NULL,
  updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND organization_id = sqlc.arg(organization_id)
  AND state = 'failed'
  AND deleted_at IS NULL;

-- name: GatewayTransitionWorkspaceProvisioning :execrows
UPDATE workspaces
SET
  state = sqlc.arg(state),
  failure_reason = CASE
    WHEN sqlc.arg(state)::workspace_state = 'failed'
    THEN sqlc.narg(failure_reason)
    ELSE NULL
  END,
  updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND organization_id = sqlc.arg(organization_id)
  AND provisioning_attempt = sqlc.arg(provisioning_attempt)
  AND (
    state = 'provisioning'
    OR (state = 'ready' AND sqlc.arg(state)::workspace_state = 'failed')
  )
  AND (
    sqlc.arg(state)::workspace_state = 'ready'
    OR (
      sqlc.arg(state)::workspace_state = 'failed'
      AND NULLIF(BTRIM(sqlc.narg(failure_reason)::text), '') IS NOT NULL
    )
  )
  AND deleted_at IS NULL;

-- name: GatewayResolveWorkspaceSlug :one
WITH actor_roles AS (
  SELECT DISTINCT role_scopes.*
  FROM member_role_assignments
  JOIN role_scopes
    ON role_scopes.role_id = member_role_assignments.role_id
    AND role_scopes.organization_id = member_role_assignments.organization_id
  JOIN members
    ON members.id = member_role_assignments.member_id
    AND members.organization_id = member_role_assignments.organization_id
  WHERE members.user_id = sqlc.arg(user_id)
    AND members.organization_id = sqlc.arg(organization_id)
    AND members.disabled_at IS NULL
)
SELECT
  sqlc.embed(workspaces)
FROM workspaces
WHERE workspaces.organization_id = sqlc.arg(organization_id)
  AND workspaces.slug = sqlc.arg(slug)
  AND workspaces.deleted_at IS NULL
  AND EXISTS (
    SELECT 1
    FROM actor_roles
    WHERE (
        (
          actor_roles.immutable
          AND actor_roles.system_role = 'superadmin'
          AND actor_roles.workspace_id IS NULL
        ) OR (
          actor_roles.immutable
          AND actor_roles.system_role = 'workspace_admin'
          AND actor_roles.workspace_id = workspaces.id
        ) OR EXISTS (
          SELECT 1
          FROM permission_grants
          WHERE permission_grants.role_id = actor_roles.role_id
            AND permission_grants.organization_id = actor_roles.organization_id
            AND permission_grants.workspace_id = workspaces.id
        )
      )
  );

-- name: GatewayCreateWorkspaceAdminRole :one
WITH organization_role AS (
  INSERT INTO organization_roles(id, organization_id, role, permission)
  SELECT
    'workspace_admin:' || workspaces.id,
    workspaces.organization_id,
    'workspace_admin:' || workspaces.id,
    '{}'
  FROM workspaces
  WHERE workspaces.id = sqlc.arg(workspace_id)
    AND workspaces.organization_id = sqlc.arg(organization_id)
    AND workspaces.deleted_at IS NULL
  RETURNING id, organization_id
)
INSERT INTO role_scopes(
  role_id,
  organization_id,
  workspace_id,
  display_name,
  system_role,
  immutable
)
SELECT
  organization_role.id,
  organization_role.organization_id,
  workspaces.id,
  'Workspace Admin',
  'workspace_admin',
  TRUE
FROM organization_role
JOIN workspaces
  ON workspaces.id = sqlc.arg(workspace_id)
  AND workspaces.organization_id = organization_role.organization_id
  AND workspaces.deleted_at IS NULL
RETURNING
  role_id,
  organization_id,
  workspace_id,
  display_name,
  system_role,
  immutable,
  created_at,
  updated_at;

-- name: GatewayListUsersByID :many
SELECT id, name, email, image
FROM users
WHERE id = ANY(sqlc.arg(user_ids)::text[]);

-- name: GatewayListWorkspaceAdminCandidates :many
SELECT
  members.id AS member_id,
  members.user_id,
  users.name,
  users.email,
  users.image
FROM members
JOIN users ON users.id = members.user_id
WHERE members.organization_id = sqlc.arg(organization_id)
  AND members.disabled_at IS NULL
  AND EXISTS (
    SELECT 1
    FROM members AS actor
    JOIN member_role_assignments AS actor_roles
      ON actor_roles.member_id = actor.id
      AND actor_roles.organization_id = actor.organization_id
    JOIN role_scopes AS actor_role_scopes
      ON actor_role_scopes.role_id = actor_roles.role_id
      AND actor_role_scopes.organization_id = actor_roles.organization_id
    WHERE actor.user_id = sqlc.arg(actor_user_id)
      AND actor.organization_id = members.organization_id
      AND actor.disabled_at IS NULL
      AND actor_role_scopes.workspace_id IS NULL
      AND actor_role_scopes.system_role = 'superadmin'
      AND actor_role_scopes.immutable
  )
  AND NOT EXISTS (
    SELECT 1
    FROM member_role_assignments
    JOIN role_scopes
      ON role_scopes.role_id = member_role_assignments.role_id
      AND role_scopes.organization_id = member_role_assignments.organization_id
    WHERE member_role_assignments.member_id = members.id
      AND member_role_assignments.organization_id = members.organization_id
      AND role_scopes.workspace_id IS NULL
      AND role_scopes.system_role = 'superadmin'
      AND role_scopes.immutable
  )
ORDER BY users.name, users.email, members.id;

-- name: GatewayAssignWorkspaceAdmins :execrows
INSERT INTO member_roles(member_id, role_id, organization_id)
SELECT members.id, role_scopes.role_id, members.organization_id
FROM members
JOIN role_scopes
  ON role_scopes.role_id = sqlc.arg(role_id)
  AND role_scopes.organization_id = members.organization_id
WHERE members.id = ANY(sqlc.arg(member_ids)::text[])
  AND members.organization_id = sqlc.arg(organization_id)
  AND members.disabled_at IS NULL
  AND role_scopes.workspace_id = sqlc.arg(workspace_id)
  AND role_scopes.system_role = 'workspace_admin'
  AND role_scopes.immutable
  AND NOT EXISTS (
    SELECT 1
    FROM member_role_assignments AS superadmin_roles
    JOIN role_scopes AS superadmin_role_scopes
      ON superadmin_role_scopes.role_id = superadmin_roles.role_id
      AND superadmin_role_scopes.organization_id = superadmin_roles.organization_id
    WHERE superadmin_roles.member_id = members.id
      AND superadmin_roles.organization_id = members.organization_id
      AND superadmin_role_scopes.workspace_id IS NULL
      AND superadmin_role_scopes.system_role = 'superadmin'
      AND superadmin_role_scopes.immutable
  )
ON CONFLICT DO NOTHING;

-- name: GatewayProjectMemberRoleTransports :execrows
UPDATE members
SET role = COALESCE((
  SELECT string_agg(
    DISTINCT organization_roles.role,
    ',' ORDER BY organization_roles.role
  )
  FROM member_role_assignments
  JOIN organization_roles
    ON organization_roles.id = member_role_assignments.role_id
    AND organization_roles.organization_id = member_role_assignments.organization_id
  WHERE member_role_assignments.member_id = members.id
    AND member_role_assignments.organization_id = members.organization_id
), 'member')
WHERE members.id = ANY(sqlc.arg(member_ids)::text[])
  AND members.organization_id = sqlc.arg(organization_id);

-- name: GatewayGetAPIKeyScopeByKey :one
SELECT
  api_key_scopes.api_key_id,
  api_key_scopes.organization_id,
  api_key_scopes.workspace_id,
  api_key_scopes.creator_user_id,
  users.name AS creator_user_name,
  organizations.slug AS organization_slug,
  workspaces.slug AS workspace_slug,
  api_key_scopes.revoked_at,
  api_key_scopes.revoked_reason,
  api_key_scopes.created_at
FROM api_key_scopes
JOIN users ON users.id = api_key_scopes.creator_user_id
JOIN organizations ON organizations.id = api_key_scopes.organization_id
JOIN apikeys ON apikeys.id = api_key_scopes.api_key_id
  AND apikeys.reference_id = api_key_scopes.organization_id
JOIN workspaces ON workspaces.id = api_key_scopes.workspace_id
  AND workspaces.organization_id = api_key_scopes.organization_id
  AND workspaces.deleted_at IS NULL
WHERE api_key_scopes.api_key_id = sqlc.arg(api_key_id)
  AND api_key_scopes.organization_id = sqlc.arg(organization_id);

-- name: GatewayListAPIKeyTargets :many
SELECT target_type, agent_name, workflow_name, created_at
FROM api_key_targets
WHERE api_key_id = sqlc.arg(api_key_id)
ORDER BY target_type, agent_name, workflow_name;

-- name: GatewayRevokeScopedAPIKey :execrows
WITH revoked AS (
  UPDATE api_key_scopes
  SET revoked_at = sqlc.arg(revoked_at),
    revoked_reason = sqlc.arg(revoked_reason)
  WHERE api_key_scopes.api_key_id = sqlc.arg(api_key_id)
    AND api_key_scopes.organization_id = sqlc.arg(organization_id)
    AND api_key_scopes.workspace_id = sqlc.arg(workspace_id)
    AND api_key_scopes.revoked_at IS NULL
  RETURNING
    api_key_scopes.api_key_id,
    api_key_scopes.organization_id,
    api_key_scopes.workspace_id
), disabled AS (
  UPDATE apikeys
  SET enabled = false,
    updated_at = sqlc.arg(updated_at)
  FROM revoked
  WHERE apikeys.id = revoked.api_key_id
    AND apikeys.reference_id = revoked.organization_id
  RETURNING apikeys.id
)
INSERT INTO event_trail_events(
  id,
  organization_id,
  workspace_id,
  actor_type,
  target_type,
  target_id,
  category,
  action,
  result,
  after
)
SELECT
  sqlc.arg(event_trail_id),
  revoked.organization_id,
  revoked.workspace_id,
  'system',
  'api_key',
  revoked.api_key_id,
  'api_key',
  'api_key.revoke',
  'succeeded',
  jsonb_build_array(jsonb_build_object('field', 'state', 'value', 'revoked'))
FROM revoked
JOIN disabled ON disabled.id = revoked.api_key_id;

-- name: GatewayCreateAgentOwner :one
INSERT INTO agent_owners(
  organization_id,
  workspace_id,
  agent_name,
  creator_user_id,
  owner_user_id
)
SELECT
  workspaces.organization_id,
  workspaces.id,
  sqlc.arg(agent_name),
  creator.user_id,
  owner_member.user_id
FROM workspaces
JOIN members AS creator
  ON creator.organization_id = workspaces.organization_id
  AND creator.user_id = sqlc.arg(creator_user_id)
  AND creator.disabled_at IS NULL
JOIN members AS owner_member
  ON owner_member.organization_id = workspaces.organization_id
  AND owner_member.user_id = sqlc.arg(owner_user_id)
  AND owner_member.disabled_at IS NULL
WHERE workspaces.id = sqlc.arg(workspace_id)
  AND workspaces.organization_id = sqlc.arg(organization_id)
  AND workspaces.deleted_at IS NULL
RETURNING
  agent_owners.organization_id,
  agent_owners.workspace_id,
  agent_owners.agent_name,
  agent_owners.creator_user_id,
  agent_owners.owner_user_id,
  agent_owners.created_at,
  agent_owners.updated_at;

-- name: GatewayGetAgentOwner :one
SELECT
  organization_id,
  workspace_id,
  agent_name,
  creator_user_id,
  owner_user_id,
  created_at,
  updated_at
FROM agent_owners
WHERE agent_owners.organization_id = sqlc.arg(organization_id)
  AND agent_owners.workspace_id = sqlc.arg(workspace_id)
  AND agent_owners.agent_name = sqlc.arg(agent_name)
  AND EXISTS (
    SELECT FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
    WHERE w.id = agent_owners.workspace_id AND a.agent_name = agent_owners.agent_name AND a.deleting_at IS NULL
  );

-- name: GatewayLockAgentOwner :one
SELECT
  organization_id,
  workspace_id,
  agent_name,
  creator_user_id,
  owner_user_id,
  created_at,
  updated_at
FROM agent_owners
WHERE agent_owners.organization_id = sqlc.arg(organization_id)
  AND agent_owners.workspace_id = sqlc.arg(workspace_id)
  AND agent_owners.agent_name = sqlc.arg(agent_name)
  AND EXISTS (
    SELECT FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
    WHERE w.id = agent_owners.workspace_id AND a.agent_name = agent_owners.agent_name AND a.deleting_at IS NULL
    FOR KEY SHARE OF a
  )
FOR UPDATE;

-- name: GatewayDeleteAgentOwner :exec
DELETE FROM agent_owners
WHERE organization_id = sqlc.arg(organization_id)
  AND workspace_id = sqlc.arg(workspace_id)
  AND agent_name = sqlc.arg(agent_name);

-- name: GatewayListAgentRelationships :many
SELECT
  agent_owners.agent_name,
  agent_owners.owner_user_id,
  agent_share_grants.capability
FROM agent_owners
JOIN workspaces w ON w.id = agent_owners.workspace_id AND w.organization_id = agent_owners.organization_id
JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = agent_owners.agent_name
  AND (a.deleting_at IS NULL OR @include_deleting::boolean)
LEFT JOIN agent_shares
  ON agent_shares.organization_id = agent_owners.organization_id
  AND agent_shares.workspace_id = agent_owners.workspace_id
  AND agent_shares.agent_name = agent_owners.agent_name
  AND (
    agent_shares.target_user_id = sqlc.arg(user_id)
    OR EXISTS (
      SELECT 1
      FROM team_members
      JOIN teams
        ON teams.id = team_members.team_id
        AND teams.organization_id = agent_shares.organization_id
      WHERE team_members.team_id = agent_shares.target_team_id
        AND team_members.user_id = sqlc.arg(user_id)
    )
  )
LEFT JOIN agent_share_grants ON agent_share_grants.share_id = agent_shares.id
WHERE agent_owners.organization_id = sqlc.arg(organization_id)
  AND agent_owners.workspace_id = sqlc.arg(workspace_id)
  AND (
    sqlc.narg(agent_name)::text IS NULL
    OR agent_owners.agent_name = sqlc.narg(agent_name)
  )
ORDER BY agent_owners.agent_name, agent_share_grants.capability;

-- name: GatewayTransferAgentOwner :one
UPDATE agent_owners
SET
  owner_user_id = members.user_id,
  updated_at = sqlc.arg(updated_at)
FROM members, workspaces
WHERE workspace_id = sqlc.arg(workspace_id)
  AND agent_name = sqlc.arg(agent_name)
  AND agent_owners.organization_id = sqlc.arg(organization_id)
  AND workspaces.id = agent_owners.workspace_id
  AND workspaces.organization_id = agent_owners.organization_id
  AND workspaces.deleted_at IS NULL
  AND members.organization_id = agent_owners.organization_id
  AND members.user_id = sqlc.arg(owner_user_id)
  AND members.disabled_at IS NULL
RETURNING
  agent_owners.organization_id,
  agent_owners.workspace_id,
  agent_owners.agent_name,
  agent_owners.creator_user_id,
  agent_owners.owner_user_id,
  agent_owners.created_at,
  agent_owners.updated_at;

-- name: GatewayCreateAgentShare :one
INSERT INTO agent_shares(
  id,
  organization_id,
  workspace_id,
  agent_name,
  target_user_id,
  target_team_id,
  created_by
)
SELECT
  sqlc.arg(id),
  agent_owners.organization_id,
  agent_owners.workspace_id,
  agent_owners.agent_name,
  target_member.user_id,
  target_team.id,
  creator.user_id
FROM agent_owners
JOIN workspaces
  ON workspaces.id = agent_owners.workspace_id
  AND workspaces.organization_id = agent_owners.organization_id
  AND workspaces.deleted_at IS NULL
JOIN members AS creator
  ON creator.organization_id = agent_owners.organization_id
  AND creator.user_id = sqlc.arg(created_by)
  AND creator.disabled_at IS NULL
LEFT JOIN members AS target_member
  ON target_member.organization_id = agent_owners.organization_id
  AND target_member.user_id = sqlc.narg(target_user_id)
  AND target_member.disabled_at IS NULL
LEFT JOIN teams AS target_team
  ON target_team.organization_id = agent_owners.organization_id
  AND target_team.id = sqlc.narg(target_team_id)
WHERE agent_owners.organization_id = sqlc.arg(organization_id)
  AND agent_owners.workspace_id = sqlc.arg(workspace_id)
  AND agent_owners.agent_name = sqlc.arg(agent_name)
  AND num_nonnulls(target_member.user_id, target_team.id) = 1
RETURNING
  id,
  organization_id,
  workspace_id,
  agent_name,
  target_user_id,
  target_team_id,
  created_by,
  created_at;

-- name: GatewayListAgentShares :many
SELECT
  id,
  organization_id,
  workspace_id,
  agent_name,
  target_user_id,
  target_team_id,
  created_by,
  created_at
FROM agent_shares
WHERE organization_id = sqlc.arg(organization_id)
  AND workspace_id = sqlc.arg(workspace_id)
  AND agent_name = sqlc.arg(agent_name)
  AND (sqlc.arg(manage_all)::bool OR created_by = sqlc.arg(user_id))
  AND (created_at, id)
    < (COALESCE(sqlc.narg(cursor_created_at)::timestamptz, 'infinity'), sqlc.arg(cursor_id)::text)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayGetAgentShare :one
SELECT
  id,
  organization_id,
  workspace_id,
  agent_name,
  target_user_id,
  target_team_id,
  created_by,
  created_at
FROM agent_shares
WHERE organization_id = sqlc.arg(organization_id)
  AND workspace_id = sqlc.arg(workspace_id)
  AND agent_name = sqlc.arg(agent_name)
  AND id = sqlc.arg(id);

-- name: GatewayLockAgentShares :many
SELECT
  id,
  organization_id,
  workspace_id,
  agent_name,
  target_user_id,
  target_team_id,
  created_by,
  created_at
FROM agent_shares
WHERE organization_id = sqlc.arg(organization_id)
  AND workspace_id = sqlc.arg(workspace_id)
  AND agent_name = sqlc.arg(agent_name)
ORDER BY target_user_id NULLS LAST, target_team_id NULLS LAST, id
FOR UPDATE;

-- name: GatewayTeamExists :one
SELECT EXISTS(
  SELECT 1
  FROM teams
  WHERE id = sqlc.arg(team_id)
    AND organization_id = sqlc.arg(organization_id)
);

-- name: GatewayListTeamAgentShareCapabilities :many
SELECT DISTINCT permission_grants.action
FROM teams
JOIN team_roles
  ON team_roles.team_id = teams.id
  AND team_roles.organization_id = teams.organization_id
JOIN role_scopes
  ON role_scopes.role_id = team_roles.role_id
  AND role_scopes.organization_id = team_roles.organization_id
JOIN permission_grants
  ON permission_grants.role_id = role_scopes.role_id
  AND permission_grants.organization_id = role_scopes.organization_id
  AND (
    role_scopes.workspace_id IS NULL
    OR permission_grants.workspace_id IS NOT DISTINCT FROM role_scopes.workspace_id
  )
WHERE teams.id = sqlc.arg(team_id)
  AND teams.organization_id = sqlc.arg(organization_id)
  AND permission_grants.workspace_id = sqlc.arg(workspace_id)
  AND permission_grants.resource = 'agent'
  AND permission_grants.action IN (
    'share_non_authored',
    'use_shared',
    'read_shared_secret',
    'write_shared_secret',
    'delete_shared_secret'
  )
ORDER BY permission_grants.action;

-- name: GatewayListAgentAccessTargets :many
WITH assigned_roles AS (
  SELECT DISTINCT members.user_id, member_role_assignments.role_id
  FROM member_role_assignments
  JOIN members
    ON members.id = member_role_assignments.member_id
    AND members.organization_id = member_role_assignments.organization_id
  WHERE members.organization_id = sqlc.arg(organization_id)
    AND members.disabled_at IS NULL
), user_targets AS (
  SELECT DISTINCT
    'user'::text AS kind,
    users.id,
    users.name AS label,
    users.email,
    users.image,
    EXISTS (
      SELECT 1
      FROM member_role_assignments AS administrator_roles
      JOIN role_scopes AS administrator_scopes
        ON administrator_scopes.role_id = administrator_roles.role_id
        AND administrator_scopes.organization_id = administrator_roles.organization_id
      WHERE administrator_roles.member_id = members.id
        AND administrator_roles.organization_id = members.organization_id
        AND administrator_scopes.immutable
        AND (
          (
            administrator_scopes.system_role = 'superadmin'
            AND administrator_scopes.workspace_id IS NULL
          ) OR (
            administrator_scopes.system_role = 'workspace_admin'
            AND administrator_scopes.workspace_id = sqlc.arg(workspace_id)
          )
        )
    ) AS administrator,
    permission_grants.action
  FROM members
  JOIN users ON users.id = members.user_id
  LEFT JOIN assigned_roles ON assigned_roles.user_id = members.user_id
  LEFT JOIN role_scopes
    ON role_scopes.role_id = assigned_roles.role_id
    AND role_scopes.organization_id = members.organization_id
  LEFT JOIN permission_grants
    ON permission_grants.role_id = role_scopes.role_id
    AND permission_grants.organization_id = role_scopes.organization_id
    AND permission_grants.workspace_id = sqlc.arg(workspace_id)
    AND permission_grants.resource = 'agent'
    AND (
      role_scopes.workspace_id IS NULL
      OR permission_grants.workspace_id IS NOT DISTINCT FROM role_scopes.workspace_id
    )
  WHERE members.organization_id = sqlc.arg(organization_id)
    AND members.disabled_at IS NULL
), team_targets AS (
  SELECT DISTINCT
    'team'::text AS kind,
    teams.id,
    teams.name AS label,
    ''::text AS email,
    NULL::text AS image,
    EXISTS (
      SELECT 1
      FROM team_roles AS administrator_roles
      JOIN role_scopes AS administrator_scopes
        ON administrator_scopes.role_id = administrator_roles.role_id
        AND administrator_scopes.organization_id = administrator_roles.organization_id
      WHERE administrator_roles.team_id = teams.id
        AND administrator_roles.organization_id = teams.organization_id
        AND administrator_scopes.immutable
        AND (
          (
            administrator_scopes.system_role = 'superadmin'
            AND administrator_scopes.workspace_id IS NULL
          ) OR (
            administrator_scopes.system_role = 'workspace_admin'
            AND administrator_scopes.workspace_id = sqlc.arg(workspace_id)
          )
        )
    ) AS administrator,
    permission_grants.action
  FROM teams
  LEFT JOIN team_roles
    ON team_roles.team_id = teams.id
    AND team_roles.organization_id = teams.organization_id
  LEFT JOIN role_scopes
    ON role_scopes.role_id = team_roles.role_id
    AND role_scopes.organization_id = team_roles.organization_id
  LEFT JOIN permission_grants
    ON permission_grants.role_id = role_scopes.role_id
    AND permission_grants.organization_id = role_scopes.organization_id
    AND permission_grants.workspace_id = sqlc.arg(workspace_id)
    AND permission_grants.resource = 'agent'
    AND (
      role_scopes.workspace_id IS NULL
      OR permission_grants.workspace_id IS NOT DISTINCT FROM role_scopes.workspace_id
    )
  WHERE teams.organization_id = sqlc.arg(organization_id)
)
SELECT * FROM user_targets
UNION ALL
SELECT * FROM team_targets
ORDER BY kind, label, email, id, action;

-- name: GatewayLockTeam :one
SELECT id
FROM teams
WHERE id = sqlc.arg(team_id)
  AND organization_id = sqlc.arg(organization_id)
FOR SHARE;

-- name: GatewayDeleteAgentShare :execrows
DELETE FROM agent_shares
WHERE id = sqlc.arg(id)
  AND organization_id = sqlc.arg(organization_id)
  AND workspace_id = sqlc.arg(workspace_id);

-- name: GatewayAddAgentShareGrant :execrows
INSERT INTO agent_share_grants(share_id, capability)
SELECT agent_shares.id, sqlc.arg(capability)
FROM agent_shares
JOIN workspaces
  ON workspaces.id = agent_shares.workspace_id
  AND workspaces.organization_id = agent_shares.organization_id
  AND workspaces.deleted_at IS NULL
WHERE agent_shares.id = sqlc.arg(share_id)
  AND agent_shares.organization_id = sqlc.arg(organization_id)
  AND agent_shares.workspace_id = sqlc.arg(workspace_id)
ON CONFLICT DO NOTHING;

-- name: GatewayListAgentShareGrants :many
SELECT agent_share_grants.share_id, agent_share_grants.capability
FROM agent_share_grants
JOIN agent_shares ON agent_shares.id = agent_share_grants.share_id
WHERE agent_share_grants.share_id = ANY(sqlc.arg(share_ids)::text[])
  AND agent_shares.organization_id = sqlc.arg(organization_id)
  AND agent_shares.workspace_id = sqlc.arg(workspace_id)
ORDER BY agent_share_grants.capability;

-- name: GatewayGetCleanupRequest :one
SELECT operation, target_id, created_at, completed_at, coalesce(payload->>'actor_id', 'system')::text AS actor_id
FROM cleanup_requests
WHERE id = @id AND organization_id = @organization_id AND job_id = @job_id::bigint
  AND payload->>'operation' = operation::text
  AND (operation <> 'workspace_delete' OR payload->>'workspace_id' = target_id);

-- name: GatewayListCleanupTargets :many
WITH request AS (
  SELECT * FROM cleanup_requests c
  WHERE c.id = @id AND c.organization_id = @organization_id AND c.job_id = @job_id::bigint
), targets AS (
  SELECT a.tenant_namespace, a.agent_name, a.deletion_job_id
  FROM request r
  JOIN workspaces w ON w.id = r.target_id AND w.organization_id = r.organization_id
  JOIN agents a ON a.tenant_namespace = w.namespace
  WHERE r.operation = 'workspace_delete' AND w.deleted_at IS NOT NULL

  UNION ALL

  SELECT a.tenant_namespace, a.agent_name, a.deletion_job_id
  FROM request r
  CROSS JOIN LATERAL jsonb_to_recordset(r.payload->'owned_agents') AS owned(workspace_id text, agent_name text)
  JOIN workspaces w ON w.id = owned.workspace_id AND w.organization_id = r.organization_id
  JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = owned.agent_name
  WHERE r.operation <> 'workspace_delete' AND a.created_at <= r.created_at
    AND NOT EXISTS (
      SELECT FROM installation_removals gone
      WHERE gone.installation_id = w.installation_id AND gone.abandoned_at IS NOT NULL
    )
    AND NOT EXISTS (
      SELECT 1 FROM agent_owners o
      WHERE o.organization_id = w.organization_id AND o.workspace_id = w.id AND o.agent_name = a.agent_name
    )
)
SELECT tenant_namespace, agent_name, deletion_job_id
FROM targets
ORDER BY deletion_job_id NULLS FIRST
LIMIT 100;

-- name: GatewayCompleteCleanupRequest :one
WITH completed AS (
  UPDATE cleanup_requests SET completed_at = now()
  WHERE cleanup_requests.id = @id AND cleanup_requests.organization_id = @organization_id AND job_id = @job_id::bigint
    AND completed_at IS NULL
  RETURNING id, workspace_id
)
SELECT completed.id FROM completed
LEFT JOIN workspaces w ON w.id = completed.workspace_id
LEFT JOIN LATERAL (SELECT pg_notify('agentz_cluster_health', w.installation_id::text || '/dependencies')
                   WHERE w.installation_id IS NOT NULL) AS notified ON true;

-- name: GatewayIsActiveSuperadmin :one
SELECT EXISTS(
  SELECT 1
  FROM member_role_assignments
  JOIN members
    ON members.id = member_role_assignments.member_id
    AND members.organization_id = member_role_assignments.organization_id
  JOIN role_scopes
    ON role_scopes.role_id = member_role_assignments.role_id
    AND role_scopes.organization_id = member_role_assignments.organization_id
  WHERE members.user_id = sqlc.arg(user_id)
    AND members.organization_id = sqlc.arg(organization_id)
    AND members.disabled_at IS NULL
    AND role_scopes.system_role = 'superadmin'
    AND role_scopes.immutable
);

-- name: GatewayResolvePermissions :many
WITH actor AS (
  SELECT members.id, members.user_id, members.organization_id
  FROM members
  WHERE members.user_id = sqlc.arg(user_id)
    AND members.organization_id = sqlc.arg(organization_id)
    AND members.disabled_at IS NULL
), assigned_role_ids AS (
  SELECT DISTINCT
    member_role_assignments.role_id,
    member_role_assignments.organization_id
  FROM actor
  JOIN member_role_assignments
    ON member_role_assignments.member_id = actor.id
    AND member_role_assignments.organization_id = actor.organization_id
  WHERE member_role_assignments.user_id = sqlc.arg(user_id)
    AND member_role_assignments.organization_id = sqlc.arg(organization_id)
), assigned_roles AS (
  SELECT role_scopes.*
  FROM assigned_role_ids
  JOIN role_scopes
    ON role_scopes.role_id = assigned_role_ids.role_id
    AND role_scopes.organization_id = assigned_role_ids.organization_id
), authority AS (
  SELECT
    EXISTS(SELECT 1 FROM actor) AS active,
    EXISTS(
      SELECT 1
      FROM assigned_roles
      WHERE system_role = 'superadmin'
        AND workspace_id IS NULL
        AND immutable
    ) AS superadmin
), access AS (
  SELECT DISTINCT
    permission_grants.workspace_id,
    permission_grants.resource,
    permission_grants.action,
    FALSE AS workspace_admin
  FROM assigned_roles
  JOIN permission_grants
    ON permission_grants.role_id = assigned_roles.role_id
    AND permission_grants.organization_id = assigned_roles.organization_id
    AND (
      assigned_roles.workspace_id IS NULL
      OR permission_grants.workspace_id IS NOT DISTINCT FROM assigned_roles.workspace_id
    )
  UNION ALL
  SELECT DISTINCT
    assigned_roles.workspace_id,
    NULL::permission_resource,
    NULL::permission_action,
    TRUE
  FROM assigned_roles
  WHERE assigned_roles.system_role = 'workspace_admin'
    AND assigned_roles.workspace_id IS NOT NULL
    AND assigned_roles.immutable
)
SELECT
  authority.active,
  authority.superadmin,
  access.workspace_id,
  access.resource,
  access.action,
  COALESCE(access.workspace_admin, FALSE) AS workspace_admin
FROM authority
LEFT JOIN access ON TRUE
ORDER BY
  access.workspace_id NULLS FIRST,
  access.resource,
  access.action;

-- name: GatewayIsActiveOrganizationMember :one
SELECT EXISTS(
  SELECT 1
  FROM members
  WHERE user_id = sqlc.arg(user_id)
    AND organization_id = sqlc.arg(organization_id)
    AND disabled_at IS NULL
);

-- name: GatewayLockActiveOrganizationMember :one
SELECT id
FROM members
WHERE user_id = sqlc.arg(user_id)
  AND organization_id = sqlc.arg(organization_id)
  AND disabled_at IS NULL
FOR UPDATE;

-- name: GatewayShareActiveOrganizationMember :one
-- Blocks changes to the member, but not other readers holding this lock.
SELECT id
FROM members
WHERE user_id = sqlc.arg(user_id)
  AND organization_id = sqlc.arg(organization_id)
  AND disabled_at IS NULL
FOR SHARE;

-- name: GatewayCreateEventTrailEvent :one
INSERT INTO event_trail_events(
  id,
  organization_id,
  workspace_id,
  actor_type,
  actor_id,
  target_type,
  target_id,
  category,
  action,
  result,
  before,
  after
)
VALUES (
  sqlc.arg(id),
  sqlc.arg(organization_id),
  sqlc.narg(workspace_id),
  sqlc.arg(actor_type),
  sqlc.narg(actor_id),
  sqlc.arg(target_type),
  sqlc.arg(target_id),
  sqlc.arg(category),
  sqlc.arg(action),
  sqlc.arg(result),
  sqlc.narg(before),
  sqlc.narg(after)
)
RETURNING
  id,
  organization_id,
  workspace_id,
  actor_type,
  actor_id,
  target_type,
  target_id,
  category,
  action,
  result,
  before,
  after,
  created_at;

-- name: GatewayListEventTrailEvents :many
-- Name lookups run only for the selected page.
WITH page AS MATERIALIZED (
  SELECT * FROM event_trail_events
  WHERE event_trail_events.organization_id = sqlc.arg(organization_id)
    AND event_trail_events.created_at >= sqlc.arg(retained_after)
    AND (
      sqlc.narg(event_id)::text IS NULL
      OR event_trail_events.id = sqlc.narg(event_id)::text
    )
    AND (
      COALESCE(cardinality(sqlc.arg(actor_types)::text[]), 0) = 0
      OR event_trail_events.actor_type = ANY(sqlc.arg(actor_types)::text[]::event_trail_actor[])
    )
    AND (
      COALESCE(cardinality(sqlc.arg(actor_ids)::text[]), 0) = 0
      OR event_trail_events.actor_id = ANY(sqlc.arg(actor_ids)::text[])
    )
    AND (
      COALESCE(cardinality(sqlc.arg(categories)::text[]), 0) = 0
      OR event_trail_events.category = ANY(sqlc.arg(categories)::text[])
    )
    AND (
      sqlc.narg(scope_workspace_id)::text IS NULL
      OR event_trail_events.workspace_id = sqlc.narg(scope_workspace_id)::text
    )
    AND (
      COALESCE(cardinality(sqlc.arg(workspace_ids)::text[]), 0) = 0
      OR event_trail_events.workspace_id = ANY(sqlc.arg(workspace_ids)::text[])
    )
    AND (
      COALESCE(cardinality(sqlc.arg(target_types)::text[]), 0) = 0
      OR event_trail_events.target_type = ANY(sqlc.arg(target_types)::text[]::event_trail_target[])
    )
    AND (
      COALESCE(cardinality(sqlc.arg(results)::text[]), 0) = 0
      OR event_trail_events.result = ANY(sqlc.arg(results)::text[]::event_trail_result[])
    )
    AND (
      sqlc.narg(created_after)::timestamptz IS NULL
      OR event_trail_events.created_at >= sqlc.narg(created_after)::timestamptz
    )
    AND (
      sqlc.narg(created_before)::timestamptz IS NULL
      OR event_trail_events.created_at <= sqlc.narg(created_before)::timestamptz
    )
    AND (event_trail_events.created_at, event_trail_events.id)
      < (COALESCE(sqlc.narg(cursor_created_at)::timestamptz, 'infinity'), sqlc.arg(cursor_id)::text)
  ORDER BY event_trail_events.created_at DESC, event_trail_events.id DESC
  LIMIT sqlc.arg(page_size)
)
SELECT
  event_trail_events.id,
  event_trail_events.organization_id,
  event_trail_events.workspace_id,
  event_trail_events.actor_type,
  event_trail_events.actor_id,
  COALESCE(users.name, apikeys.name, event_trail_events.actor_id, 'System') AS actor_name,
  users.email AS actor_email,
  event_trail_events.target_type,
  event_trail_events.target_id,
  COALESCE(
    CASE event_trail_events.target_type
      WHEN 'organization' THEN organizations.name
      WHEN 'workspace' THEN target_workspaces.name
      WHEN 'organization_membership' THEN target_users.name
      WHEN 'team' THEN target_teams.name
      WHEN 'api_key' THEN target_api_keys.name
    END,
    event_trail_events.target_id
  ) AS target_name,
  (COALESCE(
    (CASE event_trail_events.target_type
      WHEN 'organization' THEN organizations.slug
      WHEN 'workspace' THEN target_workspaces.slug
    END)::text,
    ''
  ))::text AS target_slug,
  event_trail_events.category,
  event_trail_events.action,
  event_trail_events.result,
  event_trail_events.before,
  event_trail_events.after,
  event_trail_events.created_at,
  workspaces.name AS workspace_name,
  workspaces.slug AS workspace_slug
FROM page AS event_trail_events
JOIN organizations
  ON organizations.id = event_trail_events.organization_id
LEFT JOIN users
  ON event_trail_events.actor_type = 'user'
  AND users.id = event_trail_events.actor_id
LEFT JOIN apikeys
  ON event_trail_events.actor_type = 'api_key'
  AND apikeys.id = event_trail_events.actor_id
LEFT JOIN workspaces
  ON workspaces.id = event_trail_events.workspace_id
  AND workspaces.organization_id = event_trail_events.organization_id
LEFT JOIN workspaces AS target_workspaces
  ON event_trail_events.target_type = 'workspace'
  AND target_workspaces.id = event_trail_events.target_id
  AND target_workspaces.organization_id = event_trail_events.organization_id
LEFT JOIN members AS target_members
  ON event_trail_events.target_type = 'organization_membership'
  AND target_members.id = event_trail_events.target_id
  AND target_members.organization_id = event_trail_events.organization_id
LEFT JOIN users AS target_users
  ON target_users.id = target_members.user_id
LEFT JOIN teams AS target_teams
  ON event_trail_events.target_type = 'team'
  AND target_teams.id = event_trail_events.target_id
  AND target_teams.organization_id = event_trail_events.organization_id
LEFT JOIN apikeys AS target_api_keys
  ON event_trail_events.target_type = 'api_key'
  AND target_api_keys.id = event_trail_events.target_id
  AND target_api_keys.reference_id = event_trail_events.organization_id
ORDER BY event_trail_events.created_at DESC, event_trail_events.id DESC;

-- name: GatewayListEventTrailActors :many
SELECT
  event_trail_events.actor_type,
  event_trail_events.actor_id,
  COALESCE(users.name, apikeys.name, event_trail_events.actor_id, 'System') AS actor_name,
  users.email AS actor_email
FROM event_trail_events
LEFT JOIN users
  ON event_trail_events.actor_type = 'user'
  AND users.id = event_trail_events.actor_id
LEFT JOIN apikeys
  ON event_trail_events.actor_type = 'api_key'
  AND apikeys.id = event_trail_events.actor_id
WHERE event_trail_events.organization_id = sqlc.arg(organization_id)
  AND event_trail_events.created_at >= sqlc.arg(retained_after)
  AND (
    sqlc.narg(workspace_id)::text IS NULL
    OR event_trail_events.workspace_id = sqlc.narg(workspace_id)::text
  )
GROUP BY
  event_trail_events.actor_type,
  event_trail_events.actor_id,
  users.name,
  users.email,
  apikeys.name
ORDER BY COALESCE(users.name, apikeys.name, event_trail_events.actor_id, 'System'), event_trail_events.actor_type;

-- name: GatewayListEventTrailCategories :many
SELECT DISTINCT category
FROM event_trail_events
WHERE event_trail_events.organization_id = sqlc.arg(organization_id)
  AND event_trail_events.created_at >= sqlc.arg(retained_after)
  AND (
    sqlc.narg(workspace_id)::text IS NULL
    OR event_trail_events.workspace_id = sqlc.narg(workspace_id)::text
  )
ORDER BY category;

-- name: GatewayListEventTrailTargetTypes :many
SELECT DISTINCT target_type
FROM event_trail_events
WHERE event_trail_events.organization_id = sqlc.arg(organization_id)
  AND event_trail_events.created_at >= sqlc.arg(retained_after)
  AND (
    sqlc.narg(workspace_id)::text IS NULL
    OR event_trail_events.workspace_id = sqlc.narg(workspace_id)::text
  )
ORDER BY target_type;

-- name: GatewayListEventTrailWorkspaces :many
SELECT
  event_trail_events.workspace_id,
  workspaces.name,
  workspaces.slug
FROM event_trail_events
LEFT JOIN workspaces
  ON workspaces.id = event_trail_events.workspace_id
  AND workspaces.organization_id = event_trail_events.organization_id
WHERE event_trail_events.organization_id = sqlc.arg(organization_id)
  AND event_trail_events.workspace_id IS NOT NULL
  AND event_trail_events.created_at >= sqlc.arg(retained_after)
  AND (
    sqlc.narg(workspace_id)::text IS NULL
    OR event_trail_events.workspace_id = sqlc.narg(workspace_id)::text
  )
GROUP BY event_trail_events.workspace_id, workspaces.name, workspaces.slug
ORDER BY workspaces.name, event_trail_events.workspace_id;

-- name: GatewayDeleteExpiredEventTrailEvents :execrows
DELETE FROM event_trail_events
WHERE ctid = ANY(ARRAY(
  SELECT expired.ctid FROM event_trail_events expired
  WHERE expired.created_at < sqlc.arg(expires_before)
  LIMIT sqlc.arg(batch_size) FOR UPDATE SKIP LOCKED
));

-- name: GatewayListFileEventsAggregated :many
SELECT
  agent_name,
  MAX(event_time)::timestamptz AS last_seen,
  file_path_accessed,
  process,
  command_invocation,
  action,
  COUNT(*) AS occurrences
FROM observer_file_events
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND event_time >= sqlc.arg(event_time_after)
  AND event_time <= sqlc.arg(event_time_before)
  AND (
    sqlc.arg(action)::text = ''
    OR action = sqlc.arg(action)
  )
GROUP BY agent_name, file_path_accessed, process, command_invocation, action
HAVING (
  NOT sqlc.arg(cursor_set)::bool
  OR MAX(event_time) < sqlc.arg(cursor_event_time)
)
ORDER BY MAX(event_time) DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayListNetworkEvents :many
SELECT
  id,
  agent_name,
  event_time,
  ingested_at,
  destination_domain,
  destination_ip,
  destination_port,
  protocol,
  action
FROM observer_network_events
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND CASE
    WHEN action = 'Blocked' THEN true
    WHEN lower(rtrim(destination_domain, '.') COLLATE "C") LIKE ANY (ARRAY['%.cluster.local', '%.svc', '%.pod']) THEN false
    WHEN pg_input_is_valid(destination_ip, 'inet') THEN
      NOT (destination_ip::inet <<= ANY (ARRAY[
        '10.0.0.0/8', '100.64.0.0/10', '172.16.0.0/12', '192.168.0.0/16', 'fc00::/7',
        '::ffff:10.0.0.0/104', '::ffff:100.64.0.0/106', '::ffff:172.16.0.0/108', '::ffff:192.168.0.0/112'
      ]::inet[]))
    ELSE true
  END
  AND event_time >= sqlc.arg(event_time_after)
  AND event_time <= sqlc.arg(event_time_before)
  AND (
    sqlc.arg(action)::text = ''
    OR action = sqlc.arg(action)
  )
  AND (event_time, id)
    < (COALESCE(sqlc.narg(cursor_event_time)::timestamptz, 'infinity'), sqlc.arg(cursor_id)::bigint)
ORDER BY event_time DESC, id DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayListNetworkEventsAggregated :many
SELECT
  agent_name,
  MAX(event_time)::timestamptz AS last_seen,
  destination_domain,
  destination_ip,
  destination_port,
  protocol,
  action,
  COUNT(*) AS occurrences
FROM observer_network_events
WHERE tenant_namespace = sqlc.arg(tenant_namespace)
  AND agent_name = sqlc.arg(agent_name)
  AND CASE
    WHEN action = 'Blocked' THEN true
    WHEN lower(rtrim(destination_domain, '.') COLLATE "C") LIKE ANY (ARRAY['%.cluster.local', '%.svc', '%.pod']) THEN false
    WHEN pg_input_is_valid(destination_ip, 'inet') THEN
      NOT (destination_ip::inet <<= ANY (ARRAY[
        '10.0.0.0/8', '100.64.0.0/10', '172.16.0.0/12', '192.168.0.0/16', 'fc00::/7',
        '::ffff:10.0.0.0/104', '::ffff:100.64.0.0/106', '::ffff:172.16.0.0/108', '::ffff:192.168.0.0/112'
      ]::inet[]))
    ELSE true
  END
  AND event_time >= sqlc.arg(event_time_after)
  AND event_time <= sqlc.arg(event_time_before)
  AND (
    sqlc.arg(action)::text = ''
    OR action = sqlc.arg(action)
  )
GROUP BY agent_name, destination_domain, destination_ip, destination_port,
         protocol, action
HAVING (
  NOT sqlc.arg(cursor_set)::bool
  OR MAX(event_time) < sqlc.arg(cursor_event_time)
)
ORDER BY MAX(event_time) DESC
LIMIT sqlc.arg(page_size);

-- name: GatewayListCodingProjects :many
SELECT * FROM coding_projects
WHERE workspace_id = sqlc.arg(workspace_id) AND owner_id = sqlc.arg(owner_id) AND NOT deleting
ORDER BY lower(name), id;

-- name: GatewayCreateCodingProject :one
INSERT INTO coding_projects(id, workspace_id, owner_id, name, repository_id, repository, default_branch)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(owner_id), sqlc.arg(name), sqlc.arg(repository_id), sqlc.arg(repository), sqlc.arg(default_branch))
RETURNING *;

-- name: GatewayGetCodingProject :one
SELECT * FROM coding_projects
WHERE id = sqlc.arg(id) AND workspace_id = sqlc.arg(workspace_id) AND owner_id = sqlc.arg(owner_id);

-- name: GatewayRenameCodingProject :execrows
UPDATE coding_projects SET name = sqlc.arg(name)
WHERE id = sqlc.arg(id) AND workspace_id = sqlc.arg(workspace_id) AND owner_id = sqlc.arg(owner_id);

-- name: GatewayBeginCodingProjectDeletion :exec
WITH project AS (UPDATE coding_projects SET deleting = true WHERE id = @id)
UPDATE coding_worktrees SET deleting = true WHERE project_id = @id;

-- name: GatewayDeletingCodingProjects :many
SELECT sqlc.embed(p), w.namespace FROM coding_projects p
JOIN workspaces w ON w.id = p.workspace_id
WHERE p.deleting ORDER BY p.id;

-- name: GatewayCodingProjectAgents :many
SELECT DISTINCT t.agent_name, (a.agent_name IS NOT NULL)::boolean AS agent_exists
FROM coding_worktrees t
LEFT JOIN agents a ON a.tenant_namespace = @tenant_namespace AND a.agent_name = t.agent_name
WHERE t.project_id = @project_id
ORDER BY t.agent_name;

-- name: GatewayDeleteCodingAgentCheckouts :exec
WITH threads AS (
  DELETE FROM coding_threads WHERE worktree_id IN (
    SELECT id FROM coding_worktrees WHERE project_id = @project_id AND agent_name = @agent_name
  )
), snapshots AS (
  DELETE FROM coding_snapshots WHERE project_id = @project_id AND agent_name = @agent_name
)
DELETE FROM coding_worktrees WHERE coding_worktrees.project_id = @project_id AND coding_worktrees.agent_name = @agent_name;

-- name: GatewayListCodingWorktreeThreads :many
SELECT * FROM coding_threads WHERE worktree_id = @worktree_id;

-- name: GatewayDeleteCodingProject :execrows
DELETE FROM coding_projects
WHERE coding_projects.id = sqlc.arg(id) AND coding_projects.workspace_id = sqlc.arg(workspace_id) AND coding_projects.owner_id = sqlc.arg(owner_id)
AND NOT EXISTS (SELECT 1 FROM coding_worktrees WHERE project_id = coding_projects.id);

-- name: GatewayListCodingWorktrees :many
SELECT * FROM coding_worktrees WHERE project_id = sqlc.arg(project_id) AND workspace_id = sqlc.arg(workspace_id) ORDER BY created_at;

-- name: GatewayGetCodingWorktree :one
SELECT sqlc.embed(coding_worktrees), sqlc.embed(coding_projects)
FROM coding_worktrees JOIN coding_projects ON coding_projects.id = coding_worktrees.project_id
WHERE coding_worktrees.id = sqlc.arg(id) AND coding_worktrees.workspace_id = sqlc.arg(workspace_id);

-- name: GatewayCreateCodingWorktree :one
INSERT INTO coding_worktrees(id, workspace_id, project_id, agent_name, directory, branch)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(project_id), sqlc.arg(agent_name), sqlc.arg(directory), sqlc.arg(branch))
ON CONFLICT (id) DO NOTHING
RETURNING *;

-- name: GatewayReadyCodingWorktree :exec
UPDATE coding_worktrees SET ready = true, branch = sqlc.arg(branch) WHERE id = sqlc.arg(id);

-- name: GatewayUpdateCodingBranch :exec
UPDATE coding_worktrees SET branch = sqlc.arg(branch) WHERE id = sqlc.arg(id);

-- name: GatewayLockCodingWorktree :exec
SELECT id FROM coding_worktrees WHERE id = @id FOR UPDATE;

-- name: GatewayBindCodingSession :exec
WITH binding AS (
  INSERT INTO coding_threads(id, workspace_id, agent_name, worktree_id, session_id)
  VALUES (@id, @workspace_id, @agent_name, @worktree_id, @session_id)
  ON CONFLICT (workspace_id, agent_name, session_id) DO NOTHING
  RETURNING worktree_id
)
UPDATE coding_worktrees SET shared = true
WHERE id IN (SELECT worktree_id FROM binding)
  AND EXISTS (SELECT 1 FROM coding_threads thread WHERE thread.worktree_id = @worktree_id);

-- name: GatewayGetCodingThread :one
SELECT sqlc.embed(coding_threads), sqlc.embed(coding_worktrees), sqlc.embed(coding_projects)
FROM coding_threads JOIN coding_worktrees ON coding_worktrees.id = coding_threads.worktree_id
JOIN coding_projects ON coding_projects.id = coding_worktrees.project_id
WHERE coding_threads.workspace_id = sqlc.arg(workspace_id) AND coding_threads.agent_name = sqlc.arg(agent_name)
AND (coding_threads.id = sqlc.arg(id) OR coding_threads.session_id = sqlc.arg(session_id));

-- name: GatewayListCodingThreads :many
SELECT sqlc.embed(coding_threads), sqlc.embed(coding_worktrees), sqlc.embed(coding_projects)
FROM coding_threads JOIN coding_worktrees ON coding_worktrees.id = coding_threads.worktree_id
JOIN coding_projects ON coding_projects.id = coding_worktrees.project_id
WHERE coding_projects.id = sqlc.arg(project_id) AND coding_projects.workspace_id = sqlc.arg(workspace_id)
ORDER BY coding_threads.created_at DESC;

-- name: GatewayDeleteCodingWorktree :exec
WITH deleted AS (DELETE FROM coding_threads WHERE worktree_id = sqlc.arg(id))
DELETE FROM coding_worktrees WHERE coding_worktrees.id = sqlc.arg(id);

-- name: GatewayLockResource :exec
SELECT CASE WHEN @shared::boolean
  THEN pg_advisory_lock_shared(hashtextextended(@identity::text, 0))
  ELSE pg_advisory_lock(hashtextextended(@identity::text, 0)) END;

-- name: GatewayTryLockResource :one
SELECT pg_try_advisory_lock(hashtextextended(@identity::text, 0))::boolean;

-- name: GatewayResourceBusy :one
SELECT (NOT pg_try_advisory_xact_lock(hashtextextended(@identity::text, 0)))::boolean AS busy;

-- name: GatewayUnlockResources :exec
SELECT pg_advisory_unlock_all();

-- name: GatewayUnlockResource :one
SELECT (CASE WHEN @shared::boolean
  THEN pg_advisory_unlock_shared(hashtextextended(@identity::text, 0))
  ELSE pg_advisory_unlock(hashtextextended(@identity::text, 0)) END)::boolean;

-- name: GatewayRecordCodingMainCheckout :exec
INSERT INTO coding_worktrees (id, workspace_id, project_id, agent_name, directory, branch, ready)
VALUES (@id, @workspace_id, @project_id, @agent_name, @directory, @branch, true)
ON CONFLICT (workspace_id, agent_name, directory) DO NOTHING;

-- name: GatewayDeleteCodingConversations :exec
WITH changed AS (
DELETE FROM chat_sessions
WHERE chat_sessions.workspace_id = @workspace_id AND chat_sessions.agent_name = @agent_name
AND chat_sessions.session_id IN (SELECT session_id FROM coding_threads WHERE coding_threads.worktree_id = @worktree_id)
RETURNING chat_sessions.workspace_id, chat_sessions.agent_name, chat_sessions.session_id
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id
GROUP BY changed.workspace_id, project.owner_id;

-- name: GatewayDeletingCodingWorktree :exec
UPDATE coding_worktrees SET deleting = @deleting WHERE id = @id;

-- name: GatewayCodingConnection :one
SELECT * FROM github_connections WHERE user_id = @user_id;

-- name: GatewayLockCodingIdentity :one
SELECT id FROM users WHERE id = @id FOR UPDATE;

-- name: GatewayRefreshCodingConnection :exec
UPDATE github_connections SET access_token = @access_token, refresh_token = @refresh_token,
expires_at = @expires_at, refresh_expires_at = @refresh_expires_at WHERE user_id = @user_id;

-- name: GatewayCreateCodingOperation :one
INSERT INTO coding_operations(id, workspace_id, organization_id, owner_id, project_id, worktree_id, request, result)
VALUES (@id, @workspace_id, @organization_id, @owner_id, @project_id, @worktree_id, @request, @result)
ON CONFLICT (id) DO UPDATE SET id = coding_operations.id
WHERE coding_operations.owner_id = @owner_id AND coding_operations.workspace_id = @workspace_id
RETURNING *;

-- name: GatewayGetCodingOperation :one
SELECT * FROM coding_operations WHERE id = @id AND workspace_id = @workspace_id AND owner_id = @owner_id;

-- name: GatewayListCodingOperations :many
SELECT op.* FROM coding_operations op WHERE op.workspace_id = @workspace_id AND op.owner_id = @owner_id
AND (op.result->>'state' IN ('queued', 'running') OR op.id IN (
SELECT recent.id FROM coding_operations recent WHERE recent.workspace_id = @workspace_id AND recent.owner_id = @owner_id
AND recent.result->>'state' NOT IN ('queued', 'running') ORDER BY recent.created_at DESC LIMIT 100))
ORDER BY op.created_at DESC;

-- name: GatewayClaimCodingOperation :one
UPDATE coding_operations SET lease_token = @lease_token, lease_until = now() + interval '60 seconds',
result = jsonb_set(result, '{state}', '"running"')
WHERE id = (SELECT queued.id FROM coding_operations queued WHERE queued.result->>'state' = 'queued'
AND EXISTS (SELECT 1 FROM coding_projects p WHERE p.id = queued.project_id AND NOT p.deleting)
AND NOT EXISTS (SELECT 1 FROM coding_operations running WHERE running.project_id = queued.project_id
AND running.result->>'state' = 'running')
ORDER BY queued.created_at FOR UPDATE OF queued SKIP LOCKED LIMIT 1)
RETURNING *;

-- name: GatewayHeartbeatCodingOperation :execrows
UPDATE coding_operations SET lease_until = now() + interval '60 seconds'
WHERE id = @id AND lease_token = @lease_token AND result->>'state' = 'running'
AND lease_until > now();

-- name: GatewayUpdateCodingOperation :execrows
UPDATE coding_operations SET result = @result
WHERE id = @id AND lease_token = @lease_token AND lease_until > now();

-- name: GatewayInterruptCodingOperations :many
UPDATE coding_operations SET result = result || jsonb_build_object('state', 'interrupted',
'error', 'Execution was interrupted. Refresh the checkout before retrying; a remote write may have completed.', 'updated_at', now())
WHERE result->>'state' = 'running' AND lease_until <= now()
RETURNING workspace_id, owner_id;

-- name: GatewayDeleteOldCodingOperations :exec
DELETE FROM coding_operations WHERE created_at < now() - interval '7 days'
AND result->>'state' NOT IN ('queued', 'running');

-- name: GatewayTouchCodingSnapshot :one
INSERT INTO coding_snapshots(project_id, agent_name, worktree_id, demand_until)
VALUES (@project_id, @agent_name, @worktree_id, now() + interval '45 seconds')
ON CONFLICT (project_id, agent_name, worktree_id) DO UPDATE SET demand_until = EXCLUDED.demand_until
RETURNING *;

-- name: GatewaySeedCodingSnapshots :exec
INSERT INTO coding_snapshots(project_id, agent_name, worktree_id)
SELECT project_id, agent_name, '' FROM coding_worktrees WHERE ready AND NOT deleting
UNION
SELECT project_id, agent_name, id FROM coding_worktrees WHERE ready AND NOT deleting
ON CONFLICT DO NOTHING;

-- name: GatewayClaimCodingSnapshot :one
UPDATE coding_snapshots SET lease_until = now() + interval '150 seconds'
WHERE (project_id, agent_name, worktree_id) = (
SELECT project_id, agent_name, worktree_id FROM coding_snapshots
WHERE next_refresh <= now() AND lease_until <= now()
AND EXISTS (SELECT 1 FROM coding_projects p WHERE p.id = coding_snapshots.project_id AND NOT p.deleting)
ORDER BY next_refresh FOR UPDATE SKIP LOCKED LIMIT 1)
RETURNING *;

-- name: GatewaySaveCodingSnapshot :execrows
UPDATE coding_snapshots SET result = CASE WHEN generation = @generation THEN @result::jsonb ELSE result END, lease_until = 'epoch',
next_refresh = CASE WHEN generation = @generation THEN @next_refresh::timestamptz ELSE now() END,
next_remote = CASE WHEN generation = @generation THEN @next_remote::timestamptz ELSE now() END,
failures = @failures, remote_refs = @remote_refs
WHERE project_id = @project_id AND agent_name = @agent_name AND worktree_id = @worktree_id
AND lease_until = @lease_until;

-- name: GatewayInvalidateCodingSnapshots :exec
-- Status reads must bypass pre-mutation worktree data until the worker refreshes it.
UPDATE coding_snapshots SET result = CASE WHEN worktree_id <> '' THEN '{}'::jsonb ELSE result END,
next_refresh = now(), next_remote = now(), generation = generation + 1
WHERE project_id = @project_id;

-- name: GatewayCodingProjectIdentity :one
SELECT sqlc.embed(coding_projects), workspaces.organization_id FROM coding_projects
JOIN workspaces ON workspaces.id = coding_projects.workspace_id WHERE coding_projects.id = @id;

-- name: GatewayAdoptCodingWorktree :one
INSERT INTO coding_worktrees(id, workspace_id, project_id, agent_name, directory, branch, ready, shared)
VALUES (@id, @workspace_id, @project_id, @agent_name, @directory, @branch, true, true)
ON CONFLICT (workspace_id, agent_name, directory) DO UPDATE SET branch = EXCLUDED.branch
WHERE coding_worktrees.project_id = EXCLUDED.project_id AND NOT coding_worktrees.deleting
RETURNING *;

-- name: GatewayCodingWorktreeBound :one
SELECT EXISTS(SELECT 1 FROM coding_threads WHERE coding_threads.worktree_id = @worktree_id);

-- name: GatewayNotifyCoding :exec
SELECT pg_notify('agentz_coding', @workspace_id::text || '/' || @owner_id::text);

-- name: GatewayListenCoding :exec
LISTEN agentz_coding;

-- name: GatewayListenExternalAgents :exec
LISTEN agentz_external_agents;

-- name: GatewayPruneCodingSnapshots :exec
DELETE FROM coding_snapshots s WHERE
(worktree_id <> '' AND NOT EXISTS (
SELECT 1 FROM coding_worktrees w WHERE w.id = s.worktree_id AND w.ready AND NOT w.deleting))
OR (worktree_id = '' AND demand_until < now() AND NOT EXISTS (
SELECT 1 FROM coding_worktrees w WHERE w.project_id = s.project_id AND w.agent_name = s.agent_name
AND w.ready AND NOT w.deleting));

-- name: GatewayUpdateCodingRepository :exec
UPDATE coding_projects SET repository = @repository, default_branch = @default_branch WHERE id = @id;

-- name: GatewayCodingCooldown :one
SELECT COALESCE(max(github_retry_after), 'epoch'::timestamptz)::timestamptz AS retry_after
FROM coding_snapshots s JOIN coding_projects p ON p.id = s.project_id WHERE p.owner_id = @owner_id;

-- name: GatewayDelayCodingGitHub :exec
UPDATE coding_snapshots s SET github_retry_after = greatest(s.github_retry_after, @retry_after::timestamptz)
FROM coding_projects p WHERE p.id = s.project_id AND p.owner_id = @owner_id;

-- name: GatewayUpdateCodingProjectPreference :execrows
UPDATE coding_projects SET last_agent_name = @agent_name
WHERE id = @id AND workspace_id = @workspace_id AND owner_id = @owner_id;

-- name: GatewayOwnedCodingDirectory :one
SELECT coding_worktrees.*
FROM coding_worktrees JOIN coding_projects ON coding_projects.id = coding_worktrees.project_id
WHERE coding_worktrees.workspace_id = @workspace_id
  AND coding_worktrees.agent_name = @agent_name
  AND coding_projects.owner_id = @owner_id
  AND (@directory::text = coding_worktrees.directory
    OR starts_with(@directory::text, coding_worktrees.directory || '/'))
ORDER BY length(coding_worktrees.directory) DESC
LIMIT 1;

-- name: GatewayCodingSessionsInDirectory :many
WITH RECURSIVE ancestors(requested, session_id) AS (
  SELECT id, id FROM unnest(@session_ids::text[]) AS ids(id)
  UNION
  SELECT ancestors.requested, s.parent_session_id
  FROM chat_sessions s JOIN ancestors ON ancestors.session_id = s.session_id
  WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name
    AND s.parent_session_id IS NOT NULL
)
SELECT DISTINCT ancestors.requested::text AS session_id
FROM ancestors
JOIN coding_threads t ON t.session_id = ancestors.session_id
JOIN coding_worktrees w ON w.id = t.worktree_id
JOIN coding_projects p ON p.id = w.project_id
WHERE t.workspace_id = @workspace_id AND t.agent_name = @agent_name
  AND p.owner_id = @owner_id AND w.directory = @directory;

-- name: GatewayResolveCodingSession :one
WITH RECURSIVE ancestors(session_id) AS (
  SELECT @session_id::text
  UNION
  SELECT sessions.parent_session_id
  FROM chat_sessions sessions JOIN ancestors ON ancestors.session_id = sessions.session_id
  WHERE sessions.workspace_id = @workspace_id AND sessions.agent_name = @agent_name
    AND sessions.parent_session_id IS NOT NULL
)
SELECT sqlc.embed(coding_threads), sqlc.embed(coding_worktrees), sqlc.embed(coding_projects)
FROM ancestors
JOIN coding_threads ON coding_threads.session_id = ancestors.session_id
JOIN coding_worktrees ON coding_worktrees.id = coding_threads.worktree_id
JOIN coding_projects ON coding_projects.id = coding_worktrees.project_id
WHERE coding_threads.workspace_id = @workspace_id AND coding_threads.agent_name = @agent_name
  AND coding_projects.owner_id = @owner_id
LIMIT 1;

-- name: GatewayCreateChatInput :one
INSERT INTO chat_inputs (id, workspace_id, agent_name, session_id,
  organization_id, author_id, author_name, directory, content, delivery, generation, agent_uid, request_hash)
SELECT @id, @workspace_id, @agent_name, @session_id,
  @organization_id, @author_id, @author_name, @directory, @content, @delivery, @generation,
  a.kubernetes_uid, sha256(convert_to(jsonb_build_array(@content::jsonb, @delivery::text)::text, 'UTF8'))
FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
WHERE w.id = @workspace_id AND a.agent_name = @agent_name AND a.deleting_at IS NULL
  AND a.kubernetes_uid <> ''
  AND (w.installation_id IS NULL OR a.kubernetes_uid = @expected_uid::text)
  AND EXISTS (SELECT 1 FROM chat_sessions s WHERE s.workspace_id = @workspace_id
    AND s.agent_name = @agent_name AND s.session_id = @session_id
    AND NOT s.deleting AND s.generation = @generation)
  AND (EXISTS (SELECT 1 FROM chat_inputs old WHERE old.id = @id)
    OR (NOT @replay_only::boolean AND NOT EXISTS (
      SELECT 1 FROM chat_input_sessions i WHERE i.workspace_id = @workspace_id
        AND i.agent_name = @agent_name AND i.session_id = @session_id AND i.stopping)))
ON CONFLICT (id) DO UPDATE SET id = chat_inputs.id
WHERE chat_inputs.workspace_id = EXCLUDED.workspace_id
  AND chat_inputs.agent_name = EXCLUDED.agent_name
  AND chat_inputs.session_id = EXCLUDED.session_id
  AND chat_inputs.author_id = EXCLUDED.author_id
  AND chat_inputs.origin = 'user'
  AND chat_inputs.organization_id = EXCLUDED.organization_id
  AND chat_inputs.generation = EXCLUDED.generation
  AND chat_inputs.agent_uid = EXCLUDED.agent_uid
  AND chat_inputs.request_hash = EXCLUDED.request_hash
RETURNING *;

-- name: GatewayListChatInputs :many
SELECT * FROM chat_inputs
WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND session_id = @session_id
  AND origin = 'user' AND state NOT IN ('delivered', 'removed')
  AND (author_id = @author_id OR state <> 'recovered')
ORDER BY sequence;

-- name: GatewayGetChatInput :one
SELECT * FROM chat_inputs WHERE id = @id AND workspace_id = @workspace_id
  AND agent_name = @agent_name AND session_id = @session_id;

-- name: GatewayUpdateChatInput :one
WITH changed AS (
UPDATE chat_inputs SET state = @state, error = @error,
  content = @content, delivery = @delivery,
  dispatch_id = CASE WHEN @state = 'sending' AND state = 'queued'
    THEN nextval('chat_dispatch_id') ELSE dispatch_id END,
  stopped = stopped AND NOT (@state = 'sending' AND state = 'queued'),
  message_id = @message_id, resume = @resume, revision = revision + 1, updated_at = now()
WHERE chat_inputs.id = @id AND chat_inputs.revision = @revision RETURNING *
), busy AS (
  UPDATE chat_sessions s SET status = 'busy', updated_at = now()
  FROM changed c WHERE c.state = 'sending' AND s.status = 'idle'
    AND (s.workspace_id,s.agent_name,s.session_id) = (c.workspace_id,c.agent_name,c.session_id)
), notified AS (
  SELECT pg_notify('agentz_chat_sessions', c.workspace_id || coalesce('/' || p.owner_id, ''))
  FROM changed c
  LEFT JOIN coding_threads t ON t.workspace_id = c.workspace_id AND t.agent_name = c.agent_name AND t.session_id = c.session_id
  LEFT JOIN coding_worktrees tree ON tree.id = t.worktree_id
  LEFT JOIN coding_projects p ON p.id = tree.project_id
)
SELECT changed.* FROM changed CROSS JOIN notified;

-- name: GatewayAgentActivity :one
-- Busy checkouts are where a Coding Agent may run turns; the caller confirms
-- them against the Agent, since a mirrored status lags the Agent.
SELECT
  EXISTS (
    SELECT 1 FROM chat_inputs input
    WHERE input.workspace_id = @workspace_id AND input.agent_name = @agent_name
      AND input.state IN ('queued', 'sending')
      AND (input.origin = 'user' OR input.completed_at IS NULL)
  )::boolean AS pending_inputs,
  ARRAY(
    SELECT DISTINCT tree.directory
    FROM chat_sessions chat
    JOIN coding_threads thread ON thread.workspace_id = chat.workspace_id
      AND thread.agent_name = chat.agent_name AND thread.session_id = chat.session_id
    JOIN coding_worktrees tree ON tree.id = thread.worktree_id
    WHERE chat.workspace_id = @workspace_id AND chat.agent_name = @agent_name
      AND chat.status <> 'idle'
  )::text[] AS busy_checkouts;

-- name: GatewayChatInputTargets :many
SELECT w.installation_id, array_agg(w.id)::text[] AS workspace_ids,
  (w.installation_id IS NOT NULL AND NOT EXISTS (
    SELECT 1 FROM cluster_connections c JOIN cluster_enrollments e ON e.id = c.enrollment_id
    WHERE c.installation_id = w.installation_id AND c.expires_at > now() AND e.retired_at IS NULL
  ))::boolean AS offline
FROM (
  SELECT DISTINCT workspace_id
  FROM chat_inputs
  WHERE completed_at IS NULL AND (
    state IN ('queued', 'sending')
    OR (state = 'failed' AND message_id <> '')
    OR (origin <> 'user' AND state IN ('failed', 'delivered'))
  )
) pending
JOIN workspaces w ON w.id = pending.workspace_id
GROUP BY w.installation_id;

-- name: GatewayPendingChatInputs :many
-- The predicate matches chat_inputs_pending_head_idx. A scalar agent lookup
-- stays a per-head probe instead of a join against every agent.
-- Fetch the payload under the admission lock once the conversation is ready.
SELECT DISTINCT ON (workspace_id, agent_name, session_id)
  id, workspace_id, agent_name, session_id, organization_id, author_id, author_name,
  directory, resume, delivery, state, revision, message_id, origin, generation, agent_uid
FROM chat_inputs
WHERE ((state IN ('queued', 'sending', 'failed') AND (origin = 'user' OR completed_at IS NULL))
  OR (origin <> 'user' AND state = 'delivered' AND completed_at IS NULL))
 AND (
   SELECT a.deleting_at IS NULL FROM workspaces w JOIN agents a ON a.tenant_namespace = w.namespace
   WHERE w.id = chat_inputs.workspace_id AND a.agent_name = chat_inputs.agent_name
 )
 AND NOT EXISTS (
   SELECT 1 FROM chat_sessions s WHERE s.workspace_id = chat_inputs.workspace_id
     AND s.agent_name = chat_inputs.agent_name AND s.session_id = chat_inputs.session_id AND s.deleting
 )
 AND (workspace_id, agent_name, session_id)
  > (@after_workspace_id::text, @after_agent_name::text, @after_session_id::text)
 AND workspace_id = ANY(@workspace_ids::text[])
ORDER BY workspace_id, agent_name, session_id,
 CASE
  WHEN state='sending' OR message_id <> '' AND state='failed' THEN 0
  WHEN origin='user' AND delivery='steer' AND state='queued' THEN 1
  WHEN origin <> 'user' AND state='delivered' THEN 2
  WHEN origin='user' THEN 3
  ELSE 4
 END, sequence
LIMIT 64;

-- name: GatewayChatInputsStopping :one
SELECT EXISTS (SELECT 1 FROM chat_input_sessions WHERE workspace_id = @workspace_id
  AND agent_name = @agent_name AND session_id = @session_id AND stopping)::boolean;

-- name: GatewayChatSessionExists :one
SELECT EXISTS (SELECT 1 FROM chat_sessions WHERE workspace_id = @workspace_id
  AND agent_name = @agent_name AND session_id = @session_id)::boolean;

-- name: GatewayLastChatDispatch :one
-- No input is dispatched while Stop holds the conversation, so this is the
-- last dispatch a pending Stop closes, however often it is retried.
SELECT * FROM chat_inputs
WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND session_id = @session_id
  AND dispatch_id > 0
ORDER BY dispatch_id DESC
LIMIT 1;

-- name: GatewayStopChatInputs :exec
-- Stop fences every admitted input for good, so a delayed tool call of the
-- interrupted turn can never act, even after the barrier clears.
WITH fenced AS (
  UPDATE chat_inputs SET stopped = true
  WHERE @stopping::boolean AND workspace_id = @workspace_id AND agent_name = @agent_name
    AND session_id = @session_id AND message_id <> '' AND NOT stopped
)
INSERT INTO chat_input_sessions (workspace_id, agent_name, session_id, stopping, stop_through,
  stop_actor, stop_agent_uid, stop_generation)
SELECT s.workspace_id, s.agent_name, s.session_id, @stopping, nextval('chat_dispatch_id'),
  @stop_actor, a.kubernetes_uid, s.generation
FROM chat_sessions s JOIN workspaces w ON s.workspace_id = w.id
JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = s.agent_name
WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name AND s.session_id = @session_id
ON CONFLICT (workspace_id, agent_name, session_id) DO UPDATE SET
  stopping = EXCLUDED.stopping,
  stop_through = CASE WHEN EXCLUDED.stopping THEN EXCLUDED.stop_through ELSE chat_input_sessions.stop_through END,
  stop_actor = CASE WHEN EXCLUDED.stopping THEN EXCLUDED.stop_actor ELSE chat_input_sessions.stop_actor END,
  stop_agent_uid = CASE WHEN EXCLUDED.stopping THEN EXCLUDED.stop_agent_uid ELSE chat_input_sessions.stop_agent_uid END,
  stop_generation = CASE WHEN EXCLUDED.stopping THEN EXCLUDED.stop_generation ELSE chat_input_sessions.stop_generation END,
  stopped_at = CASE WHEN NOT EXCLUDED.stopping THEN now() END
WHERE chat_input_sessions.stopping <> EXCLUDED.stopping OR chat_input_sessions.stop_through = 0;

-- name: GatewayChatStop :one
SELECT * FROM chat_input_sessions WHERE workspace_id = @workspace_id
  AND agent_name = @agent_name AND session_id = @session_id;

-- name: GatewayRecentChatInputs :many
SELECT author_name, left(content->>'text', 4096)::text AS prompt, created_at
FROM chat_inputs WHERE workspace_id = @workspace_id AND agent_name = @agent_name
  AND session_id = @session_id AND origin = 'user' AND state = 'delivered'
ORDER BY dispatch_id DESC LIMIT 20;

-- name: GatewayRecoverChatInputs :exec
WITH canceled AS (
  -- Background turns must not restart execution after Stop clears the barrier.
  UPDATE chat_inputs AS background
  SET state = 'removed', completed_at = now(), outcome = 'canceled',
    content = '{}'::jsonb, error = '',
    revision = background.revision + 1, updated_at = now()
  WHERE background.workspace_id = @workspace_id
    AND background.agent_name = @agent_name AND background.session_id = @session_id
    AND background.origin <> 'user' AND background.completed_at IS NULL
)
UPDATE chat_inputs AS inputs SET state = 'recovered', error = '',
  revision = inputs.revision + 1, updated_at = now()
WHERE inputs.workspace_id = @workspace_id
  AND inputs.agent_name = @agent_name AND inputs.session_id = @session_id
  AND inputs.origin = 'user' AND inputs.state IN ('queued', 'failed')
  AND inputs.message_id = '';

-- name: GatewayNotifyChatInputs :exec
SELECT pg_notify('agentz_chat_sessions', @workspace_id::text ||
  COALESCE((SELECT '/' || p.owner_id FROM coding_threads t
    JOIN coding_worktrees tree ON tree.id = t.worktree_id
    JOIN coding_projects p ON p.id = tree.project_id
    WHERE t.workspace_id = @workspace_id AND t.agent_name = @agent_name AND t.session_id = @session_id),
 ''));

-- name: GatewayHeadChatInput :one
SELECT * FROM chat_inputs
WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND session_id = @session_id
  AND state IN ('queued', 'sending', 'failed') AND (origin = 'user' OR completed_at IS NULL)
ORDER BY CASE
  WHEN state = 'sending' OR message_id <> '' AND state = 'failed' THEN 0
  WHEN origin = 'user' AND delivery = 'steer' AND state = 'queued' THEN 1
  WHEN origin = 'user' THEN 2
  ELSE 3
END, sequence
LIMIT 1;

-- name: GatewayGetDelegationGrant :one
SELECT sqlc.embed(g), a.organization_id AS agent_organization_id, a.workspace_id, a.user_id AS agent_user_id, a.kind,
  (w.id IS NOT NULL)::boolean AS workspace_ready, access.policies, app.policies AS app_policies,
  (@session_id::text = '' OR EXISTS (
    SELECT 1 FROM sessions WHERE id = @session_id AND user_id = g.user_id AND expires_at > now()
  ))::boolean AS session_active,
  (@key_hash::text = '' OR EXISTS (
    SELECT 1 FROM delegation_api_keys k WHERE k.hash = @key_hash AND k.grant_id = g.id
      AND (k.expires_at IS NULL OR k.expires_at > now())
  ))::boolean AS key_active,
  authority.placements::jsonb AS placements,
  authority.inference_workspaces::text[] AS inference_workspaces,
  authority.mcp_workspaces::text[] AS mcp_workspaces
FROM delegation_grants g
JOIN oauth_clients c ON c.client_id = g.client_id AND c.disabled IS NOT TRUE AND g.scopes <@ c.scopes
LEFT JOIN external_agents a ON a.client_id = g.client_id
LEFT JOIN workspaces w ON w.id = a.workspace_id AND w.organization_id = a.organization_id
  AND w.deleted_at IS NULL AND w.state = 'ready'
LEFT JOIN guardrail_client_access access ON access.client_id = a.client_id
  AND access.organization_id = a.organization_id AND access.workspace_id = a.workspace_id
CROSS JOIN LATERAL (
  SELECT min(coalesce(ws.installation_id::text, '')) AS installation_id,
    jsonb_object_agg(ws.id, jsonb_build_object(
      'installation', ws.installation_id, 'uid', ws.worker_uid
    )) AS placements,
    array_agg(DISTINCT ws.id) FILTER (WHERE p.resource = 'inference_provider' OR
      (r.immutable AND ((r.system_role = 'superadmin' AND r.workspace_id IS NULL) OR
        (r.system_role = 'workspace_admin' AND r.workspace_id = ws.id)))) AS inference_workspaces,
    array_agg(DISTINCT ws.id) FILTER (WHERE p.resource = 'mcp_connection' OR
      (r.immutable AND ((r.system_role = 'superadmin' AND r.workspace_id IS NULL) OR
        (r.system_role = 'workspace_admin' AND r.workspace_id = ws.id)))) AS mcp_workspaces
  FROM members m
  JOIN member_role_assignments ma ON ma.member_id = m.id AND ma.organization_id = m.organization_id AND ma.user_id = m.user_id
  JOIN role_scopes r ON r.role_id = ma.role_id AND r.organization_id = ma.organization_id
  JOIN workspaces ws ON ws.organization_id = r.organization_id AND (r.workspace_id IS NULL OR r.workspace_id = ws.id)
  LEFT JOIN permission_grants p ON p.role_id = r.role_id AND p.organization_id = r.organization_id
    AND p.workspace_id = ws.id AND p.action = 'delegate'
  WHERE m.user_id = g.user_id AND m.organization_id = coalesce(a.organization_id, g.organization_id)
    AND m.disabled_at IS NULL AND ws.deleted_at IS NULL AND ws.state = 'ready'
    AND ws.id = ANY(CASE WHEN a.workspace_id IS NOT NULL THEN ARRAY[a.workspace_id]
      ELSE ARRAY(SELECT item->>'workspace_id' FROM jsonb_array_elements(
        coalesce(g.selection->'models', '[]') || coalesce(g.selection->'mcp', '[]')
      ) item) END)
) authority
LEFT JOIN application_guardrails app ON app.client_id = c.client_id AND c.reference_id = g.organization_id
  AND coalesce(app.installation_id::text, '') = authority.installation_id
WHERE g.id = sqlc.arg(id) AND g.client_id = sqlc.arg(client_id)
  AND g.user_id = sqlc.arg(user_id)
  AND (
    sqlc.arg(origin)::text = ''
    OR (
      c.application_type = 'web' AND c.token_endpoint_auth_method = 'none'
      AND EXISTS (
        SELECT 1 FROM oauth_client_origins o
        WHERE o.client_id = c.client_id AND o.origin = sqlc.arg(origin)
      )
    )
  )
  AND g.approved_at IS NOT NULL AND g.revoked_at IS NULL
  AND (
    (g.selection->'models' = '[]'::jsonb AND g.selection->'mcp' = '[]'::jsonb)
    OR EXISTS (
      SELECT 1 FROM organization_delegation d
      JOIN members m ON m.organization_id = d.organization_id
      WHERE d.organization_id = g.organization_id AND d.enabled
        AND m.user_id = g.user_id AND m.disabled_at IS NULL
    )
  );

-- name: GatewayDelegationProviders :many
-- A pending edit or deletion can already have reached the worker.
SELECT DISTINCT ON (name) name, revision, outcome
FROM configuration_changes
WHERE organization_id = @organization_id AND installation_id = @installation_id
  AND workspace_id = @workspace_id AND owner_uid = @owner_uid
  AND kind = 'InferenceProvider' AND name = ANY(@names::text[])
  AND (outcome IN ('saved', 'deleted') OR outcome = 'pending')
ORDER BY name, sequence DESC;

-- name: GatewayGetDelegationAPIKeyGrant :one
-- Use is recorded in the lookup's round trip, at most every five minutes per
-- key, so busy keys do not write a row per request. Checking the target row
-- lets concurrent requests skip the update once one of them has made it.
WITH key AS (
  SELECT k.id AS key_id, g.id, g.client_id, g.user_id, g.scopes
  FROM delegation_api_keys k
  JOIN delegation_grants g ON g.id = k.grant_id
  WHERE k.hash = sqlc.arg(hash) AND g.revoked_at IS NULL
    AND (k.expires_at IS NULL OR k.expires_at > now())
), used AS (
  UPDATE delegation_api_keys SET last_used_at = now()
  WHERE id = (SELECT key_id FROM key)
    AND (last_used_at IS NULL OR last_used_at < now() - interval '5 minutes')
)
SELECT id, client_id, user_id, scopes FROM key;

-- name: GatewayGetExternalAgent :one
SELECT * FROM external_agents WHERE client_id = sqlc.arg(client_id);

-- name: GatewayListExternalAgentMCP :many
SELECT g.* FROM delegation_grants g
JOIN oauth_clients c ON c.client_id = g.client_id AND c.disabled IS NOT TRUE AND g.scopes <@ c.scopes
JOIN organization_delegation d ON d.organization_id = g.organization_id AND d.enabled
WHERE g.client_id = sqlc.arg(client_id) AND g.user_id = sqlc.arg(user_id)
  AND g.organization_id = sqlc.arg(organization_id)
  AND g.approved_at IS NOT NULL AND g.revoked_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM delegation_api_keys k WHERE k.grant_id = g.id AND k.expires_at <= now())
  AND g.scopes @> ARRAY['mcp:use']::text[] AND g.selection->'mcp' <> '[]'::jsonb;

-- name: GatewayReserveDelegatedRequest :execrows
INSERT INTO delegated_requests (grant_id, key_hash)
VALUES (@grant_id, @key_hash) ON CONFLICT DO NOTHING;

-- name: GatewayDelegationWorkers :many
SELECT c.installation_id, i.organization_id
FROM cluster_connections c
JOIN installations i ON i.id = c.installation_id
JOIN cluster_enrollments e ON e.id = c.enrollment_id AND e.retired_at IS NULL
WHERE c.expires_at > now() AND c.report_sequence > 0;

-- name: GatewayListDelegationGrants :many
SELECT sqlc.embed(g), COALESCE(c.name, c.client_id)::text AS app_name,
 COALESCE(e.kind::text, '')::text AS agent_kind, COALESCE(k.id, '')::text AS api_key_id
FROM delegation_grants g
JOIN oauth_clients c ON c.client_id = g.client_id AND c.disabled IS NOT TRUE AND g.scopes <@ c.scopes
LEFT JOIN delegation_api_keys k ON k.grant_id = g.id
LEFT JOIN external_agents e ON e.client_id = g.client_id
  AND e.organization_id = g.organization_id AND e.user_id = g.user_id
WHERE g.approved_at IS NOT NULL AND g.revoked_at IS NULL
  AND (k.expires_at IS NULL OR k.expires_at > now())
  AND (
    (g.selection->'models' = '[]'::jsonb AND g.selection->'mcp' = '[]'::jsonb)
    OR EXISTS (
      SELECT 1 FROM organization_delegation d
      JOIN members m ON m.organization_id = d.organization_id
      WHERE d.organization_id = g.organization_id AND d.enabled
        AND m.user_id = g.user_id AND m.disabled_at IS NULL
    )
  );

-- name: GatewayCheckDelegationMCPSession :one
SELECT EXISTS (
  SELECT 1 FROM delegation_mcp_sessions
  WHERE id = sqlc.arg(id) AND grant_id = sqlc.arg(grant_id) AND expires_at > now()
);

-- name: GatewaySaveDelegationMCPSession :execrows
INSERT INTO delegation_mcp_sessions (id, grant_id, expires_at)
VALUES (sqlc.arg(id), sqlc.arg(grant_id), sqlc.arg(expires_at))
ON CONFLICT (id) DO UPDATE SET expires_at = EXCLUDED.expires_at
WHERE delegation_mcp_sessions.grant_id = EXCLUDED.grant_id;

-- name: GatewayDeleteDelegationMCPSession :exec
DELETE FROM delegation_mcp_sessions
WHERE id = sqlc.arg(id) AND grant_id = sqlc.arg(grant_id);

-- name: GatewayCheckDelegationOrigin :one
SELECT EXISTS (
  SELECT 1 FROM oauth_client_origins o
  JOIN oauth_clients c ON c.client_id = o.client_id
  WHERE o.origin = sqlc.arg(origin) AND c.disabled IS NOT TRUE
    AND c.application_type = 'web' AND c.token_endpoint_auth_method = 'none'
);

-- name: GatewayPruneDelegationSessions :exec
DELETE FROM delegation_mcp_sessions WHERE expires_at <= now();

-- name: GatewayPruneDelegationTransactions :exec
DELETE FROM delegation_transactions WHERE expires_at <= now();

-- name: GatewayGetBrowserSessionExpiry :one
SELECT (expires_at AT TIME ZONE 'UTC')::timestamptz AS expires_at
FROM sessions
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
  AND expires_at AT TIME ZONE 'UTC' > now();

-- name: GatewayListLensApps :many
WITH subjects AS (
 SELECT op.client_id, op.app_name AS name, op.agent_kind, op.user_id, MAX(op.start_time) AS last_seen
 FROM observer_app_operations op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
 GROUP BY op.client_id, op.app_name, op.agent_kind, op.user_id
 UNION ALL
 SELECT g.client_id, COALESCE(c.name, c.client_id)::text, COALESCE(e.kind::text, ''), g.user_id, now()
 FROM delegation_grants g JOIN oauth_clients c ON c.client_id = g.client_id
 LEFT JOIN external_agents e ON e.client_id = g.client_id AND e.organization_id = g.organization_id
   AND e.workspace_id = sqlc.arg(workspace_id)
 WHERE g.organization_id = sqlc.arg(organization_id)
   AND g.approved_at IS NOT NULL AND g.revoked_at IS NULL AND c.disabled IS NOT TRUE
   AND EXISTS (
    SELECT 1 FROM jsonb_array_elements((g.selection->'models') || (g.selection->'mcp')) AS selected
    WHERE selected->>'workspace_id' = sqlc.arg(workspace_id)
   )
 UNION ALL
 SELECT e.client_id, COALESCE(c.name, e.client_id)::text, e.kind::text, e.user_id, now()
 FROM external_agents e LEFT JOIN oauth_clients c ON c.client_id = e.client_id
 WHERE e.organization_id = sqlc.arg(organization_id) AND e.workspace_id = sqlc.arg(workspace_id)
), latest AS (
 SELECT DISTINCT ON (client_id) client_id, name FROM subjects ORDER BY client_id, last_seen DESC, name
), kinds AS (
 SELECT client_id, MAX(NULLIF(agent_kind, ''))::text AS agent_kind FROM subjects GROUP BY client_id
), sources AS (
 -- Members share an app, so each member's use is its own source. An
 -- external agent is its owner's, and only while registered here.
 SELECT DISTINCT subjects.client_id, subjects.user_id FROM subjects
 JOIN kinds ON kinds.client_id = subjects.client_id WHERE kinds.agent_kind IS NULL
 UNION ALL
 SELECT owner.client_id, owner.user_id FROM external_agents owner
 WHERE owner.organization_id = sqlc.arg(organization_id) AND owner.workspace_id = sqlc.arg(workspace_id)
)
SELECT latest.client_id, COALESCE(c.name, latest.name)::text AS name, COALESCE(kinds.agent_kind, '')::text AS agent_kind,
 source.user_id::text AS user_id, COALESCE(u.name, '')::text AS user_name,
 COALESCE(u.email, '')::text AS user_email, u.image AS user_image
FROM latest JOIN kinds ON kinds.client_id = latest.client_id
JOIN sources source ON source.client_id = latest.client_id
LEFT JOIN oauth_clients c ON c.client_id = latest.client_id
LEFT JOIN users u ON u.id = source.user_id
ORDER BY COALESCE(c.name, latest.name), latest.client_id, u.name, source.user_id;

-- name: GatewayLensAppExists :one
SELECT EXISTS (
 SELECT 1 FROM observer_app_operations op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id)
   AND (EXISTS (
    SELECT 1 FROM external_agents e
    WHERE e.client_id = op.client_id AND e.organization_id = op.organization_id
      AND e.workspace_id = op.workspace_id
   ) OR NOT EXISTS (
    SELECT 1 FROM observer_app_operations native
    WHERE native.organization_id = sqlc.arg(organization_id) AND native.workspace_id = sqlc.arg(workspace_id)
      AND native.client_id = sqlc.arg(client_id) AND native.agent_kind <> ''
   ))
 UNION ALL
 SELECT 1 FROM delegation_grants g JOIN oauth_clients c ON c.client_id = g.client_id
 WHERE g.organization_id = sqlc.arg(organization_id) AND g.client_id = sqlc.arg(client_id)
   AND g.approved_at IS NOT NULL AND g.revoked_at IS NULL AND c.disabled IS NOT TRUE
   AND EXISTS (
    SELECT 1 FROM jsonb_array_elements((g.selection->'models') || (g.selection->'mcp')) AS selected
    WHERE selected->>'workspace_id' = sqlc.arg(workspace_id)
   )
 UNION ALL
 SELECT 1 FROM external_agents e
 WHERE e.organization_id = sqlc.arg(organization_id) AND e.workspace_id = sqlc.arg(workspace_id)
   AND e.client_id = sqlc.arg(client_id)
) AS exists;

-- name: GatewayGetLensApp :one
WITH subjects AS (
 SELECT op.client_id, op.app_name AS name, op.agent_kind, MAX(op.start_time) AS last_seen
 FROM observer_app_operations op
 WHERE op.client_id = sqlc.arg(client_id) AND op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
 GROUP BY op.client_id, op.app_name, op.agent_kind
 UNION ALL
 SELECT g.client_id, COALESCE(c.name, c.client_id)::text, COALESCE(e.kind::text, ''), now()
 FROM delegation_grants g JOIN oauth_clients c ON c.client_id = g.client_id
 LEFT JOIN external_agents e ON e.client_id = g.client_id AND e.organization_id = g.organization_id
   AND e.workspace_id = sqlc.arg(workspace_id)
 WHERE g.client_id = sqlc.arg(client_id) AND g.organization_id = sqlc.arg(organization_id)
   AND g.approved_at IS NOT NULL AND g.revoked_at IS NULL AND c.disabled IS NOT TRUE
   AND EXISTS (
    SELECT 1 FROM jsonb_array_elements((g.selection->'models') || (g.selection->'mcp')) AS selected
    WHERE selected->>'workspace_id' = sqlc.arg(workspace_id)
   )
 UNION ALL
 SELECT e.client_id, COALESCE(c.name, e.client_id)::text, e.kind::text, now()
 FROM external_agents e LEFT JOIN oauth_clients c ON c.client_id = e.client_id
 WHERE e.client_id = sqlc.arg(client_id) AND e.organization_id = sqlc.arg(organization_id) AND e.workspace_id = sqlc.arg(workspace_id)
), latest AS (
 SELECT DISTINCT ON (client_id) client_id, name FROM subjects ORDER BY client_id, last_seen DESC, name
), kinds AS (
 SELECT client_id, MAX(NULLIF(agent_kind, ''))::text AS agent_kind FROM subjects GROUP BY client_id
)
SELECT latest.client_id, COALESCE(c.name, latest.name)::text AS name, COALESCE(kinds.agent_kind, '')::text AS agent_kind
FROM latest JOIN kinds ON kinds.client_id = latest.client_id LEFT JOIN oauth_clients c ON c.client_id = latest.client_id
LEFT JOIN external_agents e ON e.client_id = latest.client_id
 AND e.organization_id = sqlc.arg(organization_id) AND e.workspace_id = sqlc.arg(workspace_id)
WHERE kinds.agent_kind IS NULL OR e.client_id IS NOT NULL
LIMIT 1;

-- name: GatewayListAppSessions :many
WITH sessions AS (
 SELECT session_id, MAX(end_time)::timestamptz AS last_seen
 FROM observer_app_operations
 WHERE organization_id = sqlc.arg(organization_id) AND workspace_id = sqlc.arg(workspace_id)
   AND client_id = sqlc.arg(client_id) AND agent_kind IN ('claude', 'codex', 'github-copilot-cli', 'github-copilot-desktop', 'chatgpt-desktop', 'claude-desktop', 'microsoft-copilot-studio')
   AND (agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR native)
   AND session_id <> '' AND run_id IS NULL AND resource_kind <> 'tool'
   AND (sqlc.arg(session_id)::text = '' OR session_id = sqlc.arg(session_id))
 GROUP BY session_id
)
SELECT session_id, last_seen FROM sessions
WHERE NOT sqlc.arg(cursor_set)::boolean
  OR (last_seen, session_id) < (sqlc.arg(cursor_last_seen)::timestamptz, sqlc.arg(cursor_session_id)::text)
ORDER BY last_seen DESC, session_id DESC LIMIT sqlc.arg(page_size);

-- name: GatewayListAppTraces :many
WITH identities AS (
 SELECT op.id AS root_id, op.trace_id, op.start_time AS started_at
 FROM observer_app_operations op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id) AND op.resource_kind = 'turn' AND op.run_id IS NULL
   AND (sqlc.arg(session_id)::text = '' OR op.session_id = sqlc.arg(session_id))
   AND (sqlc.arg(user_id)::text = '' OR op.user_id = sqlc.arg(user_id))
   AND op.start_time >= sqlc.arg(started_after)::timestamptz AND op.start_time <= sqlc.arg(started_before)::timestamptz
 UNION ALL
 SELECT NULL::bigint AS root_id, op.trace_id, MIN(op.start_time)::timestamptz AS started_at
 FROM observer_app_operations op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id) AND op.run_id IS NULL AND op.resource_kind IN ('inference', 'mcp')
   AND (op.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR op.native)
   AND (sqlc.arg(user_id)::text = '' OR op.user_id = sqlc.arg(user_id))
   AND op.start_time >= sqlc.arg(started_after)::timestamptz AND op.start_time <= sqlc.arg(started_before)::timestamptz
 GROUP BY op.trace_id
 -- Limit aggregation to the selected range without moving a trace's true start.
 HAVING NOT EXISTS (
   SELECT 1 FROM observer_app_operations earlier
   WHERE earlier.organization_id = sqlc.arg(organization_id) AND earlier.workspace_id = sqlc.arg(workspace_id)
     AND earlier.client_id = sqlc.arg(client_id) AND earlier.trace_id = op.trace_id
     AND earlier.run_id IS NULL AND earlier.resource_kind IN ('inference', 'mcp')
     AND (earlier.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR earlier.native)
     AND earlier.start_time < sqlc.arg(started_after)::timestamptz
 ) AND (sqlc.arg(session_id)::text = '' OR EXISTS (
   SELECT 1 FROM observer_app_operations session
   WHERE session.organization_id = sqlc.arg(organization_id) AND session.workspace_id = sqlc.arg(workspace_id)
     AND session.client_id = sqlc.arg(client_id) AND session.trace_id = op.trace_id
     AND session.run_id IS NULL AND session.resource_kind IN ('inference', 'mcp')
     AND (session.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR session.native)
     AND session.session_id = sqlc.arg(session_id)
 ))
), candidates AS MATERIALIZED (
 SELECT * FROM identities
 WHERE NOT sqlc.arg(cursor_set)::boolean
   OR (started_at, trace_id) < (sqlc.arg(cursor_started_at)::timestamptz, sqlc.arg(cursor_trace_id)::bytea)
 ORDER BY started_at DESC, trace_id DESC LIMIT sqlc.arg(page_size)
), members AS MATERIALIZED (
 SELECT candidate.trace_id AS logical_trace_id, candidate.started_at, op.id
 FROM candidates candidate JOIN observer_app_operations op
   ON op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id)
   AND (op.run_id = candidate.root_id OR op.id = candidate.root_id
     OR (candidate.root_id IS NULL AND op.run_id IS NULL AND op.trace_id = candidate.trace_id))
)
SELECT members.logical_trace_id AS trace_id, members.started_at, MIN(span.agent_kind)::text AS agent_kind,
 MAX(span.end_time)::timestamptz AS ended_at,
 (ARRAY_AGG(span.span_id ORDER BY span.resource_kind <> 'turn', span.start_time, span.id))[1]::bytea AS root_span_id,
 (EXTRACT(EPOCH FROM MAX(span.end_time) - members.started_at) * 1000000000)::bigint AS duration_ns,
 COUNT(*)::bigint AS span_count,
 COUNT(*) FILTER (WHERE span.resource_kind <> 'turn' AND span.status_code = 'ERROR')::bigint AS error_count,
 COUNT(*) FILTER (WHERE span.span_class = 'tool')::bigint AS tool_count,
 COUNT(*) FILTER (WHERE span.span_class = 'llm')::bigint AS model_count,
 COALESCE(SUM(span.input_tokens) FILTER (WHERE span.span_class = 'llm'), 0)::bigint AS input_tokens,
 COUNT(span.input_tokens) FILTER (WHERE span.span_class = 'llm') > 0
   AND COUNT(span.input_tokens) FILTER (WHERE span.span_class = 'llm') = COUNT(*) FILTER (WHERE span.span_class = 'llm') AS input_tokens_known,
 COALESCE(SUM(span.output_tokens) FILTER (WHERE span.span_class = 'llm'), 0)::bigint AS output_tokens,
 COUNT(span.output_tokens) FILTER (WHERE span.span_class = 'llm') > 0
   AND COUNT(span.output_tokens) FILTER (WHERE span.span_class = 'llm') = COUNT(*) FILTER (WHERE span.span_class = 'llm') AS output_tokens_known,
 COALESCE(SUM(span.cached_input_tokens) FILTER (WHERE span.span_class = 'llm'), 0)::bigint AS cached_input_tokens,
 COUNT(span.cached_input_tokens) FILTER (WHERE span.span_class = 'llm') > 0
   AND COUNT(span.cached_input_tokens) FILTER (WHERE span.span_class = 'llm') = COUNT(*) FILTER (WHERE span.span_class = 'llm') AS cached_input_tokens_known,
 COALESCE(SUM(span.cached_write_tokens) FILTER (WHERE span.span_class = 'llm'), 0)::bigint AS cached_write_tokens,
 COUNT(span.cached_write_tokens) FILTER (WHERE span.span_class = 'llm') > 0
   AND COUNT(span.cached_write_tokens) FILTER (WHERE span.span_class = 'llm') = COUNT(*) FILTER (WHERE span.span_class = 'llm') AS cached_write_tokens_known,
 COALESCE(SUM(span.cost_usd) FILTER (WHERE span.span_class = 'llm'), 0)::double precision AS cost_usd,
 COUNT(span.cost_usd) FILTER (WHERE span.span_class = 'llm') > 0
   AND COUNT(span.cost_usd) FILTER (WHERE span.span_class = 'llm') = COUNT(*) FILTER (WHERE span.span_class = 'llm') AS cost_usd_known,
 CASE WHEN BOOL_OR(span.status_code = 'ERROR') THEN 'ERROR' WHEN MIN(span.agent_kind) = 'microsoft-copilot-studio' THEN 'UNSET' ELSE 'OK' END::text AS status_code,
 MAX(span.ingested_at)::timestamptz AS updated_at
FROM members JOIN observer_app_spans span ON span.id = members.id
WHERE span.visible
GROUP BY members.logical_trace_id, members.started_at
ORDER BY members.started_at DESC, members.logical_trace_id DESC;

-- name: GatewayGetAppTraceChart :many
WITH identities AS (
 SELECT op.id AS root_id, op.trace_id, op.start_time AS started_at
 FROM observer_app_operations op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id) AND op.resource_kind = 'turn' AND op.run_id IS NULL
   AND (sqlc.arg(session_id)::text = '' OR op.session_id = sqlc.arg(session_id))
   AND (sqlc.arg(user_id)::text = '' OR op.user_id = sqlc.arg(user_id))
   AND op.start_time >= sqlc.arg(started_after)::timestamptz AND op.start_time <= sqlc.arg(started_before)::timestamptz
 UNION ALL
 SELECT NULL::bigint AS root_id, op.trace_id, MIN(op.start_time)::timestamptz AS started_at
 FROM observer_app_operations op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id) AND op.run_id IS NULL AND op.resource_kind IN ('inference', 'mcp')
   AND (op.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR op.native)
   AND (sqlc.arg(user_id)::text = '' OR op.user_id = sqlc.arg(user_id))
   AND op.start_time >= sqlc.arg(started_after)::timestamptz AND op.start_time <= sqlc.arg(started_before)::timestamptz
 GROUP BY op.trace_id
 -- Limit aggregation to the selected range without moving a trace's true start.
 HAVING NOT EXISTS (
   SELECT 1 FROM observer_app_operations earlier
   WHERE earlier.organization_id = sqlc.arg(organization_id) AND earlier.workspace_id = sqlc.arg(workspace_id)
     AND earlier.client_id = sqlc.arg(client_id) AND earlier.trace_id = op.trace_id
     AND earlier.run_id IS NULL AND earlier.resource_kind IN ('inference', 'mcp')
     AND (earlier.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR earlier.native)
     AND earlier.start_time < sqlc.arg(started_after)::timestamptz
 ) AND (sqlc.arg(session_id)::text = '' OR EXISTS (
   SELECT 1 FROM observer_app_operations session
   WHERE session.organization_id = sqlc.arg(organization_id) AND session.workspace_id = sqlc.arg(workspace_id)
     AND session.client_id = sqlc.arg(client_id) AND session.trace_id = op.trace_id
     AND session.run_id IS NULL AND session.resource_kind IN ('inference', 'mcp')
     AND (session.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR session.native)
     AND session.session_id = sqlc.arg(session_id)
 ))
)
SELECT date_trunc('hour', started_at)::timestamptz AS time, COUNT(*)::bigint AS count
FROM identities GROUP BY time ORDER BY time;

-- name: GatewayListAppSpans :many
WITH roots AS MATERIALIZED (
 SELECT root.id FROM observer_app_operations root
 WHERE root.organization_id = sqlc.arg(organization_id) AND root.workspace_id = sqlc.arg(workspace_id)
   AND root.client_id = sqlc.arg(client_id) AND root.trace_id = sqlc.arg(trace_id) AND root.resource_kind = 'turn'
), candidates AS MATERIALIZED (
 SELECT op.id FROM observer_app_operations op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id) AND op.run_id IS NULL AND op.trace_id = sqlc.arg(trace_id)
 UNION ALL
 SELECT op.id FROM roots JOIN observer_app_operations op ON op.run_id = roots.id
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.client_id = sqlc.arg(client_id)
)
SELECT sqlc.embed(span) FROM candidates JOIN observer_app_spans span ON span.id = candidates.id
WHERE span.visible AND (NOT sqlc.arg(cursor_set)::boolean
  OR (span.resource_kind <> 'turn', span.start_time, span.id)
    > (sqlc.arg(cursor_non_root)::boolean, sqlc.arg(cursor_start_time)::timestamptz, sqlc.arg(cursor_id)::bigint))
ORDER BY span.resource_kind <> 'turn', span.start_time, span.id LIMIT sqlc.arg(page_size);

-- name: GatewayGetAppOperations :many
-- A tool call read from a model response has no content of its own. Its
-- arguments belong to that response and its result to a later request.
SELECT sqlc.embed(span),
 (span.resource_kind = 'tool' AND NOT span.native)::boolean AS derived,
 captured.trace_id AS captured_trace_id, captured.span_id AS captured_span_id,
 captured.start_time AS captured_start_time, captured.installation_id AS captured_installation_id,
 captured.detail_expires_at AS captured_expires_at,
 source.trace_id AS result_trace_id, source.span_id AS result_span_id,
 source.start_time AS result_start_time, source.installation_id AS result_installation_id,
 source.detail_expires_at AS result_expires_at,
 result.protocol AS result_protocol, result.source_ordinal AS result_ordinal,
 CASE WHEN NOT sqlc.arg(recording)::boolean OR span.id = sqlc.arg(prompt_operation_id)::bigint
   THEN COALESCE(payload.input_messages, 'null'::jsonb) ELSE 'null'::jsonb END::jsonb AS input_messages,
 CASE WHEN sqlc.arg(recording)::boolean AND span.resource_kind = 'inference' AND NOT span.native
   AND payload.output_messages <> 'null'::jsonb
   THEN jsonb_build_object('completion', payload.output_messages->'completion')
   ELSE COALESCE(payload.output_messages, 'null'::jsonb) END::jsonb AS output_messages,
 COALESCE(payload.tool_arguments, 'null'::jsonb)::jsonb AS tool_arguments,
 CASE WHEN span.resource_kind = 'tool' AND NOT span.native THEN COALESCE(
   CASE result.protocol
     WHEN 'messages' THEN (jsonb_path_query_array(result_payload.input_messages,
       '$.messages[*] ? (@.role == "user").content[*] ? (@.type == "tool_result")') -> (result.source_ordinal - 1)::int) -> 'content'
     WHEN 'responses' THEN (jsonb_path_query_array(result_payload.input_messages,
       '$.input[*] ? (@.type == "function_call_output" || @.type == "custom_tool_call_output")') -> (result.source_ordinal - 1)::int) -> 'output'
     WHEN 'chat' THEN (jsonb_path_query_array(result_payload.input_messages,
       '$.messages[*] ? (@.role == "tool")') -> (result.source_ordinal - 1)::int) -> 'content'
   END, 'null'::jsonb)
   ELSE COALESCE(payload.tool_result, 'null'::jsonb) END::jsonb AS tool_result,
 COALESCE(payload.tool_error, 'null'::jsonb)::jsonb AS tool_error
FROM observer_app_spans span
LEFT JOIN observer_app_operation_payloads payload ON payload.operation_id = span.id
LEFT JOIN observer_app_tool_results result ON result.id = span.result_id
LEFT JOIN observer_app_operation_payloads result_payload ON result_payload.operation_id = result.source_operation_id
LEFT JOIN observer_app_operations captured ON captured.id =
  CASE WHEN span.resource_kind = 'tool' AND NOT span.native THEN span.source_operation_id ELSE span.id END
LEFT JOIN observer_app_operations source ON source.id = result.source_operation_id
WHERE span.organization_id = sqlc.arg(organization_id) AND span.workspace_id = sqlc.arg(workspace_id)
  AND span.client_id = sqlc.arg(client_id) AND span.id = ANY(sqlc.arg(operation_ids)::bigint[])
ORDER BY array_position(sqlc.arg(operation_ids)::bigint[], span.id);

-- name: GatewayGetAppMCPGraph :many
WITH selected AS (
 SELECT op.resource_uid, op.resource_name, op.resource_namespace, op.tool_name, op.duration_ns, op.status_code, op.start_time, op.agent_kind, op.operation_name FROM observer_app_spans op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.visible AND op.client_id = sqlc.arg(client_id) AND (op.resource_kind = 'mcp' OR (op.agent_kind = 'microsoft-copilot-studio' AND op.resource_kind = 'tool' AND op.operation_name IN ('allow_tool', 'block_tool')))
   AND op.start_time >= sqlc.arg(start_time_after) AND op.start_time < sqlc.arg(start_time_before)
   AND (sqlc.arg(user_id)::text = '' OR op.user_id = sqlc.arg(user_id))
   AND sqlc.arg(session_id)::text = ''
 UNION ALL
 SELECT op.resource_uid, op.resource_name, op.resource_namespace, op.tool_name, op.duration_ns, op.status_code, op.start_time, op.agent_kind, op.operation_name FROM observer_app_spans op
 WHERE op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.visible AND op.client_id = sqlc.arg(client_id) AND (op.resource_kind = 'mcp' OR (op.agent_kind = 'microsoft-copilot-studio' AND op.resource_kind = 'tool' AND op.operation_name IN ('allow_tool', 'block_tool')))
   AND op.start_time >= sqlc.arg(start_time_after) AND op.start_time < sqlc.arg(start_time_before)
   AND (sqlc.arg(user_id)::text = '' OR op.user_id = sqlc.arg(user_id))
   AND sqlc.arg(session_id)::text <> '' AND op.session_id = sqlc.arg(session_id)
 UNION ALL
 SELECT op.resource_uid, op.resource_name, op.resource_namespace, op.tool_name, op.duration_ns, op.status_code, op.start_time, op.agent_kind, op.operation_name FROM observer_app_operations run JOIN observer_app_spans op ON op.run_id = run.id
 WHERE run.organization_id = sqlc.arg(organization_id) AND run.workspace_id = sqlc.arg(workspace_id)
   AND run.client_id = sqlc.arg(client_id) AND run.resource_kind = 'turn'
   AND run.session_id = sqlc.arg(session_id) AND sqlc.arg(session_id)::text <> ''
   AND op.organization_id = sqlc.arg(organization_id) AND op.workspace_id = sqlc.arg(workspace_id)
   AND op.visible AND op.client_id = sqlc.arg(client_id) AND (op.resource_kind = 'mcp' OR (op.agent_kind = 'microsoft-copilot-studio' AND op.resource_kind = 'tool' AND op.operation_name IN ('allow_tool', 'block_tool'))) AND op.session_id = ''
   AND op.start_time >= sqlc.arg(start_time_after) AND op.start_time < sqlc.arg(start_time_before)
   AND (sqlc.arg(user_id)::text = '' OR op.user_id = sqlc.arg(user_id))
)
SELECT op.resource_uid, op.resource_name, op.resource_namespace, op.tool_name,
 COALESCE(AVG(op.duration_ns::double precision / 1000000) FILTER (WHERE op.agent_kind <> 'microsoft-copilot-studio'), 0)::double precision AS avg_latency_ms,
 COUNT(*) FILTER (WHERE op.operation_name = 'allow_tool')::bigint AS allowed_count,
 COUNT(*) FILTER (WHERE op.operation_name = 'block_tool')::bigint AS blocked_count,
 COUNT(*) FILTER (WHERE op.agent_kind <> 'microsoft-copilot-studio' AND op.status_code <> 'ERROR')::bigint AS success_count,
 COUNT(*) FILTER (WHERE op.agent_kind <> 'microsoft-copilot-studio' AND op.status_code = 'ERROR')::bigint AS failed_count,
 MAX(op.start_time)::timestamptz AS last_called_at
FROM selected op
GROUP BY op.resource_uid, op.resource_name, op.resource_namespace, op.tool_name
ORDER BY op.resource_namespace, op.resource_name, op.tool_name;

-- name: GatewayFindGuardrailTraceSource :many
-- Each match kind has its own arm so every lookup stays an index probe.
WITH event AS (
  SELECT ev.*, w.namespace, w.type::text AS workspace_type
  FROM observer_guardrail_events ev
  JOIN workspaces w ON w.organization_id = ev.organization_id
    AND w.deleted_at IS NULL
    AND w.id = ev.workspace_id
  WHERE ev.id = sqlc.arg(event_id)
    AND ev.organization_id = sqlc.arg(organization_id)
    AND ev.expires_at > now()
), candidates AS (
  SELECT event.workspace_id, event.namespace, event.workspace_type,
    sp.agent_name, ''::text AS client_id, ''::text AS user_id, sp.session_id,
    sp.trace_id, sp.span_id, sp.id AS operation_id, true AS listed, 0 AS priority
  FROM event
  JOIN observer_trace_spans sp ON sp.tenant_namespace = event.namespace
    AND sp.agent_name = event.agent_name
    AND sp.trace_id = event.trace_id AND sp.span_id = event.span_id
  WHERE event.agent_name <> '' AND sp.span_class = 'llm'
  UNION ALL
  SELECT event.workspace_id, event.namespace, event.workspace_type,
    sp.agent_name, '', '', sp.session_id,
    sp.trace_id, sp.span_id, sp.id, true, 1
  FROM event
  JOIN observer_trace_spans sp ON sp.tenant_namespace = event.namespace
    AND sp.agent_name = event.agent_name
    AND sp.session_id = event.session_id
    AND event.occurred_at >= sp.start_time AND event.occurred_at <= sp.end_time
  WHERE event.agent_name <> '' AND event.session_id <> '' AND sp.span_class = 'llm'
  UNION ALL
  SELECT event.workspace_id, event.namespace, event.workspace_type,
    '', op.client_id, op.user_id, op.session_id,
    coalesce(run.trace_id, op.trace_id), op.span_id, op.id,
    -- Lens records unparented Copilot gateway calls only through native telemetry.
    op.run_id IS NOT NULL OR op.native OR op.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop'),
    op.priority
  FROM event
  CROSS JOIN LATERAL (
    SELECT exact.*, 0 AS priority
    FROM observer_app_operations exact
    WHERE exact.organization_id = event.organization_id AND exact.workspace_id = event.workspace_id
      AND exact.client_id = event.client_id
      AND exact.trace_id = event.trace_id AND exact.span_id = event.span_id
    UNION ALL
    SELECT nearby.*, 1
    FROM observer_app_operations nearby
    WHERE nearby.organization_id = event.organization_id AND nearby.workspace_id = event.workspace_id
      AND nearby.client_id = event.client_id
      AND nearby.session_id <> '' AND nearby.session_id = event.session_id
      AND event.occurred_at >= nearby.start_time AND event.occurred_at <= nearby.end_time
  ) op
  LEFT JOIN observer_app_operations run ON run.id = op.run_id
  WHERE event.client_id <> ''
    AND (op.span_class = 'llm' OR (op.agent_kind = 'microsoft-copilot-studio' AND op.operation_name IN ('allow_tool', 'block_tool')))
)
SELECT * FROM candidates
WHERE priority = (SELECT min(priority) FROM candidates)
ORDER BY operation_id
LIMIT 2;

-- name: GatewayUpdateChatSession :one
WITH target AS MATERIALIZED (
  SELECT sessions.workspace_id, sessions.agent_name, sessions.session_id,
    sessions.archived_at, sessions.snoozed_until, sessions.pinned, sessions.locked,
    (@shelf::text = 'active' OR NOT (sessions.pinned OR sessions.locked))
    AND (@shelf::text <> 'snoozed' OR (sessions.archived_at IS NULL AND (
      sessions.snoozed_until IS NULL OR sessions.snoozed_until <= now()
      OR sessions.snoozed_until IS NOT DISTINCT FROM sqlc.narg(snoozed_until)::timestamptz
    ))) AS allowed
  FROM chat_sessions sessions
  WHERE sessions.workspace_id = @workspace_id AND sessions.agent_name = @agent_name
    AND sessions.session_id = @session_id
    AND (sqlc.narg(owner_id)::text IS NULL OR EXISTS (
      SELECT 1 FROM coding_threads t
      JOIN coding_worktrees w ON w.id = t.worktree_id
      JOIN coding_projects p ON p.id = w.project_id
      WHERE t.workspace_id = sessions.workspace_id
        AND t.agent_name = sessions.agent_name AND t.session_id = sessions.session_id
        AND p.owner_id = sqlc.narg(owner_id)))
  FOR UPDATE OF sessions
), changed AS (
  UPDATE chat_sessions sessions SET
    archived_at = CASE WHEN @shelf::text = 'archived' THEN now() END,
    snoozed_until = sqlc.narg(snoozed_until)::timestamptz,
    resumed_at = now(),
    woke_at = NULL
  FROM target
  WHERE sessions.workspace_id = target.workspace_id
    AND sessions.agent_name = target.agent_name AND sessions.session_id = target.session_id
    AND target.allowed
    AND ((target.archived_at IS NOT NULL) IS DISTINCT FROM (@shelf::text = 'archived')
      OR target.snoozed_until IS DISTINCT FROM sqlc.narg(snoozed_until)::timestamptz)
  RETURNING sessions.workspace_id, sessions.agent_name, sessions.session_id
), notified AS (
  SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
  FROM changed
  LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
    AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
  LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
  LEFT JOIN coding_projects project ON project.id = tree.project_id
)
SELECT COALESCE(target.allowed::boolean, false)::boolean AS allowed,
  (target.pinned OR target.locked)::boolean AS protected,
  (SELECT COUNT(*) FROM notified) AS notifications FROM target;

-- name: GatewayExpireChatSessions :one
WITH RECURSIVE policies AS (
  SELECT unnest(@namespaces::text[]) AS namespace,
    unnest(@agent_names::text[]) AS agent_name,
    unnest(@hours::int[]) AS hours
  UNION ALL
  SELECT w.namespace, a.agent_name, (a.observation->'spec'->>'autoArchiveHours')::int
  FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
  WHERE w.installation_id IS NOT NULL AND a.deleting_at IS NULL
    AND a.observation->'spec' ? 'autoArchiveHours'
), candidates AS MATERIALIZED (
  SELECT workspace_id, agent_name, session_id, 0 AS hours
  FROM chat_sessions
  WHERE archived_at IS NULL AND parent_session_id IS NULL
    AND snoozed_until <= now()
  UNION ALL
  SELECT sessions.workspace_id, sessions.agent_name, sessions.session_id, policies.hours
  FROM policies JOIN workspaces w ON w.namespace = policies.namespace
  JOIN chat_sessions sessions ON sessions.workspace_id = w.id
    AND sessions.agent_name = policies.agent_name
  WHERE policies.hours > 0 AND sessions.archived_at IS NULL
    AND NOT sessions.pinned AND NOT sessions.locked
    AND sessions.parent_session_id IS NULL AND sessions.snoozed_until IS NULL
    AND sessions.status = 'idle'
    AND GREATEST(sessions.source_updated_at, sessions.resumed_at) < now() - make_interval(hours => policies.hours)
), active AS (
  SELECT workspace_id, agent_name, session_id FROM (
    SELECT workspace_id, agent_name, session_id FROM chat_sessions
    WHERE status <> 'idle'
    UNION
    SELECT workspace_id, agent_name, session_id FROM chat_inputs
    WHERE state IN ('queued', 'sending')
  ) inputs
  UNION
  SELECT parent.workspace_id, parent.agent_name, parent.session_id
  FROM active running
  JOIN chat_sessions child ON child.workspace_id = running.workspace_id
    AND child.agent_name = running.agent_name AND child.session_id = running.session_id
  JOIN chat_sessions parent ON parent.workspace_id = child.workspace_id
    AND parent.agent_name = child.agent_name AND parent.session_id = child.parent_session_id
), changed AS (
  UPDATE chat_sessions sessions SET
    archived_at = CASE WHEN sessions.snoozed_until IS NULL THEN now() END,
    resumed_at = CASE WHEN sessions.snoozed_until IS NOT NULL THEN now() ELSE sessions.resumed_at END,
    woke_at = CASE WHEN sessions.snoozed_until IS NOT NULL THEN now() END,
    snoozed_until = NULL
  FROM candidates
  WHERE sessions.workspace_id = candidates.workspace_id
    AND sessions.agent_name = candidates.agent_name
    AND sessions.session_id = candidates.session_id
    AND sessions.archived_at IS NULL AND sessions.parent_session_id IS NULL
    AND (
      sessions.snoozed_until <= now()
      OR (sessions.snoozed_until IS NULL AND sessions.status = 'idle' AND candidates.hours > 0
        AND NOT sessions.pinned AND NOT sessions.locked
        AND GREATEST(sessions.source_updated_at, sessions.resumed_at) < now() - make_interval(hours => candidates.hours)
        AND NOT EXISTS (SELECT 1 FROM active
          WHERE active.workspace_id = sessions.workspace_id
            AND active.agent_name = sessions.agent_name
            AND active.session_id = sessions.session_id))
    )
  RETURNING sessions.workspace_id, sessions.agent_name, sessions.session_id
), notified AS (
  SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
  FROM changed
  LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
    AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
  LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
  LEFT JOIN coding_projects project ON project.id = tree.project_id
)
-- The aggregate forces execution of the notification CTE.
SELECT (SELECT COUNT(*) FROM notified) AS notifications,
  COALESCE(MIN(snoozed_until), now() + interval '30 seconds')::timestamptz AS next_wake FROM chat_sessions
WHERE snoozed_until > now();

-- name: GatewayRenameChatSession :execrows
WITH changed AS (
UPDATE chat_sessions s SET title = @title, pending_title = @title, updated_at = NOW()
WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name AND s.session_id = @session_id
  AND s.parent_session_id IS NULL AND NOT s.deleting
RETURNING s.workspace_id, s.agent_name, s.session_id
)
SELECT pg_notify('agentz_chat_sessions', changed.workspace_id || COALESCE('/' || project.owner_id, ''))
FROM changed
LEFT JOIN coding_threads thread ON thread.workspace_id = changed.workspace_id
  AND thread.agent_name = changed.agent_name AND thread.session_id = changed.session_id
LEFT JOIN coding_worktrees tree ON tree.id = thread.worktree_id
LEFT JOIN coding_projects project ON project.id = tree.project_id;

-- name: GatewaySettleChatTitle :exec
UPDATE chat_sessions SET pending_title = NULL
WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND session_id = @session_id
  AND pending_title = @title;

-- name: GatewaySessionMetadata :many
SELECT s.session_id, s.parent_session_id, s.title, s.source_created_at, s.source_updated_at
FROM chat_sessions s
WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name
  AND s.session_id = ANY(@session_ids::text[]) AND NOT s.deleting
  AND (@directory::text = '' OR EXISTS (
    SELECT 1 FROM coding_threads t
    JOIN coding_worktrees w ON w.id = t.worktree_id
    JOIN coding_projects p ON p.id = w.project_id
    WHERE t.workspace_id = s.workspace_id AND t.agent_name = s.agent_name AND t.session_id = s.session_id
      AND p.owner_id = @owner_id AND w.directory = @directory AND w.ready AND NOT w.deleting AND NOT p.deleting
  ));

-- name: GatewayGetChatSession :one
SELECT * FROM chat_sessions
WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND session_id = @session_id;

-- name: GatewayChatRoot :one
WITH RECURSIVE lineage AS (
  SELECT s.session_id, s.parent_session_id FROM chat_sessions s
  WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name AND s.session_id = @session_id
  UNION
  SELECT p.session_id, p.parent_session_id FROM chat_sessions p
  JOIN lineage c ON p.session_id = c.parent_session_id
  WHERE p.workspace_id = @workspace_id AND p.agent_name = @agent_name
)
SELECT s.* FROM chat_sessions s JOIN lineage l ON l.session_id = s.session_id
WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name AND s.parent_session_id IS NULL LIMIT 1;

-- name: GatewayCompleteBackgroundInput :one
UPDATE chat_inputs SET completed_at = now(), outcome = @outcome, content = '{}'::jsonb,
  revision = revision + 1, updated_at = now()
 WHERE chat_inputs.id = @id AND origin <> 'user' AND completed_at IS NULL
 RETURNING chat_inputs.*;

-- name: GatewayListChatBackground :many
SELECT * FROM chat_inputs
WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND session_id = @session_id
  AND origin <> 'user' ORDER BY sequence;

-- name: GatewayMarkChatDeleting :one
WITH changed AS (
  UPDATE chat_sessions s SET deleting = true,
    generation = generation + 1, updated_at = now()
  WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name AND s.session_id = @session_id
    AND parent_session_id IS NULL AND NOT deleting
  RETURNING s.*
), retired AS (
 INSERT INTO chat_input_sessions (workspace_id, agent_name, session_id, stopping, stop_through, stop_agent_uid, stop_generation)
 SELECT c.workspace_id, c.agent_name, c.session_id, false, nextval('chat_dispatch_id'), a.kubernetes_uid, c.generation - 1
 FROM changed c JOIN workspaces w ON w.id = c.workspace_id
 JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = c.agent_name
 WHERE w.installation_id IS NOT NULL
 ON CONFLICT (workspace_id, agent_name, session_id) DO UPDATE SET
   stopping = false, stop_through = EXCLUDED.stop_through, stop_agent_uid = EXCLUDED.stop_agent_uid,
   stop_generation = EXCLUDED.stop_generation
 RETURNING workspace_id
), removed AS (
 -- A worker may still need the issued identity to distinguish delivery from a lost reply.
 DELETE FROM chat_inputs i USING changed c
 WHERE i.workspace_id=c.workspace_id AND i.agent_name=c.agent_name AND i.session_id=c.session_id
   AND (NOT EXISTS (SELECT 1 FROM retired) OR i.message_id = '' OR i.state NOT IN ('sending','failed'))
)
SELECT * FROM changed;

-- name: GatewayPendingChatCleanup :many
-- The page limit applies to the partial-index walk, so a page costs the same at any backlog.
-- Candidates the joins rule out come back as not pending so the cursor still moves past them.
SELECT sqlc.embed(s), w.organization_id, w.namespace, w.installation_id, w.worker_uid, COALESCE(o.owner_user_id, '')::text AS author_id,
  (a.tenant_namespace IS NOT NULL AND a.deleting_at IS NULL
    AND s.cleanup_completed_at IS NULL
    AND (s.deleting OR s.pending_title IS NOT NULL OR COALESCE(i.stopping, false)))::boolean AS pending
FROM (
  SELECT workspace_id, agent_name, session_id FROM chat_sessions
  WHERE parent_session_id IS NULL AND cleanup_completed_at IS NULL AND (deleting OR pending_title IS NOT NULL)
    AND (workspace_id, agent_name, session_id) > (@workspace_id::text, @agent_name::text, @session_id::text)
  UNION
  SELECT workspace_id, agent_name, session_id FROM chat_input_sessions
  WHERE stopping AND (workspace_id, agent_name, session_id) > (@workspace_id, @agent_name, @session_id)
  ORDER BY 1, 2, 3 LIMIT 128
) p
JOIN chat_sessions s ON s.workspace_id = p.workspace_id AND s.agent_name = p.agent_name AND s.session_id = p.session_id
JOIN workspaces w ON w.id = s.workspace_id
LEFT JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = s.agent_name
LEFT JOIN agent_owners o ON o.workspace_id = s.workspace_id AND o.agent_name = s.agent_name
LEFT JOIN chat_input_sessions i ON i.workspace_id = s.workspace_id
 AND i.agent_name = s.agent_name AND i.session_id = s.session_id
ORDER BY p.workspace_id, p.agent_name, p.session_id;

-- name: GatewayFailBackgroundInput :one
UPDATE chat_inputs SET completed_at = now(), outcome = 'failed', error = @error,
  state = 'failed', revision = revision + 1, updated_at = now()
 WHERE chat_inputs.id = @id AND origin <> 'user' AND completed_at IS NULL RETURNING chat_inputs.*;

-- name: GatewayEnqueueWorkflowSession :execrows
INSERT INTO chat_inputs(id,workspace_id,agent_name,session_id,organization_id,author_id,
 author_name,directory,content,delivery,origin,source_id,generation,
 workflow_name,workflow_run_name,agent_uid)
SELECT gen_random_uuid(),s.workspace_id,s.agent_name,s.session_id,w.organization_id,u.id,
 u.name,'/home/agentz',@content,'queue','workflow_result',@run_uid,s.generation,
 @workflow_name::text,@workflow_run_name::text,a.kubernetes_uid
FROM chat_sessions s JOIN workspaces w ON w.id=s.workspace_id
JOIN agents a ON a.tenant_namespace=w.namespace AND a.agent_name=s.agent_name
JOIN agent_owners o ON o.workspace_id=s.workspace_id AND o.agent_name=s.agent_name
JOIN users u ON u.id=o.owner_user_id
WHERE s.workspace_id= @workspace_id AND s.agent_name= @agent_name AND s.session_id= @session_id
 AND s.kind = 'chat' AND s.parent_session_id IS NULL AND NOT s.deleting AND s.generation= @generation
ON CONFLICT (workspace_id,agent_name,session_id,origin,source_id) WHERE origin <> 'user' DO NOTHING;

-- name: GatewayFinishChatCleanup :exec
WITH finished AS (
 UPDATE chat_sessions s SET cleanup_completed_at = now()
 WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name AND s.session_id = @session_id AND s.deleting
 RETURNING s.workspace_id,s.agent_name,s.session_id
)
DELETE FROM chat_inputs i USING finished f
WHERE i.workspace_id=f.workspace_id AND i.agent_name=f.agent_name AND i.session_id=f.session_id;

-- name: GatewayWorkflowDestinations :many
SELECT agent_name, session_id, generation FROM chat_sessions
WHERE workspace_id = @workspace_id AND agent_name = ANY(@agent_names::text[])
 AND kind = 'chat' AND parent_session_id IS NULL AND NOT deleting;

-- name: GatewayGetChatSessionState :one
SELECT sessions.title, sessions.pinned, sessions.locked, sessions.state_version,
  sessions.state_changed_by, sessions.state_changed_at,
  EXISTS (SELECT 1 FROM chat_session_participants member
      WHERE member.workspace_id = sessions.workspace_id AND member.agent_name = sessions.agent_name
        AND member.session_id = sessions.session_id AND member.user_id = @viewer_id) AS is_participant
FROM chat_sessions sessions
WHERE sessions.workspace_id = @workspace_id AND sessions.agent_name = @agent_name
  AND sessions.session_id = @session_id AND NOT sessions.deleting;

-- name: GatewaySetChatSessionState :one
WITH changed AS (
  UPDATE chat_sessions SET
    pinned = COALESCE(sqlc.narg(pinned)::boolean, pinned),
    locked = COALESCE(sqlc.narg(locked)::boolean, locked),
    state_version = state_version + 1,
    state_changed_by = CASE WHEN sqlc.narg(locked)::boolean IS NOT NULL THEN @actor_id ELSE state_changed_by END,
    state_changed_at = CASE WHEN sqlc.narg(locked)::boolean IS NOT NULL THEN now() ELSE state_changed_at END
  WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND session_id = @session_id
    AND state_version = @expected_version AND NOT deleting
  RETURNING workspace_id
)
SELECT pg_notify('agentz_chat_sessions', workspace_id) FROM changed;

-- name: GatewayHasLockedAgentChats :one
SELECT EXISTS (SELECT FROM chat_sessions
  WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND locked);

-- name: GatewayListCopilotStudioIntegrations :many
SELECT i.* FROM copilot_studio_integrations i
WHERE i.organization_id = @organization_id AND i.workspace_id = @workspace_id
  AND (NOT @cursor_set::boolean OR i.id > @cursor_id::text)
ORDER BY i.id
LIMIT @page_size;

-- name: GatewayListCopilotStudioAgents :many
SELECT a.client_id, a.agent_id, COALESCE(c.name, a.agent_id)::text AS name,
  e.created_at, a.last_seen_at, COALESCE(c.disabled, false)::boolean AS disabled
FROM copilot_studio_agents a
JOIN copilot_studio_integrations i ON i.id = a.integration_id
JOIN external_agents e ON e.client_id = a.client_id
JOIN oauth_clients c ON c.client_id = a.client_id
WHERE i.id = @integration_id AND i.organization_id = @organization_id AND i.workspace_id = @workspace_id
  AND (@administer::boolean OR e.user_id = @user_id)
  AND (NOT @cursor_set::boolean OR a.agent_id > @cursor_id::text)
ORDER BY a.agent_id
LIMIT @page_size;

-- name: GatewayGetCopilotStudioIntegration :one
SELECT i.* FROM copilot_studio_integrations i
JOIN workspaces w ON w.id = i.workspace_id
  AND w.organization_id = i.organization_id
WHERE i.id = @id AND w.deleted_at IS NULL AND w.state = 'ready' AND w.installation_id IS NULL;

-- name: GatewayRevokeWorkspaceCopilotStudioIntegrations :exec
UPDATE copilot_studio_integrations SET enabled = false
WHERE workspace_id = @workspace_id AND organization_id = @organization_id AND enabled;

-- name: GatewaySaveCopilotStudioIntegration :one
WITH notification AS (
 SELECT pg_notify('agentz_external_agents', @workspace_id::text)
)
INSERT INTO copilot_studio_integrations (id, organization_id, workspace_id, user_id, name, tenant_id, application_id, environment_id, enabled, failure_mode, policies)
SELECT @id, @organization_id, @workspace_id, @user_id, @name, @tenant_id, @application_id, @environment_id, @enabled, @failure_mode, @policies
FROM notification
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, enabled = EXCLUDED.enabled, failure_mode = EXCLUDED.failure_mode, policies = EXCLUDED.policies
WHERE copilot_studio_integrations.organization_id = EXCLUDED.organization_id
  AND copilot_studio_integrations.workspace_id = EXCLUDED.workspace_id
  AND copilot_studio_integrations.tenant_id = EXCLUDED.tenant_id
  AND copilot_studio_integrations.application_id = EXCLUDED.application_id
  AND copilot_studio_integrations.environment_id = EXCLUDED.environment_id
RETURNING *;

-- name: GatewayCopilotStudioTenants :many
SELECT DISTINCT i.tenant_id FROM copilot_studio_integrations i
JOIN workspaces w ON w.id = i.workspace_id AND w.organization_id = i.organization_id
WHERE i.enabled AND w.deleted_at IS NULL AND w.state = 'ready' AND w.installation_id IS NULL
ORDER BY i.tenant_id;

-- name: GatewayCopilotStudioRuntimeSubjects :many
SELECT i.id, i.workspace_id, i.policies
FROM copilot_studio_integrations i
JOIN workspaces w ON w.id = i.workspace_id AND w.organization_id = i.organization_id
WHERE i.enabled AND w.deleted_at IS NULL AND w.state = 'ready' AND w.installation_id IS NULL
UNION
SELECT i.id, i.workspace_id, g.policies
FROM copilot_studio_integrations i JOIN copilot_studio_agents a ON a.integration_id = i.id
JOIN oauth_clients c ON c.client_id = a.client_id AND c.disabled IS NOT TRUE
JOIN guardrail_client_access g ON g.client_id = a.client_id AND g.organization_id = i.organization_id AND g.workspace_id = i.workspace_id
JOIN workspaces w ON w.id = i.workspace_id AND w.organization_id = i.organization_id
WHERE i.enabled AND w.deleted_at IS NULL AND w.state = 'ready' AND w.installation_id IS NULL;

-- name: GatewayUpdateCopilotStudioRuntime :exec
WITH changed AS (
 UPDATE copilot_studio_integrations SET runtime_error = @runtime_error
 WHERE id = @id AND runtime_error IS DISTINCT FROM @runtime_error
 RETURNING workspace_id
)
SELECT pg_notify('agentz_external_agents', workspace_id) FROM changed;

-- name: GatewayTouchCopilotStudio :exec
WITH integration AS (
 UPDATE copilot_studio_integrations ci SET
 validated_at = CASE WHEN @validated::boolean THEN now() ELSE ci.validated_at END,
 last_seen_at = CASE WHEN @validated::boolean THEN ci.last_seen_at ELSE now() END
 WHERE ci.id = @id AND ci.enabled
   AND (@validated::boolean OR ci.last_seen_at IS NULL OR ci.last_seen_at < now() - interval '15 seconds')
 RETURNING ci.workspace_id
), activity AS (
 UPDATE copilot_studio_agents a SET last_seen_at = now()
 FROM copilot_studio_integrations i
 WHERE a.integration_id = i.id AND i.id = @id AND i.enabled
   AND a.agent_id = @agent_id AND NOT @validated::boolean
   AND (a.last_seen_at IS NULL OR a.last_seen_at < now() - interval '15 seconds')
)
SELECT pg_notify('agentz_external_agents', workspace_id) FROM integration WHERE @validated::boolean;

-- name: GatewayGetCopilotStudioAgent :one
-- Callbacks for a registered agent take no locks. Registration handles the rest.
SELECT sqlc.embed(e), access.policies, (access.client_id IS NOT NULL)::boolean AS assigned
FROM copilot_studio_agents a
JOIN copilot_studio_integrations i ON i.id = a.integration_id AND i.enabled
JOIN workspaces w ON w.id = i.workspace_id AND w.organization_id = i.organization_id
  AND w.deleted_at IS NULL AND w.state = 'ready' AND w.installation_id IS NULL
JOIN external_agents e ON e.client_id = a.client_id
JOIN oauth_clients c ON c.client_id = a.client_id AND c.disabled IS NOT TRUE
LEFT JOIN guardrail_client_access access ON access.client_id = e.client_id
  AND access.organization_id = e.organization_id AND access.workspace_id = e.workspace_id
WHERE a.integration_id = @integration_id AND a.agent_id = @agent_id;

-- name: GatewayRegisterCopilotStudioAgent :one
WITH integration AS (
 SELECT ci.* FROM copilot_studio_integrations ci
 JOIN workspaces w ON w.id = ci.workspace_id AND w.organization_id = ci.organization_id
 WHERE ci.id = @integration_id AND ci.enabled
   AND w.deleted_at IS NULL AND w.state = 'ready' AND w.installation_id IS NULL
 FOR KEY SHARE OF ci
), identity AS (
 INSERT INTO oauth_clients (id, client_id, user_id, name, redirect_uris, scopes, grant_types, created_at, updated_at)
 SELECT @client_id, @client_id, i.user_id, @name, '{}', '{}', '{}', now(), now()
 FROM integration i WHERE NOT EXISTS (
  SELECT 1 FROM copilot_studio_agents a WHERE a.integration_id = i.id AND a.agent_id = @agent_id
 ) ON CONFLICT DO NOTHING RETURNING client_id
), registered AS (
 INSERT INTO external_agents (client_id, organization_id, workspace_id, user_id, kind)
 SELECT c.client_id, i.organization_id, i.workspace_id, i.user_id, 'microsoft-copilot-studio'
 FROM identity c CROSS JOIN integration i RETURNING *
), mapping AS (
 INSERT INTO copilot_studio_agents (integration_id, agent_id, client_id)
 SELECT @integration_id, @agent_id, client_id FROM registered RETURNING copilot_studio_agents.client_id
), notification AS (
 SELECT pg_notify('agentz_external_agents', workspace_id) FROM registered
)
SELECT r.* FROM registered r JOIN mapping m USING (client_id) CROSS JOIN notification
UNION ALL
SELECT e.* FROM copilot_studio_agents a JOIN external_agents e ON e.client_id = a.client_id
JOIN oauth_clients c ON c.client_id = a.client_id AND c.disabled IS NOT TRUE
WHERE a.integration_id = @integration_id AND a.agent_id = @agent_id
LIMIT 1;

-- name: GatewayStepInput :one
-- An admitted input of a live root chat that Stop has not fenced. Its author
-- is the participant on whose authority the Agent acts.
SELECT * FROM chat_inputs i
WHERE i.id = @id AND i.workspace_id = @workspace_id AND i.agent_name = @agent_name
  AND i.session_id = @session_id AND i.origin IN ('user', 'step_result')
  AND i.message_id <> '' AND i.state IN ('sending', 'delivered') AND NOT i.stopped
  AND EXISTS (
    SELECT 1 FROM chat_sessions s
    WHERE s.workspace_id = i.workspace_id AND s.agent_name = i.agent_name
      AND s.session_id = i.session_id AND s.generation = i.generation AND s.kind = 'chat'
      AND s.parent_session_id IS NULL AND NOT s.deleting
  );

-- name: GatewayStepDestination :one
SELECT s.workspace_id FROM chat_sessions s
JOIN workspaces w ON w.id = s.workspace_id
JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = s.agent_name AND a.deleting_at IS NULL
WHERE w.namespace = @namespace AND s.agent_name = @agent_name AND s.session_id = @session_id
  AND s.generation = @generation AND NOT s.deleting;

-- name: GatewayStepSubmitters :many
WITH batches AS (
  SELECT unnest(@batch_ids::text[]) AS batch_id, unnest(@input_ids::uuid[]) AS input_id
)
SELECT b.batch_id::text AS batch_id, i.id, i.author_id, i.author_name, i.organization_id, i.stopped
FROM batches b JOIN chat_inputs i ON i.id = b.input_id
WHERE i.workspace_id = @workspace_id AND i.agent_name = @agent_name AND i.session_id = @session_id;

-- name: GatewayStepDeliveries :many
SELECT d.step_id, d.state, d.message_id, d.call_id,
  (d.state = 'received' OR d.state = 'continued' AND i.message_id <> '')::boolean AS delivered
FROM chat_step_deliveries d
JOIN chat_inputs i ON i.id = d.input_id WHERE d.run_uid = @run_uid::text;

-- name: GatewayContinuedSteps :one
SELECT run_uid, array_agg(step_id ORDER BY step_id)::text[] AS step_ids
FROM chat_step_deliveries WHERE input_id = @input_id::uuid AND state = 'continued'
GROUP BY run_uid;

-- name: GatewayUnprocessedSteps :many
-- A lost admission reuses its original message ID and cutoff. Only the next
-- delivered user prompt for this participant consumes the reminder.
SELECT d.step_id FROM chat_inputs prompt
JOIN chat_sessions s USING (workspace_id, agent_name, session_id)
JOIN chat_inputs failed ON (failed.workspace_id, failed.agent_name, failed.session_id, failed.author_id)
  = (prompt.workspace_id, prompt.agent_name, prompt.session_id, prompt.author_id)
JOIN chat_step_deliveries d ON d.input_id = failed.id
WHERE prompt.id = @id AND failed.origin = 'step_result' AND failed.outcome = 'failed'
  AND failed.generation = s.generation AND NOT s.deleting AND NOT failed.stopped
  AND d.state = 'continued' AND failed.completed_at <= now()
  AND NOT EXISTS (
    SELECT 1 FROM chat_inputs prior
    WHERE (prior.workspace_id, prior.agent_name, prior.session_id, prior.author_id)
      = (prompt.workspace_id, prompt.agent_name, prompt.session_id, prompt.author_id)
      AND prior.origin = 'user' AND prior.state = 'delivered'
      AND prior.updated_at >= failed.completed_at
  )
ORDER BY failed.sequence, d.step_id;

-- name: GatewaySuppressSteps :exec
INSERT INTO chat_step_deliveries (run_uid, step_id, input_id, state)
SELECT @run_uid::text, step, @input_id::uuid, 'suppressed' FROM unnest(@step_ids::text[]) AS step
ON CONFLICT (run_uid, step_id) DO NOTHING;

-- name: GatewayEnqueueStepResults :many
-- Claims the unclaimed steps and queues them in one statement. Results for the
-- same participant join a continuation that has not been sent yet.
WITH destination AS (
  SELECT s.workspace_id, s.agent_name, s.session_id, s.generation, a.kubernetes_uid
  FROM chat_sessions s JOIN workspaces w ON w.id = s.workspace_id
  JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = s.agent_name
  WHERE s.workspace_id = @workspace_id AND s.agent_name = @agent_name
    AND s.session_id = @session_id AND s.kind = 'chat' AND s.parent_session_id IS NULL
    AND NOT s.deleting AND s.generation = @generation
), unclaimed AS (
  SELECT step FROM unnest(@step_ids::text[]) AS step
  WHERE NOT EXISTS (
    SELECT 1 FROM chat_step_deliveries d WHERE d.run_uid = @run_uid::text AND d.step_id = step
  )
), pending AS (
  SELECT i.id FROM chat_inputs i JOIN destination d ON (d.workspace_id, d.agent_name, d.session_id)
    = (i.workspace_id, i.agent_name, i.session_id)
  WHERE sqlc.narg(worker_content)::jsonb IS NULL AND i.origin = 'step_result' AND i.author_id = @author_id AND i.state = 'queued'
    AND i.message_id = '' AND i.completed_at IS NULL AND NOT i.stopped
    AND i.generation = d.generation
    AND EXISTS (
      SELECT 1 FROM chat_step_deliveries c
      WHERE c.input_id = i.id AND c.run_uid = @run_uid::text AND c.state = 'continued'
    )
  ORDER BY i.sequence LIMIT 1
), created AS (
  INSERT INTO chat_inputs (id, workspace_id, agent_name, session_id, organization_id,
    author_id, author_name, directory, content, delivery, origin, source_id, generation, agent_uid)
  SELECT @id::uuid, d.workspace_id, d.agent_name, d.session_id, @organization_id::text,
    @author_id::text, @author_name::text, '/home/agentz', COALESCE(sqlc.narg(worker_content)::jsonb, '{}'::jsonb), 'queue', 'step_result',
    (@id::uuid)::text, d.generation, d.kubernetes_uid
  FROM destination d
  WHERE EXISTS (SELECT 1 FROM unclaimed) AND NOT EXISTS (SELECT 1 FROM pending)
  RETURNING id
), target AS (
  SELECT id FROM pending UNION ALL SELECT id FROM created
)
INSERT INTO chat_step_deliveries (run_uid, step_id, input_id, state)
SELECT @run_uid::text, u.step, t.id, 'continued' FROM unclaimed u CROSS JOIN target t
ON CONFLICT (run_uid, step_id) DO NOTHING
RETURNING step_id;

-- name: GatewayReceiveSteps :many
-- A tentative inline claim wins over a continuation not sent yet, never over
-- another tool call's claim. It returns the steps delivered some other way.
WITH received AS (
  INSERT INTO chat_step_deliveries AS d (run_uid, step_id, input_id, state, message_id, call_id)
  SELECT @run_uid::text, step, @input_id::uuid, 'receiving', @message_id::text, @call_id::text
  FROM unnest(@step_ids::text[]) AS step
  ON CONFLICT (run_uid, step_id) DO UPDATE SET input_id = EXCLUDED.input_id,
    state = 'receiving', message_id = EXCLUDED.message_id, call_id = EXCLUDED.call_id
  WHERE d.state = 'receiving' AND d.message_id = EXCLUDED.message_id AND d.call_id = EXCLUDED.call_id
    OR d.state = 'continued' AND EXISTS (
      SELECT 1 FROM chat_inputs i WHERE i.id = d.input_id AND i.message_id = ''
    )
  RETURNING d.step_id
)
SELECT step::text FROM unnest(@step_ids::text[]) AS step
WHERE step NOT IN (SELECT step_id FROM received);

-- name: GatewaySettleReceipt :exec
-- Only the tool's recorded receipt confirms an inline delivery. Steps it does
-- not list return to the continuation path.
WITH released AS (
  DELETE FROM chat_step_deliveries
  WHERE run_uid = @run_uid::text AND state = 'receiving' AND message_id = @message_id::text
    AND call_id = @call_id::text AND NOT step_id = ANY(@received::text[])
)
UPDATE chat_step_deliveries SET state = 'received'
WHERE run_uid = @run_uid::text AND state = 'receiving' AND message_id = @message_id::text
  AND call_id = @call_id::text AND step_id = ANY(@received::text[]);

-- name: GatewayCreateOpenCodeTicket :exec
WITH expired AS (
  DELETE FROM opencode_tickets WHERE expires_at <= now()
)
INSERT INTO opencode_tickets (ticket_hash, api_key_id, agent_name, connect_route, pty_id, expires_at)
VALUES (
  @ticket_hash, @api_key_id, @agent_name, @connect_route, @pty_id,
  now() + make_interval(secs => @lifetime_seconds::int)
);

-- name: GatewayConsumeOpenCodeTicket :one
-- The ticket is spent even when a check below rejects it.
WITH spent AS (
  DELETE FROM opencode_tickets
  WHERE ticket_hash = @ticket_hash
  RETURNING api_key_id, agent_name, connect_route, pty_id, expires_at
)
SELECT apikeys.id, apikeys.reference_id, apikeys.name, apikeys.expires_at, spent.agent_name
FROM spent
JOIN apikeys ON apikeys.id = spent.api_key_id
WHERE spent.expires_at > now()
  AND spent.connect_route = @connect_route::text
  AND spent.pty_id = @pty_id::text
  AND apikeys.config_id = @config_id
  AND apikeys.enabled = true
  AND (apikeys.expires_at IS NULL OR apikeys.expires_at > @now_at);

-- name: GatewayListClusters :many
SELECT
  installations.id,
  installations.name,
  installations.placement_enabled,
  installations.created_at,
  (installations.cluster_uid IS NOT NULL)::boolean AS joined,
  cluster_enrollments.id AS enrollment_id,
  cluster_enrollments.created_at AS enrollment_created_at,
  cluster_enrollments.expires_at,
  cluster_enrollments.confirmed_at,
  cluster_enrollments.retired_at,
  cluster_enrollments.retirement,
  COALESCE(
    connection.expires_at > clock_timestamp()
    AND connection.enrollment_id = cluster_enrollments.id
    AND cluster_enrollments.retired_at IS NULL,
    false
  )::boolean AS connected,
  connection.last_contact_at,
  connection.expires_at AS lease_expires_at,
  clock_timestamp()::timestamptz AS lease_checked_at,
  connection.worker_version,
  connection.protocol_min,
  connection.protocol_max,
  COALESCE(connection.report_sequence > 0, false)::boolean AS reported,
  connection.status,
  connection.capacity,
  active_key.id AS active_key_id,
  active_key.proven_at AS active_key_proven_at,
  active_key.approved_at AS active_key_approved_at,
  active_key.approved_by AS active_key_approved_by,
  approver.name AS active_key_approver_name,
  approver.image AS active_key_approver_image,
  approver.email AS active_key_approver_email,
  pending_key.id AS pending_key_id,
  pending_key.proven_at AS pending_key_proven_at,
  removal.requested_at AS removal_requested_at,
  removal.problem AS removal_problem,
  removal.abandoned_at AS removal_abandoned_at
FROM installations
LEFT JOIN installation_removals AS removal ON removal.installation_id = installations.id
LEFT JOIN cluster_connections AS connection ON connection.installation_id = installations.id
LEFT JOIN recipient_keys AS active_key ON active_key.installation_id = installations.id
  AND active_key.approved_at IS NOT NULL AND active_key.retired_at IS NULL
LEFT JOIN users AS approver ON approver.id = active_key.approved_by
LEFT JOIN recipient_keys AS pending_key ON pending_key.installation_id = installations.id
  AND pending_key.approved_at IS NULL AND pending_key.retired_at IS NULL
LEFT JOIN cluster_enrollments ON cluster_enrollments.id = (
  SELECT latest.id
  FROM cluster_enrollments AS latest
  WHERE latest.installation_id = installations.id
  ORDER BY latest.created_at DESC
  LIMIT 1
)
WHERE installations.organization_id = @organization_id
  AND installations.deleted_at IS NULL
  AND (sqlc.narg(installation_id)::uuid IS NULL OR installations.id = sqlc.narg(installation_id))
ORDER BY lower(installations.name), installations.id;

-- name: GatewayCreateClusterEnrollment :exec
INSERT INTO cluster_enrollments (id, installation_id, expires_at)
VALUES (@id, @installation_id, @expires_at)
RETURNING pg_notify('agentz_cluster_health', installation_id::text);

-- name: GatewayRetireClusterEnrollment :one
WITH retired AS (
  UPDATE cluster_enrollments
  SET retired_at = clock_timestamp(), retirement = @retirement
  WHERE installation_id = @installation_id AND retired_at IS NULL
  RETURNING id, installation_id
), notified AS (
  SELECT pg_notify('agentz_clusters', installation_id::text) FROM retired
)
SELECT retired.id FROM retired, notified;

-- name: GatewayGetCurrentClusterEnrollment :one
SELECT installations.organization_id, installations.cluster_uid, cluster_enrollments.confirmed_at
FROM cluster_enrollments
JOIN installations ON installations.id = cluster_enrollments.installation_id
WHERE cluster_enrollments.id = @id
  AND cluster_enrollments.installation_id = @installation_id
  AND cluster_enrollments.retired_at IS NULL;

-- name: GatewayBindCluster :execrows
UPDATE installations
SET cluster_uid = @cluster_uid
WHERE id = @installation_id AND (cluster_uid IS NULL OR cluster_uid = @cluster_uid);

-- name: GatewayConfirmClusterEnrollment :exec
UPDATE cluster_enrollments SET confirmed_at = clock_timestamp() WHERE id = @id
RETURNING pg_notify('agentz_cluster_health', installation_id::text);

-- name: GatewayAdoptClusterConnection :one
-- A connector's own reconnects and new enrollments replace a live route. A
-- second connector waits for it to end.
WITH changed AS (
  INSERT INTO cluster_connections AS current (
    installation_id, enrollment_id, generation, connector_id, gateway_id, gateway_addr,
    worker_version, protocol_min, protocol_max, last_contact_at, expires_at
  )
  SELECT
    enrollment.installation_id, enrollment.id, 1, @connector_id, @gateway_id, @gateway_addr,
    @worker_version, @protocol_min, @protocol_max, now(), now() + @ttl::interval
  FROM cluster_enrollments AS enrollment
  WHERE enrollment.id = @enrollment_id
    AND enrollment.installation_id = @installation_id
    AND enrollment.confirmed_at IS NOT NULL
    AND enrollment.retired_at IS NULL
  ON CONFLICT (installation_id) DO UPDATE SET
    enrollment_id = excluded.enrollment_id,
    generation = current.generation + 1,
    connector_id = excluded.connector_id,
    gateway_id = excluded.gateway_id,
    gateway_addr = excluded.gateway_addr,
    worker_version = excluded.worker_version,
    protocol_min = excluded.protocol_min,
    protocol_max = excluded.protocol_max,
    last_contact_at = excluded.last_contact_at,
    expires_at = excluded.expires_at,
    report_sequence = 0,
    ready = false
  WHERE current.expires_at <= now()
    OR current.connector_id = excluded.connector_id
    OR current.enrollment_id <> excluded.enrollment_id
  RETURNING generation, installation_id
)
SELECT generation FROM changed, LATERAL pg_notify('agentz_cluster_health', changed.installation_id::text);

-- name: GatewayRecordIncompatibleCluster :exec
INSERT INTO cluster_connections AS current (
  installation_id, enrollment_id, generation, connector_id, gateway_id, gateway_addr,
  worker_version, protocol_min, protocol_max, last_contact_at, expires_at
)
SELECT
  enrollment.installation_id, enrollment.id, 0, @connector_id, @gateway_id, @gateway_addr,
  @worker_version, @protocol_min, @protocol_max, now(), now()
FROM cluster_enrollments AS enrollment
WHERE enrollment.id = @enrollment_id
  AND enrollment.installation_id = @installation_id
  AND enrollment.confirmed_at IS NOT NULL
  AND enrollment.retired_at IS NULL
ON CONFLICT (installation_id) DO UPDATE SET
  enrollment_id = excluded.enrollment_id,
  worker_version = excluded.worker_version,
  protocol_min = excluded.protocol_min,
  protocol_max = excluded.protocol_max,
  last_contact_at = excluded.last_contact_at,
  ready = false
WHERE current.expires_at <= now()
RETURNING pg_notify('agentz_cluster_health', installation_id::text);

-- name: GatewayRenewClusterConnections :many
WITH changed AS (
  UPDATE cluster_connections AS connection
  SET last_contact_at = now(), expires_at = now() + @ttl::interval
  FROM cluster_enrollments AS enrollment
  WHERE connection.gateway_id = @gateway_id
    AND connection.installation_id = ANY(@installation_ids::uuid[])
    AND connection.expires_at > now()
    AND enrollment.id = connection.enrollment_id
    AND enrollment.retired_at IS NULL
  RETURNING connection.installation_id, connection.generation
)
SELECT changed.installation_id, changed.generation FROM changed, LATERAL pg_notify('agentz_cluster_health', changed.installation_id::text || '/contact');

-- name: GatewayReleaseClusterConnection :exec
WITH released AS (
  UPDATE cluster_connections AS connection
SET last_contact_at = now(), expires_at = now(), ready = false
WHERE connection.installation_id = @installation_id
  AND connection.gateway_id = @gateway_id
  AND connection.generation = @generation
  AND connection.expires_at > now()
  RETURNING connection.installation_id
)
SELECT pg_notify('agentz_cluster_health', installation_id::text) FROM released;

-- name: GatewayGetClusterRoute :one
SELECT
  connection.gateway_id, connection.gateway_addr, connection.generation,
  -- An earlier session's status says nothing about this one's contracts.
  (CASE WHEN connection.report_sequence > 0 THEN connection.status END)::jsonb AS status
FROM cluster_connections AS connection
JOIN cluster_enrollments AS enrollment ON enrollment.id = connection.enrollment_id
WHERE connection.installation_id = @installation_id
  AND connection.expires_at > now()
  AND enrollment.retired_at IS NULL;

-- name: GatewayReportCluster :one
WITH previous AS (
  SELECT c.installation_id, c.report_sequence, c.ready, c.status -> 'features' AS features
  FROM cluster_connections AS c
  WHERE c.installation_id = @installation_id
), reported AS (
UPDATE cluster_connections AS connection
SET
  report_sequence = @sequence,
  ready = @ready,
  status = @status,
  capacity = COALESCE(sqlc.narg(capacity)::jsonb, connection.capacity)
FROM previous, cluster_enrollments AS enrollment
WHERE connection.installation_id = previous.installation_id
  AND connection.generation = @generation
  AND connection.report_sequence < @sequence
  AND connection.expires_at > now()
  AND enrollment.id = connection.enrollment_id
  AND enrollment.id = @enrollment_id
  AND enrollment.retired_at IS NULL
RETURNING connection.installation_id, (
  previous.report_sequence = 0
  OR previous.ready <> connection.ready
  OR previous.features IS DISTINCT FROM connection.status -> 'features'
)::boolean AS changed
), notified AS (
  -- Every report renews what viewers see, including when it was confirmed.
  SELECT pg_notify('agentz_cluster_health', installation_id::text) FROM reported
)
SELECT reported.changed FROM reported, notified;

-- name: ReserveConfiguration :one
INSERT INTO configuration_changes (
  operation_id, organization_id, installation_id, workspace_id, owner_uid, actor_id,
  kind, name, resource_id, action, digest, uid, generation, predecessor
)
SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14
FROM pg_notify('agentz_cluster_health', $3::text || '/dependencies')
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GatewayRecordGuardrailActivation :exec
-- Activation has already happened on the cluster. Record it directly, even
-- when an ordinary save still awaits its decision. Frozen scopes retain the
-- credential receipt and audit event but cannot accept configuration writes.
INSERT INTO configuration_changes (
  operation_id, organization_id, installation_id, workspace_id, owner_uid, actor_id,
  kind, name, resource_id, action, digest, uid, generation, predecessor, outcome, revision, state
)
SELECT c.id, c.organization_id, c.installation_id::text, coalesce(c.workspace_id, ''),
  CASE WHEN c.workspace_id IS NULL THEN c.installation_id::text ELSE coalesce(w.worker_uid, '') END, c.actor_id,
  'GuardrailConnection', c.resource_name, c.resource_id::text, @action::text, @digest::text,
  c.resource_uid, @generation::bigint, @predecessor::text, 'saved', @revision::text, 'Pending'
FROM credential_operations c
LEFT JOIN workspaces w ON w.id = c.workspace_id AND w.organization_id = c.organization_id
WHERE c.id = @operation_id AND c.kind = 'guardrail_connection'
  AND (c.workspace_id IS NULL OR (w.id IS NOT NULL AND w.deleted_at IS NULL))
  AND NOT EXISTS (SELECT FROM installation_removals r WHERE r.installation_id = c.installation_id)
ON CONFLICT (operation_id) DO NOTHING;

-- name: ConfigurationAttempt :one
SELECT * FROM configuration_changes WHERE operation_id = $1;

-- name: BindConfiguration :one
UPDATE configuration_changes SET uid = $2, generation = $3
WHERE operation_id = $1 AND outcome = 'pending' AND uid = '' AND action = 'create'
RETURNING *;

-- name: RecordConfigurationRevision :one
-- The credential is stored, but the change still has to take effect.
UPDATE configuration_changes SET revision = $2
WHERE operation_id = $1 AND outcome = 'pending'
RETURNING *;

-- name: CompleteConfiguration :one
WITH changed AS (
  UPDATE configuration_changes SET outcome = $2, revision = $3, state = $4, confirmed_at = clock_timestamp()
  WHERE operation_id = $1 AND outcome = 'pending' AND uid = $5
  RETURNING operation_id, installation_id
)
SELECT operation_id FROM changed, LATERAL pg_notify('agentz_cluster_health', changed.installation_id::text || '/dependencies');

-- name: SettleConfiguration :execrows
-- Writes the event trail with the decision it describes, so a restart cannot
-- lose the event and a repeated completion cannot add a second one.
WITH settled AS (
  UPDATE configuration_changes SET outcome = @outcome, revision = @revision, state = @state, confirmed_at = clock_timestamp()
  WHERE operation_id = @operation_id AND outcome = 'pending' AND uid = @uid
  RETURNING *
)
INSERT INTO event_trail_events(
  id, organization_id, workspace_id, actor_type, actor_id, target_type, target_id, category, action, result, after
)
SELECT
  'event-trail-' || settled.operation_id, settled.organization_id, nullif(settled.workspace_id, ''),
  'user', settled.actor_id, sqlc.arg(target_type)::event_trail_target, settled.name,
  sqlc.arg(target_type)::event_trail_target::text, sqlc.arg(action)::text, 'succeeded',
  jsonb_build_array(
    jsonb_build_object('field', 'name', 'value', settled.name),
    jsonb_build_object('field', 'resource_id', 'value', settled.resource_id)
  )
FROM settled, LATERAL pg_notify('agentz_cluster_health', settled.installation_id::text || '/dependencies');

-- name: GatewayGuardrailConnectionIdentity :one
SELECT resource_id, uid, outcome FROM configuration_changes
WHERE organization_id = @organization_id AND installation_id = @installation_id
  AND workspace_id = @workspace_id AND owner_uid = @owner_uid
  AND kind = 'GuardrailConnection' AND name = @name AND outcome IN ('saved', 'deleted')
ORDER BY sequence DESC LIMIT 1;

-- name: ConfigurationSummaries :many
SELECT DISTINCT ON (name) name, revision, state, confirmed_at, outcome
FROM configuration_changes
WHERE organization_id = $1 AND installation_id = $2 AND workspace_id = $3 AND owner_uid = $4
  AND kind = $5 AND outcome IN ('saved', 'deleted')
ORDER BY name, sequence DESC;

-- name: ObserveConfigurations :exec
UPDATE configuration_changes c SET state = observed.state, confirmed_at = clock_timestamp()
FROM (
  SELECT unnest(sqlc.arg(revisions)::text[]) AS revision, unnest(sqlc.arg(states)::text[]) AS state
) observed
WHERE c.organization_id = $1 AND c.installation_id = $2 AND c.workspace_id = $3 AND c.kind = $4
  AND c.outcome = 'saved' AND c.revision = observed.revision AND c.state <> observed.state;

-- name: DueConfigurations :many
UPDATE configuration_changes SET retry_at = now() + interval '1 minute' * (1 + random())
WHERE operation_id IN (
  SELECT c.operation_id FROM configuration_changes c
  WHERE c.kind = $1 AND c.outcome = 'pending' AND c.retry_at <= now()
    AND NOT EXISTS (
      SELECT FROM installation_removals r
      WHERE r.installation_id::text = c.installation_id AND r.abandoned_at IS NOT NULL
    )
  ORDER BY c.retry_at LIMIT 20 FOR UPDATE SKIP LOCKED
) RETURNING *;

-- name: GatewayListenClusters :exec
LISTEN agentz_clusters;

-- name: GatewayListenClusterHealth :exec
LISTEN agentz_cluster_health;

-- name: GatewayStoreAgentCompute :exec
-- An older read never replaces a newer one, and none is kept for an agent that
-- was replaced while it was being read.
INSERT INTO agent_compute AS current (tenant_namespace, agent_name, span, kubernetes_uid, observed_at, points)
SELECT a.tenant_namespace, a.agent_name, @span::text, a.kubernetes_uid, @observed_at::timestamptz, @points::jsonb
FROM agents a
WHERE a.tenant_namespace = @tenant_namespace AND a.agent_name = @agent_name
  AND a.kubernetes_uid = @uid::text AND a.deleting_at IS NULL
ON CONFLICT (tenant_namespace, agent_name, span) DO UPDATE
SET kubernetes_uid = excluded.kubernetes_uid, observed_at = excluded.observed_at, points = excluded.points
WHERE current.kubernetes_uid <> excluded.kubernetes_uid OR current.observed_at < excluded.observed_at;

-- name: GatewayGetAgentCompute :one
SELECT observed_at, points FROM agent_compute
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
  AND span = @span::text AND kubernetes_uid = @uid::text;

-- name: GatewayAddRecipientKey :one
-- A newer unapproved key takes the place of an earlier one.
WITH known AS (
  SELECT installation_id FROM recipient_keys WHERE recipient_keys.id = @id
), superseded AS (
  UPDATE recipient_keys SET retired_at = clock_timestamp()
  WHERE recipient_keys.installation_id = @installation_id AND recipient_keys.id <> @id
    AND recipient_keys.approved_at IS NULL AND recipient_keys.retired_at IS NULL
  RETURNING recipient_keys.id
), added AS (
  INSERT INTO recipient_keys (id, installation_id, public_key)
  SELECT @id, @installation_id, @public_key
  WHERE (SELECT count(*) FROM superseded) >= 0
  ON CONFLICT (id) DO NOTHING
  RETURNING installation_id
)
SELECT installation_id FROM known UNION ALL
SELECT installation_id FROM added, LATERAL pg_notify('agentz_cluster_health', added.installation_id::text)
LIMIT 1;

-- name: GatewayGetRecipientKey :one
SELECT * FROM recipient_keys WHERE id = @id;

-- name: GatewayRetireLostRecipientKeys :many
WITH changed AS (
  UPDATE recipient_keys SET retired_at = clock_timestamp()
  WHERE installation_id = @installation_id AND retired_at IS NULL AND NOT id = ANY(@held_ids::text[])
  RETURNING id, installation_id
)
SELECT id FROM changed, LATERAL pg_notify('agentz_cluster_health', changed.installation_id::text);

-- name: GatewayLockPendingRecipientKey :one
SELECT id FROM recipient_keys
WHERE installation_id = @installation_id AND approved_at IS NULL AND retired_at IS NULL
FOR UPDATE;

-- name: GatewayLockActiveRecipientKey :one
SELECT * FROM recipient_keys
WHERE installation_id = @installation_id AND approved_at IS NOT NULL AND retired_at IS NULL
FOR SHARE;

-- name: GatewayRetireActiveRecipientKey :many
UPDATE recipient_keys SET retired_at = clock_timestamp()
WHERE installation_id = @installation_id AND approved_at IS NOT NULL AND retired_at IS NULL
RETURNING id;

-- name: GatewayApproveRecipientKey :exec
UPDATE recipient_keys SET approved_at = clock_timestamp(), approved_by = @approved_by
WHERE id = @id
RETURNING pg_notify('agentz_cluster_health', installation_id::text);

-- name: GatewayCountQueuedForRecipientKey :one
SELECT count(*) FROM credential_operations
WHERE installation_id = @installation_id AND key_id = @key_id AND envelope IS NOT NULL;

-- name: UnsubmittedProviderEdit :one
-- A replay must not cancel the edit that replaced it.
SELECT sqlc.embed(c), sqlc.embed(op)
FROM configuration_changes c
JOIN credential_operations op ON op.id = c.operation_id
WHERE c.organization_id = @organization_id AND c.installation_id = @installation_id AND c.workspace_id = @workspace_id
  AND c.kind = 'InferenceProvider' AND c.name = @name AND c.action = 'edit' AND c.outcome = 'pending'
  AND op.state = 'reserved' AND op.submitted_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM configuration_changes prior WHERE prior.operation_id = @request_id);

-- name: PendingConfigurationDeletion :one
SELECT * FROM configuration_changes
WHERE organization_id = @organization_id AND installation_id = @installation_id AND workspace_id = @workspace_id
  AND resource_id = @resource_id AND action = 'delete' AND outcome = 'pending';

-- name: GatewayGetCredential :one
SELECT * FROM credential_operations WHERE id = @id;

-- name: GatewayLockCredential :one
SELECT * FROM credential_operations WHERE id = @id FOR UPDATE;

-- name: GatewayReserveCredential :one
INSERT INTO credential_operations (
  id, installation_id, organization_id, workspace_id, kind, resource_id, resource_name, resource_uid,
  agent_name, agent_uid, configuration, actor_id, purpose, expected_revision, key_id, descriptor
)
SELECT @id, @installation_id, @organization_id, sqlc.narg(workspace_id), @kind, @resource_id, @resource_name, @resource_uid,
  @agent_name, @agent_uid, @configuration, @actor_id, @purpose, sqlc.narg(expected_revision), @key_id, sqlc.narg(descriptor)
FROM pg_notify('agentz_cluster_health', (@installation_id::uuid)::text || '/dependencies')
RETURNING *;

-- name: GatewayCloseUnsubmittedCredentials :many
-- A person who starts over replaces a value that was never submitted, or a
-- provider sign-in that did not finish. Rows that are already closing are
-- returned again, so that a retry can settle them.
UPDATE credential_operations SET state = 'closing'
WHERE installation_id = @installation_id AND kind = @kind AND coalesce(workspace_id, '') = @workspace_id::text
  AND organization_id = @organization_id AND agent_uid = @agent_uid
  AND lower(resource_name) = lower(@resource_name) AND envelope_sha256 = ''
  AND state IN ('reserved', 'closing')
RETURNING *;

-- name: GatewayBindCredential :one
UPDATE credential_operations SET
  resource_uid = CASE WHEN descriptor IS NULL THEN @resource_uid ELSE resource_uid END,
  descriptor = coalesce(descriptor, @descriptor)
WHERE id = @id AND state IN ('reserved', 'closing')
RETURNING *;

-- name: GatewayFindCredential :one
-- workspace_id is empty for organization resources, agent_uid unless the
-- resource belongs to an Agent.
SELECT * FROM credential_operations
WHERE installation_id = @installation_id AND kind = @kind AND coalesce(workspace_id, '') = @workspace_id::text
  AND organization_id = @organization_id AND agent_uid = @agent_uid
  AND lower(resource_name) = lower(@resource_name) AND state IN ('active', 'removing');

-- name: GatewayListCredentials :many
-- Returns the revision each resource uses and the one it is waiting for.
SELECT
  operation.id, operation.resource_id, operation.resource_name, operation.configuration, operation.actor_id,
  operation.purpose, operation.state, operation.problem, operation.submitted_at, operation.accepted_at,
  operation.activated_at, created.actor_id AS created_by, created.created_at AS resource_created_at
FROM credential_operations AS operation
JOIN credential_operations AS created
  ON created.resource_id = operation.resource_id AND created.purpose = 'create'
WHERE operation.installation_id = @installation_id AND operation.kind = @kind
  AND coalesce(operation.workspace_id, '') = @workspace_id::text
  AND operation.organization_id = @organization_id AND operation.agent_uid = @agent_uid
  AND operation.submitted_at IS NOT NULL
  AND operation.state IN ('queued', 'accepted', 'active', 'closing', 'removing')
  AND (NOT @pending_only::boolean OR operation.state <> 'active')
ORDER BY lower(operation.resource_name), operation.resource_id;

-- name: GatewayQueuedCredentialUsage :one
SELECT count(*) AS operations, coalesce(sum(octet_length(envelope)), 0)::bigint AS bytes
FROM credential_operations
WHERE installation_id = @installation_id AND envelope IS NOT NULL;

-- name: GatewayQueueCredential :one
UPDATE credential_operations
SET state = 'queued', envelope = @envelope::bytea, envelope_sha256 = @envelope_sha256, submitted_at = clock_timestamp()
WHERE id = @id AND state = 'reserved'
RETURNING *;

-- name: GatewayAcceptCredential :execrows
-- The receipt and the removal of the ciphertext are one change.
UPDATE credential_operations
SET state = 'accepted', receipt = @receipt::jsonb, envelope = NULL, accepted_at = clock_timestamp(),
  problem = nullif(problem, 'key_unavailable')
WHERE id = @id AND state = 'queued' AND envelope_sha256 = @envelope_sha256;

-- name: GatewaySetCredentialProblem :execrows
UPDATE credential_operations SET problem = @problem
WHERE id = @id AND state = @state AND problem IS NULL;

-- name: GatewayActivateCredential :execrows
WITH previous AS (
  UPDATE credential_operations AS previous
  SET state = 'replaced', settled_at = clock_timestamp()
  FROM credential_operations AS next
  WHERE next.id = @id AND next.state IN ('accepted', 'closing')
    AND previous.resource_id = next.resource_id AND previous.state = 'active'
  RETURNING previous.id
)
UPDATE credential_operations AS operation
SET state = 'active', problem = NULL, envelope = NULL, receipt = coalesce(operation.receipt, @receipt::jsonb),
  accepted_at = coalesce(operation.accepted_at, clock_timestamp()), activated_at = clock_timestamp()
WHERE operation.id = @id AND operation.state IN ('accepted', 'closing')
  AND (SELECT count(*) FROM previous) >= 0
RETURNING pg_notify('agentz_cluster_health', operation.installation_id::text || '/dependencies');

-- name: GatewayCloseCredential :execrows
UPDATE credential_operations SET state = 'closing'
WHERE id = @id AND state IN ('reserved', 'queued', 'accepted');

-- name: GatewayCloseReservedCredential :execrows
UPDATE credential_operations SET state = 'closing'
WHERE id = @id AND state = 'reserved';

-- name: GatewaySettleClosedCredential :execrows
UPDATE credential_operations
SET state = 'closed', envelope = NULL, receipt = coalesce(sqlc.narg(receipt)::jsonb, receipt), settled_at = clock_timestamp()
WHERE id = @id AND state IN ('closing', 'queued')
RETURNING pg_notify('agentz_cluster_health', installation_id::text || '/dependencies');

-- name: GatewayWithdrawOwnedCredentials :many
-- Delete a workspace, one of its agents or an installation's shared resources.
WITH changed AS (
  UPDATE credential_operations
  SET state = CASE state WHEN 'active' THEN 'removing' ELSE 'closing' END::credential_state
  WHERE installation_id = @installation_id AND organization_id = @organization_id
    AND coalesce(workspace_id, '') = @workspace_id::text
    AND (sqlc.narg(agent_uid)::text IS NULL OR agent_uid = sqlc.narg(agent_uid))
    AND state IN ('reserved', 'queued', 'accepted', 'active')
  RETURNING id, installation_id
)
SELECT id FROM changed, LATERAL pg_notify('agentz_cluster_health', changed.installation_id::text || '/dependencies');

-- name: GatewayWithdrawCredentials :many
-- Connection identities come from If-Match. Agent secret IDs were selected
-- from the agent's own list.
WITH changed AS (
  UPDATE credential_operations
  SET state = CASE state WHEN 'active' THEN 'removing' ELSE 'closing' END::credential_state
  WHERE installation_id = @installation_id AND organization_id = @organization_id
    AND coalesce(workspace_id, '') = @workspace_id::text AND agent_uid = @agent_uid
    AND kind = @kind AND resource_id = ANY(@resource_ids::uuid[])
    AND (kind = 'agent_secret' OR (resource_name = @resource_name AND resource_uid = @resource_uid))
    AND state IN ('reserved', 'queued', 'accepted', 'active')
  RETURNING id, installation_id
)
SELECT id FROM changed, LATERAL pg_notify('agentz_cluster_health', changed.installation_id::text || '/dependencies');

-- name: GatewayMCPRemovalPending :one
SELECT EXISTS (
  SELECT FROM credential_operations
  WHERE installation_id = @installation_id AND organization_id = @organization_id
    AND coalesce(workspace_id, '') = @workspace_id::text AND kind = 'mcp_connection'
    AND resource_name = @resource_name AND resource_id = @resource_id AND resource_uid = @resource_uid
    AND submitted_at IS NOT NULL AND state IN ('queued', 'accepted', 'active', 'closing', 'removing')
);

-- name: GatewayFinishCredentialRemoval :execrows
UPDATE credential_operations AS operation
SET state = 'removed', settled_at = clock_timestamp()
FROM credential_operations AS removed
WHERE removed.id = @id AND removed.state = 'removing'
  AND operation.resource_id = removed.resource_id AND operation.state IN ('replaced', 'removing')
RETURNING pg_notify('agentz_cluster_health', operation.installation_id::text || '/dependencies');

-- name: GatewayGetInstallationOrganization :one
SELECT organization_id FROM installations WHERE id = @id;

-- name: GatewayCreateDownloadTicket :exec
WITH expired AS (
  DELETE FROM download_tickets WHERE expires_at <= now()
)
INSERT INTO download_tickets (ticket_hash, workspace_id, user_id, browser_session_id, file, expires_at)
VALUES (@ticket_hash, @workspace_id, @user_id, sqlc.narg(browser_session_id), @file, @expires_at);

-- name: GatewayGetDownloadTicket :one
-- A ticket stays valid until it expires, so that a download can resume.
SELECT ticket.workspace_id, workspaces.organization_id, ticket.user_id, users.name AS user_name,
  ticket.browser_session_id, ticket.file, ticket.expires_at
FROM download_tickets AS ticket
JOIN workspaces ON workspaces.id = ticket.workspace_id
JOIN users ON users.id = ticket.user_id
JOIN members ON members.user_id = ticket.user_id AND members.organization_id = workspaces.organization_id
LEFT JOIN sessions ON sessions.id = ticket.browser_session_id AND sessions.user_id = ticket.user_id
WHERE ticket.ticket_hash = @ticket_hash
  AND ticket.expires_at > now()
  AND members.disabled_at IS NULL
  AND (ticket.browser_session_id IS NULL OR sessions.expires_at AT TIME ZONE 'UTC' > now());

-- name: GatewaySaveAuthorization :one
-- Rows are useless soon after they expire, so each new one clears the old.
WITH expired AS (
  DELETE FROM provider_authorizations WHERE expires_at < clock_timestamp() - interval '1 day'
)
INSERT INTO provider_authorizations (
  id, organization_id, workspace_id, installation_id, actor_id, browser_session_id,
  resource_name, intent, request, expires_at
) VALUES (
  @id, @organization_id, @workspace_id, sqlc.narg(installation_id), @actor_id, @browser_session_id,
  @resource_name, @intent, @request, @expires_at
)
ON CONFLICT (id) DO UPDATE SET expires_at = provider_authorizations.expires_at
WHERE provider_authorizations.intent = EXCLUDED.intent
  AND provider_authorizations.browser_session_id = EXCLUDED.browser_session_id
  AND provider_authorizations.request = EXCLUDED.request
RETURNING *;

-- name: GatewaySetAuthorizationState :execrows
UPDATE provider_authorizations SET state_sha256 = @state_sha256
WHERE id = @id AND (state_sha256 IS NULL OR state_sha256 = @state_sha256);

-- name: GatewayGetAuthorization :one
SELECT * FROM provider_authorizations WHERE id = @id;

-- name: GatewayFindAuthorization :one
SELECT * FROM provider_authorizations WHERE state_sha256 = @state_sha256;

-- name: GatewayAnswerAuthorization :execrows
UPDATE provider_authorizations SET answered_at = clock_timestamp()
WHERE id = @id AND answered_at IS NULL AND expires_at > clock_timestamp();

-- name: GatewayBeginCredentialAuthorization :execrows
-- From here on the cluster may hold a credential nobody submitted.
UPDATE credential_operations SET submitted_at = coalesce(submitted_at, clock_timestamp())
WHERE id = @id AND state = 'reserved' AND descriptor IS NOT NULL;

-- name: GatewayRecordAuthorizedCredential :execrows
UPDATE credential_operations SET state = 'accepted', receipt = @receipt, accepted_at = clock_timestamp()
WHERE id = @id AND state = 'reserved';

-- name: GatewayStageWorkflowRevision :exec
INSERT INTO workflow_revisions (operation_id, tenant_namespace, agent_name, workflow_name, definition)
VALUES (@operation_id, @tenant_namespace, @agent_name, @workflow_name, @definition);

-- name: GatewayTrackWorkflowChange :exec
INSERT INTO workflow_publications (tenant_namespace, agent_name, workflow_name, latest_id)
VALUES (@tenant_namespace, @agent_name, @workflow_name, @operation_id)
ON CONFLICT (tenant_namespace, agent_name, workflow_name) DO UPDATE SET latest_id = EXCLUDED.latest_id;

-- name: GatewayListWorkflowPublications :many
SELECT p.agent_name, p.workflow_name, p.active_id, p.active_etag, p.active_at,
  c.operation_id, c.action, c.outcome, c.actor_id, c.confirmed_at,
  p.lock_state, p.created_at,
  coalesce(p.title, r.definition->>'title', '')::text AS title,
  coalesce(p.summary, r.definition->>'summary', '')::text AS summary
FROM workflow_publications p
JOIN configuration_changes c ON c.operation_id = p.latest_id
LEFT JOIN workflow_revisions r ON r.operation_id = p.latest_id AND p.active_id IS NULL
WHERE p.tenant_namespace = @tenant_namespace AND p.agent_name = ANY(@agent_names::text[])
  AND (@workflow_name::text = '' OR p.workflow_name = @workflow_name)
ORDER BY coalesce(p.active_at, c.confirmed_at) DESC, p.agent_name, p.workflow_name;

-- name: GatewayGetWorkflowRevision :one
SELECT definition FROM workflow_revisions
WHERE operation_id = @operation_id AND tenant_namespace = @tenant_namespace
  AND agent_name = @agent_name AND workflow_name = @workflow_name;

-- name: GatewayActivateWorkflowRevision :one
WITH published AS (
  UPDATE workflow_publications p
  SET active_id = r.operation_id, active_etag = @active_etag, active_at = now(),
      title = r.definition->>'title', summary = r.definition->>'summary',
      input_schema = jsonb_build_object('inputs', r.definition->'inputs', 'arbitrary_json', r.definition->'arbitrary_json')
  FROM workflow_revisions r
  WHERE p.tenant_namespace = @tenant_namespace AND p.agent_name = @agent_name AND p.workflow_name = @workflow_name
    AND p.latest_id = @operation_id AND r.operation_id = p.latest_id
  RETURNING p.active_id, p.created_at, p.active_at, p.lock_state
)
UPDATE workflow_revisions r
SET definition = r.definition || jsonb_build_object(
  'created_at', p.created_at, 'updated_at', p.active_at, 'lock', p.lock_state)
FROM published p WHERE r.operation_id = p.active_id
RETURNING r.workflow_name;

-- name: GatewayCloseWorkflowRevision :exec
UPDATE workflow_publications SET active_etag = @closed_etag
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = @workflow_name
  AND active_etag = @replaced_etag;

-- name: GatewayDropWorkflowRevisions :exec
WITH publication AS (
  DELETE FROM workflow_publications p
  WHERE p.tenant_namespace = @tenant_namespace AND p.agent_name = @agent_name AND p.workflow_name = @workflow_name
)
DELETE FROM workflow_revisions r
WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name AND r.workflow_name = @workflow_name;

-- name: GatewayObserveWorkflowRuns :exec
-- A late report never reopens a run that ended.
INSERT INTO workflow_runs (
  installation_id, run_uid, workspace_id, tenant_namespace, agent_name, workflow_name,
  run_name, schedule_uid, detail, delivery, created_at, observed_at
)
SELECT @installation_id::uuid, o.run_uid, @workspace_id, @tenant_namespace, o.agent_name, o.workflow_name,
  o.run_name, o.schedule_uid, o.detail, o.delivery, o.created_at, @observed_at::timestamptz
FROM jsonb_to_recordset(@runs::jsonb) AS o(
  run_uid TEXT, agent_name TEXT, workflow_name TEXT, run_name TEXT, schedule_uid TEXT,
  detail JSONB, delivery JSONB, created_at TIMESTAMPTZ
)
JOIN agents a ON a.tenant_namespace = @tenant_namespace AND a.agent_name = o.agent_name
ON CONFLICT (installation_id, run_uid) DO UPDATE SET
  detail = EXCLUDED.detail, observed_at = EXCLUDED.observed_at,
  cancel_requested_by = CASE WHEN EXCLUDED.detail->>'status' IN ('Pending', 'Running') THEN workflow_runs.cancel_requested_by END
WHERE workflow_runs.observed_at <= EXCLUDED.observed_at
  AND workflow_runs.detail IS DISTINCT FROM EXCLUDED.detail
  AND (workflow_runs.detail->>'status' IN ('Pending', 'Running') OR EXCLUDED.detail->>'status' NOT IN ('Pending', 'Running'));

-- name: GatewayForgetWorkflowRuns :exec
-- Removes runs their cluster no longer has. One reported since settled_before
-- may only be missing from a cache there. A delivery receipt outlives its run.
DELETE FROM workflow_runs
WHERE installation_id = @installation_id AND tenant_namespace = @tenant_namespace
  AND NOT EXISTS (SELECT 1 FROM unnest(@run_uids::text[]) AS live(uid) WHERE live.uid = workflow_runs.run_uid)
  AND observed_at < @settled_before AND delivery_status IS NULL;

-- name: GatewayForgetWorkflowRun :exec
-- A delivery receipt recorded meanwhile stays unless someone deleted the run.
DELETE FROM workflow_runs
WHERE installation_id = @installation_id AND run_uid = @run_uid AND (delivery_status IS NULL OR delete_requested);

-- name: GatewayListWorkflowRunDeliveries :many
SELECT min(run_name)::text AS run_name, delivery FROM workflow_runs
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = @workflow_name
  AND delivery IS NOT NULL
GROUP BY delivery;

-- name: GatewayListWorkflowRuns :many
SELECT * FROM workflow_runs
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name AND workflow_name = @workflow_name
  AND (delivery IS NULL OR delivery IN (SELECT unnest(@visible_deliveries::text[])::jsonb))
  AND (@filters::jsonb = '{}' OR detail @> @filters::jsonb)
  AND (COALESCE(cardinality(@run_names::text[]), 0) = 0 OR run_name = ANY(@run_names::text[]))
ORDER BY created_at DESC, run_name
LIMIT NULLIF(@page_size::int, 0) OFFSET @page_offset::bigint;

-- name: GatewayListWebhookRuns :many
SELECT workflow_name, api_key_id, created_at FROM (
  SELECT DISTINCT ON (workflow_name, detail->>'webhook_api_key_id')
    workflow_name, (detail->>'webhook_api_key_id')::text AS api_key_id, created_at, run_name
  FROM workflow_runs
  WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
    AND (@workflow_name::text = '' OR workflow_name = @workflow_name)
    AND detail->>'webhook_api_key_id' IS NOT NULL
  ORDER BY workflow_name, detail->>'webhook_api_key_id', created_at DESC, run_name
) AS latest
ORDER BY created_at DESC, run_name;

-- name: GatewayGetWorkflowRun :one
SELECT * FROM workflow_runs
WHERE tenant_namespace = @tenant_namespace AND agent_name = @agent_name
  AND workflow_name = @workflow_name AND run_name = @run_name
ORDER BY created_at DESC LIMIT 1;

-- name: GatewayGetWorkflowRunByUID :one
SELECT * FROM workflow_runs WHERE installation_id = @installation_id AND run_uid = @run_uid;

-- name: GatewayRecordedWorkflowRuns :many
-- Runs recorded with their session or after they ended. A newer read can still add the session.
SELECT run_uid FROM workflow_runs WHERE installation_id = @installation_id AND run_uid = ANY(@run_uids::text[])
  AND (detail ? 'session_id' OR detail->>'status' NOT IN ('Pending', 'Running'));

-- name: GatewayWorkflowFileBlocked :one
-- A run started locally may not have been reported yet.
SELECT EXISTS (
  SELECT FROM workflow_runs WHERE installation_id = @installation_id AND run_uid = @run_uid
    AND (delete_requested OR workspace_id <> @workspace_id OR agent_name <> @agent_name OR run_name <> @run_name)
);

-- name: GatewayLatestWorkflowRuns :many
SELECT DISTINCT ON (r.agent_name, r.workflow_name) r.*
FROM workflow_runs r
JOIN agents a ON a.tenant_namespace = r.tenant_namespace AND a.agent_name = r.agent_name
JOIN workspaces w ON w.id = r.workspace_id AND w.installation_id = r.installation_id
LEFT JOIN chat_sessions s ON s.workspace_id = r.workspace_id AND s.agent_name = r.agent_name
  AND s.session_id = r.delivery->>'sessionID'
WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = ANY(@agent_names::text[])
  AND (r.delivery IS NULL OR s.kind = 'chat' AND s.parent_session_id IS NULL AND NOT s.deleting
    AND a.kubernetes_uid = r.delivery->>'agentUID' AND w.worker_uid = r.delivery->>'workspaceUID'
    AND s.generation = (r.delivery->>'generation')::bigint
    AND (extract(epoch FROM s.created_at) * 1000000)::bigint = (r.delivery->>'sessionCreatedAt')::bigint)
ORDER BY r.agent_name, r.workflow_name, r.created_at DESC, r.run_name;

-- name: GatewayRequestWorkflowRunStop :execrows
UPDATE workflow_runs SET
  cancel_requested_by = coalesce(sqlc.narg(cancel_requested_by), cancel_requested_by),
  delete_requested = delete_requested OR @delete_requested::boolean
WHERE installation_id = @installation_id AND run_uid = @run_uid;

-- name: GatewayClearWorkflowRunCancel :exec
UPDATE workflow_runs SET cancel_requested_by = NULL
WHERE installation_id = @installation_id AND run_uid = @run_uid;

-- name: GatewayPurgeAgentWorkflowHistory :one
WITH runs AS (
  DELETE FROM workflow_runs d WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM workflow_runs r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    LIMIT @batch_size FOR UPDATE
  )) RETURNING 1
), revisions AS (
  DELETE FROM workflow_revisions d WHERE d.ctid = ANY(ARRAY(
    SELECT r.ctid FROM workflow_revisions r
    WHERE r.tenant_namespace = @tenant_namespace AND r.agent_name = @agent_name
    LIMIT @batch_size FOR UPDATE
  )) RETURNING 1
)
SELECT (EXISTS (SELECT FROM runs) OR EXISTS (SELECT FROM revisions))::boolean;

-- name: GatewayAddWorkflowSchedule :exec
-- Reserves a schedule's name and identity before its cluster hears of it.
INSERT INTO workflow_schedules (id, organization_id, workspace_id, installation_id, agent_name, workflow_name, name, observation, observed_at)
VALUES (@id, @organization_id, @workspace_id, @installation_id, @agent_name, @workflow_name, @name, @observation, now());

-- name: GatewayListWorkflowSchedules :many
-- A creation no cluster saved stays pending until its removal is recorded,
-- even after it was refused.
SELECT sqlc.embed(s), COALESCE(c.action, CASE WHEN NOT EXISTS (
    SELECT FROM configuration_changes saved
    WHERE saved.organization_id = s.organization_id AND saved.installation_id = s.installation_id::text
      AND saved.workspace_id = s.workspace_id AND saved.kind = 'WorkflowSchedule' AND saved.name = s.name
      AND saved.resource_id = s.id::text AND saved.outcome = 'saved'
  ) THEN 'create' END, '')::text AS pending_action, c.confirmed_at AS pending_since
FROM workflow_schedules s
LEFT JOIN configuration_changes c ON c.organization_id = s.organization_id AND c.installation_id = s.installation_id::text
  AND c.workspace_id = s.workspace_id AND c.kind = 'WorkflowSchedule' AND c.name = s.name
  AND c.resource_id = s.id::text AND c.outcome = 'pending'
WHERE s.workspace_id = @workspace_id AND s.agent_name = ANY(@agent_names::text[]) AND s.deleted_at IS NULL
ORDER BY s.name;

-- name: GatewayLockWorkflowScheduleName :one
SELECT * FROM workflow_schedules
WHERE workspace_id = @workspace_id AND name = @name AND deleted_at IS NULL
FOR UPDATE;

-- name: GatewayLockWorkflowSchedule :one
-- Finds the schedule a run came from. Recording a deletion waits for the lock.
SELECT * FROM workflow_schedules
WHERE workspace_id = @workspace_id AND kubernetes_uid = @kubernetes_uid
FOR SHARE;

-- name: GatewayBindWorkflowSchedule :execrows
UPDATE workflow_schedules SET kubernetes_uid = @kubernetes_uid::text
WHERE id = @id AND kubernetes_uid IN ('', @kubernetes_uid::text) AND deleted_at IS NULL;

-- name: GatewayObserveWorkflowSchedules :exec
-- An older read never replaces a newer one. An unchanged schedule is confirmed
-- twice a minute at most.
UPDATE workflow_schedules s SET observation = o.observation::jsonb, observed_at = sqlc.arg(observed_at)::timestamptz
FROM (
  SELECT unnest(sqlc.arg(uids)::text[]) AS uid, unnest(sqlc.arg(observations)::text[]) AS observation
) o
WHERE s.workspace_id = sqlc.arg(workspace_id) AND s.kubernetes_uid = o.uid AND s.deleted_at IS NULL
  AND s.observed_at < sqlc.arg(observed_at)::timestamptz
  AND (s.observation IS DISTINCT FROM o.observation::jsonb OR s.observed_at < sqlc.arg(observed_at)::timestamptz - interval '30 seconds');

-- name: GatewayRestrictWorkflowSchedule :one
UPDATE workflow_schedules SET restriction = @restriction, restriction_sequence = restriction_sequence + 1,
  restricted_by = @restricted_by, restricted_at = clock_timestamp()
WHERE id = @id AND deleted_at IS NULL
RETURNING *;

-- name: GatewayRestrictWorkflowSchedules :many
-- Deletes every schedule of a workflow, or of an agent when workflow_name is empty.
UPDATE workflow_schedules SET restriction = 'delete', restriction_sequence = restriction_sequence + 1,
  restricted_by = @restricted_by, restricted_at = clock_timestamp()
WHERE workspace_id = @workspace_id AND agent_name = @agent_name
  AND (@workflow_name::text = '' OR workflow_name = @workflow_name::text)
  AND restriction <> 'delete' AND deleted_at IS NULL
RETURNING name;

-- name: GatewayRejectScheduleChanges :exec
-- A write that is still in flight can no longer activate a deleted schedule.
UPDATE configuration_changes SET outcome = 'rejected', confirmed_at = clock_timestamp()
WHERE organization_id = @organization_id AND workspace_id = @workspace_id
  AND kind = 'WorkflowSchedule' AND name = ANY(@names::text[]) AND outcome = 'pending'
RETURNING pg_notify('agentz_cluster_health', installation_id::text || '/dependencies');

-- name: GatewayPendingScheduleRestrictions :many
SELECT * FROM workflow_schedules
WHERE workspace_id = @workspace_id AND agent_name = @agent_name AND restriction <> '' AND deleted_at IS NULL
ORDER BY restricted_at;

-- name: GatewayFinishScheduleSuspension :exec
UPDATE workflow_schedules SET restriction = '', observation = @observation, observed_at = now()
WHERE id = @id AND restriction = 'suspend' AND restriction_sequence = @sequence;

-- name: GatewayFinishScheduleDeletion :exec
UPDATE workflow_schedules SET deleted_at = now() WHERE id = ANY(@ids::uuid[]) AND deleted_at IS NULL;

-- name: GatewayWorkflowScheduleChangePending :one
SELECT EXISTS (
  SELECT 1 FROM configuration_changes c JOIN workflow_schedules s ON s.id::text = c.resource_id
  WHERE c.kind = 'WorkflowSchedule' AND c.outcome = 'pending' AND s.workspace_id = @workspace_id
    AND s.agent_name = @agent_name AND s.workflow_name = @workflow_name
);

-- name: GatewayPendingResults :many
SELECT c.installation_id, i.organization_id,
  coalesce(c.status->>'workflowResultsPending' = 'true', false)::boolean AS workflows,
  coalesce(c.status->>'stepResultsPending' = 'true', false)::boolean AS steps
FROM cluster_connections c
JOIN installations i ON i.id = c.installation_id
JOIN cluster_enrollments e ON e.id = c.enrollment_id AND e.retired_at IS NULL
WHERE c.expires_at > now() AND c.report_sequence > 0
  AND (c.status->>'workflowResultsPending' = 'true' OR c.status->>'stepResultsPending' = 'true');

-- name: GatewayLockWorkflowDestination :one
SELECT a.kubernetes_uid, o.owner_user_id, s.created_at, s.generation
FROM workspaces w
JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = @agent_name
JOIN agent_owners o ON o.workspace_id = w.id AND o.agent_name = a.agent_name
JOIN members m ON m.organization_id = w.organization_id AND m.user_id = o.owner_user_id
JOIN chat_sessions s ON s.workspace_id = w.id AND s.agent_name = a.agent_name
WHERE w.id = @workspace_id AND w.organization_id = @organization_id
  AND w.installation_id = @installation_id::uuid AND w.worker_uid = @worker_uid::text
  AND w.state = 'ready' AND w.deleted_at IS NULL AND m.disabled_at IS NULL
  AND a.deleting_at IS NULL AND a.kubernetes_uid <> ''
  AND s.session_id = @session_id AND s.kind = 'chat' AND NOT s.deleting AND s.parent_session_id IS NULL
FOR SHARE OF w, a, o, m, s;

-- name: GatewayGetWorkflowResultReceipt :one
SELECT * FROM workflow_result_receipts
WHERE installation_id = @installation_id AND run_uid = @run_uid;

-- name: GatewayRecordWorkflowResultReceipt :exec
INSERT INTO workflow_result_receipts (installation_id, run_uid, digest, outcome)
VALUES (@installation_id, @run_uid, @digest, @outcome);

-- name: GatewayLockWorkflowResultRun :one
SELECT * FROM workflow_runs
WHERE installation_id = @installation_id AND run_uid = @run_uid FOR UPDATE;

-- name: GatewayRecordWorkflowResult :exec
-- Preserve a richer terminal observation from a live read. Never attach old history to a replacement.
INSERT INTO workflow_runs (
  installation_id, run_uid, workspace_id, tenant_namespace, agent_name, workflow_name,
  run_name, schedule_uid, detail, delivery, created_at, observed_at, delivery_status
)
SELECT @installation_id::uuid, @run_uid, w.id, w.namespace, a.agent_name, @workflow_name,
  @run_name, @schedule_uid, @detail::jsonb, @delivery::jsonb, @created_at::timestamptz, now(), @delivery_status::text
FROM workspaces w JOIN agents a ON a.tenant_namespace = w.namespace AND a.agent_name = @agent_name
WHERE w.id = @workspace_id AND w.organization_id = @organization_id
  AND w.installation_id = @installation_id::uuid AND w.worker_uid = @worker_uid::text
  AND a.kubernetes_uid = @agent_uid::text AND a.deleting_at IS NULL AND w.deleted_at IS NULL
ON CONFLICT (installation_id, run_uid) DO UPDATE SET
  delivery_status = EXCLUDED.delivery_status, cancel_requested_by = NULL,
  detail = CASE WHEN workflow_runs.detail->>'status' IN ('Pending', 'Running')
    THEN EXCLUDED.detail ELSE workflow_runs.detail END,
  observed_at = greatest(workflow_runs.observed_at, EXCLUDED.observed_at);

-- name: GatewayHasUnsettledCredentials :one
SELECT EXISTS (
  SELECT FROM credential_operations
  WHERE workspace_id = @workspace_id::text
    AND (sqlc.narg(agent_uid)::text IS NULL OR agent_uid = sqlc.narg(agent_uid))
    AND state NOT IN ('replaced', 'closed', 'removed')
);

-- name: GatewayAuthorizeWorkerAgent :one
-- A dashboard write keeps these rows locked through its local commit.
SELECT w.organization_id, w.namespace
FROM cluster_connections c
JOIN cluster_enrollments e ON e.id = c.enrollment_id AND e.installation_id = c.installation_id
JOIN installations i ON i.id = c.installation_id
JOIN workspaces w ON w.installation_id = i.id AND w.organization_id = i.organization_id
JOIN agents a ON a.tenant_namespace = w.namespace
JOIN agent_owners o ON o.workspace_id = w.id AND o.organization_id = w.organization_id AND o.agent_name = a.agent_name
WHERE c.installation_id = @installation_id AND c.generation = @generation
  AND c.enrollment_id = @enrollment_id AND e.confirmed_at IS NOT NULL AND e.retired_at IS NULL
  AND c.expires_at > clock_timestamp()
  AND w.id = @workspace_id AND w.worker_uid = @workspace_uid::text
  AND w.state = 'ready' AND w.type = 'general' AND w.deleted_at IS NULL
  AND a.agent_name = @agent_name AND a.kubernetes_uid = @agent_uid AND a.deleting_at IS NULL
FOR SHARE OF c, e, w, a, o;

-- name: GatewayReleaseCredential :exec
-- The resource stays, but no longer uses a credential.
UPDATE credential_operations SET state = 'removed', settled_at = clock_timestamp()
WHERE resource_id = @resource_id AND state IN ('active', 'replaced');

-- name: GatewayListReservedGuardrailConnections :many
-- The connections that these credentials were reserved for. An empty UID means
-- the cluster's answer was lost.
SELECT resource_name, resource_uid, resource_id, configuration FROM credential_operations
WHERE id = ANY(@ids::uuid[]) AND workspace_id = @workspace_id::text
  AND kind = 'guardrail_connection' AND purpose = 'create';

-- name: GatewayWorkspaceRemoval :one
SELECT r.* FROM workspace_removals r JOIN workspaces w ON w.id = r.workspace_id
WHERE r.workspace_id = @workspace_id AND w.organization_id = @organization_id
  AND w.deleted_at IS NOT NULL AND w.namespace = r.namespace
  AND w.installation_id IS NOT DISTINCT FROM r.installation_id
  AND (r.uid = '' OR w.installation_id IS NULL OR r.uid = w.worker_uid);

-- name: GatewayAdvanceWorkspaceRemoval :execrows
UPDATE workspace_removals SET phase = @next_phase, problem = @problem, uid = @uid
WHERE workspace_id = @workspace_id AND phase = @phase
  AND (uid = '' OR uid = @uid) AND (phase, problem, uid) IS DISTINCT FROM (@next_phase, @problem, @uid);

-- name: GatewayFinishWorkspaceRemoval :exec
WITH schedules AS (
  UPDATE workflow_schedules AS s SET deleted_at = now(), restriction = ''
  WHERE s.workspace_id = @workspace_id AND s.deleted_at IS NULL
), retired AS (
  UPDATE configuration_changes AS c SET outcome = CASE WHEN c.action = 'delete' THEN 'deleted' ELSE 'rejected' END,
    confirmed_at = clock_timestamp()
  WHERE c.workspace_id = @workspace_id AND c.outcome = 'pending'
  RETURNING pg_notify('agentz_cluster_health', c.installation_id::text || '/dependencies')
)
DELETE FROM workspace_inherited_resources AS h WHERE h.workspace_id = @workspace_id AND h.organization_id = @organization_id;

-- name: GatewayLockInstallation :one
-- Reservations hold this row, so none can start once a removal has the lock.
SELECT id FROM installations
WHERE id = @installation_id AND organization_id = @organization_id
FOR UPDATE;

-- name: GatewayFreezeInstallation :execrows
-- Records what the installation owns before its access ends. Abandoning a
-- removal that is still pending keeps the original evidence.
INSERT INTO installation_removals AS removal (installation_id, requested_by, evidence, abandoned_at, abandoned_by)
SELECT i.id, @actor_id::text, jsonb_build_object(
  'cluster_uid', i.cluster_uid,
  'enrollments', (SELECT jsonb_agg(jsonb_build_object('id', e.id, 'confirmed_at', e.confirmed_at))
    FROM cluster_enrollments e WHERE e.installation_id = i.id),
  'keys', (SELECT jsonb_agg(k.id) FROM recipient_keys k WHERE k.installation_id = i.id AND k.retired_at IS NULL),
  'workspaces', (SELECT jsonb_agg(jsonb_build_object('id', w.id, 'name', w.name, 'uid', w.worker_uid,
      'deleted_at', w.deleted_at)) FROM workspaces w WHERE w.installation_id = i.id),
  'agents', (SELECT jsonb_agg(jsonb_build_object('workspace_id', w.id, 'name', a.agent_name, 'uid', a.kubernetes_uid,
      'resource_id', a.resource_id, 'deleting_at', a.deleting_at))
    FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace WHERE w.installation_id = i.id),
  'resources', (SELECT jsonb_agg(owned) FROM (
    SELECT latest.kind, latest.name, latest.uid, latest.resource_id FROM (
      SELECT DISTINCT ON (c.kind, c.name) c.kind, c.name, c.uid, c.resource_id, c.outcome
      FROM configuration_changes c
      WHERE c.organization_id = i.organization_id AND c.installation_id = i.id::text
        AND c.workspace_id = '' AND c.outcome <> 'rejected'
      ORDER BY c.kind, c.name, c.sequence DESC
    ) AS latest WHERE latest.outcome <> 'deleted'
    UNION
    SELECT CASE o.kind WHEN 'inference_provider' THEN 'InferenceProvider'
        WHEN 'mcp_connection' THEN 'MCPConnection' WHEN 'guardrail_connection' THEN 'GuardrailConnection'
        ELSE o.kind END, o.resource_name, o.resource_uid, o.resource_id::text
    FROM credential_operations o
    WHERE o.installation_id = i.id AND o.workspace_id IS NULL AND o.resource_uid <> ''
      AND o.state NOT IN ('closed', 'removed', 'replaced')
  ) AS owned),
  'credentials', (SELECT jsonb_agg(jsonb_build_object('id', o.id, 'workspace_id', o.workspace_id,
      'resource_id', o.resource_id, 'uid', o.resource_uid, 'state', o.state))
    FROM credential_operations o
    WHERE o.installation_id = i.id AND o.state NOT IN ('closed', 'removed', 'replaced'))
),
  CASE WHEN @abandon::boolean THEN clock_timestamp() END,
  CASE WHEN @abandon::boolean THEN @actor_id::text END
FROM installations AS i
WHERE i.id = @installation_id AND i.organization_id = @organization_id AND i.deleted_at IS NULL
ON CONFLICT (installation_id) DO UPDATE SET
  abandoned_at = excluded.abandoned_at, abandoned_by = excluded.abandoned_by, problem = '',
  evidence = removal.evidence || jsonb_build_object('at_abandonment', excluded.evidence)
WHERE removal.abandoned_at IS NULL AND excluded.abandoned_at IS NOT NULL
RETURNING pg_notify('agentz_cluster_health', installation_id::text);

-- name: GatewayGetInstallationRemoval :one
SELECT removal.*, installations.organization_id, installations.cluster_uid, installations.deleted_at,
  EXISTS (
    SELECT FROM cluster_enrollments AS enrollment
    WHERE enrollment.installation_id = installations.id AND enrollment.confirmed_at IS NOT NULL
      AND enrollment.retired_at IS NULL
  )::boolean AS admitted
FROM installation_removals AS removal
JOIN installations ON installations.id = removal.installation_id
WHERE removal.installation_id = @installation_id;

-- name: GatewaySetInstallationRemovalProblem :exec
UPDATE installation_removals AS removal SET problem = @problem
FROM installations
WHERE removal.installation_id = @installation_id AND installations.id = removal.installation_id
  AND installations.deleted_at IS NULL AND removal.abandoned_at IS NULL AND removal.problem <> @problem
RETURNING pg_notify('agentz_cluster_health', removal.installation_id::text);

-- name: GatewayInstallationDependencies :one
-- Counts what the installation still has to run or settle.
SELECT
  (SELECT count(*) FROM workspaces w
    WHERE w.installation_id = @installation_id AND w.deleted_at IS NULL) AS workspaces,
  (SELECT count(*) FROM workspaces w
    WHERE w.installation_id = @installation_id AND w.deleted_at IS NOT NULL AND NOT EXISTS (
      SELECT FROM cleanup_requests c
      WHERE c.workspace_id = w.id AND c.organization_id = w.organization_id
        AND c.operation = 'workspace_delete' AND c.completed_at IS NOT NULL
    )) AS deleting_workspaces,
  (SELECT count(*) FROM agents a JOIN workspaces w ON w.namespace = a.tenant_namespace
    WHERE w.installation_id = @installation_id) AS agents,
  (SELECT count(*) FROM credential_operations o
    WHERE o.installation_id = @installation_id
      AND o.state IN ('reserved', 'queued', 'accepted', 'closing', 'removing')) AS pending_credentials,
  (SELECT count(*) FROM configuration_changes c
    WHERE c.installation_id = (@installation_id)::uuid::text AND c.outcome = 'pending') AS pending_changes;

-- name: GatewayInstallationCredentialStatus :one
SELECT count(*) > 0 AS unsettled, count(*) FILTER (WHERE id = ANY(@unbound::uuid[])) > 0 AS unbound
FROM credential_operations
WHERE installation_id = @installation_id AND state NOT IN ('replaced', 'closed', 'removed');

-- name: GatewayFinishInstallationRemoval :execrows
-- The installation keeps its ID, so a late report still finds it retired. Its
-- cluster becomes free to join a new installation, and its name to name one.
WITH finished AS (
  UPDATE installations SET cluster_uid = NULL, placement_enabled = false, deleted_at = clock_timestamp()
  FROM installation_removals AS removal
  WHERE installations.id = @installation_id AND removal.installation_id = installations.id
    AND installations.deleted_at IS NULL AND removal.abandoned_at IS NULL
  RETURNING installations.id
), keys AS (
  UPDATE recipient_keys SET retired_at = clock_timestamp()
  FROM finished WHERE recipient_keys.installation_id = finished.id AND recipient_keys.retired_at IS NULL
), changes AS (
  UPDATE configuration_changes AS c
  SET outcome = CASE WHEN c.action = 'delete' THEN 'deleted' ELSE 'rejected' END, confirmed_at = clock_timestamp()
  FROM finished WHERE c.installation_id = finished.id::text AND c.outcome = 'pending'
)
UPDATE installation_removals AS removal SET problem = ''
FROM finished WHERE removal.installation_id = finished.id
RETURNING pg_notify('agentz_cluster_health', removal.installation_id::text);

-- name: GatewayAbandonInstallation :exec
-- Nothing here claims that the cluster removed anything. Encrypted values are
-- discarded, because the only key that opens them is lost to AgentZ.
WITH unfinished AS (
  UPDATE workspace_removals AS r SET phase = 'abandoned', problem = ''
  WHERE r.installation_id = @installation_id AND NOT EXISTS (
    SELECT FROM cleanup_requests c
    WHERE c.workspace_id = r.workspace_id AND c.operation = 'workspace_delete' AND c.completed_at IS NOT NULL
  )
  RETURNING r.workspace_id
), released AS (
  DELETE FROM workspace_inherited_resources AS h USING unfinished
  WHERE h.workspace_id = unfinished.workspace_id AND h.organization_id = @organization_id
), stuck AS (
  UPDATE workspaces AS w SET state = 'failed', failure_reason = 'Its cluster was abandoned before setup finished.'
  WHERE w.installation_id = @installation_id AND w.deleted_at IS NULL AND w.state = 'provisioning'
), credentials AS (
  UPDATE credential_operations AS o SET state = 'abandoned', envelope = NULL, settled_at = clock_timestamp()
  WHERE o.installation_id = @installation_id AND o.state NOT IN ('closed', 'removed', 'replaced')
), keys AS (
  UPDATE recipient_keys AS k SET retired_at = clock_timestamp()
  WHERE k.installation_id = @installation_id AND k.retired_at IS NULL
)
UPDATE installations AS i SET placement_enabled = false
WHERE i.id = @installation_id AND i.organization_id = @organization_id;

-- name: GatewayAbandonWorkspaceRemoval :many
-- Ends the cleanup of a workspace whose cluster was abandoned, without
-- recording it as confirmed.
WITH ended AS (
  UPDATE workspace_removals AS r SET phase = 'abandoned', problem = ''
  FROM installation_removals AS i
  WHERE r.workspace_id = @workspace_id AND i.installation_id = r.installation_id AND i.abandoned_at IS NOT NULL
  RETURNING r.workspace_id
), released AS (
  DELETE FROM workspace_inherited_resources AS h USING ended
  WHERE h.workspace_id = ended.workspace_id AND h.organization_id = @organization_id
)
SELECT workspace_id FROM ended;

-- name: GatewayRetiredScope :one
SELECT
  EXISTS (SELECT FROM organization_removals o WHERE o.organization_id = @organization_id)::boolean AS organization,
  EXISTS (
    SELECT FROM workspaces w JOIN installation_removals i ON i.installation_id = w.installation_id
    WHERE w.id = @workspace_id AND i.abandoned_at IS NOT NULL
  )::boolean AS installation;

-- name: GatewayGetOrganizationRemoval :one
SELECT * FROM organization_removals WHERE organization_id = @organization_id;

-- name: GatewayListInstallationsToRetire :many
SELECT i.id FROM installations i
WHERE i.organization_id = @organization_id
  AND NOT EXISTS (SELECT FROM installation_removals r WHERE r.installation_id = i.id)
ORDER BY i.id;

-- name: GatewayOrganizationObligations :one
SELECT
  (SELECT count(*) FROM workspaces w
    WHERE w.organization_id = @organization_id AND w.installation_id IS NULL AND NOT EXISTS (
      SELECT FROM cleanup_requests c
      WHERE c.workspace_id = w.id AND c.operation = 'workspace_delete' AND c.completed_at IS NOT NULL
    )) AS hosted_workspaces,
  (SELECT count(*) FROM installations i
    WHERE i.organization_id = @organization_id AND i.deleted_at IS NULL AND NOT EXISTS (
      SELECT FROM installation_removals r WHERE r.installation_id = i.id AND r.abandoned_at IS NOT NULL
    )) AS installations;

-- name: GatewaySetOrganizationRemovalProblem :exec
UPDATE organization_removals SET problem = @problem
WHERE organization_id = @organization_id AND completed_at IS NULL AND problem <> @problem;

-- name: GatewayFinishOrganizationRemoval :execrows
UPDATE organization_removals SET completed_at = clock_timestamp(), problem = ''
WHERE organization_id = @organization_id AND completed_at IS NULL;
