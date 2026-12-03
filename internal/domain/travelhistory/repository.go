package travelhistory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository persists and reads travel history.
type Repository interface {
	ListVisitedCities(ctx context.Context, userID uuid.UUID, limit, offset int) ([]*VisitedCity, int, error)
	ListVisitedPOIs(ctx context.Context, userID uuid.UUID, cityID *uuid.UUID, limit, offset int) ([]*VisitedPOI, int, error)
	Summary(ctx context.Context, userID uuid.UUID, periodDays int32) (*Summary, error)
	GlobeData(ctx context.Context, userID uuid.UUID, limit int) ([]*VisitedCity, []*GlobeArc, error)
	// RecordVisit returns the place visit's id when one was inserted; nil when
	// the visit had no POI or replayed an existing one.
	RecordVisit(ctx context.Context, userID uuid.UUID, in VisitInput) (*VisitedCity, *uuid.UUID, error)
	DeleteVisit(ctx context.Context, userID, id uuid.UUID) error
	// DeleteVisitedPOI removes one place visit (user_visited_pois.id) the user
	// owns. It never touches the city row. False means no such visit for them.
	DeleteVisitedPOI(ctx context.Context, userID, id uuid.UUID) (DeletedVisit, error)
	// RecordStopVisit records the visit a checked-off trip stop stands for,
	// unless history already holds it.
	RecordStopVisit(ctx context.Context, userID uuid.UUID, v StopVisit) (StopVisitResult, error)
	// DeleteStopVisit removes the visit filed under a trip stop, and only
	// that one, and takes back what it counted towards its city.
	DeleteStopVisit(ctx context.Context, userID, stopID uuid.UUID) (DeletedVisit, error)
	// EnsureBackfilled runs the one-time pass over pre-existing signals for this
	// user, if it has not run already. Reports whether history is now populated.
	EnsureBackfilled(ctx context.Context, userID uuid.UUID) (bool, error)
	// CountVisitedCities backs the statistics domain, replacing its placeholder.
	CountVisitedCities(ctx context.Context, userID uuid.UUID) (int32, error)
}

type repository struct {
	db     *pgxpool.Pool
	logger *slog.Logger
	// now is injected so the period arithmetic in Summary is testable without
	// sleeping or freezing the process clock.
	now func() time.Time
}

// NewRepository builds the travel-history repository.
func NewRepository(db *pgxpool.Pool, logger *slog.Logger) Repository {
	return &repository{
		db:     db,
		logger: logger.With(slog.String("component", "travelhistory-repository")),
		now:    time.Now,
	}
}

const visitedCityColumns = `
	id, city_id, city_name, country, country_code, latitude, longitude,
	source, trip_id, first_visit_at, last_visit_at, visit_count`

func scanVisitedCity(row pgx.Row) (*VisitedCity, error) {
	var c VisitedCity
	var source string
	if err := row.Scan(
		&c.ID, &c.CityID, &c.CityName, &c.Country, &c.CountryCode,
		&c.Latitude, &c.Longitude, &source, &c.TripID,
		&c.FirstVisitAt, &c.LastVisitAt, &c.VisitCount,
	); err != nil {
		return nil, err
	}
	c.Source = Source(source)
	return &c, nil
}

func (r *repository) ListVisitedCities(ctx context.Context, userID uuid.UUID, limit, offset int) ([]*VisitedCity, int, error) {
	if limit <= 0 {
		limit = DefaultGlobeLimit
	}
	if offset < 0 {
		offset = 0
	}

	rows, err := r.db.Query(ctx, `
		SELECT `+visitedCityColumns+`
		FROM user_visited_cities
		WHERE user_id = $1
		ORDER BY last_visit_at DESC, city_name ASC
		LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list visited cities: %w", err)
	}
	defer rows.Close()

	cities := make([]*VisitedCity, 0, limit)
	for rows.Next() {
		c, scanErr := scanVisitedCity(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("scan visited city: %w", scanErr)
		}
		cities = append(cities, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate visited cities: %w", err)
	}

	var total int
	if err := r.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM user_visited_cities WHERE user_id = $1`, userID,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count visited cities: %w", err)
	}
	return cities, total, nil
}

