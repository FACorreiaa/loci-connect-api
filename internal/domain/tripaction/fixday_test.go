package tripaction

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/localcontext"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// --- fakes ---

// fakeFixStore is cities.timezone and the cities' centres.
type fakeFixStore struct {
	mu     sync.Mutex
	zones  map[uuid.UUID]string
	centre map[uuid.UUID][2]float64
	sets   []string
}

func newFakeFixStore() *fakeFixStore {
	return &fakeFixStore{zones: map[uuid.UUID]string{}, centre: map[uuid.UUID][2]float64{}}
}

func (f *fakeFixStore) CityZone(_ context.Context, id uuid.UUID) (string, *float64, *float64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.centre[id]
	if !ok {
		return f.zones[id], nil, nil, nil
	}
	return f.zones[id], f64(c[0]), f64(c[1]), nil
}

func (f *fakeFixStore) SetCityZone(_ context.Context, id uuid.UUID, zone string) error {
	if err := validZone(zone); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, zone)
	f.zones[id] = zone
	return nil
}

func (f *fakeFixStore) DaysBetween(context.Context, uuid.UUID, time.Time, time.Time) ([]DatedDay, error) {
	return nil, nil
}

// hourlyStub is the hourly forecast. With block it ignores its context and
// waits for the test to end, as a stuck dependency would.
type hourlyStub struct {
	mu    sync.Mutex
	calls int
	asked [][2]float64
	fc    localcontext.HourlyForecast
	err   error
	block chan struct{}
}

func (h *hourlyStub) Hourly(_ context.Context, lat, lon float64) (localcontext.HourlyForecast, error) {
	h.mu.Lock()
	h.calls++
	h.asked = append(h.asked, [2]float64{lat, lon})
	block := h.block
	h.mu.Unlock()
	if block != nil {
		<-block
		return localcontext.HourlyForecast{}, errors.New("too late")
	}
	return h.fc, h.err
}

func (h *hourlyStub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

// heldStub answers every stop's hours with check.
type heldStub struct {
	check func(day int, s placecheck.Stop) placecheck.Check
}

func (h heldStub) Held(context.Context, []placecheck.Day) func(int, placecheck.Stop) placecheck.Check {
	return h.check
}

type fakeFinisher struct {
	calls []uuid.UUID
	res   trip.DayFinish
	err   error
}

func (f *fakeFinisher) FinishDayIfDone(_ context.Context, _, _, dayID uuid.UUID) (trip.DayFinish, error) {
	f.calls = append(f.calls, dayID)
	return f.res, f.err
}

// fakePlaceInfo is the POI store by id.
type fakePlaceInfo map[uuid.UUID]locitypes.POIDetailedInfo

func (f fakePlaceInfo) GetPOIByID(_ context.Context, id uuid.UUID) (*locitypes.POIDetailedInfo, error) {
	p, ok := f[id]
	if !ok {
		return nil, errors.New("no such place")
	}
	return &p, nil
}

// --- fixture ---

var lisbonCentre = [2]float64{38.7223, -9.1393}

// fixFixture is the owner's Lisbon trip at version 3, one day per entry
// of days, dated from today (2026-12-10) on; it is 10:00 in Lisbon.
type fixFixture struct {
	svc      *Service
	trips    *fakeTrips
	plans    *fakePlans
	meter    *countingMeter
	log      *memEditLog
	store    *fakeFixStore
	finder   *fakeFinder
	finisher *fakeFinisher
	places   fakePlaceInfo
	uid, tid uuid.UUID
	city     uuid.UUID
	now      time.Time
	days     []uuid.UUID
}

func newFixFixture(t *testing.T, days ...[]trip.TripStop) *fixFixture {
	t.Helper()
	uid, tid, city := uuid.New(), uuid.New(), uuid.New()
	f := &fixFixture{
		meter: newCountingMeter(), log: newMemEditLog(), store: newFakeFixStore(),
		finder: &fakeFinder{found: map[string][]locitypes.POIDetailedInfo{}}, finisher: &fakeFinisher{},
		places: fakePlaceInfo{}, uid: uid, tid: tid, city: city,
		now: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
	}
	f.store.zones[city] = "Europe/Lisbon"
	f.store.centre[city] = lisbonCentre
	f.trips = &fakeTrips{t: &trip.Trip{ID: tid, UserID: uid, CityID: &city, CityName: "Lisbon", Version: 3}}
	f.setDays(days...)
	f.plans = &fakePlans{trips: f.trips}
	f.svc = NewService(Deps{
		Trips: f.trips, Plans: f.plans, Meter: f.meter, EditLog: f.log, Finder: f.finder,
		Fix: FixConfig{Enabled: true}, FixStore: f.store, PlaceInfo: f.places, DayFinisher: f.finisher,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return f.now },
	})
	return f
}

// newPlacedFixture is newFixFixture whose days build makes, so its stops can be
// stored places.
func newPlacedFixture(t *testing.T, build func(f *fixFixture) [][]trip.TripStop) *fixFixture {
	t.Helper()
	f := newFixFixture(t)
	f.setDays(build(f)...)
	return f
}

// setDays makes the trip's days, dated from 2026-12-10 on.
func (f *fixFixture) setDays(days ...[]trip.TripStop) {
	tr := f.trips.t
	tr.Days, f.days = nil, nil
	for i, stops := range days {
		date := time.Date(2026, 12, 10+i, 0, 0, 0, 0, time.UTC)
		d := trip.TripDay{ID: uuid.New(), DayNumber: int32(i + 1), Date: &date}
		for k, s := range stops {
			if s.ID == uuid.Nil {
				s.ID = uuid.New()
			}
			s.OrderIndex = int32(k)
			d.Stops = append(d.Stops, s)
		}
		tr.Days = append(tr.Days, d)
		f.days = append(f.days, d.ID)
	}
}

func (f *fixFixture) fix(req trip.DayFixRequest) (*trip.DayFixResult, error) {
	if req.UserID == uuid.Nil {
		req.UserID = f.uid
	}
	if req.TripID == uuid.Nil {
		req.TripID = f.tid
	}
	if req.RequestID == "" {
		req.RequestID = "r1"
	}
	return f.svc.FixDay(context.Background(), req)
}

func (f *fixFixture) mustFix(t *testing.T, req trip.DayFixRequest) *trip.DayFixResult {
	t.Helper()
	res, err := f.fix(req)
	require.NoError(t, err)
	require.NotNil(t, res)
	return res
}

// stop is a stop on the trip; a place makes it a stored place of that
// category at lat/lon.
func (f *fixFixture) place(name, category string, lat, lon float64) trip.TripStop {
	id := uuid.New()
	f.places[id] = locitypes.POIDetailedInfo{ID: id, Name: name, Category: category, Latitude: lat, Longitude: lon}
	return trip.TripStop{ID: uuid.New(), Name: name, POIID: id.String()}
}

