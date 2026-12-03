//go:build integration

package gamification

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/travelhistory"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// tasteLog is the taste profile's view of visits: what was recorded and what
// was taken back, by visit id.
type tasteLog struct {
	mu        sync.Mutex
	recorded  []string
	forgotten []string
	kicks     int
}

func (l *tasteLog) Record(_ context.Context, _ uuid.UUID, event string, opts preference.RecordOpts) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if event == preference.EventVisited {
		id, _ := opts.Metadata["visit_id"].(string)
		l.recorded = append(l.recorded, id)
	}
}

func (l *tasteLog) Replace(context.Context, uuid.UUID, string, string, string, preference.RecordOpts) {
}

func (l *tasteLog) Forget(_ context.Context, _ uuid.UUID, key, value string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if key == "visit_id" {
		l.forgotten = append(l.forgotten, value)
	}
}

func (l *tasteLog) Kick(uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kicks++
}

// live is one traveller, a real points service and a real travel history on
// the test database: MarkStop end to end.
type live struct {
	t       *testing.T
	pool    *pgxpool.Pool
	svc     *Service
	history travelhistory.Repository
	taste   *tasteLog
	user    uuid.UUID
	city    uuid.UUID
	trip    uuid.UUID
	day     uuid.UUID
	now     time.Time
}

