-- +goose Up
-- +goose StatementBegin
-- A trip is kept once saved_at is set; a chat search saves a draft with it NULL.
-- deleted_at is a soft delete.
ALTER TABLE trips ADD COLUMN saved_at TIMESTAMPTZ NULL, ADD COLUMN deleted_at TIMESTAMPTZ NULL;
CREATE INDEX idx_trips_kept ON trips (user_id, saved_at DESC) WHERE saved_at IS NOT NULL AND deleted_at IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_trips_kept;
ALTER TABLE trips DROP COLUMN IF EXISTS saved_at, DROP COLUMN IF EXISTS deleted_at;
-- +goose StatementEnd