func plain(name string) trip.TripStop { return trip.TripStop{ID: uuid.New(), Name: name} }

func timedStop(s trip.TripStop, start, dur int32) trip.TripStop {
	s.StartMinute, s.DurationMinutes = i32(start), i32(dur)
	return s
}

// race makes the next EditStops calls lose to another writer: each of the
// first n bumps the stored trip's version (after change, when given) first.
func (f *fixFixture) race(n int, change func(days []trip.TripDay)) *racingPlans {
	r := &racingPlans{fakePlans: f.plans, before: func(call int) {
		if call > n {
			return
		}
		tr := f.trips.t
		days := make([]trip.TripDay, len(tr.Days))
		for i, d := range tr.Days {
			d.Stops = append([]trip.TripStop(nil), d.Stops...)
			days[i] = d
		}
		if change != nil {
			change(days)
		}
		tr.Days = days
		tr.Version++
	}}
	f.svc.d.Plans = r
	return r
}

func savedStop(tr *trip.Trip, id uuid.UUID) *trip.TripStop {
	s, _ := trip.FindStop(tr, id)
	return s
}

func kinds(cs []trip.FixChange) []trip.FixChangeKind {
	out := make([]trip.FixChangeKind, len(cs))
	for i, c := range cs {
		out[i] = c.Kind
	}
	return out
}

func threeStops() []trip.TripStop { return []trip.TripStop{plain("A"), plain("B"), plain("C")} }

// --- tests ---

func TestFixIsOneVersionAndOneUnit(t *testing.T) {
	f := newFixFixture(t, threeStops(), nil)
	c := f.trips.t.Days[0].Stops[2].ID

	res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})

	require.Len(t, f.plans.edits, 1, "one write")
	call := f.plans.edits[0]
	require.Equal(t, trip.FixSource, call.meta.Source)
	require.Equal(t, f.uid, call.meta.ActorID)
	require.Equal(t, res.Summary, call.meta.Summary)
	require.Equal(t, int64(3), call.base)
	require.Equal(t, 1, f.meter.spends[UnitEdit])
	require.Zero(t, f.meter.refunds[UnitEdit])
	require.Equal(t, int64(3), res.PriorVersion)
	require.Equal(t, res.PriorVersion+1, res.AppliedVersion)
	require.False(t, res.NothingToDo)
	require.Equal(t, []trip.FixChangeKind{trip.FixSkipped}, kinds(res.Changes))
	require.Equal(t, c, res.Changes[0].StopID)
	require.Equal(t, "Skipped C.", res.Summary)
	require.Equal(t, []uuid.UUID{c}, res.ChangedStopIDs)
	require.Empty(t, res.AddedStopIDs)
	require.Equal(t, trip.StopStatusSkipped, savedStop(res.Trip, c).Status, "the skip is on the saved trip")
	require.Equal(t, res.AppliedVersion, res.Trip.Version)

	rec := f.log.rows[f.uid.String()+"r1"]
	require.NotNil(t, rec)
	require.True(t, rec.Finished)
	require.Equal(t, EditRecord{
		TripID: f.tid, PriorVersion: 3, AppliedVersion: 4, Summary: "Skipped C.",
		ChangedStopIDs: []uuid.UUID{c}, Finished: true,
	}, *rec)
}

func TestFixNoOpChargesNothing(t *testing.T) {
	f := newFixFixture(t, []trip.TripStop{timedStop(plain("A"), 600, 60), timedStop(plain("B"), 720, 60)})
	f.svc.d.Meter = failMeter{t}

	res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixRunningLate})

	require.True(t, res.NothingToDo)
	require.Equal(t, "You're on time. Nothing to fix.", res.Summary)
	require.Empty(t, res.Changes)
	require.Empty(t, f.plans.edits, "nothing written")
	require.Equal(t, int64(3), res.PriorVersion)
	require.Equal(t, int64(3), res.AppliedVersion)
	require.NotNil(t, res.Trip, "the loaded trip")
	require.Equal(t, 1, f.log.releases, "the claim is released")
	require.Empty(t, f.log.rows)
}

func TestFixFailedWriteRefunds(t *testing.T) {
	f := newFixFixture(t, threeStops())
	boom := errors.New("database down")
	f.plans.fail = boom

	_, err := f.fix(trip.DayFixRequest{Reason: trip.FixCutOne})

	require.ErrorIs(t, err, boom)
	require.Len(t, f.plans.edits, 1)
	require.Equal(t, 1, f.meter.spends[UnitEdit])
	require.Equal(t, 1, f.meter.refunds[UnitEdit])
	require.True(t, f.meter.refundCtxOK)
	require.Equal(t, 1, f.log.releases)
	require.Empty(t, f.log.rows)
}

func TestFixReplansOnceOnAConflict(t *testing.T) {
	t.Run("once: planned again on the reloaded trip, one unit", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		c := f.trips.t.Days[0].Stops[2].ID
		r := f.race(1, nil)

		// A base version from the first load is not checked against the reload.
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne, BaseVersion: 3})

		require.Equal(t, 2, r.calls)
		require.Len(t, f.plans.edits, 2)
		require.Equal(t, int64(3), f.plans.edits[0].base)
		require.Equal(t, int64(4), f.plans.edits[1].base)
		require.Equal(t, 1, f.meter.spends[UnitEdit])
		require.Zero(t, f.meter.refunds[UnitEdit])
		require.Equal(t, int64(4), res.PriorVersion, "versions count from the reloaded trip")
		require.Equal(t, int64(5), res.AppliedVersion)
		require.Equal(t, []uuid.UUID{c}, res.ChangedStopIDs)
	})
	t.Run("the reloaded day needs nothing: refunded, nothing to do", func(t *testing.T) {
		f := newFixFixture(t, []trip.TripStop{plain("A")})
		f.race(1, func(days []trip.TripDay) { days[0].Stops[0].Status = trip.StopStatusDone })

		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})

		require.True(t, res.NothingToDo)
		require.Equal(t, "Nothing left today that can be cut.", res.Summary)
		require.Len(t, f.plans.edits, 1)
		require.Equal(t, 1, f.meter.spends[UnitEdit])
		require.Equal(t, 1, f.meter.refunds[UnitEdit])
		require.Equal(t, int64(4), res.PriorVersion)
		require.Equal(t, int64(4), res.AppliedVersion)
		require.Equal(t, 1, f.log.releases)
	})
	t.Run("twice: the conflict is returned, refunded", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.race(2, nil)

		_, err := f.fix(trip.DayFixRequest{Reason: trip.FixCutOne})

		require.ErrorIs(t, err, trip.ErrVersionConflict)
		require.Len(t, f.plans.edits, 2)
		require.Equal(t, 1, f.meter.spends[UnitEdit])
		require.Equal(t, 1, f.meter.refunds[UnitEdit])
		require.Equal(t, 1, f.log.releases)
	})
	t.Run("a tick on the stop the plan skips: planned again around it", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		b, c := f.trips.t.Days[0].Stops[1].ID, f.trips.t.Days[0].Stops[2].ID
		// The tick lands without a version bump, as MarkStop's does.
		f.svc.d.Plans = &racingPlans{fakePlans: f.plans, before: func(call int) {
			if call == 1 {
				days := append([]trip.TripDay(nil), f.trips.t.Days...)
				days[0].Stops = append([]trip.TripStop(nil), days[0].Stops...)
				days[0].Stops[2].Status = trip.StopStatusDone
				f.trips.t.Days = days
			}
		}}

		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})

		require.Len(t, f.plans.edits, 2)
		require.Equal(t, 1, f.meter.spends[UnitEdit])
		require.Equal(t, []uuid.UUID{b}, res.ChangedStopIDs, "the ticked stop is not named")
		require.Equal(t, trip.StopStatusDone, savedStop(res.Trip, c).Status)
		require.Equal(t, trip.StopStatusSkipped, savedStop(res.Trip, b).Status)
	})
}