// newLive gives a traveller a one-day trip to a seeded city. The clock is
// l.now, noon UTC on 1 October 2026 until a test moves it.
func newLive(t *testing.T, enabled bool) *live {
	t.Helper()
	pool, _ := testsupport.StartPostgres(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	l := &live{t: t, pool: pool, taste: &tasteLog{}, now: noon}
	l.history = travelhistory.NewRepository(pool, log)
	l.svc = NewService(NewRepository(pool), nil, nil, log, enabled).
		WithStopVisits(travelhistory.NewStopVisits(l.history, log).WithTaste(l.taste, l.taste))
	l.svc.now = func() time.Time { return l.now }
	l.user = seedUser(t, pool)
	l.city = seedCity(t, pool, "Porto "+uuid.NewString()[:8])
	l.trip, l.day = l.newTrip(&l.city, "", "")
	return l
}

// newTrip adds a one-day trip. tripCity and dayCity are the names stored on
// the trip and on its day; cityID is the trip's city row.
func (l *live) newTrip(cityID *uuid.UUID, tripCity, dayCity string) (trip, day uuid.UUID) {
	l.t.Helper()
	ctx := context.Background()
	if err := l.pool.QueryRow(ctx, `
		INSERT INTO trips (user_id, city_id, city_name, title) VALUES ($1, $2, $3, 'On foot') RETURNING id`,
		l.user, cityID, tripCity).Scan(&trip); err != nil {
		l.t.Fatal(err)
	}
	if err := l.pool.QueryRow(ctx, `
		INSERT INTO trip_days (trip_id, day_number, city_name) VALUES ($1, 1, $2) RETURNING id`,
		trip, dayCity).Scan(&day); err != nil {
		l.t.Fatal(err)
	}
	return trip, day
}

// stop adds a stop to the trip's day. pin is nil for a stop placed by its POI.
func (l *live) stop(day uuid.UUID, name, poiID string, pin *[2]float64) uuid.UUID {
	l.t.Helper()
	var (
		id       uuid.UUID
		lat, lon *float64
	)
	if pin != nil {
		lat, lon = &pin[0], &pin[1]
	}
	if err := l.pool.QueryRow(context.Background(), `
		INSERT INTO trip_stops (day_id, name, poi_id, lat, lon, order_index)
		VALUES ($1, $2, $3, $4, $5, (SELECT COUNT(*) FROM trip_stops WHERE day_id = $1)) RETURNING id`,
		day, name, poiID, lat, lon).Scan(&id); err != nil {
		l.t.Fatal(err)
	}
	return id
}

func (l *live) mark(trip, stop uuid.UUID, status StopStatus, tz string, fix *Fix) StopResult {
	l.t.Helper()
	res, err := l.svc.MarkStop(context.Background(), l.user, trip.String(), stop.String(), status, tz, fix)
	if err != nil {
		l.t.Fatalf("mark stop %d: %v", status, err)
	}
	return res
}

func (l *live) count(sql string, args ...any) int {
	l.t.Helper()
	var n int
	if err := l.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		l.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// visits is how many visits the traveller has to the place.
func (l *live) visits(poiID string) int {
	return l.count(`SELECT COUNT(*) FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2`, l.user, poiID)
}

// linked is how many visits are filed under the stop.
func (l *live) linked(stop uuid.UUID) int {
	return l.count(`SELECT COUNT(*) FROM user_visited_pois WHERE user_id = $1 AND trip_stop_id = $2`, l.user, stop)
}

// stopPayments is how many times the traveller was paid for walking a stop.
func (l *live) stopPayments() int {
	return l.count(`SELECT COUNT(*) FROM points_events WHERE user_id = $1 AND kind = $2`, l.user, int(KindStopDone))
}

func (l *live) cityCount(name string) int {
	return l.count(`SELECT COALESCE(SUM(visit_count), 0) FROM user_visited_cities WHERE user_id = $1 AND city_name = $2`, l.user, name)
}

func (l *live) cityName() string {
	l.t.Helper()
	var name string
	if err := l.pool.QueryRow(context.Background(), `SELECT name FROM cities WHERE id = $1`, l.city).Scan(&name); err != nil {
		l.t.Fatal(err)
	}
	return name
}

func TestMarkStopDoneRecordsALinkedVisit(t *testing.T) {
	l := newLive(t, true)
	ctx := context.Background()
	poi := seedPOI(t, l.pool, l.city, "Mercado do Bolhão", 41.1496, -8.6070)
	stop := l.stop(l.day, "Bolhão", poi, nil)

	res := l.mark(l.trip, stop, StopDone, "UTC", nil)
	if !res.VisitRecorded {
		t.Fatal("visit_recorded = false for a stop with a place")
	}
	var (
		source, cityName, poiName string
		tripID, stopID            *uuid.UUID
		lat, lon                  float64
		at                        time.Time
	)
	if err := l.pool.QueryRow(ctx, `
		SELECT source, city_name, poi_name, trip_id, trip_stop_id, latitude, longitude, visited_at
		FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2`, l.user, poi).
		Scan(&source, &cityName, &poiName, &tripID, &stopID, &lat, &lon, &at); err != nil {
		t.Fatalf("read the visit: %v", err)
	}
	if source != "trip" {
		t.Errorf("source = %q, want trip with no device fix", source)
	}
	if cityName != l.cityName() || poiName != "Bolhão" {
		t.Errorf("visit to %q in %q, want Bolhão in %q", poiName, cityName, l.cityName())
	}
	if tripID == nil || *tripID != l.trip || stopID == nil || *stopID != stop {
		t.Errorf("trip %v stop %v, want %v and %v", tripID, stopID, l.trip, stop)
	}
	if lat != 41.1496 || lon != -8.6070 || !at.Equal(noon) {
		t.Errorf("at %v,%v on %v; want the place's position, now", lat, lon, at)
	}

	// The city roll-up, as RecordVisit keeps it.
	var (
		count   int
		country string
		cityID  *uuid.UUID
	)
	if err := l.pool.QueryRow(ctx, `
		SELECT visit_count, country, city_id FROM user_visited_cities WHERE user_id = $1`, l.user).
		Scan(&count, &country, &cityID); err != nil {
		t.Fatalf("read the city: %v", err)
	}
	if count != 1 || cityID == nil || *cityID != l.city || country == "" {
		t.Errorf("city = count %d, id %v, country %q; want one visit to the trip's city, with its country", count, cityID, country)
	}

	// The taste signal, as RecordVisit leaves one.
	var visitID string
	if err := l.pool.QueryRow(ctx, `SELECT id::text FROM user_visited_pois WHERE trip_stop_id = $1`, stop).Scan(&visitID); err != nil {
		t.Fatal(err)
	}
	if len(l.taste.recorded) != 1 || l.taste.recorded[0] != visitID || l.taste.kicks != 1 {
		t.Errorf("taste = %v, %d kicks; want one signal for visit %s", l.taste.recorded, l.taste.kicks, visitID)
	}

	// One payment, and it is the stop's: nothing for a place visited on the spot.
	if l.stopPayments() != 1 {
		t.Errorf("stop payments = %d, want 1", l.stopPayments())
	}
	if n := l.count(`SELECT COUNT(*) FROM points_events WHERE user_id = $1 AND kind = $2`, l.user, int(KindPlaceVisited)); n != 0 {
		t.Errorf("%d place-visited awards; the stop's award is the only payment", n)
	}
}

func TestMarkStopVisitSource(t *testing.T) {
	near := &Fix{Latitude: 41.1497, Longitude: -8.6071, AccuracyM: 15}
	far := &Fix{Latitude: 41.1579, Longitude: -8.6291, AccuracyM: 15}
	tests := []struct {
		name string
		fix  *Fix
		age  time.Duration
		want string
	}{
		{"no fix", nil, 0, "trip"},
		{"recent and close", near, time.Minute, "visit_event"},
		{"recent and far", far, time.Minute, "trip"},
		{"close but old", near, MaxVisitFixAge + time.Minute, "trip"},
	}
	l := newLive(t, true)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			poi := seedPOI(t, l.pool, l.city, "Bolhão "+tt.name, 41.1496, -8.6070)
			stop := l.stop(l.day, "Bolhão", poi, nil)
			fix := tt.fix
			if fix != nil {
				f := *fix
				f.ObservedAt = l.now.Add(-tt.age)
				fix = &f
			}
			if res := l.mark(l.trip, stop, StopDone, "UTC", fix); !res.VisitRecorded {
				t.Fatal("visit_recorded = false")
			}
			var source string
			if err := l.pool.QueryRow(context.Background(),
				`SELECT source FROM user_visited_pois WHERE trip_stop_id = $1`, stop).Scan(&source); err != nil {
				t.Fatal(err)
			}
			if source != tt.want {
				t.Fatalf("source = %q, want %q", source, tt.want)
			}
		})
	}
	if n := l.count(`SELECT COUNT(*) FROM points_events WHERE user_id = $1 AND kind = $2`, l.user, int(KindPlaceVisited)); n != 0 {
		t.Errorf("%d place-visited awards across four stops; a stop's visit is never scored on the spot", n)
	}
}

