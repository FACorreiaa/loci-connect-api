package gamification

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// day_finished and trip_finished say what this call stamped, not what the
// marks add up to and not what was paid.
func TestFinishSignalsFollowTheStamp(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, nil, nil)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 2, 1)
	tid := trip.ID.String()
	a, b := trip.Days[0].Stops[0].ID.String(), trip.Days[0].Stops[1].ID.String()
	c := trip.Days[1].Stops[0].ID.String()
	ctx := context.Background()
	mark := func(stop string, status StopStatus) StopResult {
		t.Helper()
		res, err := s.MarkStop(ctx, u, tid, stop, status, "UTC", nil)
		if err != nil {
			t.Fatalf("mark %s %d: %v", stop, status, err)
		}
		return res
	}
	finishedAt := func(when string) {
		t.Helper()
		got := repo.trips[trip.ID].state.FinishedAt
		if got == nil || !got.Equal(noon) {
			t.Fatalf("%s: finished_at = %v, want %v", when, got, noon)
		}
	}

	if res := mark(a, StopDone); res.DayFinished || res.TripFinished {
		t.Fatalf("a done = %+v; nothing is finished yet", res)
	}
	if res := mark(b, StopSkipped); !res.DayFinished || res.TripFinished {
		t.Fatalf("b skipped = %+v; want the day finished, not the trip", res)
	}
	if repo.trips[trip.ID].state.FinishedAt != nil {
		t.Fatal("the trip is stamped with a day still open")
	}
	res := mark(c, StopDone)
	if !res.DayFinished || !res.TripFinished || res.Points != 8+15+25 {
		t.Fatalf("c done = %+v; want both finished and %d points", res, 8+15+25)
	}
	finishedAt("after c")

	// b was skipped and comes back as a leftover: walking it pays the stop,
	// and finishes nothing that was not already finished.
	res = mark(b, StopDone)
	if res.DayFinished || res.TripFinished || res.Points != 8 {
		t.Fatalf("leftover b done = %+v; want 8 points and no finish", res)
	}
	finishedAt("after the leftover")

	if res := mark(b, StopOpen); res.DayFinished || res.TripFinished {
		t.Fatalf("b reopened = %+v", res)
	}
	if res := mark(b, StopDone); res.DayFinished || res.TripFinished {
		t.Fatalf("b done again = %+v", res)
	}
	finishedAt("after reopening")
}

// Finishing is history, not points.
func TestFinishStampsWithPointsOff(t *testing.T) {
	repo := newFakeRepo()
	s := NewService(repo, nil, nil, nil, false)
	s.now = func() time.Time { return noon }
	u := uuid.New()
	trip := newTrip(repo, u, nil, 1)
	res, err := s.MarkStop(context.Background(), u, trip.ID.String(), trip.Days[0].Stops[0].ID.String(), StopDone, "UTC", nil)
	if err != nil || !res.DayFinished || !res.TripFinished || res.Points != 0 {
		t.Fatalf("points off = %+v, %v; want both finished and no points", res, err)
	}
	if len(repo.events) != 0 {
		t.Fatalf("points off wrote %d ledger rows", len(repo.events))
	}
	st := repo.trips[trip.ID].state
	if st.Days[0].CompletedAt == nil || st.FinishedAt == nil {
		t.Fatalf("points off: completed_at %v, finished_at %v; want both stamped", st.Days[0].CompletedAt, st.FinishedAt)
	}
}

