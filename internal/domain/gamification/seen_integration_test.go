//go:build integration

package gamification

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// visitOf files a visit by user to poi in the travel history, on trip when
// trip is not nil, as the app records one outside MarkStop.
func (l *live) visitOf(user uuid.UUID, poi string, trip *uuid.UUID, at time.Time) {
	l.t.Helper()
	source := "manual"
	if trip != nil {
		source = "trip"
	}
	if _, err := l.pool.Exec(context.Background(), `
		INSERT INTO user_visited_pois (user_id, poi_id, trip_id, source, visited_at) VALUES ($1, $2, $3, $4, $5)`,
		user, poi, trip, source, at); err != nil {
		l.t.Fatal(err)
	}
}

// setMark writes a walked mark straight to the table.
func (l *live) setMark(trip, stop uuid.UUID, status StopStatus) {
	l.t.Helper()
	if _, err := l.pool.Exec(context.Background(), `
		INSERT INTO trip_stop_marks (stop_id, trip_id, status, via, visited_on) VALUES ($1, $2, $3, 1, NULL)`,
		stop, trip, status); err != nil {
		l.t.Fatal(err)
	}
}

// refRows is how many ledger rows of the traveller carry ref.
func (l *live) refRows(ref string) int {
	return l.count(`SELECT COUNT(*) FROM points_events WHERE user_id = $1 AND ref_key = $2`, l.user, ref)
}

func (l *live) ledgerRows() int {
	return l.count(`SELECT COUNT(*) FROM points_events WHERE user_id = $1`, l.user)
}

func (l *live) visitRows() int {
	return l.count(`SELECT COUNT(*) FROM user_visited_pois WHERE user_id = $1`, l.user)
}

func (l *live) seenStops(trip uuid.UUID, stops ...string) SeenResult {
	l.t.Helper()
	res, err := l.svc.MarkSeenStops(context.Background(), l.user, trip.String(), stops, "UTC")
	if err != nil {
		l.t.Fatalf("mark seen stops: %v", err)
	}
	return res
}

func ids(stops ...uuid.UUID) []string {
	out := make([]string, 0, len(stops))
	for _, s := range stops {
		out = append(out, s.String())
	}
	return out
}

var (
	march10 = time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	may2    = time.Date(2026, 5, 2, 15, 30, 0, 0, time.UTC)
)

func TestSeenBeforeMatchesVisitsOutsideTheTrip(t *testing.T) {
	l := newLive(t, true)
	ctx := context.Background()
	other, _ := l.newTrip(&l.city, "", "")
	stranger := seedUser(t, l.pool)
	p1 := seedPOI(t, l.pool, l.city, "Sé", 41.1429, -8.6110)
	p2 := seedPOI(t, l.pool, l.city, "Ribeira", 41.1406, -8.6131)
	p3 := seedPOI(t, l.pool, l.city, "Bolhão", 41.1496, -8.6070)
	p4 := seedPOI(t, l.pool, l.city, "Clérigos", 41.1456, -8.6146)

	l.visitOf(l.user, p1, nil, march10)
	l.visitOf(l.user, p1, &other, may2)
	l.visitOf(l.user, p2, &other, march10)
	l.visitOf(l.user, p3, &l.trip, march10)
	l.visitOf(stranger, p4, nil, march10)
	l.visitOf(stranger, p1, nil, may2.Add(time.Hour))

	s1 := l.stop(l.day, "Sé", p1, nil)
	s2 := l.stop(l.day, "Ribeira", p2, nil)
	l.stop(l.day, "Bolhão", p3, nil)
	l.stop(l.day, "Clérigos", p4, nil)
	l.stop(l.day, "A bench", "", nil)
	s6 := l.stop(l.day, "Sé again", p1, nil)
	l.setMark(l.trip, s2, StopSkipped)
	l.setMark(l.trip, s6, StopDone)

	got, err := l.svc.TripProgress(ctx, l.user, l.trip.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SeenBefore) != 2 || got.SeenBefore[0].StopID != s1 || got.SeenBefore[1].StopID != s2 {
		t.Fatalf("seen before = %+v, want s1 then s2", got.SeenBefore)
	}
	if !got.SeenBefore[0].VisitedAt.Equal(may2) {
		t.Fatalf("s1 visited at %v, want the latest visit outside the trip, %v", got.SeenBefore[0].VisitedAt, may2)
	}
	if !got.SeenBefore[1].VisitedAt.Equal(march10) {
		t.Fatalf("s2 visited at %v, want %v", got.SeenBefore[1].VisitedAt, march10)
	}

	if _, err := l.svc.TripProgress(ctx, stranger, l.trip.String()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a stranger's trip progress: err = %v", err)
	}
}

