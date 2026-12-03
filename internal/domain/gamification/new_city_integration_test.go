//go:build integration

package gamification

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"connectrpc.com/connect"
	travelhistoryv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/travelhistory"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/travelhistory"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

const (
	portoLat, portoLon = 41.1482, -8.6253
)

// onTheSpot sends RecordVisit as the apps do when the traveller is at a
// place: a city name and a position, the place, a fresh fix, no city id.
func (l *live) onTheSpot(cityName, poi string, trip *uuid.UUID, at time.Time) {
	l.t.Helper()
	h := travelhistory.NewHandler(l.history, slog.New(slog.NewTextHandler(io.Discard, nil))).WithScorer(l.svc)
	source := travelhistoryv1.VisitSource_VISIT_SOURCE_VISIT_EVENT
	req := &travelhistoryv1.RecordVisitRequest{
		CityName: cityName, Latitude: portoLat, Longitude: portoLon, PoiId: &poi,
		Source:    &source,
		VisitedAt: timestamppb.New(at),
		DeviceLocation: &travelhistoryv1.DeviceFix{
			Latitude: portoLat, Longitude: portoLon, AccuracyM: 10, ObservedAt: timestamppb.New(l.now),
		},
	}
	if trip != nil {
		req.TripId = trip.String()
	}
	ctx := context.WithValue(context.Background(), interceptors.UserIDKey, l.user.String())
	if _, err := h.RecordVisit(ctx, connect.NewRequest(req)); err != nil {
		l.t.Fatalf("record visit: %v", err)
	}
}

// newCities is how many times the traveller was paid for a new city.
func (l *live) newCities() int {
	return l.count(`SELECT COUNT(*) FROM points_events WHERE user_id = $1 AND kind = $2`, l.user, int(KindNewCity))
}