func (r *repository) ListVisitedPOIs(ctx context.Context, userID uuid.UUID, cityID *uuid.UUID, limit, offset int) ([]*VisitedPOI, int, error) {
	if limit <= 0 {
		limit = DefaultGlobeLimit
	}
	if offset < 0 {
		offset = 0
	}

	// user_visited_pois stores city_name, not city_id, so a city filter resolves
	// the name first. Matching on the normalised name mirrors the dedupe rule in
	// the uq_user_visited_cities_name index.
	rows, err := r.db.Query(ctx, `
		SELECT p.id, p.poi_id, p.poi_name, p.city_name, p.latitude, p.longitude,
		       p.trip_id, p.source, p.visited_at
		FROM user_visited_pois p
		WHERE p.user_id = $1
		  AND ($2::uuid IS NULL OR LOWER(BTRIM(p.city_name)) = (
		        SELECT LOWER(BTRIM(c.city_name)) FROM user_visited_cities c
		        WHERE c.user_id = $1 AND c.city_id = $2::uuid LIMIT 1))
		ORDER BY p.visited_at DESC
		LIMIT $3 OFFSET $4`, userID, cityID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list visited pois: %w", err)
	}
	defer rows.Close()

	pois := make([]*VisitedPOI, 0, limit)
	for rows.Next() {
		var p VisitedPOI
		var source string
		if scanErr := rows.Scan(
			&p.ID, &p.POIID, &p.POIName, &p.CityName,
			&p.Latitude, &p.Longitude, &p.TripID, &source, &p.VisitedAt,
		); scanErr != nil {
			return nil, 0, fmt.Errorf("scan visited poi: %w", scanErr)
		}
		p.Source = Source(source)
		pois = append(pois, &p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate visited pois: %w", err)
	}

	var total int
	if err := r.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM user_visited_pois WHERE user_id = $1`, userID,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count visited pois: %w", err)
	}
	return pois, total, nil
}

func (r *repository) CountVisitedCities(ctx context.Context, userID uuid.UUID) (int32, error) {
	var n int32
	if err := r.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM user_visited_cities WHERE user_id = $1`, userID,
	).Scan(&n); err != nil {
		return 0, fmt.Errorf("count visited cities: %w", err)
	}
	return n, nil
}