func TestMarkSeenStopsMarksOnlyWhatWasSeenBefore(t *testing.T) {
	l := newLive(t, true)
	ctx := context.Background()
	other, _ := l.newTrip(&l.city, "", "")
	p1 := seedPOI(t, l.pool, l.city, "Sé", 41.1429, -8.6110)
	p2 := seedPOI(t, l.pool, l.city, "Ribeira", 41.1406, -8.6131)
	p4 := seedPOI(t, l.pool, l.city, "Clérigos", 41.1456, -8.6146)
	l.visitOf(l.user, p1, nil, march10)
	l.visitOf(l.user, p2, &other, may2)
	s1 := l.stop(l.day, "Sé", p1, nil)
	s2 := l.stop(l.day, "Ribeira", p2, nil)
	s4 := l.stop(l.day, "Clérigos", p4, nil)
	l.setMark(l.trip, s2, StopSkipped)
	visits, ledger := l.visitRows(), l.ledgerRows()

	// s1 twice: the app may send a stop more than once.
	sent := append(ids(s1, s2, s1, s4, uuid.New()), "junk")
	res := l.seenStops(l.trip, sent...)
	if !slices.Equal(res.Marked, []uuid.UUID{s1, s2}) {
		t.Fatalf("marked %v, want [s1 s2]", res.Marked)
	}
	l.wantMark(s1, 2, 2, "")
	l.wantMark(s2, 2, 2, "")
	if _, ok := l.markRow(s4); ok {
		t.Fatal("s4, never visited, has a mark")
	}
	if n := l.visitRows(); n != visits {
		t.Fatalf("visits %d → %d; a history tick records no visit", visits, n)
	}
	if n := l.ledgerRows(); n != ledger {
		t.Fatalf("ledger rows %d → %d; a history tick pays nothing", ledger, n)
	}

	if _, err := l.svc.MarkSeenStops(ctx, seedUser(t, l.pool), l.trip.String(), ids(s1), "UTC"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a stranger marking seen stops: err = %v", err)
	}
}

// seenTrip gives the traveller's trip two stops, both at places visited on
// another trip.
func (l *live) seenTrip() (a, b uuid.UUID) {
	l.t.Helper()
	other, _ := l.newTrip(&l.city, "", "")
	pa := seedPOI(l.t, l.pool, l.city, "Sé", 41.1429, -8.6110)
	pb := seedPOI(l.t, l.pool, l.city, "Ribeira", 41.1406, -8.6131)
	l.visitOf(l.user, pa, &other, march10)
	l.visitOf(l.user, pb, &other, may2)
	return l.stop(l.day, "Sé", pa, nil), l.stop(l.day, "Ribeira", pb, nil)
}

func (l *live) dayCompletedAt(day uuid.UUID) *time.Time {
	l.t.Helper()
	var at *time.Time
	if err := l.pool.QueryRow(context.Background(), `SELECT completed_at FROM trip_days WHERE id = $1`, day).Scan(&at); err != nil {
		l.t.Fatal(err)
	}
	return at
}