// "New city" is paid once: on the first visit made on the spot, or by the
// first stop walked on a trip to a city the server knows. A check-off puts
// the city on the globe before the app's own visit arrives, which must not
// cost the traveller the award, pay it twice, or pay it for a city they had
// already been to.
func TestNewCityIsPaidOnce(t *testing.T) {
	place := func(l *live, name string) string { return seedPOI(t, l.pool, l.city, name, portoLat, portoLon) }

	t.Run("a check-off first, on a trip that names no known city", func(t *testing.T) {
		l := newLive(t, true)
		trip, day := l.newTrip(nil, "Braga", "")
		stop := l.stop(day, "Sé", place(l, "Sé"), nil)
		l.mark(trip, stop, StopDone, "UTC", nil)
		if n := l.newCities(); n != 0 {
			t.Fatalf("paid %d times for a check-off with no fix and no known city", n)
		}
		l.onTheSpot("Braga", place(l, "Bom Jesus"), nil, l.now.Add(time.Hour))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times on the first visit made on the spot, want once", n)
		}
		l.onTheSpot("Braga", place(l, "Sameiro"), nil, l.now.Add(2*time.Hour))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times after a second visit, want once", n)
		}
	})

	t.Run("an older app: the check-off, then RecordVisit for the same place", func(t *testing.T) {
		l := newLive(t, true)
		trip, day := l.newTrip(nil, "Braga", "")
		poi := place(l, "Sé")
		stop := l.stop(day, "Sé", poi, nil)
		l.mark(trip, stop, StopDone, "UTC", nil)
		// Twice: the second is the app retrying the same visit.
		for i := 1; i <= 2; i++ {
			l.onTheSpot("Braga", poi, &trip, l.now.Add(time.Minute))
			if n := l.newCities(); n != 1 {
				t.Fatalf("paid %d times after RecordVisit %d, want once", n, i)
			}
		}
		if l.visits(poi) != 1 {
			t.Fatalf("%d visits, want one", l.visits(poi))
		}
	})

	// The most common flow: the app records the arrival (a trip, a fresh
	// fix, no city id), and the traveller ticks the same stop the same day.
	t.Run("the app's arrival, then the same stop ticked", func(t *testing.T) {
		l := newLive(t, true)
		poi := place(l, "Sé")
		stop := l.stop(l.day, "Sé", poi, nil)
		l.onTheSpot(l.cityName(), poi, &l.trip, l.now.Add(-time.Minute))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times on arrival, want once", n)
		}
		l.mark(l.trip, stop, StopDone, "UTC", nil)
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times after the tick, want once", n)
		}
		if n := l.count(`SELECT COUNT(*) FROM user_visited_cities WHERE user_id = $1 AND city_id = $2`, l.user, l.city); n != 1 {
			t.Fatalf("the globe row did not learn its city from the tick")
		}
	})

	t.Run("a city they had been to before", func(t *testing.T) {
		l := newLive(t, true)
		if _, err := l.pool.Exec(context.Background(), `
			INSERT INTO user_visited_cities (user_id, city_name, country, latitude, longitude, first_visit_at, last_visit_at)
			VALUES ($1, 'Braga', '', $2, $3, '2025-05-01Z', '2025-05-01Z')`, l.user, portoLat, portoLon); err != nil {
			t.Fatal(err)
		}
		trip, day := l.newTrip(nil, "Braga", "")
		stop := l.stop(day, "Sé", place(l, "Sé"), nil)
		l.mark(trip, stop, StopDone, "UTC", nil)
		l.onTheSpot("Braga", place(l, "Bom Jesus"), nil, l.now.Add(time.Hour))
		if n := l.newCities(); n != 0 {
			t.Fatalf("paid %d times for a city already on the globe", n)
		}
	})

	t.Run("a trip to a known city: the walked stop pays, the visit does not pay again", func(t *testing.T) {
		l := newLive(t, true)
		stop := l.stop(l.day, "Sé", place(l, "Sé"), nil)
		l.mark(l.trip, stop, StopDone, "UTC", nil)
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times for the first stop walked in the city, want once", n)
		}
		l.onTheSpot(l.cityName(), place(l, "Bom Jesus"), nil, l.now.Add(time.Hour))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times after the app's visit, want once", n)
		}
	})

	t.Run("paid on the spot before the globe knew which city it was", func(t *testing.T) {
		l := newLive(t, true)
		l.onTheSpot(l.cityName(), place(l, "Bom Jesus"), nil, l.now.Add(-time.Hour))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times on the first visit made on the spot, want once", n)
		}
		// The check-off names the city by id and the row learns it.
		stop := l.stop(l.day, "Sé", place(l, "Sé"), nil)
		l.mark(l.trip, stop, StopDone, "UTC", nil)
		if n := l.count(`SELECT COUNT(*) FROM user_visited_cities WHERE user_id = $1 AND city_id = $2`, l.user, l.city); n != 1 {
			t.Fatalf("the globe has %d rows for the city by id, want the one row", n)
		}
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times once the row learnt its city, want once", n)
		}
	})

	// The tick pays for the city by its id and puts it on the globe. The
	// reopen takes the globe row away and leaves the award. The app's
	// arrival then names the city by name only, on a row of its own.
	t.Run("a known city: ticked, reopened, then the app's arrival", func(t *testing.T) {
		l := newLive(t, true)
		stop := l.stop(l.day, "Sé", place(l, "Sé"), nil)
		l.mark(l.trip, stop, StopDone, "UTC", nil)
		l.mark(l.trip, stop, StopOpen, "UTC", nil)
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times for the first stop walked, want once", n)
		}
		l.onTheSpot(l.cityName(), place(l, "Bom Jesus"), nil, l.now.Add(time.Hour))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times after the arrival, want once", n)
		}
	})

	// A pasted pin has no place behind it, so its tick records no visit and
	// never meets the globe row the arrival made.
	t.Run("the app's arrival, then a stop with no place ticked", func(t *testing.T) {
		l := newLive(t, true)
		l.onTheSpot(l.cityName(), place(l, "Bom Jesus"), nil, l.now.Add(-time.Hour))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times on arrival, want once", n)
		}
		pin := l.stop(l.day, "A pin", "", &[2]float64{portoLat, portoLon})
		l.mark(l.trip, pin, StopDone, "UTC", nil)
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times after the pin was ticked, want once", n)
		}
	})

	// The same, for a traveller whose globe row is from before rows learnt
	// their city on arrival: it has no city id, and was paid under its own.
	t.Run("a city paid under an old globe row, then a stop with no place ticked", func(t *testing.T) {
		l := newLive(t, true)
		var row uuid.UUID
		if err := l.pool.QueryRow(context.Background(), `
			INSERT INTO user_visited_cities (user_id, city_name, country, latitude, longitude, first_visit_at, last_visit_at)
			VALUES ($1, $2, '', $3, $4, '2026-09-01Z', '2026-09-01Z') RETURNING id`, l.user, " "+l.cityName()+" ", portoLat, portoLon).Scan(&row); err != nil {
			t.Fatal(err)
		}
		if _, err := l.svc.Award(context.Background(), Award{UserID: l.user, Kind: KindNewCity, RefKey: "city:" + row.String(), Label: "New city"}); err != nil {
			t.Fatal(err)
		}
		pin := l.stop(l.day, "A pin", "", &[2]float64{portoLat, portoLon})
		l.mark(l.trip, pin, StopDone, "UTC", nil)
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times, want once", n)
		}
	})

	// A real first visit is still paid when the traveller has been paid for
	// another city of the same name.
	t.Run("another city of the same name is still a new city", func(t *testing.T) {
		l := newLive(t, true)
		var row uuid.UUID
		if err := l.pool.QueryRow(context.Background(), `
			INSERT INTO user_visited_cities (user_id, city_name, country, latitude, longitude, first_visit_at, last_visit_at)
			VALUES ($1, $2, 'Elsewhere', 33.66, -95.55, '2026-09-01Z', '2026-09-01Z') RETURNING id`, l.user, l.cityName()).Scan(&row); err != nil {
			t.Fatal(err)
		}
		if _, err := l.svc.Award(context.Background(), Award{UserID: l.user, Kind: KindNewCity, RefKey: "city:" + row.String(), Label: "New city"}); err != nil {
			t.Fatal(err)
		}
		if _, err := l.pool.Exec(context.Background(),
			`UPDATE cities SET center_location = ST_SetSRID(ST_MakePoint($2, $3), 4326) WHERE id = $1`, l.city, portoLon, portoLat); err != nil {
			t.Fatal(err)
		}
		stop := l.stop(l.day, "Sé", place(l, "Sé"), nil)
		l.mark(l.trip, stop, StopDone, "UTC", nil)
		if n := l.newCities(); n != 2 {
			t.Fatalf("paid %d times, want the old city and this one", n)
		}
	})

	t.Run("a mis-tap undone, then a visit", func(t *testing.T) {
		l := newLive(t, true)
		trip, day := l.newTrip(nil, "Braga", "")
		stop := l.stop(day, "Sé", place(l, "Sé"), nil)
		l.mark(trip, stop, StopDone, "UTC", nil)
		l.mark(trip, stop, StopOpen, "UTC", nil)
		l.onTheSpot("Braga", place(l, "Bom Jesus"), nil, l.now.Add(time.Hour))
		if n := l.newCities(); n != 1 {
			t.Fatalf("paid %d times, want once", n)
		}
	})
}

