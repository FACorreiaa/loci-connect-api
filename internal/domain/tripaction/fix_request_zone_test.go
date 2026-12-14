package tripaction

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

// R-F2, narrowed: a day is today in its city's stored zone, else in the
// request's valid IANA zone, else in none. The city's zone always wins.
func TestRouteFixTakesTheRequestZoneWhenTheCityHasNone(t *testing.T) {
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	lisbon := kept("Lisbon", "Lisbon", 1)
	for _, c := range []struct {
		cityZone, requestZone string
		want                  RouteKind
	}{
		{"", "Europe/Lisbon", RouteFix},
		{"", "", RouteSearch},
		{"", "Local", RouteSearch},
		{"", "Mars/Base", RouteSearch},
		// At 12:00 UTC it is already 2 December in Kiritimati.
		{"", "Pacific/Kiritimati", RouteSearch},
		{"Pacific/Kiritimati", "Europe/Lisbon", RouteSearch},
		{"Europe/Lisbon", "Pacific/Kiritimati", RouteFix},
	} {
		store := &routeFixStore{days: []DatedDay{{Trip: lisbon, DayID: uuid.New(), Date: today, CityZone: c.cityZone}}}
		s := NewService(Deps{
			Owned: &fakeOwned{trips: []trip.TripSummary{lisbon}}, SessionTrips: fakeSessionTrips{},
			Fix: FixConfig{Enabled: true}, FixStore: store, Now: func() time.Time { return routeNow },
		})
		got, err := s.Route(context.Background(), RouteInput{UserID: uuid.New(), Message: "it's pouring", Timezone: c.requestZone})
		require.NoError(t, err)
		assert.Equal(t, c.want, got.Kind, "city zone %q, request zone %q", c.cityZone, c.requestZone)

		got, err = s.Route(context.Background(), RouteInput{
			UserID: uuid.New(), TripID: lisbon.ID, Message: "it's pouring", Timezone: c.requestZone,
		})
		require.NoError(t, err)
		if c.want == RouteFix {
			assert.Equal(t, RouteFix, got.Kind, "bound, city zone %q, request zone %q", c.cityZone, c.requestZone)
		} else {
			assert.Equal(t, RouteEdit, got.Kind, "bound, city zone %q, request zone %q", c.cityZone, c.requestZone)
		}
	}
}

// With the flag off a request zone is ignored: no day is read.
func TestRouteFixWithTheFlagOffReadsNoZone(t *testing.T) {
	lisbon := kept("Lisbon", "Lisbon", 1)
	store := &routeFixStore{days: []DatedDay{{
		Trip: lisbon, DayID: uuid.New(), Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}}}
	s := NewService(Deps{
		Owned: &fakeOwned{trips: []trip.TripSummary{lisbon}}, SessionTrips: fakeSessionTrips{},
		Fix: FixConfig{}, FixStore: store, Now: func() time.Time { return routeNow },
	})
	got, err := s.Route(context.Background(), RouteInput{UserID: uuid.New(), Message: "it's pouring", Timezone: "Europe/Lisbon"})
	require.NoError(t, err)
	assert.Equal(t, RouteSearch, got.Kind)
	assert.Zero(t, store.calls)
}

