package gamification

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/travelhistory"
)

// fakeVisits is history as MarkStop sees it: one visit per stop, plus the
// visits the traveller already had some other way.
type fakeVisits struct {
	recorded []travelhistory.StopVisit
	removed  []uuid.UUID
	byStop   map[uuid.UUID]bool
	already  map[string]bool // poi ids visited some other way
	err      error
}

func newFakeVisits() *fakeVisits {
	return &fakeVisits{byStop: map[uuid.UUID]bool{}, already: map[string]bool{}}
}

func (f *fakeVisits) Record(_ context.Context, _ uuid.UUID, v travelhistory.StopVisit) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	f.recorded = append(f.recorded, v)
	if !f.already[v.Visit.POIID] {
		f.byStop[v.StopID] = true
	}
	return true, nil
}

func (f *fakeVisits) Remove(_ context.Context, _, stopID uuid.UUID) error {
	if f.err != nil {
		return f.err
	}
	f.removed = append(f.removed, stopID)
	delete(f.byStop, stopID)
	return nil
}

var pantheon = Place{Found: true, Name: "Pantheon", HasLocation: true, Lat: 41.8986, Lon: 12.4769}

// visitTrip gives u a one-day trip in Rome whose first stop is the Pantheon.
func visitTrip(repo *fakeRepo, u uuid.UUID, stops int) (*TripState, *StopState) {
	rome := uuid.New()
	repo.places["pantheon"] = pantheon
	trip := newTrip(repo, u, &rome, stops)
	stop := &repo.trips[trip.ID].state.Days[0].Stops[0]
	stop.POIID, stop.Name = "pantheon", "Pantheon"
	return trip, stop
}