func TestFixStaleBaseVersionIsAConflict(t *testing.T) {
	f := newFixFixture(t, threeStops())
	f.svc.d.Meter = failMeter{t}

	_, err := f.fix(trip.DayFixRequest{Reason: trip.FixCutOne, BaseVersion: 2})

	require.ErrorIs(t, err, trip.ErrVersionConflict)
	require.Empty(t, f.plans.edits)
	require.Equal(t, 1, f.log.releases)
}

func TestFixIsOwnerOnlyAndFlagged(t *testing.T) {
	t.Run("flag off", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.svc.d.Fix.Enabled = false
		f.svc.d.EditLog, f.svc.d.Meter = failLog{t}, failMeter{t}
		_, err := f.fix(trip.DayFixRequest{Reason: trip.FixCutOne})
		require.ErrorIs(t, err, trip.ErrFixOff)
		require.Empty(t, f.plans.edits)
	})
	t.Run("another user", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.svc.d.EditLog, f.svc.d.Meter = failLog{t}, failMeter{t}
		_, err := f.fix(trip.DayFixRequest{UserID: uuid.New(), Reason: trip.FixCutOne})
		require.ErrorIs(t, err, trip.ErrNotFound)
		require.Empty(t, f.plans.edits)
	})
}

// Review Focus 4: today is the city's.
func TestFixOnlyToday(t *testing.T) {
	setup := func(t *testing.T) *fixFixture {
		f := newFixFixture(t, threeStops(), threeStops(), threeStops())
		// Days 12-09, 12-10, 12-11; it is 00:30 on 12-10 in Tokyo.
		for i := range f.trips.t.Days {
			d := time.Date(2026, 12, 9+i, 0, 0, 0, 0, time.UTC)
			f.trips.t.Days[i].Date = &d
		}
		f.now = time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC)
		f.store.zones[f.city] = "Asia/Tokyo"
		return f
	}
	for _, zone := range []string{"", "Pacific/Honolulu"} {
		t.Run("device zone "+zone, func(t *testing.T) {
			f := setup(t)
			for _, i := range []int{0, 2} {
				_, err := f.fix(trip.DayFixRequest{DayID: f.days[i], Reason: trip.FixCutOne, Timezone: zone})
				require.ErrorIs(t, err, trip.ErrInvalidEdit, "day %d", i+1)
				require.Contains(t, err.Error(), "fixes are for today only")
			}
			require.Empty(t, f.plans.edits)

			res := f.mustFix(t, trip.DayFixRequest{DayID: f.days[1], Reason: trip.FixCutOne, Timezone: zone, RequestID: "r2"})
			require.Equal(t, []uuid.UUID{f.trips.t.Days[1].Stops[2].ID}, res.ChangedStopIDs, "the city's today")

			res = f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne, Timezone: zone, RequestID: "r3"})
			require.Equal(t, []uuid.UUID{f.trips.t.Days[1].Stops[1].ID}, res.ChangedStopIDs, "no day named: today's")
		})
	}
	t.Run("no day today", func(t *testing.T) {
		f := setup(t)
		f.now = time.Date(2027, 1, 20, 10, 0, 0, 0, time.UTC)
		f.svc.d.Meter = failMeter{t}
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.True(t, res.NothingToDo)
		require.Equal(t, "This trip has no day today.", res.Summary)
	})
}

// R-F2: with no city zone, the request's decides; with neither, the fix
// does not guess (no home zone, no UTC) and says so, free.
func TestFixZoneFallsBackToTheRequestOnly(t *testing.T) {
	setup := func(t *testing.T) *fixFixture {
		f := newFixFixture(t, threeStops(), threeStops())
		for i := range f.trips.t.Days {
			d := time.Date(2026, 12, 9+i, 0, 0, 0, 0, time.UTC)
			f.trips.t.Days[i].Date = &d
		}
		f.now = time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC)
		f.store.zones[f.city] = "" // not filled, and no weather to fill it
		return f
	}
	t.Run("the request's zone", func(t *testing.T) {
		f := setup(t)
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne, Timezone: "Asia/Tokyo"})
		require.Equal(t, []uuid.UUID{f.trips.t.Days[1].Stops[2].ID}, res.ChangedStopIDs)
	})
	for name, zone := range map[string]string{"no request zone": "", "a bad request zone": "Mars/Olympus"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.svc.d.Meter = failMeter{t}
			res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne, Timezone: zone})
			require.True(t, res.NothingToDo)
			require.Equal(t, "I can't tell the local time in Lisbon yet.", res.Summary)
			require.Empty(t, f.plans.edits)
		})
	}
}

// lisbonHours is a forecast for 2026-12-10 and 11 in Lisbon: every hour at
// pct, except the hours in wet at their own chance.
func lisbonHours(pct int, wet map[int]int) localcontext.HourlyForecast {
	loc, _ := time.LoadLocation("Europe/Lisbon")
	fc := localcontext.HourlyForecast{Timezone: "Europe/Lisbon"}
	for day := 10; day <= 11; day++ {
		for h := range 24 {
			p := pct
			if v, ok := wet[h]; ok && day == 10 {
				p = v
			}
			fc.Hours = append(fc.Hours, localcontext.HourlyPrecip{At: time.Date(2026, 12, day, h, 0, 0, 0, loc), ProbPct: p})
		}
	}
	return fc
}

