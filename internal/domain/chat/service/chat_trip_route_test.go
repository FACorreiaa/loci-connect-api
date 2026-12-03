package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// fakeTripRouter stands in for tripaction.Service.Route.
type fakeTripRouter struct {
	mu    sync.Mutex
	route tripaction.Route
	err   error
	calls int
	got   tripaction.RouteInput
}

func (f *fakeTripRouter) Route(_ context.Context, in tripaction.RouteInput) (tripaction.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.got = in
	return f.route, f.err
}

func (f *fakeTripRouter) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// routedService is a service with routing on (unless cfg says otherwise).
func routedService(t *testing.T, ed *fakeEditor, r *fakeTripRouter, cfg TripEditConfig) *ServiceImpl {
	t.Helper()
	l := newStreamService(t, &TestLLMClient{})
	l.SetTripEditor(ed)
	l.SetTripRouter(r)
	l.SetTripEdit(cfg)
	return l
}

// capableTurn is an unbound turn from a client that renders trip_edit and trip_pick.
func capableTurn(msg string) common.ChatContext {
	return common.ChatContext{
		Ctx: context.Background(), UserID: uuid.New(), Message: msg, CityName: "Lisbon",
		EventCh: make(chan locitypes.StreamEvent, 1), TripEditCapable: true,
		RequestedSessionID: uuid.New(), RequestID: "req-1",
	}
}

func written(tripID uuid.UUID, summary string) *tripaction.EditResult {
	return &tripaction.EditResult{
		TripID: tripID, Trip: &trip.Trip{ID: tripID}, PriorVersion: 3, AppliedVersion: 4,
		AddedStopIDs: []uuid.UUID{uuid.New()}, Summary: summary,
	}
}

func eventTypesOf(evs []locitypes.StreamEvent) []string {
	out := make([]string, len(evs))
	for i, ev := range evs {
		out[i] = ev.Type
	}
	return out
}

func TestRouteTripTurnGate(t *testing.T) {
	on := TripEditConfig{Routing: true, AutoApply: true, SessionFollowUps: true}
	never := map[string]struct {
		cfg  TripEditConfig
		turn func(common.ChatContext) common.ChatContext
	}{
		"routing on, not capable": {cfg: on, turn: func(cc common.ChatContext) common.ChatContext { cc.TripEditCapable = false; return cc }},
		"routing on, search only": {cfg: on, turn: func(cc common.ChatContext) common.ChatContext { cc.SearchOnly = true; return cc }},
		"routing on, resume":      {cfg: on, turn: func(cc common.ChatContext) common.ChatContext { cc.ResumeToken = "rt-1"; return cc }},
		"routing on, hotel links": {cfg: on, turn: func(cc common.ChatContext) common.ChatContext {
			cc.HotelComparisonCapable = true
			cc.Message = hotelLinksMessage
			return cc
		}},
		"routing off, capable": {cfg: TripEditConfig{AutoApply: true, SessionFollowUps: true}},
	}
	for name, tc := range never {
		for _, bound := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", unbound", true: ", bound"}[bound], func(t *testing.T) {
				r := &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RoutePick, Candidates: []trip.TripSummary{{ID: uuid.New()}}}}
				ed := &fakeEditor{res: cards("Set dates")}
				l := routedService(t, ed, r, tc.cfg)
				l.SetHotelCompare(&fakeComparer{rep: barcelonaReport()}, &fakeStayChoices{})
				cc := capableTurn("add the Belém Tower to my trip")
				if bound {
					cc.TripID = uuid.New()
				}
				if tc.turn != nil {
					cc = tc.turn(cc)
				}
				turn, err := l.RouteTripTurn(cc)
				require.NoError(t, err)
				require.Zero(t, r.callCount(), "the router is never asked")
				for _, ev := range turn.Events {
					require.NotEqual(t, locitypes.EventTypeTripEdit, ev.Type)
					require.NotEqual(t, locitypes.EventTypeTripPick, ev.Type)
				}
				if !turn.Handled {
					return
				}
				// Only the gate-closed card branch answers here, and only bound.
				require.True(t, bound)
				require.Equal(t, 1, ed.callCount())
				require.False(t, ed.got.EditMode, "the card branch never edits in edit mode")
				require.False(t, ed.got.AutoApply, "AutoApply only ever comes with EditMode")
				require.Equal(t, cc.TripID, ed.got.TripID)
			})
		}
	}

	t.Run("routing off, a capable bound turn still takes the card branch", func(t *testing.T) {
		r := &fakeTripRouter{}
		ed := &fakeEditor{res: cards("Set dates", "Hotels")}
		l := routedService(t, ed, r, TripEditConfig{AutoApply: true})
		cc := capableTurn("12 to 17 Nov, 4-star hotels")
		cc.TripID = uuid.New()
		turn, err := l.RouteTripTurn(cc)
		require.NoError(t, err)
		require.True(t, turn.Handled)
		require.Equal(t, []string{locitypes.EventTypeActionProposal, locitypes.EventTypeActionProposal, locitypes.EventTypeComplete},
			eventTypesOf(turn.Events))
		require.Zero(t, r.callCount())
		require.Equal(t, tripaction.EditRequest{
			UserID: cc.UserID, TripID: cc.TripID, SessionID: cc.RequestedSessionID, Message: cc.Message, RequestID: "req-1",
		}, ed.got, "EditMode and AutoApply both false")
	})

	t.Run("routing on without a router is the card branch", func(t *testing.T) {
		ed := &fakeEditor{res: cards("Set dates")}
		l := newStreamService(t, &TestLLMClient{})
		l.SetTripEditor(ed)
		l.SetTripEdit(on)
		cc := capableTurn("12 to 17 Nov")
		cc.TripID = uuid.New()
		turn, err := l.RouteTripTurn(cc)
		require.NoError(t, err)
		require.True(t, turn.Handled)
		require.False(t, ed.got.EditMode)
		require.False(t, ed.got.AutoApply)
	})

	t.Run("no editor: nothing is routed", func(t *testing.T) {
		r := &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RoutePick}}
		l := newStreamService(t, &TestLLMClient{})
		l.SetTripRouter(r)
		l.SetTripEdit(on)
		turn, err := l.RouteTripTurn(capableTurn("add a bar to my trip"))
		require.NoError(t, err)
		require.False(t, turn.Handled)
		require.Zero(t, r.callCount())
	})
}