func (r *repository) Summary(ctx context.Context, userID uuid.UUID, periodDays int32) (*Summary, error) {
	if periodDays <= 0 {
		periodDays = DefaultPeriodDays
	}
	now := r.now()
	windowStart := now.AddDate(0, 0, -int(periodDays))
	prevStart := windowStart.AddDate(0, 0, -int(periodDays))

	s := &Summary{PeriodDays: periodDays}

	// All-time totals, plus counts for two equal windows: [windowStart, now]
	// and [prevStart, windowStart). A city counts in the window its first
	// visit falls in; a country in the window its earliest city falls in.
	err := r.db.QueryRow(ctx, `
		SELECT
			COUNT(*),
			COUNT(DISTINCT NULLIF(BTRIM(country), '')),
			COUNT(DISTINCT trip_id) FILTER (WHERE trip_id IS NOT NULL),
			MIN(first_visit_at),
			MAX(last_visit_at),
			COUNT(*) FILTER (WHERE first_visit_at >= $2),
			COUNT(*) FILTER (WHERE first_visit_at >= $3 AND first_visit_at < $2)
		FROM user_visited_cities
		WHERE user_id = $1`, userID, windowStart, prevStart,
	).Scan(
		&s.CitiesVisited, &s.CountriesVisited, &s.TripsCompleted,
		&s.FirstVisitAt, &s.LastVisitAt,
		&s.CitiesVisitedThisPeriod, &s.CitiesVisitedPrev,
	)
	if err != nil {
		return nil, fmt.Errorf("summarise visited cities: %w", err)
	}

	if err := r.db.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE first_at >= $2),
			COUNT(*) FILTER (WHERE first_at >= $3 AND first_at < $2)
		FROM (
			SELECT MIN(first_visit_at) AS first_at
			FROM user_visited_cities
			WHERE user_id = $1 AND BTRIM(country) <> ''
			GROUP BY BTRIM(country)
		) countries`, userID, windowStart, prevStart,
	).Scan(&s.CountriesVisitedThisPeriod, &s.CountriesVisitedPrev); err != nil {
		return nil, fmt.Errorf("summarise visited countries: %w", err)
	}

	if err := r.db.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE visited_at >= $2),
		       COUNT(*) FILTER (WHERE visited_at >= $3 AND visited_at < $2)
		FROM user_visited_pois WHERE user_id = $1`, userID, windowStart, prevStart,
	).Scan(&s.POIsVisited, &s.POIsVisitedThisPeriod, &s.POIsVisitedPrev); err != nil {
		return nil, fmt.Errorf("summarise visited pois: %w", err)
	}

	// DistanceKm is computed in Go rather than SQL so it uses the same haversine
	// the client draws arcs with — a mismatch there would show up as a leg
	// labelled with a distance that does not match its own curve.
	cities, _, err := r.ListVisitedCities(ctx, userID, DefaultGlobeLimit, 0)
	if err != nil {
		return nil, err
	}
	sort.Slice(cities, func(i, j int) bool {
		return cities[i].FirstVisitAt.Before(cities[j].FirstVisitAt)
	})
	s.DistanceKm = TotalDistanceKm(cities)

	return s, nil
}

func (r *repository) GlobeData(ctx context.Context, userID uuid.UUID, limit int) ([]*VisitedCity, []*GlobeArc, error) {
	if limit <= 0 {
		limit = DefaultGlobeLimit
	}

	cities, _, err := r.ListVisitedCities(ctx, userID, limit, 0)
	if err != nil {
		return nil, nil, err
	}

	// Arcs come from real trip legs only. A leg missing any endpoint coordinate
	// is skipped rather than straightened onto a city centroid: half a real arc
	// is a fabricated one.
	rows, err := r.db.Query(ctx, `
		SELECT l.id, l.duration_mins, l.from_name, l.to_name, l.from_lat, l.from_lon, l.to_lat, l.to_lon,
		       l.distance_km, l.trip_id, l.mode, d.date
		FROM trip_legs l
		JOIN trips t ON t.id = l.trip_id
		LEFT JOIN trip_days d ON d.trip_id = l.trip_id AND d.day_number = l.after_day
		WHERE t.user_id = $1 AND t.deleted_at IS NULL
		  AND l.from_lat IS NOT NULL AND l.from_lon IS NOT NULL
		  AND l.to_lat IS NOT NULL AND l.to_lon IS NOT NULL
		ORDER BY COALESCE(d.date, t.created_at) DESC, l.after_day ASC
		LIMIT $2`, userID, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("list globe arcs: %w", err)
	}
	defer rows.Close()

	arcs := make([]*GlobeArc, 0, limit)
	for rows.Next() {
		var a GlobeArc
		var tripID uuid.UUID
		if scanErr := rows.Scan(
			&a.ID, &a.DurationMins, &a.FromName, &a.ToName, &a.FromLat, &a.FromLon, &a.ToLat, &a.ToLon,
			&a.DistanceKm, &tripID, &a.Mode, &a.OccurredAt,
		); scanErr != nil {
			return nil, nil, fmt.Errorf("scan globe arc: %w", scanErr)
		}
		a.TripID = &tripID
		// Legs written before distance was populated report 0; recompute rather
		// than render a leg claiming to be zero kilometres long.
		if a.DistanceKm <= 0 {
			a.DistanceKm = HaversineKm(a.FromLat, a.FromLon, a.ToLat, a.ToLon)
		}
		arcs = append(arcs, &a)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate globe arcs: %w", err)
	}

	return cities, arcs, nil
}

