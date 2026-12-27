-- +goose Up
ALTER TABLE workflow_runs ADD COLUMN delivery_status TEXT
  CHECK (delivery_status IN ('Enqueued', 'Undeliverable', 'Quiet'));

-- Acknowledgments can be lost even after an agent and its history are purged.
CREATE TABLE workflow_result_receipts (
  installation_id UUID NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
  run_uid TEXT NOT NULL,
  digest BYTEA NOT NULL,
  outcome TEXT NOT NULL CHECK (outcome IN ('Enqueued', 'Undeliverable', 'Quiet')),
  PRIMARY KEY (installation_id, run_uid)
);

-- +goose Down
DROP TABLE workflow_result_receipts;
ALTER TABLE workflow_runs DROP COLUMN delivery_status;
