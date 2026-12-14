package tripaction

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

func TestFixPhrase(t *testing.T) {
	tests := []struct {
		msg    string
		reason trip.FixReason
		ok     bool
	}{
		{"we're running late, fix the afternoon", trip.FixRunningLate, true},
		{"It's RAINING", trip.FixRaining, true},
		{"the castle is closed", trip.FixClosed, true},
		{"too much today, drop one", trip.FixCutOne, true},
		{"add a late dinner", 0, false},
		// Review Focus 1: a question, another day, an ordinary edit beside it.
		{"is the Louvre closed on Mondays?", 0, false},
		{"will it be raining tomorrow?", 0, false},
		{"closed captions", 0, false},
		{"add a museum in case it's raining tomorrow", 0, false},
		{"drop one of the museums on day 3", 0, false},
		{"the castle is closed on monday", 0, false},
		{"the castle is closed, swap it for a museum", 0, false},
		// R14a: other days.
		{"drop one on the last day", 0, false},
		{"too many stops on the final day", 0, false},
		{"the castle is closed on the 24th", 0, false},
		{"the castle is closed on 24 December", 0, false},
		{"its raining next week", 0, false},
		{"it's raining all weekend", 0, false},
		{"the market was closed the day before", 0, false},
		{"we may be late, it's raining", trip.FixRaining, true},
		{"the castle is closed on 3 may", 0, false},
		// R14b: cut one with an object is an ordinary edit.
		{"drop one of the museums", 0, false},
		{"skip one museum", 0, false},
		{"cut one hour from lunch", 0, false},
		{"drop one stop", trip.FixCutOne, true},
		{"cut one please", trip.FixCutOne, true},
		{"skip one today", trip.FixCutOne, true},
		// R14d: pouring is rain only as rain.
		{"pouring wine at the tasting", 0, false},
		{"it's pouring", trip.FixRaining, true},
		{"pouring rain here", trip.FixRaining, true},
		{"it's pouring down", trip.FixRaining, true},
		// R14e: dictated questions.
		{"is it raining", 0, false},
		{"will it be pouring rain", 0, false},
		{"can you drop one", 0, false},
		// Follow-ups: "next" is another day only before a time word; a
		// cut-one with an object blocks every reason.
		{"the next stop is closed", trip.FixClosed, true},
		{"skip the next stop", 0, false},
		{"its raining next monday", 0, false},
		{"closed next 3 days", 0, false},
		{"it's raining, skip one museum", 0, false},
		// R-F3: negation and past tense never fix today.
		{"it stopped raining", 0, false},
		{"glad it's not raining, what a day", 0, false},
		{"it was raining this morning but fine now", 0, false},
		{"good thing we're not running late", 0, false},
		{"not too much today", 0, false},
		{"sorry we were late", 0, false},
		{"it is no longer raining", 0, false},
		{"it isn't raining", 0, false},
		{"we weren't running late", 0, false},
		{"it never rains, it's pouring", 0, false},
		// R-FW1: a hope, a condition or a "don't" is not a fix now.
		{"if it's raining later let me know", 0, false},
		{"hope we don't end up running late", 0, false},
		{"hope it isn't too much today", 0, false},
		{"in case it's raining, what's indoors", 0, false},
		{"we're running late unless the bus comes", 0, false},
		{"it doesn't look like it's raining", 0, false},
		{"don't think the castle is closed", 0, false},
		{"we won't be running late", 0, false},
		// R-F3: a closed message with a date, or with anything after the
		// closed phrase but the end of its clause, today, now or again.
		{"the Louvre is closed on the 24", 0, false},
		{"heads up the castle is closed 12/24", 0, false},
		{"the bridge is closed to cars so we walked", 0, false},
		{"the castle is closed at 5", 0, false},
		// R-F3: rows that must still match.
		{"ugh, it's closed", trip.FixClosed, true},
		{"oh no it's closed", trip.FixClosed, true},
		{"the castle is closed today", trip.FixClosed, true},
		{"the castle is closed now", trip.FixClosed, true},
		{"the castle is closed again, ugh", trip.FixClosed, true},
		{"the castle is closed. damn", trip.FixClosed, true},
		{"we're late", trip.FixRunningLate, true},
		{"I'm late", trip.FixRunningLate, true},
		{"it is pouring", trip.FixRaining, true},
		{"its closed", trip.FixClosed, true},
		{"We’re running late", trip.FixRunningLate, true},
	}
	for _, tc := range tests {
		t.Run(tc.msg, func(t *testing.T) {
			reason, ok := FixPhrase(tc.msg)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.reason, reason)
		})
	}
}