// Marking done twice, or done, open, done, ends with one visit and one
// payment; reopening or skipping takes the visit back.
func TestMarkStopVisitIsIdempotent(t *testing.T) {
	l := newLive(t, true)
	poi := seedPOI(t, l.pool, l.city, "Livraria Lello", 41.1469, -8.6148)
	stop := l.stop(l.day, "Lello", poi, nil)
	l.stop(l.day, "Another stop", "", nil) // so the day is not finished by one mark

	steps := []struct {
		name         string
		status       StopStatus
		wantRecorded bool
		wantVisits   int
	}{
		{"done", StopDone, true, 1},
		{"done again", StopDone, true, 1},
		{"open", StopOpen, false, 0},
		{"open again", StopOpen, false, 0},
		{"done after open", StopDone, true, 1},
		{"skipped after done", StopSkipped, false, 0},
		{"done after skipped", StopDone, true, 1},
	}
	for _, st := range steps {
		res := l.mark(l.trip, stop, st.status, "UTC", nil)
		if res.VisitRecorded != st.wantRecorded {
			t.Errorf("%s: visit_recorded = %v, want %v", st.name, res.VisitRecorded, st.wantRecorded)
		}
		if got := l.visits(poi); got != st.wantVisits || l.linked(stop) != st.wantVisits {
			t.Errorf("%s: %d visits to the place, %d filed under the stop; want %d", st.name, got, l.linked(stop), st.wantVisits)
		}
		if n := l.stopPayments(); n != 1 {
			t.Errorf("%s: paid for the stop %d times, want once", st.name, n)
		}
	}
	// Every visit taken back took its taste signal with it.
	if len(l.taste.recorded) != 3 || len(l.taste.forgotten) != 2 {
		t.Fatalf("taste: %d recorded, %d forgotten; want 3 and 2", len(l.taste.recorded), len(l.taste.forgotten))
	}
	for i, id := range l.taste.forgotten {
		if id != l.taste.recorded[i] {
			t.Errorf("forgot visit %s, want %s", id, l.taste.recorded[i])
		}
	}
	// Each reopening took its visit's count back, so the city shows the one
	// visit that stands.
	if got := l.cityCount(l.cityName()); got != 1 {
		t.Errorf("city visit_count = %d after ticking three times and reopening twice, want 1", got)
	}
	// And a mis-tap undone leaves no city behind.
	l.mark(l.trip, stop, StopOpen, "UTC", nil)
	if n := l.count(`SELECT COUNT(*) FROM user_visited_cities WHERE user_id = $1`, l.user); n != 0 {
		t.Errorf("%d cities left on the globe after the only check-off was undone", n)
	}
}

// Reopening a stop is a correction to the day. It does not say the traveller
// has no opinion of the place, so their ranking of it stays, even though the
// visit taken back was their only one.
func TestMarkStopOpenKeepsTheRanking(t *testing.T) {
	l := newLive(t, true)
	poi := seedPOI(t, l.pool, l.city, "Torre dos Clérigos", 41.1458, -8.6139)
	stop := l.stop(l.day, "Clérigos", poi, nil)
	l.mark(l.trip, stop, StopDone, "UTC", nil)
	if _, err := l.pool.Exec(context.Background(), `
		INSERT INTO user_poi_rankings (user_id, poi_id, poi_name, city_key, city_name, verdict, position)
		VALUES ($1, $2, 'Clérigos', 'porto', 'Porto', 1, 0)`, l.user, poi); err != nil {
		t.Fatal(err)
	}
	l.mark(l.trip, stop, StopOpen, "UTC", nil)
	if l.visits(poi) != 0 {
		t.Fatal("the visit was not taken back")
	}
	if n := l.count(`SELECT COUNT(*) FROM user_poi_rankings WHERE user_id = $1 AND poi_id = $2`, l.user, poi); n != 1 {
		t.Fatalf("reopening the stop deleted the traveller's ranking of the place")
	}
}

