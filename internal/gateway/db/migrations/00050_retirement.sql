-- +goose Up
-- A value whose cluster was abandoned. Nobody can confirm what happened to it.
ALTER TYPE credential_state ADD VALUE IF NOT EXISTS 'abandoned';

-- The end of an installation: confirmed by its cluster, or given up without
-- that confirmation. It can never be both, and neither is undone.
CREATE TABLE installation_removals (
  installation_id UUID PRIMARY KEY REFERENCES installations(id),
  requested_by TEXT NOT NULL,
  requested_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  -- What the installation owned when it was frozen, without any credential.
  evidence JSONB NOT NULL,
  problem TEXT NOT NULL DEFAULT '',
  completed_at TIMESTAMPTZ,
  abandoned_at TIMESTAMPTZ,
  abandoned_by TEXT,
  CHECK (completed_at IS NULL OR abandoned_at IS NULL),
  CHECK ((abandoned_at IS NULL) = (abandoned_by IS NULL))
);

CREATE TABLE organization_removals (
  organization_id TEXT PRIMARY KEY REFERENCES organizations(id),
  requested_by TEXT NOT NULL,
  requested_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  evidence JSONB NOT NULL,
  problem TEXT NOT NULL DEFAULT '',
  completed_at TIMESTAMPTZ
);

-- Retiring an installation locks its row FOR UPDATE, so a reservation either
-- commits before the freeze and is part of it, or sees the removal here.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION require_live_workspace() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  target UUID := nullif(to_jsonb(NEW)->>'installation_id', '')::uuid;
BEGIN
  IF NEW.workspace_id IS NOT NULL AND NEW.workspace_id <> '' THEN
    PERFORM FROM workspaces WHERE id = NEW.workspace_id AND organization_id = NEW.organization_id
      AND deleted_at IS NULL FOR SHARE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'workspace unavailable' USING ERRCODE = '23503', CONSTRAINT = 'reservation_live_workspace';
    END IF;
  END IF;
  IF target IS NOT NULL THEN
    PERFORM FROM installations WHERE id = target FOR KEY SHARE;
    PERFORM FROM installation_removals WHERE installation_id = target;
    IF FOUND THEN
      RAISE EXCEPTION 'installation unavailable' USING ERRCODE = '23503', CONSTRAINT = 'reservation_live_installation';
    END IF;
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION require_live_workspace() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.workspace_id IS NOT NULL AND NEW.workspace_id <> '' THEN
    PERFORM FROM workspaces WHERE id = NEW.workspace_id AND organization_id = NEW.organization_id
      AND deleted_at IS NULL FOR SHARE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'workspace unavailable' USING ERRCODE = '23503', CONSTRAINT = 'reservation_live_workspace';
    END IF;
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd
DROP TABLE organization_removals;
DROP TABLE installation_removals;
-- PostgreSQL cannot remove the added credential state.
