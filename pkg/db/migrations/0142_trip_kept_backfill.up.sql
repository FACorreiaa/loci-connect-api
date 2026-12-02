-- +goose Up
-- +goose StatementBegin
-- Every existing trip counts as kept unless it is an untouched auto-saved draft.
UPDATE trips t SET saved_at = t.updated_at
WHERE t.saved_at IS NULL
  AND NOT (
        t.version = 1
    AND t.source_session_id IS NOT NULL
    AND t.start_date IS NULL
    AND t.visibility = 1
    AND NOT EXISTS (SELECT 1 FROM trip_stays x WHERE x.trip_id = t.id)
    AND NOT EXISTS (SELECT 1 FROM trip_flights x WHERE x.trip_id = t.id)
    AND NOT EXISTS (SELECT 1 FROM trip_members x WHERE x.trip_id = t.id)
    AND NOT EXISTS (SELECT 1 FROM trip_stop_marks x WHERE x.trip_id = t.id)
    AND NOT EXISTS (SELECT 1 FROM trip_days x WHERE x.trip_id = t.id AND x.completed_at IS NOT NULL)
    AND NOT EXISTS (SELECT 1 FROM user_saved_itineraries x WHERE x.session_id::text = t.source_session_id)
  );
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- No-op: the backfill cannot be told apart from later keeps, and 0139's down drops the column.
SELECT 1;
-- +goose StatementEnd