// An older app sends RecordVisit itself. Marking the stop done the same day
// adds no second visit and still reports the visit; reopening the stop then
// leaves that visit, which the mark did not create, where it is.
func TestMarkStopAfterRecordVisit(t *testing.T) {
	l := newLive(t, true)
	ctx := context.Background()
	poi := seedPOI(t, l.pool, l.city, "Ribeira", 41.1407, -8.6130)
	stop := l.stop(l.day, "Ribeira", poi, nil)
	trip := l.trip

	if _, id, err := l.history.RecordVisit(ctx, l.user, travelhistory.VisitInput{
		CityID: &l.city, CityName: l.cityName(), Latitude: 41.1407, Longitude: -8.6130,
		POIID: poi, POIName: "Ribeira", TripID: &trip, Source: travelhistory.SourceVisitEvent,
		VisitedAt: l.now.Add(-2 * time.Hour),
	}); err != nil || id == nil {
		t.Fatalf("record visit = %v, %v", id, err)
	}
	before := l.cityCount(l.cityName())

	res := l.mark(l.trip, stop, StopDone, "UTC", nil)
	if !res.VisitRecorded {
		t.Error("visit_recorded = false, but history holds the visit")
	}
	if l.visits(poi) != 1 || l.linked(stop) != 0 {
		t.Fatalf("%d visits, %d filed under the stop; want the one the app recorded and no other", l.visits(poi), l.linked(stop))
	}
	if got := l.cityCount(l.cityName()); got != before {
		t.Errorf("city visit_count went from %d to %d for a visit that was already counted", before, got)
	}
	if len(l.taste.recorded) != 0 {
		t.Errorf("a second taste signal for the same visit: %v", l.taste.recorded)
	}
	if l.stopPayments() != 1 {
		t.Errorf("stop payments = %d, want 1", l.stopPayments())
	}

	if res := l.mark(l.trip, stop, StopOpen, "UTC", nil); res.VisitRecorded {
		t.Error("visit_recorded = true on reopening")
	}
	if l.visits(poi) != 1 {
		t.Fatal("reopening the stop deleted a visit the mark did not create")
	}
	if len(l.taste.forgotten) != 0 {
		t.Errorf("reopening forgot a taste signal it did not record: %v", l.taste.forgotten)
	}
	if res := l.mark(l.trip, stop, StopSkipped, "UTC", nil); res.VisitRecorded || l.visits(poi) != 1 {
		t.Fatal("skipping the stop touched the older visit")
	}
	if res := l.mark(l.trip, stop, StopDone, "UTC", nil); !res.VisitRecorded || l.visits(poi) != 1 {
		t.Fatalf("done again: visit_recorded = %v, %d visits; want true and 1", res.VisitRecorded, l.visits(poi))
	}
	if l.stopPayments() != 1 {
		t.Errorf("stop payments = %d after done, open, skipped, done; want 1", l.stopPayments())
	}
}

// "The same visit" is the same place, on the same trip, on the same day where
// the traveller is. Anything else is another visit, and the mark records its own.
func TestMarkStopSameVisitMeansSamePlaceTripAndLocalDay(t *testing.T) {
	// 11:30 UTC on 1 October is 00:30 on the 2nd in Auckland; an hour before
	// is 23:30 on the 1st there.
	at := time.Date(2026, 10, 1, 11, 30, 0, 0, time.UTC)
	tests := []struct {
		name      string
		tz        string
		earlier   time.Duration // how long before the mark the older visit was
		otherTrip bool
		wantAdded bool
	}{
		{name: "an hour ago, the same day in UTC", tz: "UTC", earlier: time.Hour},
		{name: "an hour ago, yesterday in Auckland", tz: "Pacific/Auckland", earlier: time.Hour, wantAdded: true},
		{name: "twenty minutes ago, today in Auckland", tz: "Pacific/Auckland", earlier: 20 * time.Minute},
		{name: "yesterday in UTC", tz: "UTC", earlier: 24 * time.Hour, wantAdded: true},
		{name: "the same day on another trip", tz: "UTC", earlier: time.Hour, otherTrip: true, wantAdded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newLive(t, true)
			l.now = at
			poi := seedPOI(t, l.pool, l.city, "Sé", 41.1429, -8.6113)
			stop := l.stop(l.day, "Sé", poi, nil)
			visitTrip := l.trip
			if tt.otherTrip {
				visitTrip, _ = l.newTrip(&l.city, "", "")
			}
			if _, id, err := l.history.RecordVisit(context.Background(), l.user, travelhistory.VisitInput{
				CityID: &l.city, CityName: l.cityName(), Latitude: 41.1429, Longitude: -8.6113,
				POIID: poi, TripID: &visitTrip, VisitedAt: at.Add(-tt.earlier),
			}); err != nil || id == nil {
				t.Fatalf("record visit = %v, %v", id, err)
			}
			res := l.mark(l.trip, stop, StopDone, tt.tz, nil)
			if !res.VisitRecorded {
				t.Error("visit_recorded = false")
			}
			want := 1
			if tt.wantAdded {
				want = 2
			}
			if got := l.visits(poi); got != want {
				t.Fatalf("%d visits, want %d", got, want)
			}
			if got := l.linked(stop); (got == 1) != tt.wantAdded {
				t.Fatalf("%d visits filed under the stop, want added = %v", got, tt.wantAdded)
			}
			// Reopening removes the mark's visit only.
			l.mark(l.trip, stop, StopOpen, tt.tz, nil)
			if got := l.visits(poi); got != 1 {
				t.Fatalf("%d visits after reopening, want the older one alone", got)
			}
		})
	}
}

// A stop with no place behind it, or with nowhere to put it on the map,
// records nothing. The mark still succeeds and still pays.
func TestMarkStopWithNothingToVisit(t *testing.T) {
	l := newLive(t, true)
	unplaced := uuid.NewString() // an id no place has
	tests := []struct {
		name         string
		poiID        string
		pin          *[2]float64
		wantRecorded bool
	}{
		{name: "no place", poiID: ""},
		{name: "no place, but a pin", poiID: "", pin: &[2]float64{41.1496, -8.6070}},
		{name: "a place the server has no position for", poiID: unplaced},
		{name: "an unknown place with a pin", poiID: uuid.NewString(), pin: &[2]float64{41.1496, -8.6070}, wantRecorded: true},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stop := l.stop(l.day, "Somewhere", tt.poiID, tt.pin)
			res := l.mark(l.trip, stop, StopDone, "UTC", &Fix{Latitude: 41.1496, Longitude: -8.6070, AccuracyM: 10, ObservedAt: l.now})
			if res.Status != StopDone {
				t.Fatalf("the mark did not take: %+v", res)
			}
			if res.VisitRecorded != tt.wantRecorded || (l.linked(stop) == 1) != tt.wantRecorded {
				t.Fatalf("visit_recorded = %v, %d visits filed; want recorded = %v", res.VisitRecorded, l.linked(stop), tt.wantRecorded)
			}
			if n := l.stopPayments(); n != i+1 {
				t.Fatalf("stop payments = %d, want %d: the stop is paid whatever its visit did", n, i+1)
			}
		})
	}
}

