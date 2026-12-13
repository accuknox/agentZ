-- +goose Up
ALTER TYPE chat_input_origin ADD VALUE 'step_result';
ALTER TABLE chat_inputs ADD COLUMN stopped BOOLEAN NOT NULL DEFAULT false;
CREATE TYPE chat_step_delivery_state AS ENUM ('receiving', 'received', 'continued', 'suppressed');
CREATE TABLE chat_step_deliveries (
  run_uid TEXT NOT NULL,
  step_id TEXT NOT NULL,
  input_id UUID NOT NULL REFERENCES chat_inputs(id) ON DELETE CASCADE,
  state chat_step_delivery_state NOT NULL,
  message_id TEXT NOT NULL DEFAULT '',
  call_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (run_uid, step_id),
  CHECK (state NOT IN ('receiving', 'received') OR message_id <> '' AND call_id <> '')
);
CREATE INDEX chat_step_deliveries_input_idx ON chat_step_deliveries(input_id);

-- +goose Down
DROP TABLE chat_step_deliveries;
DROP TYPE chat_step_delivery_state;
ALTER TABLE chat_inputs DROP COLUMN stopped;