func (r *repository) RecordVisit(ctx context.Context, userID uuid.UUID, in VisitInput) (*VisitedCity, *uuid.UUID, error) {
	// No timestamp from the client means "I've been here", not an arrival
	// observed at a moment. Marking a place twice is the same fact, so it must
	// not add a visit, a taste signal, or a city count.
	serverStamped := in.VisitedAt.IsZero()
	in.Normalise(r.now())
	if err := in.Validate(); err != nil {
		return nil, nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin record visit: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// One writer of the traveller's visits at a time: a stop being marked
	// while this runs would otherwise be missed by the check below, or find
	// this visit half written.
	if err := lockTraveller(ctx, tx, userID); err != nil {
		return nil, nil, err
	}

	if serverStamped && in.POIID != "" {
		var known bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2)`,
			userID, in.POIID).Scan(&known); err != nil {
			return nil, nil, fmt.Errorf("check known visit: %w", err)
		}
		if known {
			return nil, nil, nil
		}
	}

	// An app that predates check-off visits marks the stop done and then
	// sends this as well, with the phone's own timestamp. The mark already
	// recorded the visit (RecordStopVisit), so this is the same one: same
	// place, same trip, same day where the traveller is.
	if in.POIID != "" && in.TripID != nil {
		held, err := stopVisitHeld(ctx, tx, userID, in)
		if err != nil {
			return nil, nil, err
		}
		if held != nil {
			// Nothing new to record. The city the visit counted towards is
			// returned as it stands: this is the app's first word of it.
			// An adopted visit is the app's own now, so it is the one visit
			// that makes the city new; one left with the stop is not.
			own := 0
			if held.Adopted {
				own = 1
			}
			var city *VisitedCity
			if held.CityRow != nil {
				city, err = scanVisitedCity(tx.QueryRow(ctx, `
					SELECT `+visitedCityColumns+` FROM user_visited_cities WHERE id = $1 AND user_id = $2`, *held.CityRow, userID))
				switch {
				case errors.Is(err, pgx.ErrNoRows):
					city = nil
				case err != nil:
					return nil, nil, fmt.Errorf("read visited city: %w", err)
				default:
					if err := markNewToTraveller(ctx, tx, userID, city, own); err != nil {
						return nil, nil, err
					}
				}
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, nil, fmt.Errorf("commit: %w", err)
			}
			return city, nil, nil
		}
	}

	// The same visit sent again (the same place at the same instant: a
	// retry) is already here, and must not count towards its city twice.
	if in.POIID != "" && !serverStamped {
		var replay bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2 AND visited_at = $3)`,
			userID, in.POIID, in.VisitedAt).Scan(&replay); err != nil {
			return nil, nil, fmt.Errorf("check replayed visit: %w", err)
		}
		if replay {
			return nil, nil, nil
		}
	}

	city, err := upsertVisitedCity(ctx, tx, userID, in)
	if err != nil {
		return nil, nil, err
	}
	if err := markNewToTraveller(ctx, tx, userID, city, 1); err != nil {
		return nil, nil, err
	}

	var visitID *uuid.UUID
	if in.POIID != "" {
		// A replay inserts nothing, so visitID stays nil.
		visitID, err = insertVisitedPOI(ctx, tx, userID, in, nil)
		if err != nil {
			return nil, nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit record visit: %w", err)
	}
	return city, visitID, nil
}

// upsertVisitedCity merges a visit into the existing row for that city, widening
// the first/last window and incrementing the count. Split out because the
// backfill needs the same merge semantics inside its own transaction.
func upsertVisitedCity(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput) (*VisitedCity, error) {
	city, _, err := countVisitedCity(ctx, tx, userID, in)
	return city, err
}

