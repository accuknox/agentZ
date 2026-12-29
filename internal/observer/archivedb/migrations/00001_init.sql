-- +goose Up
CREATE TABLE sources (
  id BLOB PRIMARY KEY,
  sequence INTEGER NOT NULL
) STRICT;

-- Reports wait here until the control plane has stored them.
CREATE TABLE reports (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  source_id BLOB NOT NULL,
  sequence INTEGER NOT NULL,
  namespace TEXT NOT NULL,
  -- Samples may be dropped for lack of room. Evidence may not.
  sample INTEGER NOT NULL,
  size INTEGER NOT NULL,
  body BLOB NOT NULL,
  UNIQUE (source_id, sequence)
) STRICT;
CREATE INDEX reports_namespace ON reports (namespace);

-- start_time is in microseconds, the precision the control plane keeps. owner
-- is an agent's UID or an app's client ID.
CREATE TABLE detail (
  id INTEGER PRIMARY KEY,
  namespace TEXT NOT NULL,
  kind TEXT NOT NULL,
  owner TEXT NOT NULL,
  trace_id BLOB NOT NULL,
  span_id BLOB NOT NULL,
  start_time INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  size INTEGER NOT NULL,
  body BLOB NOT NULL,
  UNIQUE (namespace, kind, trace_id, span_id, start_time)
) STRICT;
CREATE INDEX detail_expiry ON detail (expires_at);
CREATE INDEX detail_age ON detail (namespace, expires_at) WHERE kind <> 'guardrail';
CREATE INDEX detail_owner ON detail (namespace, kind, owner);

CREATE TABLE gaps (
  namespace TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  agent_uid TEXT NOT NULL,
  kind TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  ended_at INTEGER NOT NULL,
  dropped INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (namespace, agent_uid, kind)
) STRICT;

-- Clients whose activity is not accepted again. Their IDs are never reused.
CREATE TABLE purged (
  namespace TEXT NOT NULL,
  client_id TEXT NOT NULL,
  PRIMARY KEY (namespace, client_id)
) STRICT;

-- A retired workspace namespace or installation ID accepts nothing more.
CREATE TABLE retired (
  scope TEXT PRIMARY KEY
) STRICT;

-- +goose Down
DROP TABLE retired;
DROP TABLE purged;
DROP TABLE gaps;
DROP TABLE detail;
DROP TABLE reports;
DROP TABLE sources;
