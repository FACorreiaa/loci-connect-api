//go:build integration

package tripaction

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func seedFixCity(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(context.Background(), `INSERT INTO cities (id, name, country, center_location)
		VALUES ($1, $2, 'Portugal', ST_SetSRID(ST_MakePoint(-9.14, 38.72), 4326))`, id, "Fix "+id.String()[:8])
	require.NoError(t, err)
	return id
}

func seedFixTrip(t *testing.T, owner, city uuid.UUID, date time.Time, deleted bool) (tripID, dayID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, testDB.QueryRow(ctx,
		`INSERT INTO trips (user_id, city_name, title, constraints, version, city_id) VALUES ($1, 'Lisbon', 'T', '{}', 1, $2) RETURNING id`,
		owner, city).Scan(&tripID))
	require.NoError(t, testDB.QueryRow(ctx,
		`INSERT INTO trip_days (trip_id, day_number, date) VALUES ($1, 1, $2) RETURNING id`, tripID, date).Scan(&dayID))
	if deleted {
		_, err := testDB.Exec(ctx, `UPDATE trips SET deleted_at = NOW() WHERE id = $1`, tripID)
		require.NoError(t, err)
	}
	return tripID, dayID
}

func TestFixStoreCityZoneRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := NewFixStore(testDB)
	city := seedFixCity(t)

	zone, lat, lon, err := s.CityZone(ctx, city)
	require.NoError(t, err)
	require.Equal(t, "", zone)
	require.NotNil(t, lat)
	require.NotNil(t, lon)
	require.InDelta(t, 38.72, *lat, 0.001)
	require.InDelta(t, -9.14, *lon, 0.001)

	require.NoError(t, s.SetCityZone(ctx, city, "Europe/Lisbon"))
	zone, _, _, err = s.CityZone(ctx, city)
	require.NoError(t, err)
	require.Equal(t, "Europe/Lisbon", zone)

	uid, _ := newUserAndTrip(t)
	_, err = testDB.Exec(ctx, `UPDATE users SET timezone = 'Asia/Tokyo' WHERE id = $1`, uid)
	require.NoError(t, err)
	uz, err := s.UserZone(ctx, uid)
	require.NoError(t, err)
	require.Equal(t, "Asia/Tokyo", uz)
}

func TestFixStoreDaysBetween(t *testing.T) {
	ctx := context.Background()
	s := NewFixStore(testDB)
	city := seedFixCity(t)
	require.NoError(t, s.SetCityZone(ctx, city, "Europe/Lisbon"))
	user, _ := newUserAndTrip(t)
	other, _ := newUserAndTrip(t)

	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	t1, day1 := seedFixTrip(t, user, city, d(9), false)
	t2, day2 := seedFixTrip(t, user, city, d(10), false)
	seedFixTrip(t, user, city, d(9), true)   // deleted
	seedFixTrip(t, user, city, d(20), false) // outside the window
	memberTrip, _ := seedFixTrip(t, other, city, d(9), false)
	_, err := testDB.Exec(ctx, `INSERT INTO trip_members (trip_id, user_id, role) VALUES ($1, $2, 'co_planner')`, memberTrip, user)
	require.NoError(t, err)

	got, err := s.DaysBetween(ctx, user, d(8), d(10))
	require.NoError(t, err)
	require.Len(t, got, 2)
	byTrip := map[uuid.UUID]DatedDay{}
	for _, g := range got {
		byTrip[g.Trip.ID] = g
	}
	require.Equal(t, day1, byTrip[t1].DayID)
	require.Equal(t, d(9), byTrip[t1].Date)
	require.Equal(t, "Europe/Lisbon", byTrip[t1].CityZone)
	require.Equal(t, day2, byTrip[t2].DayID)
	require.Equal(t, d(10), byTrip[t2].Date)
	require.Equal(t, 1, byTrip[t2].Trip.Days)
}
