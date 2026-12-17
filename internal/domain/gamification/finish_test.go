package gamification

import (
	"context"
	"slices"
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

// every_stop fires on the call that makes it true: the trip stamped finished
// and every stop done. It is derived from the marks, not stored, so a stop
// reopened and ticked again fires it again.
func TestEveryStopFiresWhenItBecomesTrue(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, nil, nil)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 3)
	tid := trip.ID.String()
	a, b, c := trip.Days[0].Stops[0].ID, trip.Days[0].Stops[1].ID, trip.Days[0].Stops[2].ID
	ctx := context.Background()
	mark := func(stop uuid.UUID, status StopStatus) StopResult {
		t.Helper()
		res, err := s.MarkStop(ctx, u, tid, stop.String(), status, "UTC", nil)
		if err != nil {
			t.Fatalf("mark %s %d: %v", stop, status, err)
		}
		return res
	}
	step := func(name string, stop uuid.UUID, status StopStatus, want bool) StopResult {
		t.Helper()
		res := mark(stop, status)
		if res.EveryStop != want {
			t.Fatalf("%s = %+v; want every_stop %v", name, res, want)
		}
		return res
	}

	step("a done", a, StopDone, false)
	step("b skipped", b, StopSkipped, false)
	step("c done", c, StopDone, false)
	step("b done", b, StopDone, true)
	step("b done again", b, StopDone, false)

	// A stop added by an edit: the trip stays stamped, and the new stop is open.
	fourth := StopState{ID: uuid.New(), Name: "Stop", Status: StopOpen}
	days := repo.trips[trip.ID].state.Days
	days[0].Stops = append(days[0].Stops, fourth)
	step("a open", a, StopOpen, false)
	step("a done, fourth open", a, StopDone, false)
	res := step("fourth done", fourth.ID, StopDone, true)
	if res.TripFinished {
		t.Fatalf("fourth done = %+v; the trip was stamped long ago", res)
	}
	step("b open", b, StopOpen, false)
	step("b done again", b, StopDone, true)
}

// Achievements are judged once on a mark that paid nothing but may have
// changed what they count: a stop walked again after a reopen, or a finish.
func TestMarkStopJudgesAchievementsWhenNothingPaid(t *testing.T) {
	repo := newFakeRepo()
	ach := &fakeAchiever{}
	s := newTestService(repo, nil, nil).WithAchievements(ach)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 2)
	tid := trip.ID.String()
	a := trip.Days[0].Stops[0].ID.String()
	ctx, got := collectUnlocks(context.Background())

	res, err := s.MarkStop(ctx, u, tid, a, StopDone, "UTC", nil)
	if err != nil || res.Points == 0 {
		t.Fatalf("a done = %+v, %v; want it to pay", res, err)
	}
	if ach.calls < 1 {
		t.Fatalf("calls = %d after a paying stop", ach.calls)
	}

	ach.calls = 0
	if _, err := s.MarkStop(ctx, u, tid, a, StopOpen, "UTC", nil); err != nil {
		t.Fatal(err)
	}
	res, err = s.MarkStop(ctx, u, tid, a, StopDone, "UTC", nil)
	if err != nil || res.Points != 0 {
		t.Fatalf("a done again = %+v, %v; want nothing paid", res, err)
	}
	if ach.calls != 1 {
		t.Fatalf("calls = %d, want 1 for a done mark that paid nothing", ach.calls)
	}
	if len(got.list()) != 1 || got.list()[0].GetId() != "trailhead" {
		t.Fatalf("unlocks = %v; want the one judged on the tick", got.list())
	}

	// A skip that finishes nothing judges nothing.
	ach.calls = 0
	other := newTrip(repo, u, nil, 2)
	if _, err := s.MarkStop(ctx, u, other.ID.String(), other.Days[0].Stops[0].ID.String(), StopSkipped, "UTC", nil); err != nil {
		t.Fatal(err)
	}
	if ach.calls != 0 {
		t.Fatalf("calls = %d after a skip that finished nothing", ach.calls)
	}
}

