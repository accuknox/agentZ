-- +goose Up
-- A browser cannot send its bearer token when it navigates to a download.
-- file is the runtimepb.StepFile the user was allowed to read. Tickets live
-- for an hour, so they skip the WAL.
CREATE UNLOGGED TABLE download_tickets (
  ticket_hash BYTEA PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  browser_session_id TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  file BYTEA NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE download_tickets;