// cityDates are a visited-city row's first and last visit.
type cityDates struct {
	First, Last time.Time
}

// countVisitedCity counts one visit towards the traveller's row for in's
// city, making the row when they have none. It also returns the row's dates
// as they were before, nil when the row is new.
//
// A city reaches here named in two ways: with the shared city's id (a
// check-off, the backfill) and with a name and a position only (the apps'
// RecordVisit). The two partial unique indexes cannot see that those are one
// city, so the row is looked for first (findVisitedCity) and only inserted
// when there is none.
func countVisitedCity(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput) (*VisitedCity, *cityDates, error) {
	if in.Country == "" {
		country, err := countryFromCities(ctx, tx, in)
		if err != nil {
			return nil, nil, err
		}
		in.Country = country
	}

	if in.CityID == nil {
		cityID, err := cityIDFromCities(ctx, tx, in)
		if err != nil {
			return nil, nil, err
		}
		in.CityID = cityID
	}

	id, was, err := findVisitedCity(ctx, tx, userID, in)
	if err != nil {
		return nil, nil, err
	}
	if id != nil {
		// Only ever fill blanks. A later, less-informed write must not erase
		// a country or trip we already resolved.
		//
		// city_id is filled only on a row that has none, and findVisitedCity
		// prefers the row that already holds the id, so no second row can
		// end up with it. A country is not filled in where that would make
		// this row the twin of another unresolved one (uq_user_visited_cities_name).
		row := tx.QueryRow(ctx, `
			UPDATE user_visited_cities c SET
				first_visit_at = LEAST(c.first_visit_at, $3),
				last_visit_at  = GREATEST(c.last_visit_at, $3),
				visit_count    = c.visit_count + 1,
				country = CASE
					WHEN BTRIM(c.country) <> '' OR $4 = '' THEN c.country
					WHEN EXISTS (
						SELECT 1 FROM user_visited_cities o
						WHERE o.user_id = c.user_id AND o.id <> c.id AND o.city_id IS NULL
						  AND LOWER(BTRIM(o.city_name)) = LOWER(BTRIM(c.city_name))
						  AND LOWER(BTRIM(o.country)) = LOWER(BTRIM($4))) THEN c.country
					ELSE $4 END,
				country_code = COALESCE(c.country_code, $5),
				city_id      = COALESCE(c.city_id, $6),
				trip_id      = COALESCE(c.trip_id, $7),
				updated_at   = NOW()
			WHERE c.id = $1 AND c.user_id = $2
			RETURNING `+visitedCityColumns,
			*id, userID, in.VisitedAt, in.Country, in.CountryCode, in.CityID, in.TripID)
		city, err := scanVisitedCity(row)
		if err != nil {
			return nil, nil, fmt.Errorf("count visited city: %w", err)
		}
		return city, was, nil
	}

	// Two partial unique indexes cover this table (resolved vs unresolved city),
	// and ON CONFLICT can only name one. Resolve which one applies first. The
	// conflict arm is for a row another request made since the look above.
	conflict := `(user_id, LOWER(BTRIM(city_name)), LOWER(BTRIM(country))) WHERE city_id IS NULL`
	if in.CityID != nil {
		conflict = `(user_id, city_id) WHERE city_id IS NOT NULL`
	}

	row := tx.QueryRow(ctx, `
		INSERT INTO user_visited_cities (
			user_id, city_id, city_name, country, country_code, latitude, longitude,
			source, trip_id, first_visit_at, last_visit_at, visit_count
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, 1)
		ON CONFLICT `+conflict+` DO UPDATE SET
			first_visit_at = LEAST(user_visited_cities.first_visit_at, EXCLUDED.first_visit_at),
			last_visit_at  = GREATEST(user_visited_cities.last_visit_at, EXCLUDED.last_visit_at),
			visit_count    = user_visited_cities.visit_count + 1,
			country      = COALESCE(NULLIF(user_visited_cities.country, ''), EXCLUDED.country),
			country_code = COALESCE(user_visited_cities.country_code, EXCLUDED.country_code),
			city_id      = COALESCE(user_visited_cities.city_id, EXCLUDED.city_id),
			trip_id      = COALESCE(user_visited_cities.trip_id, EXCLUDED.trip_id),
			updated_at   = NOW()
		RETURNING `+visitedCityColumns,
		userID, in.CityID, in.CityName, in.Country, in.CountryCode,
		in.Latitude, in.Longitude, string(in.Source), in.TripID, in.VisitedAt,
	)

	city, err := scanVisitedCity(row)
	if err != nil {
		return nil, nil, fmt.Errorf("upsert visited city: %w", err)
	}
	return city, nil, nil
}

