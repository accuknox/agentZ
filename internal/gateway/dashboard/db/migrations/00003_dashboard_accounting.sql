-- +goose Up
ALTER TABLE dashboards ADD UNIQUE (tenant_namespace, id);

ALTER TABLE dashboard_widgets
  DROP CONSTRAINT dashboard_widgets_dashboard_id_fkey,
  ADD FOREIGN KEY (tenant_namespace, dashboard_id)
    REFERENCES dashboards(tenant_namespace, id) ON DELETE CASCADE;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION dashboard_account_deleted_data()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  -- Retention can remove records between a count and the foreign key cascade.
  WITH removed AS (
    DELETE FROM dashboard_temporal_records t
    USING dashboard_widgets w
    WHERE (w.tenant_namespace, w.dashboard_id) = (OLD.tenant_namespace, OLD.id)
      AND (t.tenant_namespace, t.widget_revision) = (w.tenant_namespace, w.revision)
    RETURNING t.byte_size
  ), totals AS (
    SELECT count(*) AS records, sum(byte_size) AS bytes FROM removed
  )
  UPDATE dashboard_tenant_usage u
  SET temporal_records = u.temporal_records - totals.records,
      temporal_bytes = u.temporal_bytes - totals.bytes,
      updated_at = now()
  FROM totals
  WHERE u.tenant_namespace = OLD.tenant_namespace AND totals.records > 0;

  WITH totals AS (
    SELECT sum(l.byte_size) AS bytes
    FROM dashboard_latest_records l
    JOIN dashboard_widgets w ON (w.tenant_namespace, w.revision) = (l.tenant_namespace, l.widget_revision)
    WHERE (w.tenant_namespace, w.dashboard_id) = (OLD.tenant_namespace, OLD.id)
  )
  UPDATE dashboard_agent_usage u
  SET latest_bytes = greatest(0, u.latest_bytes - totals.bytes),
      updated_at = now()
  FROM totals
  WHERE (u.tenant_namespace, u.agent_name) = (OLD.tenant_namespace, OLD.agent_name)
    AND totals.bytes IS NOT NULL
    -- Deleting the agent cascades to its usage row as well.
    AND EXISTS (SELECT FROM agents WHERE (tenant_namespace, agent_name) = (OLD.tenant_namespace, OLD.agent_name));

  RETURN OLD;
END;
$$;
-- +goose StatementEnd

-- Repair earlier double debits, including missing counters and empty tenants.
LOCK TABLE dashboard_temporal_records, dashboard_tenant_usage IN SHARE ROW EXCLUSIVE MODE;

WITH actual AS (
  SELECT tenant_namespace, count(*) AS records, sum(byte_size) AS bytes
  FROM dashboard_temporal_records
  GROUP BY tenant_namespace
)
INSERT INTO dashboard_tenant_usage (tenant_namespace, temporal_records, temporal_bytes)
SELECT tenant_namespace, coalesce(records, 0), coalesce(bytes, 0)
FROM actual FULL JOIN dashboard_tenant_usage USING (tenant_namespace)
ON CONFLICT (tenant_namespace) DO UPDATE
SET temporal_records = excluded.temporal_records,
    temporal_bytes = excluded.temporal_bytes,
    updated_at = now()
WHERE (dashboard_tenant_usage.temporal_records, dashboard_tenant_usage.temporal_bytes)
   <> (excluded.temporal_records, excluded.temporal_bytes);