// The request zone reaches every fix path when the city has none stored
// (and no forecast fills it), and it is never stored.
func TestRequestZoneReachesEveryFixPath(t *testing.T) {
	const (
		sentence = "I can't tell the local time in Lisbon yet."
		cutOne   = `{"actions":[{"kind":"fix_day","reason":"cut_one"}]}`
		zone     = "Europe/Lisbon"
	)
	setup := func(t *testing.T) *fixTogether {
		t.Helper()
		g := newFixTogether(t, threeStops())
		delete(g.store.zones, g.city)
		g.svc.d.Hourly = nil
		return g
	}
	notStored := func(t *testing.T, g *fixTogether) {
		t.Helper()
		require.Empty(t, g.store.sets, "the request zone is not stored")
	}
	edit := func(t *testing.T, g *fixTogether, user uuid.UUID, tz string) (*EditResult, *scripted) {
		t.Helper()
		gen := &scripted{replies: []string{cutOne}}
		g.svc.d.LLM = gen
		res, err := g.svc.Edit(context.Background(), EditRequest{
			UserID: user, TripID: g.tid, Message: "too much today", RequestID: "e1",
			EditMode: true, AutoApply: true, Timezone: tz,
		})
		require.NoError(t, err)
		return res, gen
	}
	proposeInZone := func(t *testing.T, g *fixTogether) *View {
		t.Helper()
		v, err := g.svc.ProposeEditInZone(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3, zone)
		require.NoError(t, err)
		return v
	}

	t.Run("RouteEdit, owner, with zone", func(t *testing.T) {
		g := setup(t)
		res, gen := edit(t, g, g.uid, zone)
		require.Contains(t, gen.prompts[0], `"kind":"fix_day"`, "the request zone makes the day today")
		require.True(t, res.Fix)
		require.Equal(t, []uuid.UUID{g.trips.t.Days[0].Stops[2].ID}, res.ChangedStopIDs)
		require.Equal(t, 1, g.meter.spends[UnitEdit])
		notStored(t, g)
	})
	t.Run("RouteEdit, no or bad zone", func(t *testing.T) {
		for _, tz := range []string{"", "Mars/Olympus"} {
			t.Run(tz, func(t *testing.T) {
				g := setup(t)
				g.svc.d.Meter = failMeter{t}
				_, gen := edit(t, g, g.uid, tz)
				require.NotContains(t, gen.prompts[0], `"kind":"fix_day"`, "no usable zone: no fix is offered")
				require.Empty(t, g.plans.edits)
			})
		}
	})
	t.Run("RouteEdit, co-planner, with zone", func(t *testing.T) {
		g := setup(t)
		res, _ := edit(t, g, g.co, zone)
		require.True(t, res.AwaitsOwner)
		require.Len(t, res.Proposals, 1)
		lisbon, err := time.LoadLocation(zone)
		require.NoError(t, err)
		y, m, d := g.now.In(lisbon).Date()
		midnight := time.Date(y, m, d+1, 0, 0, 0, 0, lisbon)
		require.True(t, res.Proposals[0].ExpiresAt.Equal(midnight), "expires %s, want %s", res.Proposals[0].ExpiresAt, midnight)
		require.Empty(t, g.plans.edits)
		notStored(t, g)
	})
	t.Run("chat RouteFix and Ask Loci", func(t *testing.T) {
		for name, req := range map[string]trip.DayFixRequest{
			"chat":     {Reason: trip.FixCutOne, Message: "too much today, drop one", RequestID: "chat-1", Timezone: zone},
			"Ask Loci": {Reason: trip.FixCutOne, Message: "drop one", Timezone: zone},
		} {
			t.Run(name, func(t *testing.T) {
				g := setup(t)
				req.UserID, req.TripID = g.uid, g.tid
				res, err := g.svc.FixTurn(context.Background(), req)
				require.NoError(t, err)
				require.True(t, res.Fix)
				require.False(t, res.NothingToDo)
				require.Equal(t, []uuid.UUID{g.trips.t.Days[0].Stops[2].ID}, res.ChangedStopIDs)
				require.Len(t, g.plans.edits, 1)
				require.Equal(t, 1, g.meter.spends[UnitEdit])
				notStored(t, g)
			})
		}
	})
	t.Run("proposal, with zone", func(t *testing.T) {
		g := setup(t)
		v := proposeInZone(t, g)
		require.Equal(t, StatusPending, v.Status)
		require.Len(t, g.board.byID, 1)
		require.Len(t, g.notify.sent, 1)
		require.Equal(t, []uuid.UUID{g.uid}, g.notify.sent[0].to)
		require.Zero(t, g.meter.spends[UnitEdit])
		notStored(t, g)
	})
	t.Run("proposal, bad zone", func(t *testing.T) {
		g := setup(t)
		_, err := g.svc.ProposeEditInZone(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3, "Mars/Olympus")
		require.ErrorIs(t, err, ErrInvalid)
		require.ErrorContains(t, err, sentence)
		require.Empty(t, g.board.byID)
		require.Empty(t, g.notify.sent)
	})
	t.Run("confirm, with zone", func(t *testing.T) {
		for name, confirm := range map[string]func(g *fixTogether, id uuid.UUID) (*trip.Trip, string, error){
			"the trip view": func(g *fixTogether, id uuid.UUID) (*trip.Trip, string, error) {
				tr, msg, err := g.svc.ApplyInZone(context.Background(), g.uid, id, nil, 3, zone)
				if msg == nil {
					return tr, "", err
				}
				return tr, msg.Content, err
			},
			"Ask Loci": func(g *fixTogether, id uuid.UUID) (*trip.Trip, string, error) {
				tr, msg, err := g.svc.ApplyCurrentInZone(context.Background(), g.uid, id, nil, zone)
				if msg == nil {
					return tr, "", err
				}
				return tr, msg.Content, err
			},
		} {
			t.Run(name, func(t *testing.T) {
				g := setup(t)
				v := proposeInZone(t, g)
				_, said, err := confirm(g, v.ID)
				require.NoError(t, err)
				require.Len(t, g.plans.edits, 1)
				require.Equal(t, trip.FixSource, g.plans.edits[0].meta.Source)
				require.Equal(t, "Skipped C.", said)
				require.Equal(t, 1, g.meter.spends[UnitEdit]-g.meter.refunds[UnitEdit], "net spend 1")
				require.Equal(t, StatusApplied, g.board.byID[v.ID].Status)
				notStored(t, g)
			})
		}
	})
	// Review Focus 4: Telegram's confirm carries no zone.
	t.Run("confirm, no zone", func(t *testing.T) {
		g := setup(t)
		v := proposeInZone(t, g)
		_, msg, err := g.svc.ApplyCurrent(context.Background(), g.uid, v.ID, nil)
		require.NoError(t, err)
		require.Equal(t, sentence, msg.Content)
		require.Empty(t, g.plans.edits)
		require.Zero(t, g.meter.spends[UnitEdit]-g.meter.refunds[UnitEdit], "net spend 0")
		require.Equal(t, StatusApplied, g.board.byID[v.ID].Status)
		notStored(t, g)
	})
}