// History is not points. With points switched off the stop pays nothing and
// its visit is recorded all the same, and taken back all the same.
func TestMarkStopRecordsVisitsWithPointsOff(t *testing.T) {
	l := newLive(t, false)
	poi := seedPOI(t, l.pool, l.city, "Serralves", 41.1597, -8.6597)
	stop := l.stop(l.day, "Serralves", poi, nil)

	res := l.mark(l.trip, stop, StopDone, "UTC", nil)
	if res.Points != 0 || l.stopPayments() != 0 {
		t.Fatalf("points off paid %d", res.Points)
	}
	if !res.VisitRecorded || l.linked(stop) != 1 {
		t.Fatalf("visit_recorded = %v, %d visits; the visit must be recorded with points off", res.VisitRecorded, l.linked(stop))
	}
	if res := l.mark(l.trip, stop, StopOpen, "UTC", nil); res.VisitRecorded || l.linked(stop) != 0 {
		t.Fatal("reopening with points off left the visit")
	}
}

// The visit is filed under the trip day's city, else the trip's.
func TestMarkStopVisitCity(t *testing.T) {
	tests := []struct {
		name              string
		tripCity, dayCity string
		cityRow           bool // the trip names a city row, which has another name
		want              string
	}{
		{name: "the day's city", tripCity: "Lisbon", dayCity: "Sintra", want: "Sintra"},
		{name: "the trip's when the day has none", tripCity: "Lisbon", dayCity: "", want: "Lisbon"},
		// The name an app would send, and the one the recaps read from the trip.
		{name: "the trip's own spelling, not its city row's", tripCity: "Oporto", dayCity: "", cityRow: true, want: "Oporto"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newLive(t, true)
			// The names the trip stores are what is filed.
			suffix := " " + uuid.NewString()[:8]
			tripCity, dayCity, want := tt.tripCity+suffix, tt.dayCity, tt.want+suffix
			if dayCity != "" {
				dayCity += suffix
			}
			var cityID *uuid.UUID
			if tt.cityRow {
				cityID = &l.city
			}
			trip, day := l.newTrip(cityID, tripCity, dayCity)
			stop := l.stop(day, "Palace", uuid.NewString(), &[2]float64{38.7876, -9.3906})
			if res := l.mark(trip, stop, StopDone, "UTC", nil); !res.VisitRecorded {
				t.Fatal("visit_recorded = false")
			}
			var city string
			if err := l.pool.QueryRow(context.Background(),
				`SELECT city_name FROM user_visited_pois WHERE trip_stop_id = $1`, stop).Scan(&city); err != nil {
				t.Fatal(err)
			}
			if city != want {
				t.Fatalf("filed under %q, want %q", city, want)
			}
			if got := l.cityCount(want); got != 1 {
				t.Fatalf("city %q visit_count = %d, want 1", want, got)
			}
			if tt.cityRow {
				if n := l.count(`SELECT COUNT(*) FROM user_visited_cities WHERE user_id = $1 AND city_id = $2`, l.user, l.city); n != 1 {
					t.Fatalf("the visit's city is not tied to the trip's city row")
				}
			}
		})
	}
}

// A whole-trip save deletes and re-inserts the trip's stops under their ids.
// The visit must outlive that, and reopening the stop must still find it.
func TestStopVisitSurvivesTheStopBeingRewritten(t *testing.T) {
	l := newLive(t, true)
	ctx := context.Background()
	poi := seedPOI(t, l.pool, l.city, "Palácio da Bolsa", 41.1414, -8.6156)
	stop := l.stop(l.day, "Bolsa", poi, nil)
	l.mark(l.trip, stop, StopDone, "UTC", nil)

	// What SaveTrip does to a stop that survives an edit.
	if _, err := l.pool.Exec(ctx, `DELETE FROM trip_stops WHERE id = $1`, stop); err != nil {
		t.Fatal(err)
	}
	if l.linked(stop) != 1 {
		t.Fatal("deleting the stop row took the traveller's visit with it")
	}
	if _, err := l.pool.Exec(ctx, `
		INSERT INTO trip_stops (id, day_id, name, poi_id, order_index) VALUES ($1, $2, 'Bolsa', $3, 0)`,
		stop, l.day, poi); err != nil {
		t.Fatal(err)
	}
	if res := l.mark(l.trip, stop, StopDone, "UTC", nil); !res.VisitRecorded || l.visits(poi) != 1 {
		t.Fatalf("done after a save: visit_recorded = %v, %d visits; want true and 1", res.VisitRecorded, l.visits(poi))
	}
	l.mark(l.trip, stop, StopOpen, "UTC", nil)
	if l.visits(poi) != 0 {
		t.Fatal("reopening after a save did not find the visit")
	}
}