func TestFixFillsTheCityZoneForAnyReason(t *testing.T) {
	t.Run("zone empty: one forecast, one fill", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.store.zones[f.city] = ""
		h := &hourlyStub{fc: lisbonHours(0, nil)}
		f.svc.d.Hourly = h
		f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.Equal(t, 1, h.count())
		require.Equal(t, []string{"Europe/Lisbon"}, f.store.sets)
	})
	t.Run("zone set: no forecast for cut one", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		h := &hourlyStub{fc: lisbonHours(0, nil)}
		f.svc.d.Hourly = h
		f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.Zero(t, h.count())
		require.Empty(t, f.store.sets)
	})
	t.Run("zone set: one forecast for rain, at the city centre", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		h := &hourlyStub{fc: lisbonHours(0, nil)}
		f.svc.d.Hourly = h
		f.mustFix(t, trip.DayFixRequest{Reason: trip.FixRaining, Lat: f64(38.7139), Lon: f64(-9.1394)})
		require.Equal(t, 1, h.count())
		require.Equal(t, [][2]float64{lisbonCentre}, h.asked, "never the traveller's position")
		require.Empty(t, f.store.sets)
	})
	t.Run("the filled zone decides today", func(t *testing.T) {
		f := newFixFixture(t, threeStops(), threeStops())
		for i := range f.trips.t.Days {
			d := time.Date(2026, 12, 9+i, 0, 0, 0, 0, time.UTC)
			f.trips.t.Days[i].Date = &d
		}
		f.now = time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC)
		f.store.zones[f.city] = ""
		f.svc.d.Hourly = &hourlyStub{fc: localcontext.HourlyForecast{Timezone: "Asia/Tokyo", Hours: []localcontext.HourlyPrecip{{At: f.now, ProbPct: 0}}}}
		res := f.mustFix(t, trip.DayFixRequest{DayID: f.days[1], Reason: trip.FixCutOne})
		require.Equal(t, []uuid.UUID{f.trips.t.Days[1].Stops[2].ID}, res.ChangedStopIDs)
		require.Equal(t, []string{"Asia/Tokyo"}, f.store.sets)
	})
}

// rainDay is a park in the rain now and a museum this afternoon, with two
// later days a park could move to if they were known dry.
func rainDay(f *fixFixture) [][]trip.TripStop {
	return [][]trip.TripStop{
		{timedStop(f.place("Jardim da Estrela", "Park", 38.7139, -9.16), 600, 60), timedStop(f.place("Museu do Oriente", "Museum", 38.70, -9.17), 900, 60)},
		nil, nil,
	}
}

// Review Focus 3.
func TestFixSurvivesAWeatherFailure(t *testing.T) {
	for name, h := range map[string]*hourlyStub{
		"an error": {err: errors.New("open-meteo hourly status 503")},
		"a hang":   {block: make(chan struct{})},
		"no hours": {fc: localcontext.HourlyForecast{Timezone: "Europe/Lisbon"}},
	} {
		t.Run(name, func(t *testing.T) {
			f2 := newPlacedFixture(t, rainDay)
			f2.svc.d.Hourly = h
			if h.block != nil {
				t.Cleanup(func() { close(h.block) })
			}
			start := time.Now()
			res := f2.mustFix(t, trip.DayFixRequest{Reason: trip.FixRaining})
			require.Less(t, time.Since(start), 3*time.Second)
			require.NotContains(t, kinds(res.Changes), trip.FixMovedDay, "no day is known dry")
			require.False(t, res.NothingToDo, "the tapped hour is wet whatever the forecast")
		})
	}
}

func TestFixRainThresholdIsAPercentage(t *testing.T) {
	run := func(t *testing.T, threshold, pct int) *trip.DayFixResult {
		t.Helper()
		// It is 10:00, so 10 and 11 are wet by the tap; the park is at 15:00.
		g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
			return [][]trip.TripStop{{
				timedStop(f.place("Jardim da Estrela", "Park", 38.7139, -9.16), 900, 60),
				timedStop(f.place("Museu do Oriente", "Museum", 38.70, -9.17), 1020, 60),
			}}
		})
		g.svc.d.Fix.RainThreshold = threshold
		g.svc.d.Hourly = &hourlyStub{fc: lisbonHours(0, map[int]int{15: pct})}
		return g.mustFix(t, trip.DayFixRequest{Reason: trip.FixRaining})
	}
	require.True(t, run(t, 0, 59).NothingToDo, "59% is dry at the default 60")
	wet := run(t, 0, 60)
	require.False(t, wet.NothingToDo, "60% is wet at the default 60")
	require.NotEmpty(t, wet.Changes)
	require.True(t, run(t, 70, 60).NothingToDo, "60% is dry at 70")
}

// R-F1: the 150 m rule reads the position only when it is within an hour's
// walk of today's first OPEN timed stop; a stale or default one picks
// nothing.
func TestClosedStopIgnoresAFarPosition(t *testing.T) {
	start := int32(600)
	castelo := trip.FixStop{ID: uuid.New(), Name: "Castelo", Start: &start, Lat: f64(38.7139), Lon: f64(-9.1335)}
	lello := trip.FixStop{ID: uuid.New(), Name: "Livraria Lello", Lat: f64(41.1469), Lon: f64(-8.6115)}
	in := trip.FixInput{Reason: trip.FixClosed, Days: []trip.FixDayInfo{{Stops: []trip.FixStop{castelo, lello}}}}

	in.Position = &routeorder.Position{Lat: 41.1470, Lon: -8.6116}
	require.Equal(t, uuid.Nil, closedStop(in, "it's closed"), "beside a stop 275 km from the day's first: no position")

	in.Position = &routeorder.Position{Lat: 38.7140, Lon: -9.1336}
	require.Equal(t, castelo.ID, closedStop(in, "it's closed"), "beside the first stop: the 150 m rule")
}

