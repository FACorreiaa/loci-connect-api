// Package geoplace names the town and country a position is in, from data the
// server carries itself: GeoNames towns and Natural Earth borders, in Postgres.
//
// It replaced BigDataCloud, whose keyless endpoint is for browsers and phones
// only and which banned our server for calling it (December 2026). Nothing here
// leaves the cluster, so a traveller's position does not either.
//
// The queries take that position, so they stay silent about it: no logger, no
// spans, and errors that never format their arguments. Do not add either.
//
// GeoNames is CC BY 4.0: an app that shows these names must credit GeoNames.
package geoplace

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Place is a position named at town level. Any field may be empty.
type Place struct {
	Locality    string
	Region      string
	CountryCode string
	CountryName string
}

const (
	// townWithinKm is how far the nearest town may be and still name a place.
	townWithinKm = 30
	// shoreDegrees is how far outside every border a position may be and still
	// belong to the nearest country, about 10 km. Borders are drawn coarsely,
	// so quays and beaches fall just outside them.
	shoreDegrees = 0.1
)

// Store answers from the geo_towns and geo_borders tables, which Sync fills.
type Store struct {
	pool *pgxpool.Pool
}

// New returns a store on pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// errNotLoaded is returned until Sync has filled the tables, so that "we cannot
// tell yet" is not taken for "at sea".
var errNotLoaded = errors.New("geoplace: place names not loaded yet")

// CountryCode returns the ISO-3166-1 alpha-2 code of the country the position
// is in, or "" at sea and in places no country's rules cover.
func (s *Store) CountryCode(ctx context.Context, lat, lon float64) (string, error) {
	p, err := s.Place(ctx, lat, lon)
	return p.CountryCode, err
}

// Place names the town, its region and its country. Far from any town only the
// country is set; at sea nothing is.
//
// The town is the nearest one in the same country, with distance measured
// against how far each town extends: 6 km from the middle of Lisbon is Lisbon,
// although a village is nearer.
//
// The country is the one whose border holds the position, except inside a town
// that the borders put in the wrong country (off_border); there it is the
// town's.
func (s *Store) Place(ctx context.Context, lat, lon float64) (Place, error) {
	const query = `
        WITH here AS (
            SELECT ST_SetSRID(ST_MakePoint($1::DOUBLE PRECISION, $2::DOUBLE PRECISION), 4326) AS point
        ), near AS MATERIALIZED (
            SELECT t.geonames_id, t.name, t.region, t.country_code, t.off_border,
                   ST_Distance(t.location, here.point::geography) / 1000 / t.reach_km AS reaches
            FROM geo_towns t, here
            WHERE ST_DWithin(t.location, here.point::geography, $3::DOUBLE PRECISION)
        ), inside AS (
            SELECT country_code, off_border FROM near
            WHERE reaches <= 1
            ORDER BY reaches, geonames_id
            LIMIT 1
        ), country AS (
            SELECT COALESCE(
                (SELECT country_code FROM inside WHERE off_border),
                (SELECT b.country_code FROM geo_borders b, here
                 WHERE ST_DWithin(b.area, here.point, $4::DOUBLE PRECISION)
                 ORDER BY ST_Distance(b.area, here.point), b.country_code
                 LIMIT 1)
            ) AS code
        )
        SELECT COALESCE(town.name, ''), COALESCE(town.region, ''), COALESCE(country.code, ''),
               COALESCE((SELECT country_name FROM geo_borders WHERE country_code = country.code LIMIT 1), ''),
               EXISTS (SELECT 1 FROM geo_places_version)
        FROM country
        LEFT JOIN LATERAL (
            SELECT name, region FROM near
            WHERE near.country_code = country.code
            ORDER BY reaches, geonames_id
            LIMIT 1
        ) town ON TRUE`
	var p Place
	var loaded bool
	if err := s.pool.QueryRow(ctx, query, lon, lat, townWithinKm*1000, shoreDegrees).
		Scan(&p.Locality, &p.Region, &p.CountryCode, &p.CountryName, &loaded); err != nil {
		return Place{}, fmt.Errorf("geoplace: look up: %w", err)
	}
	if !loaded {
		return Place{}, errNotLoaded
	}
	return p, nil
}