func TestRoutedEditTurn(t *testing.T) {
	for _, autoApply := range []bool{true, false} {
		t.Run(map[bool]string{true: "auto-apply on", false: "auto-apply off"}[autoApply], func(t *testing.T) {
			target := uuid.New()
			r := &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}}
			ed := &fakeEditor{res: written(target, "Added Belém Tower to day 2.")}
			l := routedService(t, ed, r, TripEditConfig{Routing: true, AutoApply: autoApply, SessionFollowUps: true})
			cc := capableTurn("add the Belém Tower to my Lisbon trip")

			turn, err := l.RouteTripTurn(cc)
			require.NoError(t, err)
			require.True(t, turn.Handled)
			require.Equal(t, []string{locitypes.EventTypeTripEdit, locitypes.EventTypeComplete}, eventTypesOf(turn.Events))
			require.Equal(t, "Added Belém Tower to day 2.", turn.Events[0].Message)
			require.Same(t, ed.res, turn.Events[0].Data)
			require.True(t, turn.Events[1].IsFinal)
			for _, ev := range turn.Events {
				require.NotEmpty(t, ev.EventID)
				require.False(t, ev.Timestamp.IsZero())
			}
			require.Equal(t, uuid.Nil, turn.SessionTripID)

			require.Equal(t, tripaction.RouteInput{
				UserID: cc.UserID, SessionID: cc.RequestedSessionID, Message: cc.Message, SessionFollowUps: true,
			}, r.got)
			require.Equal(t, tripaction.EditRequest{
				UserID: cc.UserID, TripID: target, SessionID: cc.RequestedSessionID, Message: cc.Message,
				RequestID: "req-1", EditMode: true, AutoApply: autoApply,
			}, ed.got)
		})
	}

	t.Run("the router is told the bound trip and the follow-up flag", func(t *testing.T) {
		r := &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteSearch}}
		l := routedService(t, &fakeEditor{}, r, TripEditConfig{Routing: true})
		cc := capableTurn("what's good for dinner?")
		cc.TripID = uuid.New()
		_, err := l.RouteTripTurn(cc)
		require.NoError(t, err)
		require.Equal(t, cc.TripID, r.got.TripID)
		require.False(t, r.got.SessionFollowUps)
	})

	t.Run("a trip_edit, then a card each, then complete", func(t *testing.T) {
		target := uuid.New()
		res := written(target, "Added Belém Tower.")
		res.Proposals = cards("Re-plan as 4 days").Proposals
		l := routedService(t, &fakeEditor{res: res}, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}},
			TripEditConfig{Routing: true, AutoApply: true})
		turn, err := l.RouteTripTurn(capableTurn("add Belém Tower and make it 4 days on my trip"))
		require.NoError(t, err)
		require.True(t, turn.Handled)
		require.Equal(t, []string{locitypes.EventTypeTripEdit, locitypes.EventTypeActionProposal, locitypes.EventTypeComplete},
			eventTypesOf(turn.Events))
		require.Equal(t, "Re-plan as 4 days", turn.Events[1].Message)
	})

	t.Run("cards alone carry no trip_edit", func(t *testing.T) {
		target := uuid.New()
		res := cards("Suggest Belém Tower")
		res.TripID, res.PriorVersion, res.AppliedVersion, res.AwaitsOwner = target, 3, 3, true
		l := routedService(t, &fakeEditor{res: res}, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}},
			TripEditConfig{Routing: true, AutoApply: true})
		turn, err := l.RouteTripTurn(capableTurn("add Belém Tower to our trip"))
		require.NoError(t, err)
		require.Equal(t, []string{locitypes.EventTypeActionProposal, locitypes.EventTypeComplete}, eventTypesOf(turn.Events))
	})

	t.Run("skipped or unresolved alone is a trip_edit", func(t *testing.T) {
		target := uuid.New()
		for name, res := range map[string]*tripaction.EditResult{
			"skipped":    {TripID: target, PriorVersion: 3, AppliedVersion: 3, Skipped: []string{"Alfama"}, Summary: "Alfama is already on the trip."},
			"unresolved": {TripID: target, PriorVersion: 3, AppliedVersion: 3, Unresolved: []tripaction.Unresolved{{Query: "unicorn bar"}}},
		} {
			t.Run(name, func(t *testing.T) {
				l := routedService(t, &fakeEditor{res: res}, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}},
					TripEditConfig{Routing: true, AutoApply: true})
				turn, err := l.RouteTripTurn(capableTurn("add it to my trip"))
				require.NoError(t, err)
				require.True(t, turn.Handled)
				require.Equal(t, []string{locitypes.EventTypeTripEdit, locitypes.EventTypeComplete}, eventTypesOf(turn.Events))
			})
		}
	})

	t.Run("a replay is the same trip_edit as the first reply", func(t *testing.T) {
		target := uuid.New()
		first := written(target, "Added Belém Tower to day 2.")
		first.ChangedStopIDs = []uuid.UUID{uuid.New()}
		first.Skipped = []string{"Alfama"}
		first.Unresolved = []tripaction.Unresolved{{Query: "unicorn bar", City: "Lisbon"}}
		replay := *first
		replay.Replayed = true

		route := &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}}
		cfg := TripEditConfig{Routing: true, AutoApply: true}
		a, err := routedService(t, &fakeEditor{res: first}, route, cfg).RouteTripTurn(capableTurn("add Belém Tower to my trip"))
		require.NoError(t, err)
		b, err := routedService(t, &fakeEditor{res: &replay}, route, cfg).RouteTripTurn(capableTurn("add Belém Tower to my trip"))
		require.NoError(t, err)
		require.Equal(t, eventTypesOf(a.Events), eventTypesOf(b.Events))
		require.Equal(t, a.Events[0].Message, b.Events[0].Message)
		got := *b.Events[0].Data.(*tripaction.EditResult)
		got.Replayed = false
		require.Equal(t, *first, got)
	})

	t.Run("a re-send still in flight is aborted", func(t *testing.T) {
		target := uuid.New()
		l := routedService(t, &fakeEditor{res: &tripaction.EditResult{TripID: target, Replayed: true, InFlight: true}},
			&fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}}, TripEditConfig{Routing: true})
		turn, err := l.RouteTripTurn(capableTurn("add Belém Tower to my trip"))
		var ce *connect.Error
		require.ErrorAs(t, err, &ce)
		require.Equal(t, connect.CodeAborted, ce.Code())
		require.Equal(t, "Still working on your last message. Try again in a moment.", ce.Message())
		require.False(t, turn.Handled)
	})

	t.Run("cap refusal and missing meter are the error", func(t *testing.T) {
		for name, editErr := range map[string]error{
			"cap":      &tripaction.LimitError{Unit: tripaction.UnitEdit, Limit: 20},
			"no meter": tripaction.ErrNoMeter,
		} {
			t.Run(name, func(t *testing.T) {
				target := uuid.New()
				l := routedService(t, &fakeEditor{err: editErr}, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}},
					TripEditConfig{Routing: true})
				turn, err := l.RouteTripTurn(capableTurn("add Belém Tower to my trip"))
				require.ErrorIs(t, err, editErr)
				require.False(t, turn.Handled)
			})
		}
	})
}

