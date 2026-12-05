-- +goose Up
ALTER TABLE chat_sessions ADD COLUMN pending_title text;

-- +goose Down
ALTER TABLE chat_sessions DROP COLUMN pending_title;