// Ruling R2a: a still-valid card confirmed in a request zone where its day
// is already over closes as applied with the shared today line, free; one
// confirmed where the day is still today runs the fix. The city has no
// stored zone, so the confirm's zone is the one the day is judged in.
func TestFixCardConfirmedInAnotherZone(t *testing.T) {
	const notToday = "Fix my day only works on today's plan."
	setup := func(t *testing.T) (*fixTogether, *View) {
		t.Helper()
		g := newFixTogether(t, threeStops())
		delete(g.store.zones, g.city)
		g.svc.d.Hourly = nil
		// Proposed at 10:00 on 10 December in Lisbon; the card lasts until
		// Lisbon's midnight.
		v, err := g.svc.ProposeEditInZone(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3, "Europe/Lisbon")
		require.NoError(t, err)
		// 16:00 in Lisbon: 01:00 on 11 December in Tokyo, 11:00 on 10
		// December in New York.
		g.now = time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
		return g, v
	}
	type confirmFn func(g *fixTogether, id uuid.UUID, zone string) (*trip.Trip, string, error)
	confirms := map[string]confirmFn{
		"ApplyInZone": func(g *fixTogether, id uuid.UUID, zone string) (*trip.Trip, string, error) {
			tr, msg, err := g.svc.ApplyInZone(context.Background(), g.uid, id, nil, 3, zone)
			if msg == nil {
				return tr, "", err
			}
			return tr, msg.Content, err
		},
		"ApplyCurrentInZone": func(g *fixTogether, id uuid.UUID, zone string) (*trip.Trip, string, error) {
			tr, msg, err := g.svc.ApplyCurrentInZone(context.Background(), g.uid, id, nil, zone)
			if msg == nil {
				return tr, "", err
			}
			return tr, msg.Content, err
		},
	}
	for name, confirm := range confirms {
		t.Run("not today, "+name, func(t *testing.T) {
			g, v := setup(t)
			tr, said, err := confirm(g, v.ID, "Asia/Tokyo")
			require.NoError(t, err)
			require.NotNil(t, tr)
			require.Equal(t, int64(3), tr.Version, "the trip unchanged")
			require.Equal(t, notToday, said)
			require.Empty(t, g.plans.edits)
			require.Zero(t, g.meter.spends[UnitEdit]-g.meter.refunds[UnitEdit], "net spend 0")
			require.Equal(t, StatusApplied, g.board.byID[v.ID].Status, "the card is closed, not left to fail again")
			require.Empty(t, g.store.sets)
		})
		t.Run("still today, "+name, func(t *testing.T) {
			g, v := setup(t)
			tr, said, err := confirm(g, v.ID, "America/New_York")
			require.NoError(t, err)
			require.Equal(t, int64(4), tr.Version)
			require.Len(t, g.plans.edits, 1)
			require.Equal(t, trip.FixSource, g.plans.edits[0].meta.Source)
			require.Equal(t, "Skipped C.", said)
			require.Equal(t, 1, g.meter.spends[UnitEdit]-g.meter.refunds[UnitEdit], "net spend 1")
			require.Equal(t, StatusApplied, g.board.byID[v.ID].Status)
			require.Empty(t, g.store.sets)
		})
	}
}

