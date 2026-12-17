-- +goose NO TRANSACTION
-- +goose Up
-- A canceled concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS chat_inputs_author_idx;
CREATE INDEX CONCURRENTLY chat_inputs_author_idx ON chat_inputs(author_id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS chat_inputs_author_idx;