// routeFixStore is a FixStore whose DaysBetween answers days and counts its calls.
type routeFixStore struct {
	mu    sync.Mutex
	days  []DatedDay
	calls int
	from  time.Time
	to    time.Time
}

func (f *routeFixStore) CityZone(context.Context, uuid.UUID) (string, *float64, *float64, error) {
	return "", nil, nil, nil
}

func (f *routeFixStore) SetCityZone(context.Context, uuid.UUID, string) error { return nil }

func (f *routeFixStore) DaysBetween(_ context.Context, _ uuid.UUID, from, to time.Time) ([]DatedDay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.from, f.to = from, to
	return f.days, nil
}

func TestRouteFix(t *testing.T) {
	user := uuid.New()
	// 2026-12-01 12:00 UTC: today is 2026-12-01 in Lisbon and in UTC.
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tomorrow := today.AddDate(0, 0, 1)
	lisbon, porto := kept("Lisbon · 3 days", "Lisbon", 1), kept("Porto", "Porto", 2)
	tokyo := kept("Tokyo", "Tokyo", 3)
	rome := kept("Rome", "Rome", 5)
	dayOf := func(s trip.TripSummary, date time.Time, zone string) DatedDay {
		return DatedDay{Trip: s, DayID: uuid.New(), Date: date, CityZone: zone}
	}
	lisbonToday := dayOf(lisbon, today, "Europe/Lisbon")
	portoToday := dayOf(porto, today, "Europe/Lisbon")
	// At 12:00 UTC it is 21:00 on 2026-12-01 in Tokyo: a day dated
	// 2026-12-02 there is tomorrow.
	tokyoTomorrow := dayOf(tokyo, tomorrow, "Asia/Tokyo")
	// At 12:00 UTC it is 02:00 on 2026-12-02 in Kiritimati (UTC+14): a day
	// dated 2026-12-01 is today in UTC only, yesterday in its city.
	kiritimati := dayOf(kept("Kiritimati", "Kiritimati", 4), today, "Pacific/Kiritimati")

	tests := []struct {
		name   string
		msg    string
		days   []DatedDay
		owned  []trip.TripSummary
		bound  uuid.UUID
		kind   RouteKind
		trip   uuid.UUID
		reason trip.FixReason
		cands  []uuid.UUID
		// off is the kind with the flag off: today's routing.
		off RouteKind
	}{
		{
			name: "one trip today", msg: "we're running late", days: []DatedDay{lisbonToday}, owned: []trip.TripSummary{lisbon},
			kind: RouteFix, trip: lisbon.ID, reason: trip.FixRunningLate, off: RouteSearch,
		},
		{
			name: "drop one is a fix, not an edit", msg: "drop one", days: []DatedDay{lisbonToday}, owned: []trip.TripSummary{lisbon},
			kind: RouteFix, trip: lisbon.ID, reason: trip.FixCutOne, off: RouteSearch,
		},
		{
			name: "no trip today is a search", msg: "it's raining", days: []DatedDay{tokyoTomorrow}, owned: []trip.TripSummary{tokyo},
			kind: RouteSearch, off: RouteSearch,
		},
		{
			name: "two trips today is a pick", msg: "it's raining", days: []DatedDay{lisbonToday, portoToday},
			owned: []trip.TripSummary{lisbon, porto}, kind: RoutePick, cands: []uuid.UUID{lisbon.ID, porto.ID}, off: RouteSearch,
		},
		{
			name: "bound, a day today", msg: "it's raining", days: []DatedDay{lisbonToday}, bound: lisbon.ID,
			kind: RouteFix, trip: lisbon.ID, reason: trip.FixRaining, off: RouteEdit,
		},
		{
			name: "bound, no day today", msg: "it's raining", days: []DatedDay{lisbonToday}, bound: porto.ID,
			kind: RouteEdit, trip: porto.ID, off: RouteEdit,
		},
		{
			name: "bound, another day named", msg: "drop one of the museums on day 3", days: []DatedDay{lisbonToday}, bound: lisbon.ID,
			kind: RouteEdit, trip: lisbon.ID, off: RouteEdit,
		},
		{
			name: "today in UTC only, not in its city", msg: "it's raining", days: []DatedDay{kiritimati}, owned: []trip.TripSummary{kiritimati.Trip},
			kind: RouteSearch, off: RouteSearch,
		},
		// R14c: a message that names another of the caller's trips is never
		// a fix of the one dated today.
		{
			// An ordinary edit of Rome, never a fix of Lisbon.
			name: "another trip named: drop one", msg: "drop one from my Rome trip", days: []DatedDay{lisbonToday},
			owned: []trip.TripSummary{lisbon, rome}, kind: RouteEdit, trip: rome.ID, off: RouteEdit,
		},
		{
			name: "another trip named: raining", msg: "it's raining on my Rome trip", days: []DatedDay{lisbonToday},
			owned: []trip.TripSummary{lisbon, rome}, kind: RouteSearch, off: RouteSearch,
		},
		{
			name: "today's trip named", msg: "it's raining on my Lisbon trip", days: []DatedDay{lisbonToday},
			owned: []trip.TripSummary{lisbon, rome}, kind: RouteFix, trip: lisbon.ID, reason: trip.FixRaining, off: RouteSearch,
		},
		{
			name: "two days of one trip is one trip", msg: "cut one", days: []DatedDay{lisbonToday, dayOf(lisbon, today, "Europe/Lisbon")},
			owned: []trip.TripSummary{lisbon}, kind: RouteFix, trip: lisbon.ID, reason: trip.FixCutOne, off: RouteSearch,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, on := range []bool{true, false} {
				store := &routeFixStore{days: tc.days}
				s := NewService(Deps{
					Owned: &fakeOwned{trips: tc.owned}, SessionTrips: fakeSessionTrips{},
					Fix: FixConfig{Enabled: on}, FixStore: store,
					Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return routeNow },
				})
				got, err := s.Route(context.Background(), RouteInput{UserID: user, TripID: tc.bound, Message: tc.msg})
				require.NoError(t, err)
				if !on {
					assert.Equal(t, tc.off, got.Kind, "flag off: today's routing")
					assert.Zero(t, got.Reason)
					assert.Zero(t, store.calls, "flag off: DaysBetween is never called")
					continue
				}
				assert.Equal(t, tc.kind, got.Kind)
				if tc.trip != uuid.Nil {
					assert.Equal(t, tc.trip, got.TripID)
				}
				assert.Equal(t, tc.reason, got.Reason)
				if tc.cands != nil {
					var ids []uuid.UUID
					for _, c := range got.Candidates {
						ids = append(ids, c.ID)
					}
					assert.ElementsMatch(t, tc.cands, ids)
				}
				if store.calls > 0 {
					assert.Equal(t, today.AddDate(0, 0, -1), store.from, "UTC today - 1")
					assert.Equal(t, today.AddDate(0, 0, 1), store.to, "UTC today + 1")
				}
			}
		})
	}
}

