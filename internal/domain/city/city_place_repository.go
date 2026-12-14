package city

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PlaceCity is a cities row as the place hero reads it. It is separate from
// locitypes.CityDetail, which several RowToStructByName scans depend on.
//
// The queries that return it take a device position, so they are written to
// stay silent about it: no logger, no spans, and errors that never format
// their arguments. Do not add either back; GetCity and FindCityNear are the
// ones that do, and are why these exist.
type PlaceCity struct {
	ID         uuid.UUID
	Name       string
	Country    string   // free text as stored
	Lat, Lon   *float64 // nil when center_location is NULL
	TimeZone   string   // "" when NULL
	GeoNamesID int64    // 0 when NULL
	WikidataID string
}

const placeCityColumns = `
        id, name, country,
        ST_Y(center_location), ST_X(center_location),
        COALESCE(timezone, ''), COALESCE(geonames_id, 0), COALESCE(wikidata_id, '')`

func scanPlaceCity(row pgx.Row) (*PlaceCity, error) {
	var c PlaceCity
	if err := row.Scan(&c.ID, &c.Name, &c.Country, &c.Lat, &c.Lon, &c.TimeZone, &c.GeoNamesID, &c.WikidataID); err != nil {
		return nil, err
	}
	return &c, nil
}

// NearestCity returns the closest city that has coordinates within maxKm of
// the point, or nil when there is none.
func (r *RepositoryImpl) NearestCity(ctx context.Context, lat2, lon2, maxKm float64) (*PlaceCity, error) {
	if maxKm <= 0 {
		return nil, nil
	}

	const query = `
        SELECT` + placeCityColumns + `
        FROM cities
        WHERE center_location IS NOT NULL
          AND ST_DWithin(
                center_location::geography,
                ST_SetSRID(ST_MakePoint($1::DOUBLE PRECISION, $2::DOUBLE PRECISION), 4326)::geography,
                $3::DOUBLE PRECISION
              )
        ORDER BY center_location::geography <-> ST_SetSRID(
                    ST_MakePoint($1::DOUBLE PRECISION, $2::DOUBLE PRECISION), 4326
                 )::geography
        LIMIT 1
    `

	c, err := scanPlaceCity(r.pgpool.QueryRow(ctx, query, lon2, lat2, maxKm*1000))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("nearest city: %w", err)
	}
	return c, nil
}

// PlaceCityByID returns the city with that id, or nil when there is none.
func (r *RepositoryImpl) PlaceCityByID(ctx context.Context, id uuid.UUID) (*PlaceCity, error) {
	const query = `SELECT` + placeCityColumns + ` FROM cities WHERE id = $1`

	c, err := scanPlaceCity(r.pgpool.QueryRow(ctx, query, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("place city by id: %w", err)
	}
	return c, nil
}

// PlaceCitiesByName lists the cities with that name, best first: a row with
// coordinates beats one without, then one with a GeoNames id, then the oldest.
// There is no population column to rank on.
func (r *RepositoryImpl) PlaceCitiesByName(ctx context.Context, name string, limit int) ([]PlaceCity, error) {
	const query = `
        SELECT` + placeCityColumns + `
        FROM cities
        WHERE LOWER(name) = LOWER($1)
        ORDER BY (center_location IS NOT NULL) DESC,
                 (geonames_id IS NOT NULL) DESC,
                 created_at
        LIMIT $2
    `

	rows, err := r.pgpool.Query(ctx, query, name, limit)
	if err != nil {
		return nil, fmt.Errorf("place cities by name: %w", err)
	}
	defer rows.Close()

	var out []PlaceCity
	for rows.Next() {
		c, err := scanPlaceCity(rows)
		if err != nil {
			return nil, fmt.Errorf("place cities by name: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("place cities by name: %w", err)
	}
	return out, nil
}

// FillCityGeo records a city's GeoNames id and time zone. It never overwrites:
// a zone that tripaction or an earlier fill already set stays as it is.
func (r *RepositoryImpl) FillCityGeo(ctx context.Context, id uuid.UUID, geonamesID int64, timeZone string) error {
	const query = `
        UPDATE cities SET
            geonames_id = COALESCE(geonames_id, NULLIF($2::BIGINT, 0)),
            timezone = COALESCE(timezone, NULLIF($3::TEXT, '')),
            updated_at = NOW()
        WHERE id = $1
    `
	if _, err := r.pgpool.Exec(ctx, query, id, geonamesID, timeZone); err != nil {
		return fmt.Errorf("fill city geo: %w", err)
	}
	return nil
}
