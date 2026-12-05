-- +goose Up
ALTER TABLE chat_inputs
  ADD COLUMN workflow_name TEXT,
  ADD COLUMN workflow_run_name TEXT;

-- +goose Down
ALTER TABLE chat_inputs DROP COLUMN workflow_name, DROP COLUMN workflow_run_name;