func TestRoutedPickTurn(t *testing.T) {
	cands := []trip.TripSummary{
		{ID: uuid.New(), Title: "Lisbon · 3 days", CityName: "Lisbon", Days: 3},
		{ID: uuid.New(), Title: "Lisbon weekend", CityName: "Lisbon", Days: 2},
	}
	r := &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RoutePick, Candidates: cands}}
	ed := &fakeEditor{res: cards("must not be asked")}
	l := routedService(t, ed, r, TripEditConfig{Routing: true, AutoApply: true})

	turn, err := l.RouteTripTurn(capableTurn("add a museum to my Lisbon trip"))
	require.NoError(t, err)
	require.True(t, turn.Handled)
	require.Equal(t, []string{locitypes.EventTypeTripPick, locitypes.EventTypeComplete}, eventTypesOf(turn.Events))
	require.Equal(t, cands, turn.Events[0].Data)
	require.NotEmpty(t, turn.Events[0].Message)
	require.True(t, turn.Events[1].IsFinal)
	require.Zero(t, ed.callCount(), "a pick never edits, so it spends nothing")
}

func TestRoutedTimeoutIsAnEmptyEditReply(t *testing.T) {
	const sorry = "I couldn't work that change out. Nothing was changed."
	shorten := func(t *testing.T, propose, route time.Duration) {
		t.Helper()
		oldP, oldR := proposeTimeout, routeTimeout
		proposeTimeout, routeTimeout = propose, route
		t.Cleanup(func() { proposeTimeout, routeTimeout = oldP, oldR })
	}
	requireSorry := func(t *testing.T, turn common.TripTurn, target uuid.UUID) {
		t.Helper()
		require.True(t, turn.Handled)
		require.Equal(t, []string{locitypes.EventTypeTripEdit, locitypes.EventTypeComplete}, eventTypesOf(turn.Events))
		require.Equal(t, sorry, turn.Events[0].Message)
		res, ok := turn.Events[0].Data.(*tripaction.EditResult)
		require.True(t, ok)
		require.Equal(t, target, res.TripID)
		require.Equal(t, res.PriorVersion, res.AppliedVersion, "nothing was written")
		require.Empty(t, res.Summary)
		require.Nil(t, res.Trip)
	}

	t.Run("without trip_id the route timeout applies", func(t *testing.T) {
		shorten(t, 30*time.Second, 50*time.Millisecond)
		target := uuid.New()
		l := routedService(t, &fakeEditor{hang: true}, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}},
			TripEditConfig{Routing: true, AutoApply: true})
		start := time.Now()
		turn, err := l.RouteTripTurn(capableTurn("add Belém Tower to my trip"))
		require.NoError(t, err)
		require.Less(t, time.Since(start), 5*time.Second)
		requireSorry(t, turn, target)
	})

	t.Run("with trip_id the propose timeout applies", func(t *testing.T) {
		shorten(t, 50*time.Millisecond, 30*time.Second)
		cc := capableTurn("add Belém Tower")
		cc.TripID = uuid.New()
		l := routedService(t, &fakeEditor{hang: true}, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: cc.TripID}},
			TripEditConfig{Routing: true, AutoApply: true})
		start := time.Now()
		turn, err := l.RouteTripTurn(cc)
		require.NoError(t, err)
		require.Less(t, time.Since(start), 5*time.Second)
		requireSorry(t, turn, cc.TripID)
	})

	t.Run("any other edit error is the same reply, with or without trip_id", func(t *testing.T) {
		for _, bound := range []bool{false, true} {
			cc := capableTurn("add Belém Tower to my trip")
			if bound {
				cc.TripID = uuid.New()
			}
			target := cc.TripID
			if !bound {
				target = uuid.New()
			}
			l := routedService(t, &fakeEditor{err: errors.New("model said something odd: secret detail")},
				&fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}}, TripEditConfig{Routing: true})
			turn, err := l.RouteTripTurn(cc)
			require.NoError(t, err)
			requireSorry(t, turn, target)
			for _, ev := range turn.Events {
				require.NotContains(t, ev.Message, "secret detail", "the error text never reaches the client")
			}
		}
	})

	t.Run("gate closed, the same blocked editor falls through", func(t *testing.T) {
		shorten(t, 50*time.Millisecond, 50*time.Millisecond)
		r := &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit}}
		l := routedService(t, &fakeEditor{hang: true}, r, TripEditConfig{AutoApply: true})
		cc := capableTurn("add Belém Tower")
		cc.TripID = uuid.New()
		turn, err := l.RouteTripTurn(cc)
		require.NoError(t, err)
		require.False(t, turn.Handled)
		require.Empty(t, turn.Events)
		require.Zero(t, r.callCount())
	})
}

