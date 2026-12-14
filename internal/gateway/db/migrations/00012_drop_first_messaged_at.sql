-- +goose Up
ALTER TABLE chat_session_participants DROP COLUMN first_messaged_at;

-- +goose Down
ALTER TABLE chat_session_participants
  ADD COLUMN first_messaged_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now();
