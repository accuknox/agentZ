-- +goose Up
-- A lost provider reply cannot safely be obtained by sending the request again.
CREATE TABLE delegated_requests (
  grant_id TEXT NOT NULL REFERENCES delegation_grants(id) ON DELETE CASCADE,
  key_hash BYTEA NOT NULL,
  PRIMARY KEY (grant_id, key_hash)
);

-- +goose Down
DROP TABLE delegated_requests;
