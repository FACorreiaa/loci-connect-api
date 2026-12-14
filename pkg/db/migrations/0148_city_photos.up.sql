-- +goose Up
-- +goose StatementBegin
-- One pre-blurred hero photo per city. pending: queued by GetPlaceBrief, baked
-- by the preference-rerank batch. none: no usable, credited picture; retried
-- after retry_after. A ready row must carry its credit: the licence requires it.
CREATE TABLE IF NOT EXISTS city_photos (
    city_id        UUID PRIMARY KEY REFERENCES cities(id) ON DELETE CASCADE,
    status         TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'none')),
    retry_after    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    attempts       INT NOT NULL DEFAULT 0,
    url            TEXT,
    object_key     TEXT,
    dominant_color TEXT CHECK (dominant_color IS NULL OR dominant_color ~ '^#[0-9A-F]{6}$'),
    width          INT,
    height         INT,
    author         TEXT,
    licence        TEXT,
    source_url     TEXT,
    wikidata_id    TEXT,
    commons_file   TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- Every credit column is tested for NULL as well as for emptiness: a CHECK
    -- passes when its expression is NULL, so btrim(NULL) <> '' alone would let
    -- an uncredited row through.
    CONSTRAINT city_photos_ready_is_credited CHECK (
        status <> 'ready' OR (
            url IS NOT NULL
            AND author IS NOT NULL AND btrim(author) <> ''
            AND licence IS NOT NULL AND btrim(licence) <> ''
            AND dominant_color IS NOT NULL
            AND width IS NOT NULL AND width > 0
            AND height IS NOT NULL AND height > 0))
);
CREATE INDEX IF NOT EXISTS idx_city_photos_due ON city_photos (retry_after) WHERE status <> 'ready';
-- The batch records its runs; enrichment_runs.kind is constrained (see 0085).
ALTER TABLE enrichment_runs DROP CONSTRAINT IF EXISTS enrichment_runs_kind_check;
ALTER TABLE enrichment_runs ADD CONSTRAINT enrichment_runs_kind_check
    CHECK (kind IN ('poi_embeddings', 'city_embeddings', 'preference_rerank', 'poi_images', 'city_photos'));
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DELETE FROM enrichment_runs WHERE kind = 'city_photos';
ALTER TABLE enrichment_runs DROP CONSTRAINT IF EXISTS enrichment_runs_kind_check;
ALTER TABLE enrichment_runs ADD CONSTRAINT enrichment_runs_kind_check
    CHECK (kind IN ('poi_embeddings', 'city_embeddings', 'preference_rerank', 'poi_images'));
DROP TABLE IF EXISTS city_photos;
-- +goose StatementEnd