// A message with no fix phrase never reads the dated days, flag on or off.
func TestRouteFixReadsNothingWithoutAPhrase(t *testing.T) {
	store := &routeFixStore{}
	s := NewService(Deps{
		Owned: &fakeOwned{}, SessionTrips: fakeSessionTrips{}, Fix: FixConfig{Enabled: true}, FixStore: store,
		Now: func() time.Time { return routeNow },
	})
	got, err := s.Route(context.Background(), RouteInput{UserID: uuid.New(), Message: "add a rooftop bar to my trip"})
	require.NoError(t, err)
	assert.Equal(t, RouteSearch, got.Kind)
	assert.Zero(t, store.calls)
}

// R-F2: a day whose city has no stored zone is never routed as a fix: the
// router asks for no forecast and does not guess from the home zone or UTC.
func TestRouteFixNeedsTheCitysStoredZone(t *testing.T) {
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	lisbon := kept("Lisbon", "Lisbon", 1)
	for zone, want := range map[string]RouteKind{
		"": RouteSearch, "Local": RouteSearch, "Mars/Base": RouteSearch,
		"Europe/Lisbon": RouteFix, "Pacific/Kiritimati": RouteSearch,
	} {
		store := &routeFixStore{days: []DatedDay{{Trip: lisbon, DayID: uuid.New(), Date: today, CityZone: zone}}}
		s := NewService(Deps{
			Owned: &fakeOwned{trips: []trip.TripSummary{lisbon}}, SessionTrips: fakeSessionTrips{},
			Fix: FixConfig{Enabled: true}, FixStore: store, Now: func() time.Time { return routeNow },
		})
		got, err := s.Route(context.Background(), RouteInput{UserID: uuid.New(), Message: "it's pouring"})
		require.NoError(t, err)
		assert.Equal(t, want, got.Kind, "city zone %q", zone)

		// Bound to the trip, it is an ordinary edit, never a fix.
		got, err = s.Route(context.Background(), RouteInput{UserID: uuid.New(), TripID: lisbon.ID, Message: "it's pouring"})
		require.NoError(t, err)
		if want == RouteFix {
			assert.Equal(t, RouteFix, got.Kind)
		} else {
			assert.Equal(t, RouteEdit, got.Kind, "bound, city zone %q", zone)
		}
	}
}