func TestMarkStopDoneRecordsTheVisit(t *testing.T) {
	fresh := func(lat, lon float64) *Fix {
		return &Fix{Latitude: lat, Longitude: lon, AccuracyM: 20, ObservedAt: noon.Add(-time.Minute)}
	}
	pin := func(lat, lon float64) func(*StopState) {
		return func(s *StopState) { s.Lat, s.Lon = &lat, &lon }
	}
	tests := []struct {
		name string
		stop func(*StopState)
		fix  *Fix
		// want is nil when nothing must be recorded.
		wantSource       travelhistory.Source
		wantLat, wantLon float64
		wantNone         bool
	}{
		{name: "no device fix: taken from the trip", wantSource: travelhistory.SourceTrip, wantLat: 41.8986, wantLon: 12.4769},
		{name: "a fresh fix at the place: made on the spot", fix: fresh(41.8987, 12.4770), wantSource: travelhistory.SourceVisitEvent, wantLat: 41.8986, wantLon: 12.4769},
		{name: "a fresh fix across town", fix: fresh(41.9029, 12.4534), wantSource: travelhistory.SourceTrip, wantLat: 41.8986, wantLon: 12.4769},
		{
			name:       "an old fix at the place",
			fix:        &Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 20, ObservedAt: noon.Add(-MaxVisitFixAge - time.Minute)},
			wantSource: travelhistory.SourceTrip, wantLat: 41.8986, wantLon: 12.4769,
		},
		{
			name:       "a vague fix at the place",
			fix:        &Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: MaxVisitAccuracyM + 1, ObservedAt: noon},
			wantSource: travelhistory.SourceTrip, wantLat: 41.8986, wantLon: 12.4769,
		},
		{
			name:       "a fix with no time",
			fix:        &Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 20},
			wantSource: travelhistory.SourceTrip, wantLat: 41.8986, wantLon: 12.4769,
		},
		{
			name: "the stop's own pin wins over the place's location",
			stop: pin(41.9000, 12.4800), fix: fresh(41.9000, 12.4800),
			wantSource: travelhistory.SourceVisitEvent, wantLat: 41.9000, wantLon: 12.4800,
		},
		{
			name:       "a place the server does not know, with a pin",
			stop:       func(s *StopState) { s.POIID = "unknown"; pin(41.9000, 12.4800)(s) },
			wantSource: travelhistory.SourceTrip, wantLat: 41.9000, wantLon: 12.4800,
		},
		{name: "a stop with no place behind it", stop: func(s *StopState) { s.POIID = "" }, fix: fresh(41.8986, 12.4769), wantNone: true},
		{
			name:     "a pinned stop with no place behind it",
			stop:     func(s *StopState) { s.POIID = ""; pin(41.9000, 12.4800)(s) },
			wantNone: true,
		},
		{name: "a place with nowhere to put it", stop: func(s *StopState) { s.POIID = "unknown" }, wantNone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newFakeRepo()
			visits := newFakeVisits()
			s := newTestService(repo, nil, nil).WithStopVisits(visits)
			u := uuid.New()
			trip, stop := visitTrip(repo, u, 2)
			if tt.stop != nil {
				tt.stop(stop)
			}
			res, err := s.MarkStop(context.Background(), u, trip.ID.String(), stop.ID.String(), StopDone, "UTC", tt.fix)
			if err != nil {
				t.Fatalf("the mark failed: %v", err)
			}
			if res.Status != StopDone || res.Points < Rules[KindStopDone].Points {
				t.Fatalf("mark = %+v; the stop is done and paid whatever the visit did", res)
			}
			if tt.wantNone {
				if len(visits.recorded) != 0 || res.VisitRecorded {
					t.Fatalf("recorded %d visits, visit_recorded = %v; want none", len(visits.recorded), res.VisitRecorded)
				}
				return
			}
			if len(visits.recorded) != 1 || !res.VisitRecorded {
				t.Fatalf("recorded %d visits, visit_recorded = %v; want one", len(visits.recorded), res.VisitRecorded)
			}
			got := visits.recorded[0]
			if got.StopID != stop.ID || got.Visit.POIID != stop.POIID || got.Visit.POIName != "Pantheon" {
				t.Errorf("visit = %+v; want it filed under the stop and its place", got)
			}
			if got.Visit.TripID == nil || *got.Visit.TripID != trip.ID {
				t.Errorf("trip = %v, want %v", got.Visit.TripID, trip.ID)
			}
			if got.Visit.Source != tt.wantSource {
				t.Errorf("source = %q, want %q", got.Visit.Source, tt.wantSource)
			}
			if got.Visit.Latitude != tt.wantLat || got.Visit.Longitude != tt.wantLon {
				t.Errorf("position = %v,%v, want %v,%v", got.Visit.Latitude, got.Visit.Longitude, tt.wantLat, tt.wantLon)
			}
			// The time is the fix's own when it has one (TestMarkStopVisitTime).
			if want := visitTime(tt.fix, noon, tt.wantLat, tt.wantLon); !got.Visit.VisitedAt.Equal(want) {
				t.Errorf("visited at %v, want %v", got.Visit.VisitedAt, want)
			}
			if !got.DayStart.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) || !got.DayEnd.Equal(time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)) {
				t.Errorf("local day = %v to %v, want 1 October in UTC", got.DayStart, got.DayEnd)
			}
		})
	}
}

// The stop's own award is the only payment: a done stop with a fix on the
// spot must not also be scored as a place visited on the spot.
func TestMarkStopVisitPaysNothingOfItsOwn(t *testing.T) {
	onTheSpot := &Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 10, ObservedAt: noon}
	for _, fix := range []*Fix{nil, onTheSpot} {
		repo := newFakeRepo()
		s := newTestService(repo, nil, nil).WithStopVisits(newFakeVisits())
		u := uuid.New()
		trip, stop := visitTrip(repo, u, 2)
		res, err := s.MarkStop(context.Background(), u, trip.ID.String(), stop.ID.String(), StopDone, "UTC", fix)
		if err != nil {
			t.Fatal(err)
		}
		// The stop, and the first city it is in. No neighborhood: none is wired.
		if want := Rules[KindStopDone].Points + Rules[KindNewCity].Points; res.Points != want {
			t.Fatalf("fix %v: paid %d, want %d", fix != nil, res.Points, want)
		}
		for _, e := range repo.events {
			if e.Kind == KindPlaceVisited {
				t.Fatalf("fix %v: the visit was scored as one made on the spot: %+v", fix != nil, e)
			}
		}
	}
}

