//go:build integration

package gamification

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// markRow is a stop's mark as the table holds it.
type markRow struct {
	status    int
	via       int
	visitedOn *time.Time
	markedAt  time.Time
}

func (l *live) markRow(stop uuid.UUID) (markRow, bool) {
	l.t.Helper()
	var r markRow
	err := l.pool.QueryRow(context.Background(),
		`SELECT status, via, visited_on, marked_at FROM trip_stop_marks WHERE stop_id = $1`, stop).
		Scan(&r.status, &r.via, &r.visitedOn, &r.markedAt)
	if err != nil {
		return markRow{}, false
	}
	return r, true
}

func (l *live) wantMark(stop uuid.UUID, status, via int, visitedOn string) markRow {
	l.t.Helper()
	r, ok := l.markRow(stop)
	if !ok {
		l.t.Fatal("no mark row")
	}
	got := ""
	if r.visitedOn != nil {
		got = r.visitedOn.Format("2006-01-02")
	}
	if r.status != status || r.via != via || got != visitedOn {
		l.t.Fatalf("mark = status %d via %d visited_on %q, want %d %d %q", r.status, r.via, got, status, via, visitedOn)
	}
	return r
}

func TestMarkStopDatesTheWalk(t *testing.T) {
	l := newLive(t, true)
	ctx := context.Background()
	stop := l.stop(l.day, "Ribeira", "", nil)

	l.mark(l.trip, stop, StopDone, "Pacific/Auckland", nil)
	first := l.wantMark(stop, 2, 1, "2026-10-02")

	l.now = noon.Add(48 * time.Hour)
	l.mark(l.trip, stop, StopDone, "Pacific/Auckland", nil)
	again := l.wantMark(stop, 2, 1, "2026-10-02")
	if !again.markedAt.Equal(first.markedAt) {
		t.Fatalf("marked_at moved from %v to %v on a repeated done", first.markedAt, again.markedAt)
	}

	l.mark(l.trip, stop, StopSkipped, "UTC", nil)
	l.wantMark(stop, 3, 1, "")

	l.mark(l.trip, stop, StopOpen, "UTC", nil)
	if _, ok := l.markRow(stop); ok {
		t.Fatal("an open stop has a mark row")
	}

	// A second traveller with no zone and no progress row.
	l2 := newLive(t, true)
	l2.now = time.Date(2026, 10, 1, 23, 30, 0, 0, time.UTC)
	s2 := l2.stop(l2.day, "Ribeira", "", nil)
	l2.mark(l2.trip, s2, StopDone, "", nil)
	l2.wantMark(s2, 2, 1, "2026-10-01")

	// marked_at: 10:00Z the day before is 23:00 on 30 September in Auckland.
	l3 := newLive(t, true)
	poi := seedPOI(t, l3.pool, l3.city, "Mercado do Bolhão", 41.1496, -8.6070)
	s3 := l3.stop(l3.day, "Bolhão", poi, nil)
	markedAt := noon.Add(-26 * time.Hour)
	if _, err := l3.svc.MarkStopAt(ctx, l3.user, l3.trip.String(), s3.String(), StopDone, "Pacific/Auckland", nil, &markedAt); err != nil {
		t.Fatal(err)
	}
	l3.wantMark(s3, 2, 1, "2026-09-30")
	var visitedAt time.Time
	if err := l3.pool.QueryRow(ctx, `SELECT visited_at FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2`, l3.user, poi).Scan(&visitedAt); err != nil {
		t.Fatal(err)
	}
	if !visitedAt.Equal(markedAt) {
		t.Fatalf("visited_at = %v, want %v", visitedAt, markedAt)
	}

	// A history tick, then walked for real: it becomes a walk.
	s4 := l3.stop(l3.day, "Sé", "", nil)
	if _, err := l3.pool.Exec(ctx, `INSERT INTO trip_stop_marks (stop_id, trip_id, status, via, visited_on) VALUES ($1, $2, 2, 2, NULL)`, s4, l3.trip); err != nil {
		t.Fatal(err)
	}
	l3.mark(l3.trip, s4, StopDone, "UTC", nil)
	l3.wantMark(s4, 2, 1, "2026-10-01")
}

// finishedAt is the trip's finished stamp; nil when it has none.
func (l *live) finishedAt() *time.Time {
	l.t.Helper()
	var at *time.Time
	if err := l.pool.QueryRow(context.Background(), `SELECT finished_at FROM trips WHERE id = $1`, l.trip).Scan(&at); err != nil {
		l.t.Fatal(err)
	}
	return at
}

func TestTripFinishesOnceAndWithPointsOff(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "points on"
		if !enabled {
			name = "points off"
		}
		t.Run(name, func(t *testing.T) {
			l := newLive(t, enabled)
			ctx := context.Background()
			a, b, c := l.stop(l.day, "Sé", "", nil), l.stop(l.day, "Ribeira", "", nil), l.stop(l.day, "Bolhão", "", nil)

			if res := l.mark(l.trip, a, StopDone, "UTC", nil); res.TripFinished {
				t.Fatal("a done finished the trip")
			}
			if res := l.mark(l.trip, b, StopSkipped, "UTC", nil); res.TripFinished {
				t.Fatal("b skipped finished the trip")
			}
			if res := l.mark(l.trip, c, StopDone, "UTC", nil); !res.TripFinished || !res.DayFinished {
				t.Fatalf("c done = %+v; want the day and the trip finished", res)
			}
			first := l.finishedAt()
			if first == nil {
				t.Fatal("finished_at is not set")
			}

			// The skipped stop, walked later as a leftover.
			l.now = noon.Add(72 * time.Hour)
			if res := l.mark(l.trip, b, StopDone, "UTC", nil); res.TripFinished || res.DayFinished {
				t.Fatalf("leftover b done = %+v; want no finish", res)
			}
			if again := l.finishedAt(); again == nil || !again.Equal(*first) {
				t.Fatalf("finished_at moved from %v to %v", first, again)
			}
			wrote, err := NewRepository(l.pool).FinishTrip(ctx, l.trip, l.now)
			if err != nil || wrote {
				t.Fatalf("FinishTrip again = %v, %v; want false", wrote, err)
			}

			if !enabled {
				if n := l.count(`SELECT COUNT(*) FROM points_events WHERE user_id = $1`, l.user); n != 0 {
					t.Fatalf("points off wrote %d ledger rows", n)
				}
			}
		})
	}
}
