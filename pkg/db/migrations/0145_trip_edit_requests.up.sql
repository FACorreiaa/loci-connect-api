-- +goose Up
-- +goose StatementBegin
-- One row per AI edit turn a client sent, keyed by the client's request_id, so
-- a re-sent turn is answered from this row instead of costing a second unit.
CREATE TABLE trip_edit_requests (
    user_id         UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    request_id      TEXT        NOT NULL,
    trip_id         UUID        NOT NULL,
    prior_version   BIGINT,
    applied_version BIGINT,
    proposal_ids    UUID[]      NOT NULL DEFAULT '{}',
    finished_at     TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, request_id)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS trip_edit_requests;
-- +goose StatementEnd
