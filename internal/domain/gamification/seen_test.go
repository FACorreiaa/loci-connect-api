package gamification

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// seeAll says every stop of trip was visited before, outside it.
func seeAll(repo *fakeRepo, trip *TripState) []uuid.UUID {
	var out []uuid.UUID
	for _, d := range trip.Days {
		for _, st := range d.Stops {
			repo.seen[trip.ID] = append(repo.seen[trip.ID], SeenStop{StopID: st.ID, VisitedAt: noon.AddDate(0, -3, 0)})
			out = append(out, st.ID)
		}
	}
	return out
}

func strs(us []uuid.UUID) []string {
	out := make([]string, 0, len(us))
	for _, u := range us {
		out = append(out, u.String())
	}
	return out
}

// A call that marks stops judges achievements once, on the trip; a call that
// marks nothing judges nothing. Nothing is paid for a trip ticked from history.
func TestMarkSeenStopsJudgesAchievementsOnce(t *testing.T) {
	repo := newFakeRepo()
	ach := &fakeAchiever{}
	s := newTestService(repo, nil, nil).WithAchievements(ach)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 2)
	stops := seeAll(repo, trip)
	ctx := context.Background()

	res, err := s.MarkSeenStops(ctx, u, trip.ID.String(), strs(stops), "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Marked, stops) || res.DaysFinished != 1 || !res.TripFinished || !res.EveryStop {
		t.Fatalf("result = %+v; want both stops, the day, the trip and every stop", res)
	}
	if ach.calls != 1 || !slices.Equal(ach.trips, []uuid.UUID{trip.ID}) {
		t.Fatalf("achievements judged %d times on %v; want once, on the trip", ach.calls, ach.trips)
	}
	if len(repo.events) != 0 {
		t.Fatalf("ledger = %+v; a history tick pays nothing", repo.events)
	}

	res, err = s.MarkSeenStops(ctx, u, trip.ID.String(), strs(stops), "UTC")
	if err != nil || len(res.Marked) != 0 || res.DaysFinished != 0 || res.TripFinished || res.EveryStop {
		t.Fatalf("second call = %+v, %v; want nothing", res, err)
	}
	if ach.calls != 1 {
		t.Fatalf("a call that marked nothing judged achievements (%d calls)", ach.calls)
	}
}

// A history tick that finishes a day with a walked stop on it pays the day,
// and that award judges achievements; the call does not judge them again.
func TestMarkSeenStopsOnAMixedDayJudgesAchievementsOnce(t *testing.T) {
	repo := newFakeRepo()
	ach := &fakeAchiever{}
	s := newTestService(repo, nil, nil).WithAchievements(ach)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 2, 1)
	ctx := context.Background()
	walked, seen := trip.Days[0].Stops[0].ID, trip.Days[0].Stops[1].ID
	if _, err := s.MarkStop(ctx, u, trip.ID.String(), walked.String(), StopDone, "UTC", nil); err != nil {
		t.Fatal(err)
	}
	repo.seen[trip.ID] = []SeenStop{{StopID: seen, VisitedAt: noon.AddDate(0, -3, 0)}}
	ach.calls = 0

	res, err := s.MarkSeenStops(ctx, u, trip.ID.String(), []string{seen.String()}, "UTC")
	if err != nil || res.DaysFinished != 1 || res.TripFinished {
		t.Fatalf("result = %+v, %v; want day one finished and the trip open", res, err)
	}
	if keys := refKeys(repo.events); !strings.Contains(keys, "tripday:"+trip.Days[0].ID.String()) {
		t.Fatalf("ledger = %s; want day one paid, a stop on it was walked", keys)
	}
	if ach.calls != 1 {
		t.Fatalf("achievements judged %d times; want once, by the day's award", ach.calls)
	}
}
