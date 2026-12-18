-- +goose Up
-- Tickets live for a minute and are consumed once, so they skip the WAL.
CREATE UNLOGGED TABLE opencode_tickets (
  ticket_hash BYTEA PRIMARY KEY,
  api_key_id TEXT NOT NULL REFERENCES apikeys(id) ON DELETE CASCADE,
  agent_name TEXT NOT NULL,
  connect_route TEXT NOT NULL,
  pty_id TEXT NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE opencode_tickets;