func TestMarkStopVisitIsIdempotentAndUndone(t *testing.T) {
	repo := newFakeRepo()
	visits := newFakeVisits()
	s := newTestService(repo, nil, nil).WithStopVisits(visits)
	u := uuid.New()
	trip, stop := visitTrip(repo, u, 2)
	tid, sid := trip.ID.String(), stop.ID.String()
	ctx := context.Background()

	steps := []struct {
		status       StopStatus
		wantRecorded bool
		wantHeld     bool // history holds a visit filed under the stop afterwards
	}{
		{StopDone, true, true},
		{StopDone, true, true},
		{StopOpen, false, false},
		{StopDone, true, true},
		{StopSkipped, false, false},
		{StopOpen, false, false},
	}
	paid := 0
	for i, st := range steps {
		res, err := s.MarkStop(ctx, u, tid, sid, st.status, "UTC", nil)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		paid += res.Points
		if res.VisitRecorded != st.wantRecorded {
			t.Errorf("step %d (%d): visit_recorded = %v, want %v", i, st.status, res.VisitRecorded, st.wantRecorded)
		}
		if visits.byStop[stop.ID] != st.wantHeld {
			t.Errorf("step %d (%d): visit held = %v, want %v", i, st.status, visits.byStop[stop.ID], st.wantHeld)
		}
	}
	if want := Rules[KindStopDone].Points + Rules[KindNewCity].Points; paid != want {
		t.Fatalf("paid %d over done, done, open, done, skipped, open; want %d, once", paid, want)
	}
}

// An older app records the visit itself before marking the stop. History
// holds it, so the mark says so, and reopening the stop leaves it alone.
func TestMarkStopReportsAVisitRecordedAnotherWay(t *testing.T) {
	repo := newFakeRepo()
	visits := newFakeVisits()
	visits.already["pantheon"] = true
	s := newTestService(repo, nil, nil).WithStopVisits(visits)
	u := uuid.New()
	trip, stop := visitTrip(repo, u, 2)
	res, err := s.MarkStop(context.Background(), u, trip.ID.String(), stop.ID.String(), StopDone, "UTC", nil)
	if err != nil || !res.VisitRecorded {
		t.Fatalf("mark = %+v, %v; want visit_recorded for a visit history already holds", res, err)
	}
}

// History is not points: with points switched off the visit is still
// recorded, and still taken back.
func TestMarkStopRecordsTheVisitWithPointsOff(t *testing.T) {
	repo := newFakeRepo()
	visits := newFakeVisits()
	s := NewService(repo, nil, nil, nil, false).WithStopVisits(visits)
	s.now = func() time.Time { return noon }
	u := uuid.New()
	trip, stop := visitTrip(repo, u, 2)
	ctx := context.Background()

	res, err := s.MarkStop(ctx, u, trip.ID.String(), stop.ID.String(), StopDone, "UTC", nil)
	if err != nil || res.Points != 0 || !res.VisitRecorded || len(visits.recorded) != 1 {
		t.Fatalf("done with points off = %+v, %v, %d visits; want the visit and no points", res, err, len(visits.recorded))
	}
	res, err = s.MarkStop(ctx, u, trip.ID.String(), stop.ID.String(), StopOpen, "UTC", nil)
	if err != nil || res.VisitRecorded || len(visits.removed) != 1 {
		t.Fatalf("open with points off = %+v, %v, %d removals", res, err, len(visits.removed))
	}
}

