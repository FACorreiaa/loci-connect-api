-- +goose Up
-- +goose StatementBegin
-- One row per user per day: how many AI trip edits and re-plans they have spent.
CREATE TABLE trip_edit_daily_usage (
    user_id UUID NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    day     DATE NOT NULL DEFAULT CURRENT_DATE,
    edits   INT  NOT NULL DEFAULT 0,
    replans INT  NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, day)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS trip_edit_daily_usage;
-- +goose StatementEnd