func TestFixClosedResolvesTheNamedStop(t *testing.T) {
	type setup struct {
		f                    *fixFixture
		castelo, azulejo, to uuid.UUID
	}
	build := func(t *testing.T) setup {
		g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
			return [][]trip.TripStop{{
				f.place("Castelo de São Jorge", "Castle", 38.7139, -9.1335),
				f.place("Museu Nacional do Azulejo", "Museum", 38.7247, -9.1136),
				f.place("Time Out Market", "Market", 38.7069, -9.1459),
				// About 150 m from the castle.
				f.place("Miradouro de Santa Luzia", "Viewpoint", 38.7150, -9.1325),
			}}
		})
		d := g.trips.t.Days[0]
		return setup{f: g, castelo: d.Stops[0].ID, azulejo: d.Stops[1].ID, to: d.Stops[2].ID}
	}
	shut := func(names ...string) HeldHours {
		return heldStub{check: func(_ int, s placecheck.Stop) placecheck.Check {
			for _, n := range names {
				if s.Name == n {
					return placecheck.Check{Status: placecheck.StatusChecked, Hours: placecheck.HoursShutThatDay}
				}
			}
			return placecheck.Check{}
		}}
	}
	t.Run("named in the message", func(t *testing.T) {
		s := build(t)
		res := s.f.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, Message: "ugh, the castelo de sao jorge is closed"})
		require.Equal(t, []uuid.UUID{s.castelo}, res.ChangedStopIDs)
	})
	t.Run("the only open stop within 150 m", func(t *testing.T) {
		s := build(t)
		// About 60 m from the azulejo museum, kilometres from the rest.
		res := s.f.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, Message: "it's closed", Lat: f64(38.7252), Lon: f64(-9.1131)})
		require.Equal(t, []uuid.UUID{s.azulejo}, res.ChangedStopIDs)
	})
	t.Run("it's closed with a position is the stop within 150 m", func(t *testing.T) {
		s := build(t)
		s.f.svc.d.Hours = shut("Time Out Market")
		res := s.f.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, Message: "it's closed", Lat: f64(38.7252), Lon: f64(-9.1131)})
		require.Equal(t, []uuid.UUID{s.azulejo}, res.ChangedStopIDs)
	})
	t.Run("an interjection still names nothing", func(t *testing.T) {
		for _, msg := range []string{"ugh, it's closed", "oh no it's closed"} {
			s := build(t)
			res := s.f.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, Message: msg, Lat: f64(38.7252), Lon: f64(-9.1131)})
			require.Equal(t, []uuid.UUID{s.azulejo}, res.ChangedStopIDs, msg)
		}
	})
	t.Run("the only known-shut stop", func(t *testing.T) {
		s := build(t)
		s.f.svc.d.Hours = shut("Time Out Market")
		res := s.f.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, Message: "it's closed"})
		require.Equal(t, []uuid.UUID{s.to}, res.ChangedStopIDs)
	})
	for name, req := range map[string]func(s setup) trip.DayFixRequest{
		"two stops named": func(setup) trip.DayFixRequest {
			return trip.DayFixRequest{Reason: trip.FixClosed, Message: "time out market or the castelo de sao jorge is closed"}
		},
		"two stops within 150 m": func(s setup) trip.DayFixRequest {
			// Between the castle and the miradouro, both close by.
			return trip.DayFixRequest{Reason: trip.FixClosed, Message: "closed", Lat: f64(38.71445), Lon: f64(-9.1330)}
		},
		"two known shut": func(s setup) trip.DayFixRequest {
			s.f.svc.d.Hours = shut("Time Out Market", "Castelo de São Jorge")
			return trip.DayFixRequest{Reason: trip.FixClosed, Message: "closed"}
		},
		"nothing to go on": func(setup) trip.DayFixRequest {
			return trip.DayFixRequest{Reason: trip.FixClosed}
		},
		// R14d: a stop named that is not on today, a position near another
		// open stop, and one known-shut stop: neither fallback is taken.
		"a stop not on today is named": func(s setup) trip.DayFixRequest {
			s.f.svc.d.Hours = shut("Time Out Market")
			return trip.DayFixRequest{Reason: trip.FixClosed, Message: "the Louvre is closed", Lat: f64(38.7252), Lon: f64(-9.1131)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := build(t)
			s.f.svc.d.Meter = failMeter{t}
			res := s.f.mustFix(t, req(s))
			require.True(t, res.NothingToDo)
			require.Equal(t, "Which stop is closed?", res.Summary)
			require.Empty(t, s.f.plans.edits)
			require.Equal(t, 1, s.f.log.releases)
		})
	}
}

func TestFixReplacementReportsTheNewStop(t *testing.T) {
	t.Run("closed", func(t *testing.T) {
		g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
			return [][]trip.TripStop{{
				plain("Breakfast"),
				timedStop(f.place("Museu do Azulejo", "Museum", 38.7247, -9.1136), 840, 90),
				plain("Dinner"),
			}}
		})
		g.finder.found["Museum"] = []locitypes.POIDetailedInfo{cand("Museu Gulbenkian", "Art Museum", 38.737, -9.154)}
		old := g.trips.t.Days[0].Stops[1].ID

		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, StopID: old})

		require.Equal(t, []trip.FixChangeKind{trip.FixReplaced}, kinds(res.Changes))
		ch := res.Changes[0]
		require.Equal(t, old, ch.StopID)
		require.Equal(t, "Museu Gulbenkian", ch.NewStopName)
		require.True(t, ch.HoursUnverified, "no hours are held for a place off the trip")
		require.Equal(t, "Swapped Museu do Azulejo for Museu Gulbenkian. Its hours are not verified.", res.Summary)
		saved := res.Trip.Days[0].Stops[1]
		require.Equal(t, "Museu Gulbenkian", saved.Name)
		require.Equal(t, saved.ID, ch.NewStopID, "the saved trip's id at the old stop's place")
		require.NotEqual(t, old, ch.NewStopID, "never the old stop's id")
		require.Equal(t, int32(840), *saved.StartMinute, "the slot is kept")
		require.Equal(t, []uuid.UUID{ch.NewStopID}, res.AddedStopIDs)
		require.NotContains(t, res.ChangedStopIDs, old, "the old stop is gone")
		require.Nil(t, savedStop(res.Trip, old))
		for _, op := range g.plans.edits[0].ops {
			require.NotEqual(t, trip.StopSkip, op.Kind, "the old stop gets no SKIPPED mark")
			require.Equal(t, uuid.Nil, op.Stop.ID, "the replacement carries no id")
		}
	})
	t.Run("rain: a move before the replacement shifts the day", func(t *testing.T) {
		g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
			return [][]trip.TripStop{
				{
					timedStop(f.place("Jardim da Estrela", "Park", 38.7139, -9.16), 600, 60),
					timedStop(f.place("Parque Eduardo VII", "Park", 38.7287, -9.1527), 660, 60),
				},
				{timedStop(plain("Lunch"), 660, 60)},
				nil,
			}
		})
		// Tomorrow is dry all day; the day after is not in the forecast.
		g.svc.d.Hourly = &hourlyStub{fc: lisbonHours(0, nil)}
		g.finder.found[rainQuery] = []locitypes.POIDetailedInfo{cand("MAAT", "Museum", 38.6957, -9.1940)}
		estrela, parque := g.trips.t.Days[0].Stops[0].ID, g.trips.t.Days[0].Stops[1].ID

		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixRaining})

		require.Equal(t, []trip.FixChangeKind{trip.FixMovedDay, trip.FixReplaced}, kinds(res.Changes))
		require.Equal(t, estrela, res.Changes[0].StopID)
		require.Equal(t, g.days[1], res.Changes[0].ToDayID)
		ch := res.Changes[1]
		require.Equal(t, parque, ch.StopID)
		require.Len(t, res.Trip.Days[0].Stops, 1)
		require.Equal(t, res.Trip.Days[0].Stops[0].ID, ch.NewStopID)
		require.Equal(t, "MAAT", res.Trip.Days[0].Stops[0].Name)
		require.Equal(t, []uuid.UUID{ch.NewStopID}, res.AddedStopIDs)
		require.Equal(t, []uuid.UUID{estrela}, res.ChangedStopIDs)
	})
	t.Run("two replacements never pick the same place", func(t *testing.T) {
		g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
			return [][]trip.TripStop{{
				timedStop(f.place("Jardim da Estrela", "Park", 38.7139, -9.16), 600, 60),
				timedStop(f.place("Parque Eduardo VII", "Park", 38.7287, -9.1527), 660, 60),
			}}
		})
		g.finder.found[rainQuery] = []locitypes.POIDetailedInfo{
			cand("MAAT", "Museum", 38.6957, -9.1940), cand("Museu do Oriente", "Museum", 38.7038, -9.1729),
		}

		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixRaining})

		require.Equal(t, []trip.FixChangeKind{trip.FixReplaced, trip.FixReplaced}, kinds(res.Changes))
		require.NotEqual(t, res.Changes[0].NewStopName, res.Changes[1].NewStopName)
		require.ElementsMatch(t, []uuid.UUID{res.Trip.Days[0].Stops[0].ID, res.Trip.Days[0].Stops[1].ID},
			[]uuid.UUID{res.Changes[0].NewStopID, res.Changes[1].NewStopID})
	})
	t.Run("none found: the else step", func(t *testing.T) {
		g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
			return [][]trip.TripStop{{f.place("Museu do Azulejo", "Museum", 38.7247, -9.1136)}}
		})
		old := g.trips.t.Days[0].Stops[0].ID
		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, StopID: old})
		require.Equal(t, []trip.FixChangeKind{trip.FixSkipped}, kinds(res.Changes))
		require.Equal(t, "Skipped Museu do Azulejo.", res.Summary)
	})
	t.Run("rain, none found: kept, nothing to do", func(t *testing.T) {
		g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
			return [][]trip.TripStop{{timedStop(f.place("Jardim da Estrela", "Park", 38.7139, -9.16), 600, 60)}}
		})
		g.svc.d.Meter = failMeter{t}
		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixRaining})
		require.True(t, res.NothingToDo)
		require.Equal(t, "Kept Jardim da Estrela: nowhere drier to put it.", res.Summary)
	})
}