// An achievement earned by a stop, a day or a trip is stamped with the trip,
// which the awards carry in the context.
func TestMarkStopPutsTheTripInContext(t *testing.T) {
	repo := newFakeRepo()
	ach := &fakeAchiever{}
	s := newTestService(repo, nil, nil).WithAchievements(ach)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 2, 1)
	tid := trip.ID.String()
	ctx := context.Background()
	held := func(what string) {
		t.Helper()
		if len(ach.trips) == 0 {
			t.Fatalf("%s: no evaluation saw a trip", what)
		}
		for _, id := range ach.trips {
			if id != trip.ID {
				t.Fatalf("%s: trip in context = %v, want %v", what, id, trip.ID)
			}
		}
		ach.trips = nil
	}

	if _, err := s.MarkStop(ctx, u, tid, trip.Days[0].Stops[0].ID.String(), StopDone, "UTC", nil); err != nil {
		t.Fatal(err)
	}
	held("MarkStop")

	if _, err := s.CompleteTripDay(ctx, u, tid, trip.Days[1].ID.String(), 1, "UTC"); err != nil {
		t.Fatal(err)
	}
	held("CompleteTripDay")

	repo.trips[trip.ID].state.Days[0].Stops[1].Status = StopSkipped
	if res, err := s.FinishDayIfDone(ctx, u, trip.ID, trip.Days[0].ID); err != nil || res.Points == 0 {
		t.Fatalf("FinishDayIfDone = %+v, %v; want it to pay", res, err)
	}
	held("FinishDayIfDone")
}

// A finish that stamps a day or the trip but pays nothing (here, a day
// ticked only from history) still judges achievements, once, on the trip:
// no award is there to judge them. A finish that pays is judged by its award
// alone, and one that stamps nothing judges nothing.
func TestAFinishThatPaysNothingJudgesAchievements(t *testing.T) {
	repo := newFakeRepo()
	ach := &fakeAchiever{}
	s := newTestService(repo, nil, nil).WithAchievements(ach)
	u := uuid.New()
	ctx := context.Background()
	fromHistory := func(trip *TripState) {
		for i := range repo.trips[trip.ID].state.Days[0].Stops {
			st := &repo.trips[trip.ID].state.Days[0].Stops[i]
			st.Status, st.Via = StopDone, ViaHistory
		}
	}

	trip := newTrip(repo, u, nil, 2)
	fromHistory(trip)
	res, err := s.CompleteTripDay(ctx, u, trip.ID.String(), trip.Days[0].ID.String(), 0, "UTC")
	if err != nil || res.Points != 0 || !res.DayFinished || !res.TripCompleted {
		t.Fatalf("CompleteTripDay = %+v, %v; want both stamped and nothing paid", res, err)
	}
	if ach.calls != 1 || !slices.Equal(ach.trips, []uuid.UUID{trip.ID}) {
		t.Fatalf("CompleteTripDay judged achievements %d times on %v; want once, on the trip", ach.calls, ach.trips)
	}
	if _, err := s.CompleteTripDay(ctx, u, trip.ID.String(), trip.Days[0].ID.String(), 0, "UTC"); err != nil {
		t.Fatal(err)
	}
	if ach.calls != 1 {
		t.Fatalf("a repeat that stamped nothing judged achievements (%d calls)", ach.calls)
	}

	ach.calls, ach.trips = 0, nil
	other := newTrip(repo, u, nil, 2)
	fromHistory(other)
	day, err := s.FinishDayIfDone(ctx, u, other.ID, other.Days[0].ID)
	if err != nil || day.Points != 0 || !day.DayFinished {
		t.Fatalf("FinishDayIfDone = %+v, %v; want the day stamped and nothing paid", day, err)
	}
	if ach.calls != 1 || !slices.Equal(ach.trips, []uuid.UUID{other.ID}) {
		t.Fatalf("FinishDayIfDone judged achievements %d times on %v; want once, on the trip", ach.calls, ach.trips)
	}

	ach.calls = 0
	paid := newTrip(repo, u, nil, 2, 1)
	res, err = s.CompleteTripDay(ctx, u, paid.ID.String(), paid.Days[0].ID.String(), 2, "UTC")
	if err != nil || res.Points == 0 || !res.DayFinished {
		t.Fatalf("legacy CompleteTripDay = %+v, %v; want the day paid", res, err)
	}
	if ach.calls != 1 {
		t.Fatalf("a paying finish judged achievements %d times; want once, by its award", ach.calls)
	}
}
