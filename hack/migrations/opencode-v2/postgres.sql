BEGIN;
UPDATE chat_sessions SET status = 'idle' WHERE status <> 'idle';
UPDATE workflow_node_preferred_tools
SET tool_name = CASE tool_name WHEN 'bash' THEN 'shell' WHEN 'task' THEN 'subagent' WHEN 'apply_patch' THEN 'patch' END
WHERE tool_name IN ('bash', 'task', 'apply_patch');
-- Evaluation results as they were before transcripts are re-snapshotted, for rollback.
CREATE TABLE IF NOT EXISTS opencode_v1_evaluation_results (id UUID PRIMARY KEY, result JSONB NOT NULL);
INSERT INTO opencode_v1_evaluation_results SELECT id, result FROM workflow_run_evaluations ON CONFLICT DO NOTHING;
COMMIT;
