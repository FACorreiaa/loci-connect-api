package poi

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// Highlight is a place with the picture and the credit it cannot be shown
// without, for the dashboard's "places to see".
type Highlight struct {
	POIID                                               uuid.UUID
	Name, Category                                      string
	Lat, Lon                                            float64
	ImageURL, ImageAuthor, ImageLicence, ImageSourceURL string
}

// highlightsByCitySQL ranks by what the table records about quality, most
// trusted first: verified, then how many people rated it, then how well. There
// is no closure or score column to rank by. A place with no credited picture
// has no lateral row and is left out. Categories are free text, so they are
// compared case-insensitively.
//
// $1 is the city and $2 the limit. Nothing here is logged or wrapped into an
// error: the caller may be a request that knows where a person is.
const highlightsByCitySQL = `
WITH c AS (
  SELECT p.id, p.name, ` + poiKindSQL + ` AS category,
         ST_Y(p.location) AS lat, ST_X(p.location) AS lon,
         img.url, img.attribution, img.licence, img.source_page_url,
         p.is_verified,
         COALESCE(p.rating_count, 0) AS rating_count,
         COALESCE(p.average_rating, 0) AS rating
  FROM points_of_interest p
  JOIN LATERAL (
    SELECT pi.url, pi.attribution, pi.licence, pi.source_page_url
    FROM poi_images pi
    WHERE pi.poi_id = p.id
    ORDER BY pi.position, pi.fetched_at
    LIMIT 1
  ) img ON TRUE
  WHERE p.city_id = $1
), r AS (
  SELECT *, ROW_NUMBER() OVER (
           PARTITION BY lower(category)
           ORDER BY is_verified DESC, rating_count DESC, rating DESC, name, id) AS per_cat
  FROM c
)
SELECT id, name, category, lat, lon, url, attribution, licence, source_page_url
FROM r
WHERE per_cat <= 3
ORDER BY is_verified DESC, rating_count DESC, rating DESC, name, id
LIMIT $2`

// HighlightsByCity lists up to limit of a city's places that have a credited
// picture, at most three of any one category, best first. A city with none
// gives an empty slice and no error.
//
// It does not log, trace or wrap its arguments into errors.
func (r *RepositoryImpl) HighlightsByCity(ctx context.Context, cityID uuid.UUID, limit int) ([]Highlight, error) {
	if limit <= 0 || cityID == uuid.Nil {
		return []Highlight{}, nil
	}
	rows, err := r.pgpool.Query(ctx, highlightsByCitySQL, cityID, limit)
	if err != nil {
		return nil, errors.New("list place highlights failed")
	}
	defer rows.Close()

	out := []Highlight{}
	for rows.Next() {
		var h Highlight
		if err := rows.Scan(&h.POIID, &h.Name, &h.Category, &h.Lat, &h.Lon,
			&h.ImageURL, &h.ImageAuthor, &h.ImageLicence, &h.ImageSourceURL); err != nil {
			return nil, fmt.Errorf("scan place highlight: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("read place highlights failed")
	}
	return out, nil
}