// zoneReadFails is a FixStore whose CityZone read fails.
type zoneReadFails struct{ *fakeFixStore }

func (zoneReadFails) CityZone(context.Context, uuid.UUID) (string, *float64, *float64, error) {
	return "", nil, nil, errors.New("database down")
}

// A failed read of the city's zone is an unknown zone, never an empty one:
// the request's zone does not stand in for a zone that may be stored, so
// no path runs on the device's clock.
func TestCityZoneReadErrorDoesNotFallBackToTheRequestZone(t *testing.T) {
	const (
		sentence = "I can't tell the local time in Lisbon yet."
		zone     = "Europe/Lisbon"
	)
	setup := func(t *testing.T) *fixTogether {
		t.Helper()
		g := newFixTogether(t, threeStops())
		g.svc.d.Hourly = nil
		g.svc.d.FixStore = zoneReadFails{g.store}
		g.svc.d.Meter = failMeter{t}
		return g
	}
	untouched := func(t *testing.T, g *fixTogether) {
		t.Helper()
		require.Empty(t, g.plans.edits, "nothing written")
		require.Empty(t, g.board.byID, "no card")
		require.Empty(t, g.notify.sent, "no push")
		require.Empty(t, g.store.sets, "no zone stored")
	}

	t.Run("the edit offers no fix_day", func(t *testing.T) {
		g := setup(t)
		gen := &scripted{replies: []string{`{"actions":[{"kind":"fix_day","reason":"cut_one"}]}`}}
		g.svc.d.LLM = gen
		_, err := g.svc.Edit(context.Background(), EditRequest{
			UserID: g.uid, TripID: g.tid, Message: "too much today", RequestID: "e1",
			EditMode: true, AutoApply: true, Timezone: zone,
		})
		require.NoError(t, err)
		require.NotContains(t, gen.prompts[0], `"kind":"fix_day"`)
		untouched(t, g)
	})
	t.Run("the fix", func(t *testing.T) {
		g := setup(t)
		res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{
			UserID: g.uid, TripID: g.tid, Reason: trip.FixCutOne, Message: "drop one", Timezone: zone,
		})
		require.NoError(t, err)
		require.True(t, res.NothingToDo)
		require.Equal(t, sentence, res.Summary)
		untouched(t, g)
	})
	t.Run("the card", func(t *testing.T) {
		g := setup(t)
		_, err := g.svc.ProposeEditInZone(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3, zone)
		require.ErrorIs(t, err, ErrInvalid)
		require.ErrorContains(t, err, sentence)
		untouched(t, g)
	})
}