// editFix runs msg through Edit in edit mode with the model answering reply.
func (f *fixFixture) editFix(t *testing.T, user uuid.UUID, reply string) (*EditResult, error) {
	t.Helper()
	f.svc.d.LLM = &scripted{replies: []string{reply}}
	return f.svc.Edit(context.Background(), EditRequest{
		UserID: user, TripID: f.tid, Message: "ugh, today is too much", RequestID: "e1",
		EditMode: true, AutoApply: true,
	})
}

func TestEditHandsAFixToTheFixerOnce(t *testing.T) {
	f := newFixFixture(t, threeStops(), nil)
	c := f.trips.t.Days[0].Stops[2].ID
	gen := &scripted{replies: []string{`{"actions":[{"kind":"add_stop","place":"a bar"},{"kind":"fix_day","reason":"cut_one"}]}`}}
	f.svc.d.LLM = gen

	res, err := f.svc.Edit(context.Background(), EditRequest{
		UserID: f.uid, TripID: f.tid, Message: "too much today", RequestID: "e1", EditMode: true, AutoApply: true,
	})
	require.NoError(t, err)
	require.Contains(t, gen.prompts[0], `"kind":"fix_day"`, "the trip has a day today: the kind is offered")

	require.Equal(t, 1, f.meter.spends[UnitEdit], "one spend: the fix's")
	require.Zero(t, f.meter.refunds[UnitEdit])
	require.Len(t, f.plans.edits, 1, "one write")
	require.Equal(t, trip.FixSource, f.plans.edits[0].meta.Source)
	require.True(t, res.Fix)
	require.False(t, res.NothingToDo)
	require.False(t, res.Empty())
	require.NotNil(t, res.Trip)
	require.Equal(t, []trip.FixChangeKind{trip.FixSkipped}, kinds(res.Changes))
	require.Equal(t, c, res.Changes[0].StopID)
	require.Equal(t, []uuid.UUID{c}, res.ChangedStopIDs)
	require.Equal(t, "Skipped C.", res.Summary)
	require.Equal(t, int64(3), res.PriorVersion)
	require.Equal(t, int64(4), res.AppliedVersion)

	rec := f.log.rows[f.uid.String()+"e1"]
	require.NotNil(t, rec, "Edit's own claim records the turn")
	require.True(t, rec.Finished)
	require.Equal(t, "Skipped C.", rec.Summary)
	require.Equal(t, []uuid.UUID{c}, rec.ChangedStopIDs)
	require.Zero(t, f.log.releases)

	// A re-send replays: no second spend, no second write.
	f.svc.d.LLM = failGen{t}
	again, err := f.svc.Edit(context.Background(), EditRequest{
		UserID: f.uid, TripID: f.tid, Message: "too much today", RequestID: "e1", EditMode: true, AutoApply: true,
	})
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Equal(t, 1, f.meter.spends[UnitEdit])
	require.Len(t, f.plans.edits, 1)
}

func TestEditFixClosedTakesTheNamedStopOfToday(t *testing.T) {
	f := newFixFixture(t, threeStops(), []trip.TripStop{plain("D")})
	b := f.trips.t.Days[0].Stops[1].ID

	res, err := f.editFix(t, f.uid, `{"actions":[{"kind":"fix_day","reason":"closed","stop_name":"B"}]}`)
	require.NoError(t, err)
	require.True(t, res.Fix)
	require.NotEmpty(t, res.Changes)
	require.Equal(t, b, res.Changes[0].StopID)
	require.Equal(t, 1, f.meter.spends[UnitEdit])
}