// An older app marks the stop and then sends RecordVisit as well, stamped by
// the phone. The mark already recorded that visit, so the second call adds
// nothing; a visit on another day, or on another trip, is a visit of its own.
func TestRecordVisitAfterMarkStop(t *testing.T) {
	tests := []struct {
		name      string
		tz        string
		later     time.Duration
		otherTrip bool
		wantAdded bool
	}{
		{name: "a minute later", tz: "UTC", later: time.Minute},
		{name: "the phone's clock a little behind", tz: "UTC", later: -2 * time.Minute},
		{name: "the next day", tz: "UTC", later: 24 * time.Hour, wantAdded: true},
		// The mark is at noon UTC, 05:00 in Los Angeles; six hours before is
		// 23:00 the evening before there, and the same day in UTC.
		{name: "six hours earlier, the day before in Los Angeles", tz: "America/Los_Angeles", later: -6 * time.Hour, wantAdded: true},
		{name: "six hours earlier, the same day in UTC", tz: "UTC", later: -6 * time.Hour},
		{name: "the same minute on another trip", tz: "UTC", later: time.Minute, otherTrip: true, wantAdded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newLive(t, true)
			poi := seedPOI(t, l.pool, l.city, "Jardins do Palácio", 41.1482, -8.6253)
			stop := l.stop(l.day, "Jardins", poi, nil)
			l.mark(l.trip, stop, StopDone, tt.tz, nil)
			cityBefore := l.cityCount(l.cityName())

			trip := l.trip
			if tt.otherTrip {
				trip, _ = l.newTrip(&l.city, "", "")
			}
			_, id, err := l.history.RecordVisit(context.Background(), l.user, travelhistory.VisitInput{
				CityID: &l.city, CityName: l.cityName(), Latitude: 41.1482, Longitude: -8.6253,
				POIID: poi, TripID: &trip, Source: travelhistory.SourceVisitEvent, VisitedAt: l.now.Add(tt.later),
			})
			if err != nil {
				t.Fatal(err)
			}
			if (id != nil) != tt.wantAdded {
				t.Fatalf("record visit returned id %v, want added = %v", id, tt.wantAdded)
			}
			want := 1
			if tt.wantAdded {
				want = 2
			}
			if got := l.visits(poi); got != want {
				t.Fatalf("%d visits, want %d", got, want)
			}
			// The older app's mark had no fix, so the check-off was a plain
			// trip visit. Its RecordVisit says it was made on the spot, and
			// that must survive being recognised as the same visit.
			// It becomes the app's own visit: at the time the phone gave, and
			// no longer the stop's to take back.
			var (
				source string
				at     time.Time
				linked bool
			)
			if err := l.pool.QueryRow(context.Background(), `
				SELECT source, visited_at, trip_stop_id IS NOT NULL FROM user_visited_pois
				WHERE user_id = $1 AND poi_id = $2 AND trip_id = $3 ORDER BY visited_at LIMIT 1`, l.user, poi, l.trip).Scan(&source, &at, &linked); err != nil {
				t.Fatal(err)
			}
			wantSource, wantAt, wantLinked := "visit_event", l.now.Add(tt.later), false
			if tt.wantAdded {
				wantSource, wantAt, wantLinked = "trip", l.now, true
			}
			if tt.wantAdded && tt.later < 0 {
				// The app's visit is the earlier of the two rows.
				wantSource, wantAt, wantLinked = "visit_event", l.now.Add(tt.later), false
			}
			if source != wantSource || !at.Equal(wantAt) || linked != wantLinked {
				t.Fatalf("first visit: %q at %v, filed under a stop = %v; want %q at %v, %v", source, at.UTC(), linked, wantSource, wantAt, wantLinked)
			}
			if got := l.cityCount(l.cityName()); (got > cityBefore) != tt.wantAdded {
				t.Fatalf("city visit_count %d → %d, want counted = %v", cityBefore, got, tt.wantAdded)
			}
		})
	}
}