func TestFixRunsTheDayFinishCheckOnlyAfterASkip(t *testing.T) {
	t.Run("a skip that finishes the day", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.finisher.res = trip.DayFinish{PointsAwarded: 40, DayFinished: true}
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.Equal(t, []uuid.UUID{f.days[0]}, f.finisher.calls)
		require.Equal(t, &trip.DayFinish{PointsAwarded: 40, DayFinished: true}, res.Finish)
	})
	t.Run("a skip that pays a day finished before", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.finisher.res = trip.DayFinish{PointsAwarded: 15}
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.NotNil(t, res.Finish)
		require.Equal(t, &trip.DayFinish{PointsAwarded: 15}, res.Finish)
	})
	t.Run("a skip that does not", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.Len(t, f.finisher.calls, 1)
		require.Nil(t, res.Finish)
	})
	t.Run("a failing check is not the fix's failure", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.finisher.err = errors.New("ledger down")
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.Len(t, f.finisher.calls, 1)
		require.Nil(t, res.Finish)
		require.Len(t, res.Changes, 1)
	})
	t.Run("a retime only", func(t *testing.T) {
		f := newFixFixture(t, []trip.TripStop{timedStop(plain("A"), 540, 60), timedStop(plain("B"), 720, 60)})
		res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixRunningLate})
		require.Equal(t, []trip.FixChangeKind{trip.FixRetimed, trip.FixRetimed}, kinds(res.Changes))
		require.Empty(t, f.finisher.calls)
		require.Nil(t, res.Finish)
	})
}

func TestFixReplayCarriesNoChanges(t *testing.T) {
	f := newFixFixture(t, threeStops())
	first := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
	require.NotEmpty(t, first.Changes)

	second := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})

	require.True(t, second.Replayed)
	require.Empty(t, second.Changes)
	require.Equal(t, first.PriorVersion, second.PriorVersion)
	require.Equal(t, first.AppliedVersion, second.AppliedVersion)
	require.Equal(t, first.Summary, second.Summary)
	require.Equal(t, first.ChangedStopIDs, second.ChangedStopIDs)
	require.Equal(t, first.AddedStopIDs, second.AddedStopIDs)
	require.Equal(t, first.AppliedVersion, second.Trip.Version, "the trip as it is now")
	require.Equal(t, 1, f.meter.spends[UnitEdit])
	require.Len(t, f.plans.edits, 1)

	t.Run("a re-send still in flight is aborted", func(t *testing.T) {
		f := newFixFixture(t, threeStops())
		f.log.rows[f.uid.String()+"r1"] = &EditRecord{TripID: f.tid}
		_, err := f.fix(trip.DayFixRequest{Reason: trip.FixCutOne})
		var ce *connect.Error
		require.ErrorAs(t, err, &ce)
		require.Equal(t, connect.CodeAborted, ce.Code())
		require.Equal(t, "Still working on your last message. Try again in a moment.", ce.Message())
		require.Empty(t, f.plans.edits)
	})
}

func TestFixCappedUserWritesNothing(t *testing.T) {
	f := newFixFixture(t, threeStops())
	f.meter.refuse[UnitEdit] = &LimitError{Unit: UnitEdit, Plan: "free", Limit: 5}

	_, err := f.fix(trip.DayFixRequest{Reason: trip.FixCutOne})

	var le *LimitError
	require.ErrorAs(t, err, &le)
	require.Empty(t, f.plans.edits)
	require.Zero(t, f.meter.refunds[UnitEdit])
	require.Equal(t, 1, f.log.releases)
	require.Empty(t, f.log.rows)
}

func TestFixNilMeterFailsClosed(t *testing.T) {
	f := newFixFixture(t, threeStops())
	f.svc.d.Meter = nil
	_, err := f.fix(trip.DayFixRequest{Reason: trip.FixCutOne})
	require.ErrorIs(t, err, ErrNoMeter)
	require.Empty(t, f.plans.edits)
	require.Equal(t, 1, f.log.releases)
}

// logBuffer is what slog's JSON handler wrote, as a production log would
// hold it: pointers followed, groups and attributes included.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Split(strings.TrimSpace(l.b.String()), "\n")
}

// fixSpans keeps every span ended while it is installed.
type fixSpans struct {
	mu    sync.Mutex
	spans []sdktrace.ReadOnlySpan
}

