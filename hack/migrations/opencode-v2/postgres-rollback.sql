BEGIN;
UPDATE workflow_node_preferred_tools
SET tool_name = CASE tool_name WHEN 'shell' THEN 'bash' WHEN 'subagent' THEN 'task' WHEN 'patch' THEN 'apply_patch' END
WHERE tool_name IN ('shell', 'subagent', 'patch');
CREATE TABLE IF NOT EXISTS opencode_v1_evaluation_results (id UUID PRIMARY KEY, result JSONB NOT NULL);
UPDATE workflow_run_evaluations e SET result = v1.result
FROM opencode_v1_evaluation_results v1 WHERE v1.id = e.id AND e.result IS DISTINCT FROM v1.result;
COMMIT;