// The same place twice on one trip (a café at the start and the end of the
// day). The second check-off finds the visit already recorded and relies on
// it, so reopening the first may not take it away while the second is done.
func TestMarkStopSamePlaceTwice(t *testing.T) {
	l := newLive(t, true)
	poi := seedPOI(t, l.pool, l.city, "Café Majestic", 41.1473, -8.6067)
	a := l.stop(l.day, "Coffee", poi, nil)
	f := l.stop(l.day, "Coffee again", poi, nil)

	l.mark(l.trip, a, StopDone, "UTC", nil)
	l.now = l.now.Add(6 * time.Hour)
	if res := l.mark(l.trip, f, StopDone, "UTC", nil); !res.VisitRecorded {
		t.Fatal("the second stop reports no visit")
	}
	if l.visits(poi) != 1 || l.linked(a) != 1 || l.linked(f) != 0 {
		t.Fatalf("%d visits, %d under the first stop, %d under the second; want 1, 1, 0", l.visits(poi), l.linked(a), l.linked(f))
	}

	l.mark(l.trip, a, StopOpen, "UTC", nil)
	if l.visits(poi) != 1 {
		t.Fatalf("%d visits after reopening the first stop; the second is still done and has none", l.visits(poi))
	}
	if l.linked(f) != 1 || l.linked(a) != 0 {
		t.Fatalf("the visit is filed under the first stop %d times and the second %d; want 0 and 1", l.linked(a), l.linked(f))
	}
	if got := l.cityCount(l.cityName()); got != 1 {
		t.Fatalf("city visit_count = %d, want 1", got)
	}
	if len(l.taste.forgotten) != 0 {
		t.Fatalf("the taste signal of a visit that stands was forgotten")
	}

	// The first stop ticked again relies on it in turn, and adds nothing.
	l.mark(l.trip, a, StopDone, "UTC", nil)
	if l.visits(poi) != 1 || l.cityCount(l.cityName()) != 1 {
		t.Fatalf("%d visits, city count %d; want 1 and 1", l.visits(poi), l.cityCount(l.cityName()))
	}
	// Reopen the second: the visit moves back. Reopen both: it goes.
	l.mark(l.trip, f, StopOpen, "UTC", nil)
	if l.visits(poi) != 1 || l.linked(a) != 1 {
		t.Fatalf("%d visits, %d under the first stop; want 1 and 1", l.visits(poi), l.linked(a))
	}
	l.mark(l.trip, a, StopOpen, "UTC", nil)
	if l.visits(poi) != 0 || l.cityCount(l.cityName()) != 0 {
		t.Fatalf("%d visits and city count %d with both stops open; want none", l.visits(poi), l.cityCount(l.cityName()))
	}
}

// A second stop at the same place ticked on another day is a visit of its
// own, so reopening the first takes only the first's.
func TestMarkStopSamePlaceOnAnotherDay(t *testing.T) {
	l := newLive(t, true)
	poi := seedPOI(t, l.pool, l.city, "Café Majestic", 41.1473, -8.6067)
	a := l.stop(l.day, "Coffee", poi, nil)
	f := l.stop(l.day, "Coffee again", poi, nil)
	l.mark(l.trip, a, StopDone, "UTC", nil)
	l.now = l.now.AddDate(0, 0, 1)
	l.mark(l.trip, f, StopDone, "UTC", nil)
	if l.visits(poi) != 2 {
		t.Fatalf("%d visits, want one a day", l.visits(poi))
	}
	l.mark(l.trip, a, StopOpen, "UTC", nil)
	if l.visits(poi) != 1 || l.linked(f) != 1 || l.linked(a) != 0 {
		t.Fatalf("%d visits, %d under the second stop; want its own and no other", l.visits(poi), l.linked(f))
	}
}

// backdate sets when the stop was marked, which the server stamps with the
// database's clock and these tests run on their own.
func (l *live) backdate(stop uuid.UUID, at time.Time) {
	l.t.Helper()
	if _, err := l.pool.Exec(context.Background(), `UPDATE trip_stop_marks SET marked_at = $2 WHERE stop_id = $1`, stop, at); err != nil {
		l.t.Fatal(err)
	}
}

// arrive records the app's own visit to a place on the trip, made on the spot.
func (l *live) arrive(poi string, at time.Time) *uuid.UUID {
	l.t.Helper()
	trip := l.trip
	_, id, err := l.history.RecordVisit(context.Background(), l.user, travelhistory.VisitInput{
		CityID: &l.city, CityName: l.cityName(), Latitude: 41.1473, Longitude: -8.6067,
		POIID: poi, TripID: &trip, Source: travelhistory.SourceVisitEvent, VisitedAt: at,
	})
	if err != nil {
		l.t.Fatal(err)
	}
	return id
}

// A stop that is done stands for one visit to its place that day, however many
// times the app then says the traveller was there: rating it, changing the
// rating, a second arrival signal. The first such call takes the check-off's
// visit over, and the rule must go on holding after that.
func TestRepeatVisitsAfterMarkStop(t *testing.T) {
	for _, tickFirst := range []bool{true, false} {
		name := "the app's visit, then the tick"
		if tickFirst {
			name = "the tick, then the app's visit"
		}
		t.Run(name, func(t *testing.T) {
			l := newLive(t, true)
			poi := seedPOI(t, l.pool, l.city, "Café Majestic", 41.1473, -8.6067)
			stop := l.stop(l.day, "Coffee", poi, nil)
			if tickFirst {
				l.mark(l.trip, stop, StopDone, "UTC", nil)
				l.arrive(poi, l.now.Add(time.Minute))
			} else {
				l.arrive(poi, l.now.Add(-time.Minute))
				l.mark(l.trip, stop, StopDone, "UTC", nil)
			}
			for _, later := range []time.Duration{time.Hour, 2 * time.Hour} {
				if id := l.arrive(poi, l.now.Add(later)); id != nil {
					t.Fatalf("a visit %v later was recorded as another one", later)
				}
			}
			if l.visits(poi) != 1 || l.cityCount(l.cityName()) != 1 {
				t.Fatalf("%d visits, city count %d; want 1 and 1", l.visits(poi), l.cityCount(l.cityName()))
			}

			// Another day is another visit.
			if l.arrive(poi, l.now.AddDate(0, 0, 1)) == nil || l.visits(poi) != 2 {
				t.Fatalf("%d visits after going back the next day, want 2", l.visits(poi))
			}

			// The app's visits are the traveller's own: reopening keeps them.
			l.mark(l.trip, stop, StopOpen, "UTC", nil)
			if l.visits(poi) != 2 || l.cityCount(l.cityName()) != 2 {
				t.Fatalf("after reopening: %d visits, city count %d; want 2 and 2", l.visits(poi), l.cityCount(l.cityName()))
			}
		})
	}
}