func TestEditFixNeverTakesAStopOfAnotherDay(t *testing.T) {
	f := newFixFixture(t, threeStops(), []trip.TripStop{plain("D")})
	d := f.trips.t.Days[1].Stops[0].ID

	res, err := f.editFix(t, f.uid, `{"actions":[{"kind":"fix_day","reason":"closed","stop_name":"D"}]}`)
	require.NoError(t, err)
	require.True(t, res.Fix)
	for _, c := range res.Changes {
		require.NotEqual(t, d, c.StopID, "a stop on another day is never the closed one")
	}
	for _, e := range f.plans.edits {
		for _, op := range e.ops {
			require.NotEqual(t, d, op.StopID)
		}
	}
}

func TestEditFixWithNothingToDoReleasesAndChargesNothing(t *testing.T) {
	f := newFixFixture(t, []trip.TripStop{timedStop(plain("A"), 600, 60), timedStop(plain("B"), 720, 60)})
	f.svc.d.Meter = failMeter{t}

	res, err := f.editFix(t, f.uid, `{"actions":[{"kind":"fix_day","reason":"running_late"}]}`)
	require.NoError(t, err)
	require.True(t, res.Fix)
	require.True(t, res.NothingToDo)
	require.False(t, res.Empty(), "a fix is always answered")
	require.Equal(t, "You're on time. Nothing to fix.", res.Summary)
	require.Nil(t, res.Trip, "nothing written")
	require.Empty(t, f.plans.edits)
	require.Equal(t, 1, f.log.releases, "the claim is released")
	require.Empty(t, f.log.rows)
}

func TestEditFixErrorReleasesTheClaim(t *testing.T) {
	f := newFixFixture(t, threeStops())
	f.plans.fail = errors.New("db down")

	_, err := f.editFix(t, f.uid, `{"actions":[{"kind":"fix_day","reason":"cut_one"}]}`)
	require.Error(t, err)
	require.Equal(t, 1, f.meter.spends[UnitEdit])
	require.Equal(t, 1, f.meter.refunds[UnitEdit], "the fix refunds its own spend")
	require.Equal(t, 1, f.log.releases)
	require.Empty(t, f.log.rows)
}

func TestEditOffersNoFixWithoutADayToday(t *testing.T) {
	f := newFixFixture(t, threeStops())
	f.now = f.now.AddDate(0, 0, 2) // the trip's one day is two days ago
	gen := &scripted{replies: []string{`{"actions":[{"kind":"fix_day","reason":"cut_one"}]}`}}
	f.svc.d.LLM = gen
	f.svc.d.Meter = failMeter{t}

	res, err := f.svc.Edit(context.Background(), EditRequest{UserID: f.uid, TripID: f.tid, Message: "cut one", EditMode: true, AutoApply: true})
	require.NoError(t, err)
	require.NotContains(t, gen.prompts[0], "fix_day")
	require.True(t, res.Empty(), "the fix is dropped: nothing asked for")
	require.Empty(t, f.plans.edits)
}

func TestEditOffersNoFixWithTheFlagOff(t *testing.T) {
	f := newFixFixture(t, threeStops())
	f.svc.d.Fix.Enabled = false
	gen := &scripted{replies: []string{`{"actions":[{"kind":"fix_day","reason":"cut_one"}]}`}}
	f.svc.d.LLM = gen
	f.svc.d.Meter = failMeter{t}

	res, err := f.svc.Edit(context.Background(), EditRequest{UserID: f.uid, TripID: f.tid, Message: "cut one", EditMode: true, AutoApply: true})
	require.NoError(t, err)
	require.NotContains(t, gen.prompts[0], "fix_day")
	require.True(t, res.Empty())
}

