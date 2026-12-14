-- +goose Up
ALTER TABLE chat_inputs
  DROP CONSTRAINT chat_inputs_background_ck,
  DROP COLUMN part_id,
  ADD CONSTRAINT chat_inputs_background_ck CHECK (
    (origin = 'user' AND source_id IS NULL AND completed_at IS NULL AND outcome IS NULL)
    OR (origin <> 'user' AND source_id IS NOT NULL)
  );

-- +goose Down
ALTER TABLE chat_inputs ADD COLUMN part_id TEXT;
UPDATE chat_inputs SET part_id = 'prt_' || replace(gen_random_uuid()::text, '-', '') WHERE origin <> 'user';
ALTER TABLE chat_inputs
  DROP CONSTRAINT chat_inputs_background_ck,
  ADD CONSTRAINT chat_inputs_background_ck CHECK (
    (origin = 'user' AND source_id IS NULL AND part_id IS NULL
      AND completed_at IS NULL AND outcome IS NULL)
    OR (origin <> 'user' AND source_id IS NOT NULL AND part_id IS NOT NULL)
  );