// Without a stop that is done, two visits a day are two visits, as before.
func TestRepeatVisitsWithNoStopDone(t *testing.T) {
	l := newLive(t, true)
	poi := seedPOI(t, l.pool, l.city, "Café Majestic", 41.1473, -8.6067)
	l.stop(l.day, "Coffee", poi, nil)
	l.arrive(poi, l.now)
	if l.arrive(poi, l.now.Add(time.Hour)) == nil || l.visits(poi) != 2 {
		t.Fatalf("%d visits, want 2", l.visits(poi))
	}
}

// What reopening a stop leaves behind does not depend on which arrived
// first, the tick or the app's own record of the visit. The app's visit is
// the traveller's; the tick only ever takes back what it alone put there.
func TestReopenIsIndependentOfCallOrder(t *testing.T) {
	for _, tickFirst := range []bool{true, false} {
		name := "the app's visit, then the tick"
		if tickFirst {
			name = "the tick, then the app's visit"
		}
		t.Run(name, func(t *testing.T) {
			l := newLive(t, true)
			poi := seedPOI(t, l.pool, l.city, "Café Majestic", 41.1473, -8.6067)
			stop := l.stop(l.day, "Coffee", poi, nil)
			arrival := l.now.Add(time.Minute)
			if tickFirst {
				l.mark(l.trip, stop, StopDone, "UTC", nil)
				l.arrive(poi, arrival)
			} else {
				l.arrive(poi, arrival)
				l.mark(l.trip, stop, StopDone, "UTC", nil)
			}
			if l.visits(poi) != 1 {
				t.Fatalf("%d visits, want 1", l.visits(poi))
			}
			// The app sends the same visit again (a retry).
			if id := l.arrive(poi, arrival); id != nil {
				t.Fatal("a replayed visit was added again")
			}
			if l.visits(poi) != 1 || l.cityCount(l.cityName()) != 1 {
				t.Fatalf("after a replay: %d visits, city count %d; want 1 and 1", l.visits(poi), l.cityCount(l.cityName()))
			}

			l.mark(l.trip, stop, StopOpen, "UTC", nil)
			if l.visits(poi) != 1 {
				t.Fatalf("%d visits after reopening: the app's own visit was taken back with the tick", l.visits(poi))
			}
			if got := l.cityCount(l.cityName()); got != 1 {
				t.Fatalf("city visit_count = %d after reopening, want 1", got)
			}
			var (
				at          time.Time
				source      string
				first, last time.Time
			)
			if err := l.pool.QueryRow(context.Background(),
				`SELECT visited_at, source FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2`, l.user, poi).Scan(&at, &source); err != nil {
				t.Fatal(err)
			}
			if !at.Equal(arrival) || source != "visit_event" {
				t.Fatalf("the visit is %q at %v, want the app's own: visit_event at %v", source, at.UTC(), arrival)
			}
			if err := l.pool.QueryRow(context.Background(),
				`SELECT first_visit_at, last_visit_at FROM user_visited_cities WHERE user_id = $1`, l.user).Scan(&first, &last); err != nil {
				t.Fatal(err)
			}
			if !first.Equal(arrival) || !last.Equal(arrival) {
				t.Fatalf("city dates %v to %v, want the one visit's time, %v", first.UTC(), last.UTC(), arrival)
			}
		})
	}
}

// A café is stop A on day 1 and stop F on day 2. A is ticked by mistake. On
// day 2 the app records the arrival and F's tick relies on that. Reopening A
// takes the mistaken visit back: F has a visit of its day to stand on, and
// was never leaning on A's.
func TestReopenDoesNotKeepAMistakenVisit(t *testing.T) {
	l := newLive(t, true)
	poi := seedPOI(t, l.pool, l.city, "Café Majestic", 41.1473, -8.6067)
	a := l.stop(l.day, "Coffee", poi, nil)
	f := l.stop(l.day, "Coffee again", poi, nil)
	day1 := l.now

	l.mark(l.trip, a, StopDone, "UTC", nil)
	l.backdate(a, day1)

	l.now = day1.AddDate(0, 0, 1)
	day2 := l.now
	if id := l.arrive(poi, day2); id == nil {
		t.Fatal("the day-2 arrival was not recorded")
	}
	l.mark(l.trip, f, StopDone, "UTC", nil)
	l.backdate(f, day2.Add(time.Minute))
	if l.visits(poi) != 2 || l.linked(a) != 1 || l.linked(f) != 0 {
		t.Fatalf("%d visits, %d under A, %d under F; want 2, 1, 0", l.visits(poi), l.linked(a), l.linked(f))
	}

	l.mark(l.trip, a, StopOpen, "UTC", nil)
	if l.visits(poi) != 1 || l.linked(f) != 0 {
		t.Fatalf("%d visits, %d filed under F: the mistaken day-1 visit was kept", l.visits(poi), l.linked(f))
	}
}