// Decision 4 on the Edit path: a co-planner's extracted fix_day is the same
// fix_day card FixTurn makes, not an error. It spends nothing and writes
// nothing; the turn's claim records the card, so a re-send replays it.
func TestEditFixByACoPlannerIsACard(t *testing.T) {
	g := newFixTogether(t, threeStops())
	b := g.trips.t.Days[0].Stops[1].ID
	g.svc.d.Meter = failMeter{t}
	g.svc.d.LLM = &scripted{replies: []string{`{"actions":[{"kind":"fix_day","reason":"closed","stop_name":"B"}]}`}}
	req := EditRequest{
		UserID: g.co, TripID: g.tid, Message: "ugh, today is too much", RequestID: "e1",
		EditMode: true, AutoApply: true,
	}

	res, err := g.svc.Edit(context.Background(), req)

	require.NoError(t, err)
	require.True(t, res.Fix)
	require.True(t, res.AwaitsOwner)
	require.False(t, res.NothingToDo)
	require.Equal(t, "Sent to the trip's planner.", res.Summary)
	require.Nil(t, res.Trip)
	require.Equal(t, res.PriorVersion, res.AppliedVersion)
	require.Len(t, res.Proposals, 1)
	p := res.Proposals[0]
	require.Equal(t, KindFixDay, p.Action.Kind)
	require.Equal(t, Action{Kind: KindFixDay, Reason: "closed", DayID: g.days[0].String(), StopID: b.String()}, p.Action)
	require.Equal(t, "Fix today: B is closed.", p.Summary)
	require.Equal(t, SourceChat, p.Source)
	require.Equal(t, g.co, p.UserID)
	require.NotNil(t, g.board.byID[p.ID])
	raw, err := json.Marshal(g.board.byID[p.ID])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "38.7", "a position never reaches a card")
	require.NotContains(t, string(raw), "-9.14")
	require.Empty(t, g.plans.edits)
	require.Len(t, g.notify.sent, 1)
	require.Equal(t, []uuid.UUID{g.uid}, g.notify.sent[0].to)

	rec := g.log.rows[g.co.String()+"e1"]
	require.NotNil(t, rec)
	require.Equal(t, []uuid.UUID{p.ID}, rec.ProposalIDs)

	again, err := g.svc.Edit(context.Background(), req)
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Len(t, again.Proposals, 1, "a re-send replays the card")
	require.Equal(t, p.ID, again.Proposals[0].ID)
	require.Len(t, g.board.byID, 1, "and stores no second one")
	require.Len(t, g.notify.sent, 1)
}

func TestEditFixByACoPlannerNamingNoStopTodayAsks(t *testing.T) {
	g := newFixTogether(t, threeStops(), []trip.TripStop{plain("D")})
	g.svc.d.Meter = failMeter{t}
	g.svc.d.LLM = &scripted{replies: []string{`{"actions":[{"kind":"fix_day","reason":"closed","stop_name":"D"}]}`}}

	res, err := g.svc.Edit(context.Background(), EditRequest{
		UserID: g.co, TripID: g.tid, Message: "ugh, today is too much", RequestID: "e1", EditMode: true, AutoApply: true,
	})

	require.NoError(t, err)
	require.True(t, res.Fix)
	require.True(t, res.NothingToDo)
	require.Equal(t, "Which stop is closed?", res.Summary)
	require.Empty(t, res.Proposals)
	require.Empty(t, g.board.byID)
	require.Empty(t, g.notify.sent)
	require.Equal(t, 1, g.log.releases)
}

func TestFixTurn(t *testing.T) {
	f := newFixFixture(t, threeStops())
	res, err := f.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: f.uid, TripID: f.tid, Reason: trip.FixCutOne, RequestID: "t1"})
	require.NoError(t, err)
	require.True(t, res.Fix)
	require.Equal(t, f.tid, res.TripID)
	require.Equal(t, "Skipped C.", res.Summary)
	require.NotNil(t, res.Trip)
	require.Equal(t, 1, f.meter.spends[UnitEdit])

	_, err = f.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: uuid.New(), TripID: f.tid, Reason: trip.FixCutOne})
	require.ErrorIs(t, err, trip.ErrNotFound, "someone not on the trip does not find it")
}

// failGen fails the test if the model is asked.
type failGen struct{ t *testing.T }

func (g failGen) GenerateText(context.Context, string) (string, error) {
	g.t.Error("the model must not be asked")
	return "", errors.New("not asked")
}

