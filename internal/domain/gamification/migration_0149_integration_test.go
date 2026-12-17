//go:build integration

package gamification

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// Migration 0149 stamps the trips already finished and dates the walks
// already marked.
func TestMigration0149BackfillsStampsAndWalkDates(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	ctx := context.Background()
	raw, err := os.ReadFile("../../../pkg/db/migrations/0149_trip_progress.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("no Down section")
	}
	columnsPresent := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM information_schema.columns
			WHERE (table_name = 'trips' AND column_name = 'finished_at')
			   OR (table_name = 'trip_stop_marks' AND column_name IN ('via', 'visited_on'))
			   OR (table_name = 'user_achievements' AND column_name = 'trip_id')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// A failed assertion must not leave the shared database without the schema.
	t.Cleanup(func() {
		if columnsPresent() == 0 {
			if _, err := pool.Exec(ctx, up); err != nil {
				t.Errorf("restore up: %v", err)
			}
		}
	})
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	newTrip := func(user uuid.UUID) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO trips (user_id, city_name, title) VALUES ($1, 'Rome', 'Rome') RETURNING id`, user).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// addDay adds a day, with a stop unless noStop, stamped when completed is set.
	addDay := func(trip uuid.UUID, n int, completed string, noStop bool) {
		t.Helper()
		var day uuid.UUID
		var stamp any
		if completed != "" {
			stamp = completed
		}
		if err := pool.QueryRow(ctx, `
			INSERT INTO trip_days (trip_id, day_number, completed_at) VALUES ($1, $2, $3::timestamptz) RETURNING id`,
			trip, n, stamp).Scan(&day); err != nil {
			t.Fatal(err)
		}
		if !noStop {
			exec(`INSERT INTO trip_stops (day_id, name) VALUES ($1, 'stop')`, day)
		}
	}
	mark := func(trip uuid.UUID, status int, at string) uuid.UUID {
		t.Helper()
		stop := uuid.New()
		exec(`INSERT INTO trip_stop_marks (stop_id, trip_id, status, marked_at) VALUES ($1, $2, $3, $4::timestamptz)`, stop, trip, status, at)
		return stop
	}

	user := seedUser(t, pool)

	// Paid trip: the ledger row dates it.
	paid := newTrip(user)
	exec(`INSERT INTO points_events (user_id, kind, ref_key, points, field_points, label, local_date, season_id, created_at)
		VALUES ($1, 8, $2, 10, 10, 'trip', '2026-03-03', 0, '2026-03-03 10:00Z')`, user, "trip:"+paid.String())
	// A ledger key that is not a uuid must not stop the migration.
	exec(`INSERT INTO points_events (user_id, kind, ref_key, points, field_points, label, local_date, season_id)
		VALUES ($1, 8, 'trip:not-a-uuid', 10, 10, 'trip', '2026-03-04', 0)`, user)

	// Unpaid finished trip: every day with stops is stamped; a rest day is not.
	unpaid := newTrip(user)
	addDay(unpaid, 1, "2026-04-01 09:00Z", false)
	addDay(unpaid, 2, "2026-04-02 09:00Z", false)
	addDay(unpaid, 3, "", true)

	// Half finished trip.
	half := newTrip(user)
	addDay(half, 1, "2026-04-01 09:00Z", false)
	addDay(half, 2, "", false)

	// Walks.
	exec(`INSERT INTO user_progress (user_id, timezone) VALUES ($1, 'Pacific/Auckland')`, user)
	walkTrip := newTrip(user)
	walked := mark(walkTrip, 2, "2026-10-01 12:00Z")
	skipped := mark(walkTrip, 3, "2026-10-01 12:00Z")

	mars := seedUser(t, pool)
	exec(`INSERT INTO user_progress (user_id, timezone) VALUES ($1, 'Mars/Olympus')`, mars)
	marsStop := mark(newTrip(mars), 2, "2026-10-01 23:30Z")

	bare := seedUser(t, pool)
	bareStop := mark(newTrip(bare), 2, "2026-10-01 23:30Z")

	exec(up)

	finished := func(trip uuid.UUID) *time.Time {
		t.Helper()
		var at *time.Time
		if err := pool.QueryRow(ctx, `SELECT finished_at FROM trips WHERE id = $1`, trip).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	wantStamp := func(name string, trip uuid.UUID, want string) {
		t.Helper()
		got := finished(trip)
		if got == nil || !got.Equal(mustTime(t, want)) {
			t.Fatalf("%s finished_at = %v, want %s", name, got, want)
		}
	}
	wantStamp("paid trip", paid, "2026-03-03T10:00:00Z")
	wantStamp("unpaid trip", unpaid, "2026-04-02T09:00:00Z")
	if got := finished(half); got != nil {
		t.Fatalf("half-finished trip finished_at = %v, want NULL", *got)
	}

	wantMark := func(name string, stop uuid.UUID, wantOn string, wantVia int16) {
		t.Helper()
		var on *time.Time
		var via int16
		if err := pool.QueryRow(ctx, `SELECT visited_on, via FROM trip_stop_marks WHERE stop_id = $1`, stop).Scan(&on, &via); err != nil {
			t.Fatal(err)
		}
		gotOn := ""
		if on != nil {
			gotOn = on.Format(time.DateOnly)
		}
		if gotOn != wantOn || via != wantVia {
			t.Fatalf("%s visited_on = %q via %d, want %q via %d", name, gotOn, via, wantOn, wantVia)
		}
	}
	wantMark("walk in Auckland", walked, "2026-10-02", 1)
	wantMark("skipped", skipped, "", 1)
	wantMark("unknown zone", marsStop, "2026-10-01", 1)
	wantMark("no progress row", bareStop, "2026-10-01", 1)

	exec(down)
	if n := columnsPresent(); n != 0 {
		t.Fatalf("%d of the four columns survive the down half", n)
	}
	exec(up)
	if n := columnsPresent(); n != 4 {
		t.Fatalf("%d of the four columns after up again", n)
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}