func TestRoutedZeroActionsFallsThrough(t *testing.T) {
	cfg := TripEditConfig{Routing: true, AutoApply: true, SessionFollowUps: true}

	t.Run("an empty result is not handled", func(t *testing.T) {
		target := uuid.New()
		ed := &fakeEditor{res: &tripaction.EditResult{TripID: target, PriorVersion: 3, AppliedVersion: 3}}
		l := routedService(t, ed, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}}, cfg)
		turn, err := l.RouteTripTurn(capableTurn("what's good near my trip?"))
		require.NoError(t, err)
		require.False(t, turn.Handled)
		require.Empty(t, turn.Events)
		require.Equal(t, uuid.Nil, turn.SessionTripID, "not the session's trip")
		require.Equal(t, 1, ed.callCount())
	})

	t.Run("from the session, it carries the session's trip", func(t *testing.T) {
		target := uuid.New()
		ed := &fakeEditor{res: &tripaction.EditResult{TripID: target}}
		l := routedService(t, ed, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target, FromSession: true}}, cfg)
		turn, err := l.RouteTripTurn(capableTurn("now plan 3 days in Rome"))
		require.NoError(t, err)
		require.False(t, turn.Handled)
		require.Empty(t, turn.Events)
		require.Equal(t, target, turn.SessionTripID)
	})

	t.Run("a nil result is not handled", func(t *testing.T) {
		l := routedService(t, &fakeEditor{}, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: uuid.New()}}, cfg)
		turn, err := l.RouteTripTurn(capableTurn("what's good near my trip?"))
		require.NoError(t, err)
		require.False(t, turn.Handled)
	})

	t.Run("a search route never asks the editor", func(t *testing.T) {
		ed := &fakeEditor{res: cards("must not be asked")}
		l := routedService(t, ed, &fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteSearch}}, cfg)
		turn, err := l.RouteTripTurn(capableTurn("3 days in Lisbon"))
		require.NoError(t, err)
		require.False(t, turn.Handled)
		require.Zero(t, ed.callCount())
	})

	t.Run("a router error is a search", func(t *testing.T) {
		ed := &fakeEditor{res: cards("must not be asked")}
		l := routedService(t, ed, &fakeTripRouter{err: errors.New("db down")}, cfg)
		turn, err := l.RouteTripTurn(capableTurn("add a bar to my trip"))
		require.NoError(t, err)
		require.False(t, turn.Handled)
		require.Zero(t, ed.callCount())
	})
}