// Review Focus 1 on a bound edit turn: a question, another day or an
// ordinary edit is never offered fix_day, so a model that answers one
// anyway changes nothing today.
func TestEditNeverOffersAFixToAGuardedMessage(t *testing.T) {
	for _, msg := range []string{
		"is the Louvre closed on Mondays?",
		"drop one of the museums on day 3",
		"add a museum in case it's raining tomorrow",
		"the castle is closed, swap it for a museum",
		"remove the castle",
	} {
		t.Run(msg, func(t *testing.T) {
			f := newFixFixture(t, threeStops(), nil)
			gen := &scripted{replies: []string{`{"actions":[{"kind":"fix_day","reason":"cut_one"}]}`}}
			f.svc.d.LLM = gen
			f.svc.d.Meter = failMeter{t}

			res, err := f.svc.Edit(context.Background(), EditRequest{
				UserID: f.uid, TripID: f.tid, Message: msg, EditMode: true, AutoApply: true,
			})
			require.NoError(t, err)
			require.NotContains(t, gen.prompts[0], "fix_day")
			require.False(t, res.Fix)
			require.Empty(t, f.plans.edits, "today is untouched")
		})
	}
}

func TestMayFix(t *testing.T) {
	for msg, want := range map[string]bool{
		"ugh, it's bucketing down":                   true,
		"too much today, drop one":                   true,
		"we're running late, fix the afternoon":      true,
		"is the Louvre closed on Mondays?":           false,
		"drop one of the museums on day 3":           false,
		"the castle is closed, swap it for a museum": false,
		"move lunch to 2pm":                          false,
		"drop one of the museums":                    false,
		"is it raining":                              false,
		"its raining next week":                      false,
		// R-F3: negation, past tense and the closed guard reach mayFix.
		"it stopped raining":                        false,
		"sorry we were late":                        false,
		"not too much today":                        false,
		"the Louvre is closed on the 24":            false,
		"the bridge is closed to cars so we walked": false,
		"oh no it's closed":                         true,
		// R-FW1.
		"if it's raining later let me know": false,
		"hope we don't end up running late": false,
	} {
		require.Equal(t, want, mayFix(msg), msg)
	}
}

// R14d on the Edit path: a closed stop the extractor names that is not one
// of today's never falls back to the stop nearby or the one known shut.
func TestEditFixClosedOnAStopNotTodayAsks(t *testing.T) {
	g := newPlacedFixture(t, func(f *fixFixture) [][]trip.TripStop {
		return [][]trip.TripStop{
			{
				f.place("Museu Nacional do Azulejo", "Museum", 38.7247, -9.1136),
				f.place("Time Out Market", "Market", 38.7069, -9.1459),
			},
			{f.place("Louvre", "Museum", 48.8606, 2.3376)},
		}
	})
	g.svc.d.Hours = heldStub{check: func(_ int, s placecheck.Stop) placecheck.Check {
		if s.Name == "Time Out Market" {
			return placecheck.Check{Status: placecheck.StatusChecked, Hours: placecheck.HoursShutThatDay}
		}
		return placecheck.Check{}
	}}
	g.svc.d.Meter = failMeter{t}
	g.svc.d.LLM = &scripted{replies: []string{`{"actions":[{"kind":"fix_day","reason":"closed","stop_name":"Louvre"}]}`}}

	// An edit turn carries no position (R-F1): the known-shut stop is the
	// fallback refused here.
	res, err := g.svc.Edit(context.Background(), EditRequest{
		UserID: g.uid, TripID: g.tid, Message: "it's closed", RequestID: "e1",
		EditMode: true, AutoApply: true,
	})
	require.NoError(t, err)
	require.True(t, res.Fix)
	require.True(t, res.NothingToDo)
	require.Equal(t, "Which stop is closed?", res.Summary)
	require.Empty(t, g.plans.edits)
	require.Equal(t, 1, g.log.releases)
}

func TestNextIsAnotherDayOnlyBeforeATimeWord(t *testing.T) {
	for msg, want := range map[string]bool{
		"its raining next week":   true,
		"its raining next monday": true,
		"next day":                true,
		"next 24th":               true,
		"next december":           true,
		"the next stop is closed": false,
		"skip the next stop":      false,
		"whats next":              false,
	} {
		require.Equal(t, want, namesOtherDay(FoldName(msg)), msg)
	}
	require.True(t, mayFix("skip the next stop"), "an ordinary wording, not blocked by the other-day guard")
}