// A stop ticked late (in the evening, or the next day) says when the
// traveller was there when the phone knows: the fix's own time, if it is not
// in the future and at most a week old. The visit is dated then, and "the
// same day" is that day.
func TestMarkStopLateTick(t *testing.T) {
	l := newLive(t, true)
	poi := seedPOI(t, l.pool, l.city, "Sé", portoLat, portoLon)
	stop := l.stop(l.day, "Sé", poi, nil)
	trip := l.trip
	yesterday := l.now.AddDate(0, 0, -1)

	// The app logged the visit yesterday, when the traveller was there.
	if _, id, err := l.history.RecordVisit(context.Background(), l.user, travelhistory.VisitInput{
		CityID: &l.city, CityName: l.cityName(), Latitude: portoLat, Longitude: portoLon,
		POIID: poi, TripID: &trip, Source: travelhistory.SourceVisitEvent, VisitedAt: yesterday.Add(-time.Hour),
	}); err != nil || id == nil {
		t.Fatalf("record visit = %v, %v", id, err)
	}
	// Today they tick the stop, and the phone sends the fix it took there.
	res := l.mark(l.trip, stop, StopDone, "UTC", &Fix{Latitude: portoLat, Longitude: portoLon, AccuracyM: 10, ObservedAt: yesterday})
	if !res.VisitRecorded {
		t.Fatal("visit_recorded = false")
	}
	if l.visits(poi) != 1 {
		t.Fatalf("%d visits: the late tick was not read as yesterday's visit", l.visits(poi))
	}

	// Another stop, ticked late with nothing logged before: dated yesterday,
	// and not "on the spot", which still needs a fix that is fresh now.
	poi2 := seedPOI(t, l.pool, l.city, "Lello", portoLat, portoLon)
	stop2 := l.stop(l.day, "Lello", poi2, nil)
	l.mark(l.trip, stop2, StopDone, "UTC", &Fix{Latitude: portoLat, Longitude: portoLon, AccuracyM: 10, ObservedAt: yesterday})
	var (
		at     time.Time
		source string
	)
	if err := l.pool.QueryRow(context.Background(),
		`SELECT visited_at, source FROM user_visited_pois WHERE user_id = $1 AND trip_stop_id = $2`, l.user, stop2).Scan(&at, &source); err != nil {
		t.Fatal(err)
	}
	if !at.Equal(yesterday) || source != "trip" {
		t.Fatalf("visit at %v as %q, want %v as trip", at.UTC(), source, yesterday)
	}
}