func TestMarkSeenStopsFinishesAndPaysNothing(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "points on"
		if !enabled {
			name = "points off"
		}
		t.Run(name, func(t *testing.T) {
			l := newLive(t, enabled)
			a, b := l.seenTrip()

			res := l.seenStops(l.trip, ids(a, b)...)
			if res.DaysFinished != 1 || !res.TripFinished || !res.EveryStop {
				t.Fatalf("first call = %+v; want one day, the trip and every stop", res)
			}
			if l.finishedAt() == nil || l.dayCompletedAt(l.day) == nil {
				t.Fatal("finished_at or completed_at not set")
			}
			if n := l.ledgerRows(); n != 0 {
				t.Fatalf("%d ledger rows; a trip finished from history pays nothing", n)
			}

			again := l.seenStops(l.trip, ids(a, b)...)
			if len(again.Marked) != 0 || again.DaysFinished != 0 || again.TripFinished || again.EveryStop {
				t.Fatalf("second call = %+v; want nothing", again)
			}
		})
	}
}

func TestWalkingAHistoryTickPaysWhatWasWithheld(t *testing.T) {
	l := newLive(t, true)
	a, b := l.seenTrip()
	l.seenStops(l.trip, ids(a, b)...)

	res := l.mark(l.trip, a, StopDone, "UTC", nil)
	l.wantMark(a, 2, 1, "2026-10-01")
	if res.DayFinished || res.TripFinished {
		t.Fatalf("walk = %+v; the day and trip were already finished", res)
	}
	for _, ref := range []string{"stop:" + a.String(), "tripday:" + l.day.String(), "trip:" + l.trip.String()} {
		if n := l.refRows(ref); n != 1 {
			t.Fatalf("%d ledger rows for %s, want 1", n, ref)
		}
	}
	if n := l.linked(a); n != 1 {
		t.Fatalf("%d visits filed under the walked stop, want 1", n)
	}
}

func TestAMixedDayPaysAtOnce(t *testing.T) {
	l := newLive(t, true)
	a, b := l.seenTrip()
	l.mark(l.trip, a, StopDone, "UTC", nil)

	res := l.seenStops(l.trip, ids(b)...)
	if res.DaysFinished != 1 || !res.TripFinished {
		t.Fatalf("seen b = %+v; want the day and the trip finished", res)
	}
	for _, ref := range []string{"tripday:" + l.day.String(), "trip:" + l.trip.String()} {
		if n := l.refRows(ref); n != 1 {
			t.Fatalf("%d ledger rows for %s, want 1", n, ref)
		}
	}
}

func TestACopiedTripCannotBeFarmed(t *testing.T) {
	l := newLive(t, true)
	ctx := context.Background()
	pa := seedPOI(t, l.pool, l.city, "Sé", 41.1429, -8.6110)
	pb := seedPOI(t, l.pool, l.city, "Ribeira", 41.1406, -8.6131)
	a, b := l.stop(l.day, "Sé", pa, nil), l.stop(l.day, "Ribeira", pb, nil)
	l.mark(l.trip, a, StopDone, "UTC", nil)
	if res := l.mark(l.trip, b, StopDone, "UTC", nil); !res.TripFinished || res.Points == 0 {
		t.Fatalf("walking the first trip = %+v; want it finished and paid", res)
	}

	copied, day := l.newTrip(&l.city, "", "")
	c, d := l.stop(day, "Sé", pa, nil), l.stop(day, "Ribeira", pb, nil)
	got, err := l.svc.TripProgress(ctx, l.user, copied.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SeenBefore) != 2 || got.SeenBefore[0].StopID != c || got.SeenBefore[1].StopID != d {
		t.Fatalf("seen before = %+v, want both stops of the copy", got.SeenBefore)
	}

	ledger := l.ledgerRows()
	if res := l.seenStops(copied, ids(c, d)...); !res.TripFinished {
		t.Fatalf("copy = %+v; want it finished", res)
	}
	if n := l.ledgerRows(); n != ledger {
		t.Fatalf("ledger rows %d → %d; a copied trip ticked from history pays nothing", ledger, n)
	}
}