// A visit that cannot be written must not fail the mark.
func TestMarkStopSurvivesAVisitFailure(t *testing.T) {
	for _, status := range []StopStatus{StopDone, StopOpen, StopSkipped} {
		repo := newFakeRepo()
		visits := newFakeVisits()
		visits.err = errors.New("database is down")
		s := newTestService(repo, nil, nil).WithStopVisits(visits)
		u := uuid.New()
		trip, stop := visitTrip(repo, u, 2)
		res, err := s.MarkStop(context.Background(), u, trip.ID.String(), stop.ID.String(), status, "UTC", nil)
		if err != nil {
			t.Fatalf("status %d: the mark failed with the visit: %v", status, err)
		}
		if res.Status != status || res.VisitRecorded {
			t.Fatalf("status %d: mark = %+v; want the mark made and no visit claimed", status, res)
		}
		if status == StopDone && res.Points == 0 {
			t.Fatalf("the stop was not paid because its visit failed")
		}
	}
}

// Without the port MarkStop is what it was.
func TestMarkStopWithoutStopVisits(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, nil, nil)
	u := uuid.New()
	trip, stop := visitTrip(repo, u, 2)
	res, err := s.MarkStop(context.Background(), u, trip.ID.String(), stop.ID.String(), StopDone, "UTC", nil)
	if err != nil || res.VisitRecorded || res.Points == 0 {
		t.Fatalf("mark = %+v, %v", res, err)
	}
}

func TestVisitCity(t *testing.T) {
	dayCity, tripCity, placeCity := uuid.New(), uuid.New(), uuid.New()
	tests := []struct {
		name     string
		day      DayState
		trip     TripState
		place    Place
		wantID   *uuid.UUID
		wantName string
	}{
		{
			name: "the day's city", day: DayState{CityID: &dayCity, CityName: "Sintra"},
			trip: TripState{CityID: &tripCity, CityName: "Lisbon"}, wantID: &dayCity, wantName: "Sintra",
		},
		{
			name: "a day named for a city the server does not know keeps its name",
			day:  DayState{CityName: "Sintra"}, trip: TripState{CityID: &tripCity, CityName: "Lisbon"}, wantName: "Sintra",
		},
		{
			name: "under the name the trip stores for the day, not the city row's",
			day:  DayState{CityID: &dayCity, CityName: "Sintra", TypedCity: "Sintra, Portugal"},
			trip: TripState{CityID: &tripCity, CityName: "Lisbon"}, wantID: &dayCity, wantName: "Sintra, Portugal",
		},
		{name: "else the trip's", trip: TripState{CityID: &tripCity, CityName: "Lisbon"}, wantID: &tripCity, wantName: "Lisbon"},
		{
			name: "under the name the trip stores",
			trip: TripState{CityID: &tripCity, CityName: "Lisbon", TypedCity: "Lisboa"}, wantID: &tripCity, wantName: "Lisboa",
		},
		{name: "else the place's", place: Place{CityID: &placeCity, CityName: "Porto"}, wantID: &placeCity, wantName: "Porto"},
		{name: "none known"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, name := visitCity(&tt.trip, &tt.day, tt.place)
			if name != tt.wantName || (id == nil) != (tt.wantID == nil) || (id != nil && *id != *tt.wantID) {
				t.Fatalf("city = %v %q, want %v %q", id, name, tt.wantID, tt.wantName)
			}
		})
	}
}

