package poi

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// POIImage is one picture of one place, with the credit it cannot be shown
// without. Defined in internal/types so it can travel with the POI it belongs
// to, all the way to the presenter; aliased here because this package is where
// it is fetched and stored.
type POIImage = locitypes.POIImage

// ImageCheck is a place whose photo is due to be looked up on Commons. City is
// part of it because the search needs it: a name alone finds the most famous
// place that shares it, anywhere.
type ImageCheck struct {
	POIID      uuid.UUID
	Name, City string
	// WikidataID is the item OpenStreetMap links the place to, when the place
	// check matched it there. Often empty.
	WikidataID string
	// Latitude and Longitude tell namesakes in different cities apart. They can
	// be off by kilometres.
	Latitude, Longitude float64
	// HasImage is true when a photo is already stored and this is a second look.
	HasImage bool
}

// ImageCheckOutcome is how a look-up went (poi_image_checks.outcome).
type ImageCheckOutcome string

const (
	ImageCheckFound  ImageCheckOutcome = "found"
	ImageCheckNone   ImageCheckOutcome = "none"
	ImageCheckFailed ImageCheckOutcome = "failed"
)

// poisDueForImageCheckSQL is the nightly job's queue. $1 is a city or NULL for
// all, $2 the limit.
//
// A place that has a photo comes first, retries included: people see it now, and
// it may show another place. That part of the queue empties, because a place with
// a photo is due only until one look-up works.
//
// Among the rest, a place never looked up comes before any retry, so one Commons
// knows nothing about cannot hold up those behind it. After that the oldest
// place, which has been shown to more people.
//
// A failure is due again after 20 hours rather than 24, so that a nightly run
// starting a little early does not skip it.
const poisDueForImageCheckSQL = `
SELECT p.id, p.name, c.name, COALESCE(v.wikidata_id, ''), ST_Y(p.location), ST_X(p.location), img.has
FROM points_of_interest p
JOIN cities c ON c.id = p.city_id
LEFT JOIN poi_image_checks k ON k.poi_id = p.id
LEFT JOIN place_verifications v ON v.poi_id = p.id::text AND v.status = 'matched'
CROSS JOIN LATERAL (SELECT EXISTS (SELECT 1 FROM poi_images pi WHERE pi.poi_id = p.id) AS has) img
WHERE ($1::uuid IS NULL OR p.city_id = $1)
  AND (k.poi_id IS NULL
       OR (k.outcome = 'failed' AND k.checked_at < NOW() - INTERVAL '20 hours')
       OR (k.outcome = 'none' AND NOT img.has AND k.checked_at < NOW() - INTERVAL '90 days'))
ORDER BY img.has DESC, k.checked_at NULLS FIRST, p.created_at, p.id
LIMIT $2`

// POIsDueForImageCheck returns the places to look up next. uuid.Nil means every
// city. A place with no city is never due: it cannot be searched for safely.
func (r *RepositoryImpl) POIsDueForImageCheck(ctx context.Context, cityID uuid.UUID, limit int) ([]ImageCheck, error) {
	if limit <= 0 {
		return nil, nil
	}
	var cityArg any
	if cityID != uuid.Nil {
		cityArg = cityID
	}

	rows, err := r.pgpool.Query(ctx, poisDueForImageCheckSQL, cityArg, limit)
	if err != nil {
		return nil, fmt.Errorf("list POIs due for an image check: %w", err)
	}
	defer rows.Close()

	var out []ImageCheck
	for rows.Next() {
		var c ImageCheck
		if err := rows.Scan(&c.POIID, &c.Name, &c.City, &c.WikidataID, &c.Latitude, &c.Longitude, &c.HasImage); err != nil {
			return nil, fmt.Errorf("scan POI due for an image check: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RecordImageCheck stores how a place's look-up went, with the photos it found.
//
// New photos replace the Wikimedia ones the place had, in one transaction. With
// no images nothing is removed: a stored photo only ever gives way to another.
func (r *RepositoryImpl) RecordImageCheck(ctx context.Context, poiID uuid.UUID, outcome ImageCheckOutcome, images []POIImage) error {
	tx, err := r.pgpool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin image check for POI %s: %w", poiID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(images) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM poi_images WHERE poi_id = $1 AND source = 'wikimedia'`, poiID); err != nil {
			return fmt.Errorf("clear old images for POI %s: %w", poiID, err)
		}
	}
	for _, img := range images {
		if _, err := tx.Exec(ctx, `
			INSERT INTO poi_images (poi_id, url, source, licence, attribution, source_page_url, position)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (poi_id, url) DO NOTHING`,
			poiID, img.URL, img.Source, img.Licence, img.Attribution, img.SourcePageURL, img.Position,
		); err != nil {
			return fmt.Errorf("save image for POI %s: %w", poiID, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO poi_image_checks (poi_id, outcome) VALUES ($1, $2)
		ON CONFLICT (poi_id) DO UPDATE SET outcome = EXCLUDED.outcome, checked_at = NOW()`,
		poiID, string(outcome)); err != nil {
		return fmt.Errorf("record image check for POI %s: %w", poiID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit image check for POI %s: %w", poiID, err)
	}
	return nil
}

// ImagesForPOIs returns pictures for many places at once, keyed by place.
//
// One query per turn rather than one per place: an itinerary carries a dozen
// POIs, and a dozen round trips to attach thumbnails would be the slowest part
// of answering. Places with no picture are simply absent from the map.
func (r *RepositoryImpl) ImagesForPOIs(ctx context.Context, poiIDs []uuid.UUID) (map[uuid.UUID][]POIImage, error) {
	if len(poiIDs) == 0 {
		return nil, nil
	}

	rows, err := r.pgpool.Query(ctx, `
		SELECT poi_id, url, source, licence, attribution, source_page_url, position
		FROM poi_images
		WHERE poi_id = ANY($1::uuid[])
		ORDER BY poi_id, position, fetched_at`, poiIDs)
	if err != nil {
		return nil, fmt.Errorf("read images for %d POIs: %w", len(poiIDs), err)
	}
	defer rows.Close()

	out := make(map[uuid.UUID][]POIImage)
	for rows.Next() {
		var img POIImage
		if err := rows.Scan(&img.POIID, &img.URL, &img.Source, &img.Licence,
			&img.Attribution, &img.SourcePageURL, &img.Position); err != nil {
			return nil, fmt.Errorf("scan POI image: %w", err)
		}
		out[img.POIID] = append(out[img.POIID], img)
	}
	return out, rows.Err()
}

// ImagesForPOI returns a place's pictures with their credits, in display order.
//
// The read on points_of_interest returns URLs alone, which is enough to render
// a thumbnail but not enough to render it legally. Anything that shows an image
// to a person needs this.
func (r *RepositoryImpl) ImagesForPOI(ctx context.Context, poiID uuid.UUID) ([]POIImage, error) {
	rows, err := r.pgpool.Query(ctx, `
		SELECT poi_id, url, source, licence, attribution, source_page_url, position
		FROM poi_images
		WHERE poi_id = $1
		ORDER BY position, fetched_at`, poiID)
	if err != nil {
		return nil, fmt.Errorf("read images for POI %s: %w", poiID, err)
	}
	defer rows.Close()

	var out []POIImage
	for rows.Next() {
		var img POIImage
		if err := rows.Scan(&img.POIID, &img.URL, &img.Source, &img.Licence,
			&img.Attribution, &img.SourcePageURL, &img.Position); err != nil {
			return nil, fmt.Errorf("scan POI image: %w", err)
		}
		out = append(out, img)
	}
	return out, rows.Err()
}
