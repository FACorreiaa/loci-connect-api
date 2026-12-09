-- +goose Up
-- +goose StatementBegin
-- Fix my day. A city's IANA time zone, so "today" is the city's today, not the
-- server's or the device's; NULL until it is filled.
ALTER TABLE cities ADD COLUMN timezone TEXT;
-- The stops a fix marked SKIPPED in this version, so Undo re-opens exactly
-- those and never a stop the traveller ticked themselves.
ALTER TABLE trip_snapshots ADD COLUMN skipped_stop_ids UUID[] NOT NULL DEFAULT '{}';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE trip_snapshots DROP COLUMN IF EXISTS skipped_stop_ids;
ALTER TABLE cities DROP COLUMN IF EXISTS timezone;
-- +goose StatementEnd
