-- +goose Up
-- +goose StatementBegin
-- What made each version: where the edit came from, a one-line summary, and who.
ALTER TABLE trip_snapshots ADD COLUMN source TEXT NOT NULL DEFAULT 'save', ADD COLUMN summary TEXT NOT NULL DEFAULT '', ADD COLUMN actor_id UUID NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE trip_snapshots DROP COLUMN IF EXISTS source, DROP COLUMN IF EXISTS summary, DROP COLUMN IF EXISTS actor_id;
-- +goose StatementEnd