// A day an edit left with no open stop is finished by the next tick
// anywhere in the trip.
func TestATickFinishesADayAnEditCompleted(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, nil, nil)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 1, 2)
	tid := trip.ID.String()
	ctx := context.Background()

	if _, err := s.MarkStop(ctx, u, tid, trip.Days[1].Stops[0].ID.String(), StopDone, "UTC", nil); err != nil {
		t.Fatal(err)
	}
	// The edit: day two's other, open stop is deleted.
	two := &repo.trips[trip.ID].state.Days[1]
	two.Stops = two.Stops[:1]

	res, err := s.MarkStop(ctx, u, tid, trip.Days[0].Stops[0].ID.String(), StopDone, "UTC", nil)
	if err != nil || !res.DayFinished || !res.TripFinished {
		t.Fatalf("day one's tick = %+v, %v; want day one and the trip finished", res, err)
	}
	if repo.trips[trip.ID].state.Days[1].CompletedAt == nil {
		t.Fatal("day two, finished by the edit, carries no stamp")
	}
	paid := map[string]bool{}
	for _, e := range repo.events {
		paid[e.RefKey] = true
	}
	for _, d := range trip.Days {
		if !paid["tripday:"+d.ID.String()] {
			t.Fatalf("day %d not paid; ledger = %s", d.Number, refKeys(repo.events))
		}
	}
}

// Older apps that only count stops still finish and pay a day, once.
func TestLegacyCompleteTripDayStillPays(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, nil, nil)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 2, 1)
	tid, did := trip.ID.String(), trip.Days[0].ID.String()
	ctx := context.Background()

	first, err := s.CompleteTripDay(ctx, u, tid, did, 2, "UTC")
	if err != nil || first.Points != 15 || !first.DayFinished || first.TripCompleted {
		t.Fatalf("first = %+v, %v; want 15 points and the day finished", first, err)
	}
	again, err := s.CompleteTripDay(ctx, u, tid, did, 2, "UTC")
	if err != nil || again.Points != 0 || again.DayFinished || again.TripCompleted {
		t.Fatalf("again = %+v, %v; want nothing", again, err)
	}
}

// A trip of travel days only has nothing to walk, so it never finishes.
func TestATravelDayOnlyTripNeverFinishes(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, nil, nil)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 0)
	res, err := s.CompleteTripDay(context.Background(), u, trip.ID.String(), trip.Days[0].ID.String(), 1, "UTC")
	if err != nil || res.TripCompleted {
		t.Fatalf("travel day = %+v, %v; want the trip not finished", res, err)
	}
	if got := repo.trips[trip.ID].state.FinishedAt; got != nil {
		t.Fatalf("finished_at = %v, want nil", got)
	}
}

func TestHistoryOnlyAndWalked(t *testing.T) {
	stop := func(status StopStatus, via int16) StopState {
		return StopState{ID: uuid.New(), Status: status, Via: via}
	}
	cases := []struct {
		name  string
		stops []StopState
		want  bool
	}{
		{"no done stop", []StopState{stop(StopSkipped, ViaWalked), stop(StopOpen, ViaWalked)}, false},
		{"every done stop from history", []StopState{stop(StopDone, ViaHistory), stop(StopDone, ViaHistory), stop(StopSkipped, ViaWalked)}, true},
		{"one walked among them", []StopState{stop(StopDone, ViaHistory), stop(StopDone, ViaWalked)}, false},
		{"unmarked", []StopState{stop(StopOpen, ViaWalked), stop(StopOpen, ViaWalked)}, false},
	}
	for _, c := range cases {
		if got := (DayState{Stops: c.stops}).HistoryOnly(); got != c.want {
			t.Errorf("%s: HistoryOnly = %v, want %v", c.name, got, c.want)
		}
	}

	stamped := noon
	historyDay := func() DayState {
		return DayState{ID: uuid.New(), CompletedAt: &stamped, Stops: []StopState{stop(StopDone, ViaHistory)}}
	}
	trip := TripState{Days: []DayState{historyDay(), historyDay()}}
	if trip.Walked() {
		t.Fatal("two history-only days: Walked = true")
	}
	trip.Days[1].Stops = append(trip.Days[1].Stops, stop(StopDone, ViaWalked))
	if !trip.Walked() {
		t.Fatal("a walked stop on a stamped day: Walked = false")
	}
}

// refKeys lists the ledger's ref keys, for failure messages.
func refKeys(events []Event) string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.RefKey)
	}
	return strings.Join(out, ", ")
}