func (c *fixSpans) ExportSpans(_ context.Context, s []sdktrace.ReadOnlySpan) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spans = append(c.spans, s...)
	return nil
}

func (c *fixSpans) Shutdown(context.Context) error { return nil }

func TestFixKeepsPositionOutOfLogsAndSpans(t *testing.T) {
	catch := &fixSpans{}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(catch))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(context.Background())
	})
	logs := &logBuffer{}
	lat, lon := f64(38.7139), f64(-9.1394)
	digits := regexp.MustCompile(`[0-9]`)

	reqs := map[string]trip.DayFixRequest{
		"late":   {Reason: trip.FixRunningLate},
		"rain":   {Reason: trip.FixRaining},
		"closed": {Reason: trip.FixClosed, Message: "it's closed"},
		"cut":    {Reason: trip.FixCutOne},
	}
	for name, req := range reqs {
		t.Run(name, func(t *testing.T) {
			g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
				return [][]trip.TripStop{{
					timedStop(f.place("Sé de Lisboa", "Cathedral", 38.7098, -9.1334), 540, 60),
					timedStop(f.place("Jardim da Estrela", "Park", 38.7139, -9.1395), 600, 60),
					timedStop(f.place("Museu do Oriente", "Museum", 38.7038, -9.1729), 840, 90),
				}, nil}
			})
			g.svc.d.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{
				Level: slog.LevelDebug,
				// The clock's fractions of a second could read as a coordinate.
				ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
					if len(groups) == 0 && a.Key == slog.TimeKey {
						return slog.Attr{}
					}
					return a
				},
			}))
			g.svc.d.Hourly = &hourlyStub{err: errors.New("weather down")}
			g.finder.fail = map[string]error{"Park": errors.New("search down"), rainQuery: errors.New("search down")}
			g.finisher.err = errors.New("ledger down")
			g.svc.d.EditLog = nil
			req.Lat, req.Lon = lat, lon
			res := g.mustFix(t, req)
			// Stored wording holds no number at all: no coordinate, no
			// distance, no minutes that hold a walk (R12b).
			require.NotEmpty(t, res.Summary)
			for _, x := range append([]string{res.Summary}, whys(res.Changes)...) {
				require.False(t, digits.MatchString(x), "stored wording %q", x)
				require.NotContains(t, x, "min", "stored wording %q", x)
			}
		})
	}

	lines := logs.lines()
	require.NotEmpty(t, lines[0], "the fix logs what it did")
	for _, l := range lines {
		require.NotContains(t, l, "38.71", l)
		require.NotContains(t, l, "9.13", l)
	}
	catch.mu.Lock()
	defer catch.mu.Unlock()
	require.NotEmpty(t, catch.spans, "the fix is traced")
	for _, s := range catch.spans {
		texts := []string{s.Name()}
		for _, a := range s.Attributes() {
			texts = append(texts, string(a.Key)+"="+a.Value.String())
		}
		for _, e := range s.Events() {
			texts = append(texts, e.Name)
			for _, a := range e.Attributes {
				texts = append(texts, string(a.Key)+"="+a.Value.String())
			}
		}
		for _, x := range texts {
			require.NotContains(t, x, "38.71", x)
			require.NotContains(t, x, "9.13", x)
		}
	}
}

func TestFixEditFillsTheEditResult(t *testing.T) {
	tid := uuid.New()
	tr := &trip.Trip{ID: tid, Version: 4}
	r := &trip.DayFixResult{
		Trip: tr, PriorVersion: 3, AppliedVersion: 4, Summary: "Skipped C.",
		Changes:      []trip.FixChange{{Kind: trip.FixSkipped}},
		Finish:       &trip.DayFinish{DayFinished: true},
		AddedStopIDs: []uuid.UUID{uuid.New()}, ChangedStopIDs: []uuid.UUID{uuid.New()},
	}
	got := FixEdit(r, tid)
	require.True(t, got.Fix)
	require.Equal(t, tr, got.Trip)
	require.Equal(t, r.Changes, got.Changes)
	require.Equal(t, r.Finish, got.Finish)
	require.Equal(t, r.AddedStopIDs, got.AddedStopIDs)
	require.Equal(t, r.ChangedStopIDs, got.ChangedStopIDs)
	require.Equal(t, int64(3), got.PriorVersion)
	require.Equal(t, int64(4), got.AppliedVersion)

	none := FixEdit(&trip.DayFixResult{Trip: tr, PriorVersion: 4, AppliedVersion: 4, NothingToDo: true, Summary: "x"}, tid)
	require.True(t, none.Fix)
	require.True(t, none.NothingToDo)
	require.Nil(t, none.Trip, "nothing written")
}

// tickInSave is a save that met a tick between its reload and its mark:
// the save goes through and keeps the traveller's mark (trip/repository.go).
type tickInSave struct {
	*fakePlans
	stop uuid.UUID
}

func (p *tickInSave) EditStops(ctx context.Context, userID, tripID uuid.UUID, base int64, meta trip.EditMeta, ops []trip.StopOp) (*trip.Trip, error) {
	saved, err := p.fakePlans.EditStops(ctx, userID, tripID, base, meta, ops)
	if err != nil {
		return nil, err
	}
	saved.Days = append([]trip.TripDay(nil), saved.Days...)
	for i := range saved.Days {
		saved.Days[i].Stops = append([]trip.TripStop(nil), saved.Days[i].Stops...)
		for k := range saved.Days[i].Stops {
			if saved.Days[i].Stops[k].ID == p.stop {
				saved.Days[i].Stops[k].Status = trip.StopStatusDone
			}
		}
	}
	return saved, nil
}

func TestFixDropsASkipATickBeatInTheSave(t *testing.T) {
	// It is 10:00 and the day began at 09:00: the shift is an hour, and the
	// 23:30 stop cannot move past midnight or to another day, so it is skipped.
	f := newFixFixture(t, []trip.TripStop{timedStop(plain("Castle"), 540, 60), timedStop(plain("Fado"), 1410, 20)})
	castle, fado := f.trips.t.Days[0].Stops[0].ID, f.trips.t.Days[0].Stops[1].ID
	f.svc.d.Plans = &tickInSave{fakePlans: f.plans, stop: fado}

	res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixRunningLate})

	require.Len(t, f.plans.edits, 1)
	require.Contains(t, opKinds(f.plans.edits[0].ops), trip.StopSkip, "the plan skipped the late stop")
	require.Equal(t, []trip.FixChangeKind{trip.FixRetimed}, kinds(res.Changes), "no change for the ticked stop")
	require.Equal(t, []uuid.UUID{castle}, res.ChangedStopIDs)
	require.NotContains(t, res.Summary, "Fado")
	require.NotEqual(t, f.plans.edits[0].meta.Summary, res.Summary, "the summary is rebuilt")
	require.Empty(t, f.finisher.calls, "no skip stood")
}

