-- +goose Up
-- +goose StatementBegin
-- The traveller's own note on a stop, server-owned: a whole-trip save never changes it.
ALTER TABLE trip_stops ADD COLUMN user_note TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE trip_stops DROP COLUMN IF EXISTS user_note;
-- +goose StatementEnd
