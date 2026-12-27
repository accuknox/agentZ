-- +goose Up
ALTER TABLE observer_trace_spans
  ADD COLUMN installation_id UUID,
  ADD COLUMN detail_expires_at TIMESTAMPTZ;
ALTER TABLE observer_app_operations
  ADD COLUMN installation_id UUID,
  ADD COLUMN detail_expires_at TIMESTAMPTZ;
ALTER TABLE observer_guardrail_events
  ADD COLUMN installation_id UUID,
  ADD COLUMN detail_expires_at TIMESTAMPTZ;

CREATE OR REPLACE VIEW observer_app_spans AS
SELECT op.id, op.organization_id, op.workspace_id, op.client_id, op.app_name, op.grant_id, op.user_id,
  op.resource_kind, op.resource_namespace, op.resource_name, op.resource_uid, op.target_id,
  COALESCE(run.trace_id, op.trace_id)::bytea AS trace_id, op.span_id,
  CASE WHEN op.native THEN op.parent_span_id
    WHEN op.resource_kind = 'turn' THEN ''::bytea
    ELSE COALESCE(run.span_id, op.parent_span_id) END::bytea AS parent_span_id,
  op.start_time, op.end_time, op.duration_ns, op.name, op.span_class, op.operation_name,
  CASE WHEN op.native OR op.resource_kind <> 'tool' THEN op.status_code
    WHEN result.is_error THEN 'ERROR' WHEN result.id IS NOT NULL THEN 'OK' ELSE 'UNSET' END::text AS status_code,
  op.error_type, op.error_message, op.model, op.tool_name,
  COALESCE(NULLIF(op.session_id, ''), run.session_id, '')::text AS session_id,
  op.input_tokens, op.output_tokens, op.reasoning_tokens, op.cached_input_tokens, op.cached_write_tokens, op.cost_usd,
  op.ingested_at, op.agent_kind, COALESCE(NULLIF(op.turn_id, ''), run.turn_id, '')::text AS turn_id,
  op.tool_call_id, op.run_id, op.source_operation_id, op.result_id,
  ((op.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR op.native) AND (op.resource_kind <> 'tool' OR NOT EXISTS (
    SELECT 1 FROM observer_app_operations mcp
    WHERE mcp.organization_id = op.organization_id AND mcp.workspace_id = op.workspace_id
      AND mcp.client_id = op.client_id AND mcp.user_id = op.user_id
      AND mcp.resource_kind = 'mcp' AND mcp.tool_call_id = op.tool_call_id AND mcp.run_id = op.run_id
      AND mcp.agent_kind = op.agent_kind
  ))) AS visible, op.native, op.api_key_id, op.installation_id, op.detail_expires_at
FROM observer_app_operations op
LEFT JOIN observer_app_operations run ON run.id = op.run_id
LEFT JOIN observer_app_tool_results result ON result.id = op.result_id;

-- Each start of a customer cluster's observer is a source that numbers its
-- reports from one. Everything through sequence is stored here.
CREATE TABLE observer_sources (
  installation_id UUID NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
  source_id UUID NOT NULL,
  sequence BIGINT NOT NULL DEFAULT 0,
  captured_at TIMESTAMPTZ,
  PRIMARY KEY (installation_id, source_id)
);

-- Activity a customer cluster saw but had no room to keep.
CREATE TABLE observer_gaps (
  tenant_namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('process', 'file', 'network')),
  started_at TIMESTAMPTZ NOT NULL,
  ended_at TIMESTAMPTZ NOT NULL,
  dropped BIGINT NOT NULL CHECK (dropped > 0),
  FOREIGN KEY (tenant_namespace, agent_name)
    REFERENCES agents(tenant_namespace, agent_name) ON DELETE CASCADE
);
CREATE INDEX observer_gaps_agent_idx
  ON observer_gaps (tenant_namespace, agent_name, kind, ended_at DESC);

-- +goose Down
DROP TABLE observer_gaps;
DROP TABLE observer_sources;
DROP VIEW observer_app_spans;
CREATE VIEW observer_app_spans AS
SELECT op.id, op.organization_id, op.workspace_id, op.client_id, op.app_name, op.grant_id, op.user_id,
  op.resource_kind, op.resource_namespace, op.resource_name, op.resource_uid, op.target_id,
  COALESCE(run.trace_id, op.trace_id)::bytea AS trace_id, op.span_id,
  CASE WHEN op.native THEN op.parent_span_id
    WHEN op.resource_kind = 'turn' THEN ''::bytea
    ELSE COALESCE(run.span_id, op.parent_span_id) END::bytea AS parent_span_id,
  op.start_time, op.end_time, op.duration_ns, op.name, op.span_class, op.operation_name,
  CASE WHEN op.native OR op.resource_kind <> 'tool' THEN op.status_code
    WHEN result.is_error THEN 'ERROR' WHEN result.id IS NOT NULL THEN 'OK' ELSE 'UNSET' END::text AS status_code,
  op.error_type, op.error_message, op.model, op.tool_name,
  COALESCE(NULLIF(op.session_id, ''), run.session_id, '')::text AS session_id,
  op.input_tokens, op.output_tokens, op.reasoning_tokens, op.cached_input_tokens, op.cached_write_tokens, op.cost_usd,
  op.ingested_at, op.agent_kind, COALESCE(NULLIF(op.turn_id, ''), run.turn_id, '')::text AS turn_id,
  op.tool_call_id, op.run_id, op.source_operation_id, op.result_id,
  ((op.agent_kind NOT IN ('github-copilot-cli', 'github-copilot-desktop') OR op.native) AND (op.resource_kind <> 'tool' OR NOT EXISTS (
    SELECT 1 FROM observer_app_operations mcp
    WHERE mcp.organization_id = op.organization_id AND mcp.workspace_id = op.workspace_id
      AND mcp.client_id = op.client_id AND mcp.user_id = op.user_id
      AND mcp.resource_kind = 'mcp' AND mcp.tool_call_id = op.tool_call_id AND mcp.run_id = op.run_id
      AND mcp.agent_kind = op.agent_kind
  ))) AS visible, op.native, op.api_key_id
FROM observer_app_operations op
LEFT JOIN observer_app_operations run ON run.id = op.run_id
LEFT JOIN observer_app_tool_results result ON result.id = op.result_id;
ALTER TABLE observer_guardrail_events
  DROP COLUMN detail_expires_at,
  DROP COLUMN installation_id;
ALTER TABLE observer_app_operations
  DROP COLUMN detail_expires_at,
  DROP COLUMN installation_id;
ALTER TABLE observer_trace_spans
  DROP COLUMN detail_expires_at,
  DROP COLUMN installation_id;
