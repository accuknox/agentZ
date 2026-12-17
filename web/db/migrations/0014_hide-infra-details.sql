UPDATE "delegation_grants" SET "selection" = jsonb_build_object(
  'models', coalesce((
    SELECT jsonb_agg(
      (model - 'namespace' - 'uid') || jsonb_build_object(
        'scope', CASE WHEN model->>'namespace' LIKE 'org-%' THEN 'Organisation' ELSE 'Workspace' END,
        'id', (model->>'workspace_id') || '/'
          || left(encode(sha256(convert_to((model->>'workspace_id') || '/' || (model->>'uid'), 'UTF8')), 'hex'), 32)
          || '/' || (model->>'model')
      ) ORDER BY position
    )
    FROM jsonb_array_elements("selection"->'models') WITH ORDINALITY AS models(model, position)
  ), '[]'::jsonb),
  'mcp', coalesce((
    SELECT jsonb_agg(
      (connection - 'namespace' - 'uid') || jsonb_build_object(
        'scope', CASE WHEN connection->>'namespace' LIKE 'org-%' THEN 'Organisation' ELSE 'Workspace' END
      ) ORDER BY position
    )
    FROM jsonb_array_elements("selection"->'mcp') WITH ORDINALITY AS connections(connection, position)
  ), '[]'::jsonb)
)
WHERE EXISTS (
  SELECT 1 FROM jsonb_array_elements(
    coalesce("selection"->'models', '[]'::jsonb) || coalesce("selection"->'mcp', '[]'::jsonb)
  ) AS item
  WHERE item ? 'namespace'
);
--> statement-breakpoint
UPDATE "workspaces"
SET "failure_reason" = 'Workspace setup failed. Retry provisioning or contact an administrator.'
WHERE "failure_reason" IS NOT NULL;
