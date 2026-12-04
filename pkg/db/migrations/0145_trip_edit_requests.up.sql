-- +goose Up
-- +goose StatementBegin
-- One row per AI edit turn a client sent, keyed by the client's request_id, so
-- a re-sent turn is answered from this row instead of costing a second unit.
-- It keeps the whole reply (summary, stop ids, skipped and unresolved places),
-- so the re-send shows what the first attempt said.
CREATE TABLE trip_edit_requests (
    user_id          UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    request_id       TEXT        NOT NULL,
    trip_id          UUID        NOT NULL,
    prior_version    BIGINT,
    applied_version  BIGINT,
    proposal_ids     UUID[]      NOT NULL DEFAULT '{}',
    summary          TEXT        NOT NULL DEFAULT '',
    added_stop_ids   UUID[]      NOT NULL DEFAULT '{}',
    changed_stop_ids UUID[]      NOT NULL DEFAULT '{}',
    skipped          TEXT[]      NOT NULL DEFAULT '{}',
    unresolved       JSONB       NOT NULL DEFAULT '[]',
    finished_at      TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, request_id)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS trip_edit_requests;
-- +goose StatementEnd
