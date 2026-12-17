-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS chat_session_participants_user_id_idx;
CREATE INDEX CONCURRENTLY chat_session_participants_user_id_idx ON chat_session_participants(user_id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_session_participants_user_id_idx;
