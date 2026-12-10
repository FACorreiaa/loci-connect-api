package tripaction

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

// DatedDay is one day of one of the caller's trips that has a calendar date.
type DatedDay struct {
	Trip     trip.TripSummary
	DayID    uuid.UUID
	Date     time.Time // the day's calendar date, UTC midnight
	CityZone string    // cities.timezone, "" when not filled
}

// FixStore is what Fix my day reads about time and place.
type FixStore interface {
	// CityZone returns the city's IANA zone ("" when not filled yet) and its
	// centre (nil when the city has none).
	CityZone(ctx context.Context, cityID uuid.UUID) (zone string, lat, lon *float64, err error)
	SetCityZone(ctx context.Context, cityID uuid.UUID, zone string) error
	UserZone(ctx context.Context, userID uuid.UUID) (string, error)
	// DaysBetween is the caller's own live trips' days dated from..to inclusive.
	DaysBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]DatedDay, error)
}

type fixStore struct{ db *pgxpool.Pool }

func NewFixStore(pool *pgxpool.Pool) FixStore { return &fixStore{db: pool} }

func (s *fixStore) CityZone(ctx context.Context, cityID uuid.UUID) (string, *float64, *float64, error) {
	var zone *string
	var lat, lon *float64
	err := s.db.QueryRow(ctx, `
		SELECT timezone, ST_Y(center_location), ST_X(center_location)
		FROM cities WHERE id = $1`, cityID).Scan(&zone, &lat, &lon)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, nil, nil
		}
		return "", nil, nil, fmt.Errorf("city zone: %w", err)
	}
	if zone == nil {
		return "", lat, lon, nil
	}
	return *zone, lat, lon, nil
}

func (s *fixStore) SetCityZone(ctx context.Context, cityID uuid.UUID, zone string) error {
	if err := validZone(zone); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `UPDATE cities SET timezone = $2 WHERE id = $1`, cityID, zone); err != nil {
		return fmt.Errorf("set city zone: %w", err)
	}
	return nil
}

func (s *fixStore) UserZone(ctx context.Context, userID uuid.UUID) (string, error) {
	var zone *string
	err := s.db.QueryRow(ctx, `SELECT timezone FROM users WHERE id = $1`, userID).Scan(&zone)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("user zone: %w", err)
	}
	if zone == nil {
		return "", nil
	}
	return *zone, nil
}

// DaysBetween compares calendar dates in UTC (trip_days.date is a timestamptz
// holding a date). SQL cannot know each city's "today", so callers ask for UTC
// today +-1 and decide in Go.
func (s *fixStore) DaysBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]DatedDay, error) {
	rows, err := s.db.Query(ctx, `
		SELECT t.id, t.title, t.city_name, t.saved_at, t.updated_at,
		       (SELECT COUNT(*) FROM trip_days x WHERE x.trip_id = t.id),
		       d.id, (d.date AT TIME ZONE 'UTC')::date, c.timezone
		FROM trips t
		JOIN trip_days d ON d.trip_id = t.id
		LEFT JOIN cities c ON c.id = COALESCE(d.city_id, t.city_id)
		WHERE t.user_id = $1 AND t.deleted_at IS NULL
		  AND d.date IS NOT NULL
		  AND (d.date AT TIME ZONE 'UTC')::date BETWEEN $2::date AND $3::date
		ORDER BY d.date, t.id, d.day_number`,
		userID, from.UTC().Format("2006-01-02"), to.UTC().Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("days between: %w", err)
	}
	defer rows.Close()
	var out []DatedDay
	for rows.Next() {
		var d DatedDay
		var zone *string
		if err := rows.Scan(&d.Trip.ID, &d.Trip.Title, &d.Trip.CityName, &d.Trip.SavedAt, &d.Trip.UpdatedAt,
			&d.Trip.Days, &d.DayID, &d.Date, &zone); err != nil {
			return nil, fmt.Errorf("scan dated day: %w", err)
		}
		d.Date = time.Date(d.Date.Year(), d.Date.Month(), d.Date.Day(), 0, 0, 0, 0, time.UTC)
		if zone != nil {
			d.CityZone = *zone
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// validZone accepts only a real IANA zone name.
func validZone(zone string) error {
	if zone == "" || zone == "Local" {
		return fmt.Errorf("set city zone: %q is not an IANA zone", zone)
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return fmt.Errorf("set city zone: unknown zone %q", zone)
	}
	return nil
}

// fixZone is the first valid IANA zone of city, request, user; else UTC.
func fixZone(cityZone, requestZone, userZone string) *time.Location {
	for _, name := range []string{cityZone, requestZone, userZone} {
		if name == "" || name == "Local" {
			continue
		}
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.UTC
}

// todayIn is t in loc, as a calendar date at UTC midnight.
func todayIn(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