// R12c: the only skip of a fix beaten in the save. The version was written
// (the client refetches it), but nothing was fixed: the unit is refunded and
// the answer is nothing to do, in the planner's words or, with none, a
// sentence of the orchestrator's.
func TestFixWhoseOnlySkipATickBeatIsFree(t *testing.T) {
	f := newFixFixture(t, threeStops())
	c := f.trips.t.Days[0].Stops[2].ID
	f.svc.d.Plans = &tickInSave{fakePlans: f.plans, stop: c}

	res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})

	require.True(t, res.NothingToDo)
	require.Equal(t, "Nothing to change now.", res.Summary)
	require.Empty(t, res.Changes)
	require.Empty(t, res.ChangedStopIDs)
	require.Equal(t, int64(3), res.PriorVersion)
	require.Equal(t, int64(4), res.AppliedVersion, "the written version, so the client refetches")
	require.Equal(t, int64(4), res.Trip.Version)
	require.Equal(t, 1, f.meter.spends[UnitEdit])
	require.Equal(t, 1, f.meter.refunds[UnitEdit])
	require.True(t, f.meter.refundCtxOK)
	require.Empty(t, f.finisher.calls)
	require.Equal(t, 1, f.log.releases)
}

// R12d: a tick on the stop the plan replaces, between the load and the
// save, refuses the write; the replan sees the stop DONE and leaves it.
func TestFixReplansWhenATickHitsTheReplacedStop(t *testing.T) {
	g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
		return [][]trip.TripStop{{plain("Breakfast"), f.place("Museu do Azulejo", "Museum", 38.7247, -9.1136)}}
	})
	g.finder.found["Museum"] = []locitypes.POIDetailedInfo{cand("Museu Gulbenkian", "Art Museum", 38.737, -9.154)}
	museum := g.trips.t.Days[0].Stops[1].ID
	r := &racingPlans{fakePlans: g.plans, before: func(call int) {
		if call == 1 {
			days := append([]trip.TripDay(nil), g.trips.t.Days...)
			days[0].Stops = append([]trip.TripStop(nil), days[0].Stops...)
			days[0].Stops[1].Status = trip.StopStatusDone
			g.trips.t.Days = days
		}
	}}
	g.svc.d.Plans = r

	res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixClosed, StopID: museum})

	require.Equal(t, 1, r.calls, "the replan has nothing to write")
	require.Equal(t, []trip.StopOpKind{trip.StopReplace}, opKinds(g.plans.edits[0].ops))
	require.True(t, res.NothingToDo)
	require.Equal(t, "Museu do Azulejo is already done.", res.Summary)
	require.Equal(t, 1, g.meter.spends[UnitEdit])
	require.Equal(t, 1, g.meter.refunds[UnitEdit])
	s := savedStop(res.Trip, museum)
	require.NotNil(t, s, "the visited stop is still on the trip")
	require.Equal(t, trip.StopStatusDone, s.Status)
}

func whys(cs []trip.FixChange) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Why
	}
	return out
}

// Decision 4: a co-planner's typed fix is a fix_day card for the owner.
func TestFixTurnFromACoPlannerSuggests(t *testing.T) {
	g := newFixTogether(t, threeStops())
	g.svc.d.Meter = failMeter{t}
	lat, lon := 38.7, -9.14

	res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{
		UserID: g.co, TripID: g.tid, Reason: trip.FixCutOne, Message: "cut one", Lat: &lat, Lon: &lon,
	})

	require.NoError(t, err)
	require.True(t, res.Fix)
	require.True(t, res.AwaitsOwner)
	require.Equal(t, "Sent to the trip's planner.", res.Summary)
	require.Nil(t, res.Trip, "no write")
	require.Equal(t, int64(3), res.PriorVersion)
	require.Equal(t, int64(3), res.AppliedVersion)
	require.Len(t, res.Proposals, 1)
	p := res.Proposals[0]
	require.Equal(t, Action{Kind: KindFixDay, Reason: "cut_one", DayID: g.days[0].String()}, p.Action)
	require.Equal(t, "Fix today: cut one stop.", p.Summary)
	require.Equal(t, SourceChat, p.Source)
	require.Equal(t, StatusPending, g.board.byID[p.ID].Status)
	require.Empty(t, g.plans.edits, "no write")
	require.Len(t, g.notify.sent, 1, "the owner hears once")
	require.Equal(t, []uuid.UUID{g.uid}, g.notify.sent[0].to)
	require.Equal(t, "Ana suggested: Fix today: cut one stop.", g.notify.sent[0].body)

	t.Run("closed names the stop from the message", func(t *testing.T) {
		b := g.trips.t.Days[0].Stops[1].ID
		res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{
			UserID: g.co, TripID: g.tid, Reason: trip.FixClosed, Message: "b is closed",
		})
		require.NoError(t, err)
		require.Len(t, res.Proposals, 1)
		require.Equal(t, b.String(), res.Proposals[0].Action.StopID)
		require.Equal(t, "Fix today: B is closed.", res.Proposals[0].Summary)
	})
	t.Run("closed naming nothing asks", func(t *testing.T) {
		before := len(g.board.byID)
		res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{
			UserID: g.co, TripID: g.tid, Reason: trip.FixClosed, Message: "it's closed", Lat: &lat, Lon: &lon,
		})
		require.NoError(t, err)
		require.True(t, res.NothingToDo)
		require.Equal(t, "Which stop is closed?", res.Summary)
		require.Empty(t, res.Proposals)
		require.Len(t, g.board.byID, before)
	})
	t.Run("a viewer", func(t *testing.T) {
		before := len(g.board.byID)
		_, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: g.viewer, TripID: g.tid, Reason: trip.FixCutOne})
		require.ErrorIs(t, err, trip.ErrNotFound)
		require.Len(t, g.board.byID, before)
	})
	t.Run("flag off", func(t *testing.T) {
		g.svc.d.Fix.Enabled = false
		defer func() { g.svc.d.Fix.Enabled = true }()
		_, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: g.co, TripID: g.tid, Reason: trip.FixCutOne})
		require.ErrorIs(t, err, trip.ErrFixOff)
	})
}

// R-F4 (provisional): two and a half hours behind is a free note, not a shift.
func TestFixMoreThanTwoHoursLateIsFree(t *testing.T) {
	f := newFixFixture(t, []trip.TripStop{timedStop(plain("A"), 450, 60), timedStop(plain("B"), 720, 60)})
	f.svc.d.Meter = failMeter{t}
	res := f.mustFix(t, trip.DayFixRequest{Reason: trip.FixRunningLate})
	require.True(t, res.NothingToDo)
	require.Equal(t, "That's more than two hours behind. Tick off what you've done, then try again.", res.Summary)
	require.Empty(t, f.plans.edits)
}