// The visit is dated by the fix's own time when the phone sent one that can
// be believed: not in the future, and at most a week old.
func TestMarkStopVisitTime(t *testing.T) {
	at := func(d time.Duration) *Fix {
		return &Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 20, ObservedAt: noon.Add(d)}
	}
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	far := func(d time.Duration) *Fix {
		return &Fix{Latitude: 41.9029, Longitude: 12.4534, AccuracyM: 20, ObservedAt: noon.Add(d)}
	}
	tests := []struct {
		name       string
		fix        *Fix
		want       time.Time
		wantSource travelhistory.Source
	}{
		{"no fix: now", nil, noon, travelhistory.SourceTrip},
		{"a fix a minute old: then, and on the spot", at(-time.Minute), noon.Add(-time.Minute), travelhistory.SourceVisitEvent},
		{"a fix from last night: then", at(-16 * time.Hour), noon.Add(-16 * time.Hour), travelhistory.SourceTrip},
		{"a fix exactly a week old: then", at(-MaxLateTick), noon.Add(-MaxLateTick), travelhistory.SourceTrip},
		{"a fix over a week old: now", at(-MaxLateTick - time.Second), noon, travelhistory.SourceTrip},
		{"a fix from the future: now", at(time.Second), noon, travelhistory.SourceVisitEvent},
		{"a fix with no time: now", &Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 20}, noon, travelhistory.SourceTrip},
		// An absent timestamp reaches here as the Unix epoch, not the zero time.
		{"a fix dated 1970: now", &Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 20, ObservedAt: time.Unix(0, 0).UTC()}, noon, travelhistory.SourceTrip},
		// A cached position from somewhere else says nothing of when the
		// traveller was at the stop.
		{"last night's fix from across town: now", far(-16 * time.Hour), noon, travelhistory.SourceTrip},
		{"a minute-old fix from across town: now", far(-time.Minute), noon, travelhistory.SourceTrip},
		{
			"last night's fix at the stop, too vague to place: now",
			&Fix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: MaxVisitAccuracyM + 1, ObservedAt: noon.Add(-16 * time.Hour)},
			noon, travelhistory.SourceTrip,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newFakeRepo()
			visits := newFakeVisits()
			s := newTestService(repo, nil, nil).WithStopVisits(visits)
			u := uuid.New()
			trip, stop := visitTrip(repo, u, 2)
			if _, err := s.MarkStop(context.Background(), u, trip.ID.String(), stop.ID.String(), StopDone, "UTC", tt.fix); err != nil {
				t.Fatal(err)
			}
			if len(visits.recorded) != 1 {
				t.Fatalf("%d visits recorded, want 1", len(visits.recorded))
			}
			got := visits.recorded[0]
			if !got.Visit.VisitedAt.Equal(tt.want) {
				t.Errorf("visited at %v, want %v", got.Visit.VisitedAt, tt.want)
			}
			if !got.DayStart.Equal(day(tt.want)) || !got.DayEnd.Equal(day(tt.want).AddDate(0, 0, 1)) {
				t.Errorf("day = %v to %v, want the day of %v", got.DayStart, got.DayEnd, tt.want)
			}
			if got.Visit.Source != tt.wantSource {
				t.Errorf("source = %q, want %q", got.Visit.Source, tt.wantSource)
			}
		})
	}
}

func TestWalkTime(t *testing.T) {
	const lat, lon = 41.8986, 12.4769
	at := func(d time.Duration) *time.Time { v := noon.Add(d); return &v }
	here := func(d time.Duration) *Fix {
		return &Fix{Latitude: lat, Longitude: lon, AccuracyM: 20, ObservedAt: noon.Add(d)}
	}
	away := func(d time.Duration) *Fix {
		return &Fix{Latitude: 41.9029, Longitude: 12.4534, AccuracyM: 20, ObservedAt: noon.Add(d)}
	}
	zero := time.Time{}
	tests := []struct {
		name     string
		fix      *Fix
		markedAt *time.Time
		located  bool
		want     time.Time
	}{
		{"no fix, no marked_at", nil, nil, true, noon},
		{"marked a day ago", nil, at(-26 * time.Hour), true, noon.Add(-26 * time.Hour)},
		{"marked in the future", nil, at(time.Minute), true, noon},
		{"marked too long ago", nil, at(-8 * 24 * time.Hour), true, noon},
		{"marked at the zero time", nil, &zero, true, noon},
		{"a fix at the stop beats marked_at", here(-3 * time.Hour), at(-26 * time.Hour), true, noon.Add(-3 * time.Hour)},
		{"a fix across town does not", away(-3 * time.Hour), at(-26 * time.Hour), true, noon.Add(-26 * time.Hour)},
		{"a stop with no position ignores the fix", here(-3 * time.Hour), at(-26 * time.Hour), false, noon.Add(-26 * time.Hour)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := walkTime(tt.fix, tt.markedAt, noon, lat, lon, tt.located); !got.Equal(tt.want) {
				t.Fatalf("walkTime = %v, want %v", got, tt.want)
			}
		})
	}
}
