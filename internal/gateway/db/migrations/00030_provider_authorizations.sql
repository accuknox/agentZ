-- +goose Up
-- Each row binds one provider sign-in to the browser session that started it
-- and to one exact resource and target. It never holds a code or a token.
CREATE TABLE provider_authorizations (
  id UUID PRIMARY KEY,
  -- Set once the provider can send a callback.
  state_sha256 BYTEA UNIQUE,
  organization_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  installation_id UUID REFERENCES installations(id) ON DELETE CASCADE,
  actor_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  browser_session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  resource_name TEXT NOT NULL,
  -- The exact custody descriptor. Its operation is this row's ID.
  intent BYTEA NOT NULL,
  -- Public settings that finish the save.
  request JSONB NOT NULL,
  -- Set before the callback's code is relayed, so it is relayed once.
  answered_at TIMESTAMPTZ,
  expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX provider_authorizations_expiry_idx ON provider_authorizations(expires_at);
CREATE INDEX provider_authorizations_session_idx ON provider_authorizations(browser_session_id);

-- +goose Down
DROP TABLE provider_authorizations;