// cityIDFromCities finds which shared city a visit named only by name and
// position is in, nil when it cannot tell.
//
// The apps send RecordVisit that way, and a check-off names the city by id.
// A row that knows its city from the start is found by either, and "new
// city" is then keyed by the city however the traveller first reached it;
// a row left without an id is keyed by itself, which is how one city came to
// be paid twice.
//
// Only the name decides, never the nearest city: a visit to Sintra is not
// one to Lisbon. The city must be within sameCityRadiusM, its country must
// not contradict the visit's, and a city with no position on file is taken
// only when it is the one city of that name.
func cityIDFromCities(ctx context.Context, tx pgx.Tx, in VisitInput) (*uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		WITH here AS (
			SELECT ST_SetSRID(ST_MakePoint($3::float8, $4::float8), 4326)::geography AS pt
		), named AS (
			SELECT c.id, c.center_location
			FROM cities c
			WHERE LOWER(BTRIM(c.name)) = LOWER(BTRIM($1))
			  AND (BTRIM($2) = '' OR BTRIM(c.country) = '' OR LOWER(BTRIM(c.country)) = LOWER(BTRIM($2)))
		)
		SELECT n.id
		FROM named n, here
		WHERE (n.center_location IS NOT NULL AND ST_DWithin(n.center_location::geography, here.pt, $5))
		   OR (n.center_location IS NULL AND (SELECT COUNT(*) FROM named) = 1)
		ORDER BY n.center_location::geography <-> here.pt NULLS LAST, n.id
		LIMIT 1`, in.CityName, in.Country, in.Longitude, in.Latitude, sameCityRadiusM).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve visit city: %w", err)
	}
	return &id, nil
}

// sameCityRadiusM is how far apart two positions given for one city name may
// be and still be the same city. It is the distance countryFromCities allows
// between a visit and the city it is named for.
const sameCityRadiusM = 200000

// findVisitedCity finds the traveller's row for in's city and locks it: the
// row with the city's id, else a row with the same name (trimmed, any case)
// whose country agrees or is unknown on one side, placed within
// sameCityRadiusM. A row that holds another city's id is another city. So
// Paris in France and Paris in Texas stay two rows, and so do rows that were
// already duplicates: the visit goes to the best of them and nothing is
// merged.
func findVisitedCity(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput) (*uuid.UUID, *cityDates, error) {
	var (
		id  uuid.UUID
		was cityDates
	)
	err := tx.QueryRow(ctx, `
		WITH here AS (
			SELECT ST_SetSRID(ST_MakePoint($6::float8, $5::float8), 4326)::geography AS pt
		)
		SELECT c.id, c.first_visit_at, c.last_visit_at
		FROM user_visited_cities c, here
		WHERE c.user_id = $1
		  AND (
		    ($2::uuid IS NOT NULL AND c.city_id = $2)
		    OR (
		      LOWER(BTRIM(c.city_name)) = LOWER(BTRIM($3))
		      AND (c.city_id IS NULL OR $2::uuid IS NULL)
		      AND (BTRIM(c.country) = '' OR BTRIM($4) = '' OR LOWER(BTRIM(c.country)) = LOWER(BTRIM($4)))
		      AND ST_DWithin(ST_SetSRID(ST_MakePoint(c.longitude, c.latitude), 4326)::geography, here.pt, $7)
		    )
		  )
		ORDER BY ($2::uuid IS NOT NULL AND c.city_id IS NOT DISTINCT FROM $2) DESC,
		         (LOWER(BTRIM(c.country)) = LOWER(BTRIM($4))) DESC,
		         (c.city_id IS NOT NULL) DESC,
		         ST_SetSRID(ST_MakePoint(c.longitude, c.latitude), 4326)::geography <-> here.pt,
		         c.first_visit_at, c.id
		LIMIT 1
		FOR UPDATE OF c`,
		userID, in.CityID, in.CityName, in.Country, in.Latitude, in.Longitude, sameCityRadiusM,
	).Scan(&id, &was.First, &was.Last)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find visited city: %w", err)
	}
	return &id, &was, nil
}

// countryFromCities looks the country up when the caller could not attribute
// one (the POI had no city_id, so nothing joined). It trusts the cities table
// only where the place is plausibly the same: a row with the same name whose
// centre is within 200 km, or failing that the nearest centre within 50 km.
// Anything further is a namesake elsewhere, and an empty country is preferred
// to a wrong flag.
func countryFromCities(ctx context.Context, tx pgx.Tx, in VisitInput) (string, error) {
	var country string
	err := tx.QueryRow(ctx, `
		WITH here AS (
			SELECT ST_SetSRID(ST_MakePoint($2::float8, $3::float8), 4326)::geography AS pt
		)
		SELECT c.country
		FROM cities c, here
		WHERE BTRIM(c.country) <> ''
		  AND (
		    (LOWER(BTRIM(c.name)) = LOWER($1)
		      AND (c.center_location IS NULL OR ST_DWithin(c.center_location::geography, here.pt, 200000)))
		    OR (c.center_location IS NOT NULL AND ST_DWithin(c.center_location::geography, here.pt, 50000))
		  )
		ORDER BY (LOWER(BTRIM(c.name)) = LOWER($1)) DESC,
		         c.center_location::geography <-> here.pt NULLS LAST
		LIMIT 1`, in.CityName, in.Longitude, in.Latitude).Scan(&country)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve visit country: %w", err)
	}
	return strings.TrimSpace(country), nil
}

// DeletedVisit is what removing one place visit did.
type DeletedVisit struct {
	Deleted bool
	// ID is the visit that was removed (user_visited_pois.id).
	ID    uuid.UUID
	POIID string
	// LastOfPOI is set when no other visit to that place remains.
	LastOfPOI bool
}

func (r *repository) DeleteVisitedPOI(ctx context.Context, userID, id uuid.UUID) (DeletedVisit, error) {
	// The outer SELECT sees the rows as they were before the DELETE, hence
	// the explicit v.id <> d.id.
	var out DeletedVisit
	err := r.db.QueryRow(ctx, `
		WITH d AS (
			DELETE FROM user_visited_pois WHERE id = $1 AND user_id = $2 RETURNING id, poi_id
		)
		SELECT d.id, d.poi_id, NOT EXISTS (
			SELECT 1 FROM user_visited_pois v
			WHERE v.user_id = $2 AND v.poi_id = d.poi_id AND v.id <> d.id
		)
		FROM d`, id, userID).Scan(&out.ID, &out.POIID, &out.LastOfPOI)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeletedVisit{}, nil
	}
	if err != nil {
		return DeletedVisit{}, fmt.Errorf("delete visited poi: %w", err)
	}
	out.Deleted = true
	return out, nil
}

func (r *repository) DeleteVisit(ctx context.Context, userID, id uuid.UUID) error {
	tag, err := r.db.Exec(ctx,
		`DELETE FROM user_visited_cities WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("delete visit: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
