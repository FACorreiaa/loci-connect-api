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
	"github.com/FACorreiaa/loci-connect-api/internal/domain/city"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// fakeEditor stands in for tripaction.Service.Edit.
type fakeEditor struct {
	mu    sync.Mutex
	res   *tripaction.EditResult
	err   error
	hang  bool
	calls int
	got   tripaction.EditRequest
}

func (f *fakeEditor) Edit(ctx context.Context, req tripaction.EditRequest) (*tripaction.EditResult, error) {
	f.mu.Lock()
	f.calls++
	f.got = req
	f.mu.Unlock()
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.res, f.err
}

func (f *fakeEditor) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func cards(summaries ...string) *tripaction.EditResult {
	res := &tripaction.EditResult{}
	for _, s := range summaries {
		res.Proposals = append(res.Proposals, tripaction.Proposal{ID: uuid.New(), Summary: s})
	}
	return res
}

type countingResolver struct{ calls int }

func (c *countingResolver) Resolve(context.Context, city.ResolveQuery) (*city.Resolved, error) {
	c.calls++
	return nil, errors.New("not in this test")
}

func drainEvents(ch chan locitypes.StreamEvent) []locitypes.StreamEvent {
	close(ch)
	var evs []locitypes.StreamEvent
	for e := range ch {
		evs = append(evs, e)
	}
	return evs
}

func boundTurn(ch chan locitypes.StreamEvent, msg string) common.ChatContext {
	return common.ChatContext{Ctx: context.Background(), UserID: uuid.New(), TripID: uuid.New(), Message: msg, EventCh: ch, CityName: "Lisbon"}
}

func TestRouteTripTurnCards(t *testing.T) {
	t.Run("cards are handled, one event each, then complete", func(t *testing.T) {
		l := newStreamService(t, &TestLLMClient{})
		ed := &fakeEditor{res: cards("Set dates", "Hotels")}
		l.SetTripEditor(ed)
		ch := make(chan locitypes.StreamEvent, 10)
		cc := boundTurn(ch, "12 to 17 Nov, 4-star hotels")
		cc.RequestID, cc.RequestedSessionID = "req-1", uuid.New()

		turn, err := l.RouteTripTurn(cc)
		require.NoError(t, err)
		require.True(t, turn.Handled)
		require.Len(t, turn.Events, 3)
		require.Equal(t, locitypes.EventTypeActionProposal, turn.Events[0].Type)
		require.Equal(t, "Set dates", turn.Events[0].Message)
		require.IsType(t, tripaction.Proposal{}, turn.Events[0].Data)
		require.Equal(t, locitypes.EventTypeActionProposal, turn.Events[1].Type)
		require.Equal(t, "Hotels", turn.Events[1].Message)
		require.Equal(t, locitypes.EventTypeComplete, turn.Events[2].Type)
		require.True(t, turn.Events[2].IsFinal)
		require.True(t, turn.Events[2].IsTerminal())
		ids := map[string]bool{}
		for _, ev := range turn.Events {
			require.NotEmpty(t, ev.EventID, "clients dedupe by event id")
			require.False(t, ev.Timestamp.IsZero())
			ids[ev.EventID] = true
		}
		require.Len(t, ids, 3, "every event has its own id")
		require.Empty(t, drainEvents(ch), "the handler sends the events, not the router")

		require.Equal(t, 1, ed.callCount())
		require.Equal(t, tripaction.EditRequest{
			UserID: cc.UserID, TripID: cc.TripID, SessionID: cc.RequestedSessionID,
			Message: cc.Message, RequestID: "req-1",
		}, ed.got, "no edit mode, no auto-apply, the client's request id")
	})

	t.Run("a replay with no surviving cards is handled with complete alone", func(t *testing.T) {
		l := newStreamService(t, &TestLLMClient{})
		l.SetTripEditor(&fakeEditor{res: &tripaction.EditResult{Replayed: true}})
		turn, err := l.RouteTripTurn(boundTurn(make(chan locitypes.StreamEvent, 1), "again"))
		require.NoError(t, err)
		require.True(t, turn.Handled)
		require.Len(t, turn.Events, 1)
		require.Equal(t, locitypes.EventTypeComplete, turn.Events[0].Type)
		require.True(t, turn.Events[0].IsFinal)
	})

	notHandled := map[string]struct {
		editor    *fakeEditor
		turn      func(common.ChatContext) common.ChatContext
		wantCalls int
	}{
		"empty result":    {editor: &fakeEditor{res: &tripaction.EditResult{}}, wantCalls: 1},
		"nil result":      {editor: &fakeEditor{}, wantCalls: 1},
		"generic error":   {editor: &fakeEditor{err: errors.New("model down")}, wantCalls: 1},
		"no editor set":   {wantCalls: 0},
		"resume token":    {editor: &fakeEditor{res: cards("x")}, turn: func(cc common.ChatContext) common.ChatContext { cc.ResumeToken = "rt-1"; return cc }},
		"search instead":  {editor: &fakeEditor{res: cards("x")}, turn: func(cc common.ChatContext) common.ChatContext { cc.SearchOnly = true; return cc }},
		"unbound":         {editor: &fakeEditor{res: cards("x")}, turn: func(cc common.ChatContext) common.ChatContext { cc.TripID = uuid.Nil; return cc }},
		"resume, unbound": {editor: &fakeEditor{res: cards("x")}, turn: func(cc common.ChatContext) common.ChatContext { cc.ResumeToken, cc.TripID = "rt", uuid.Nil; return cc }},
	}
	for name, tc := range notHandled {
		t.Run("not handled: "+name, func(t *testing.T) {
			l := newStreamService(t, &TestLLMClient{})
			if tc.editor != nil {
				l.SetTripEditor(tc.editor)
			}
			cc := boundTurn(make(chan locitypes.StreamEvent, 1), "what's good for dinner?")
			if tc.turn != nil {
				cc = tc.turn(cc)
			}
			turn, err := l.RouteTripTurn(cc)
			require.NoError(t, err)
			require.False(t, turn.Handled)
			require.Empty(t, turn.Events)
			if tc.editor != nil {
				require.Equal(t, tc.wantCalls, tc.editor.callCount())
			}
		})
	}

	t.Run("not handled: a hanging editor times out", func(t *testing.T) {
		old := proposeTimeout
		proposeTimeout = 50 * time.Millisecond
		t.Cleanup(func() { proposeTimeout = old })
		l := newStreamService(t, &TestLLMClient{})
		l.SetTripEditor(&fakeEditor{hang: true})
		start := time.Now()
		turn, err := l.RouteTripTurn(boundTurn(make(chan locitypes.StreamEvent, 1), "anything"))
		require.NoError(t, err)
		require.False(t, turn.Handled)
		require.Less(t, time.Since(start), 5*time.Second)
	})

	t.Run("an edit cap refusal is the error", func(t *testing.T) {
		l := newStreamService(t, &TestLLMClient{})
		l.SetTripEditor(&fakeEditor{err: &tripaction.LimitError{Unit: tripaction.UnitEdit, Limit: 20}})
		turn, err := l.RouteTripTurn(boundTurn(make(chan locitypes.StreamEvent, 1), "move dinner"))
		var le *tripaction.LimitError
		require.ErrorAs(t, err, &le)
		require.Equal(t, 20, le.Limit)
		require.False(t, turn.Handled)
	})

	t.Run("a re-send of a turn still in flight is aborted, to try again", func(t *testing.T) {
		l := newStreamService(t, &TestLLMClient{})
		l.SetTripEditor(&fakeEditor{res: &tripaction.EditResult{Replayed: true, InFlight: true}})
		turn, err := l.RouteTripTurn(boundTurn(make(chan locitypes.StreamEvent, 1), "move dinner"))
		var ce *connect.Error
		require.ErrorAs(t, err, &ce)
		require.Equal(t, connect.CodeAborted, ce.Code())
		require.Equal(t, "Still working on your last message. Try again in a moment.", ce.Message())
		require.False(t, turn.Handled)
		require.Empty(t, turn.Events)
	})

	t.Run("a missing meter is the error", func(t *testing.T) {
		l := newStreamService(t, &TestLLMClient{})
		l.SetTripEditor(&fakeEditor{err: tripaction.ErrNoMeter})
		turn, err := l.RouteTripTurn(boundTurn(make(chan locitypes.StreamEvent, 1), "move dinner"))
		require.ErrorIs(t, err, tripaction.ErrNoMeter)
		require.False(t, turn.Handled)
	})
}

// A message with hotel links is a comparison, bound to a trip or not: the
// editor never sees it.
func TestBoundHotelLinksStillCompare(t *testing.T) {
	l := newStreamService(t, &TestLLMClient{})
	ed := &fakeEditor{res: cards("must not be asked")}
	l.SetTripEditor(ed)
	l.SetHotelCompare(&fakeComparer{rep: barcelonaReport()}, &fakeStayChoices{})
	cc := compareTurn(make(chan locitypes.StreamEvent, 1), uuid.New())
	cc.TripID = uuid.New()

	turn, err := l.RouteTripTurn(cc)
	require.NoError(t, err)
	require.False(t, turn.Handled)
	require.Zero(t, ed.callCount())
	require.True(t, l.isHotelComparison(cc))
}

// A bound turn the router declines goes on as a search the way StreamChat
// runs it: RouteTripTurn asks the editor once, the handler marks the turn
// routed, and the pipeline answers it without saving a new trip and without
// asking the editor again. Both gates: the card branch and a routed turn.
func TestBoundTurnStillSuppressesTripSave(t *testing.T) {
	for name, cfg := range map[string]TripEditConfig{
		"gate closed": {},
		"gate open":   {Routing: true, AutoApply: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newStreamService(t, &TestLLMClient{})
			ed := &fakeEditor{res: &tripaction.EditResult{}}
			l.SetTripEditor(ed)
			l.SetTripEdit(cfg)
			ch := make(chan locitypes.StreamEvent, 10)
			cc := boundTurn(ch, "what's good for dinner?")
			cc.TripEditCapable = true
			l.SetTripRouter(&fakeTripRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: cc.TripID}})
			var ran common.ChatContext
			runs := 0
			l.runCityFn = func(cc common.ChatContext) (*locitypes.AiCityResponse, error) {
				runs++
				ran = cc
				return &locitypes.AiCityResponse{}, nil
			}

			turn, err := l.RouteTripTurn(cc)
			require.NoError(t, err)
			require.False(t, turn.Handled, "nothing asked: the turn is a search")
			require.Equal(t, 1, ed.callCount(), "routing asked the editor")
			require.Equal(t, cfg.Routing, ed.got.EditMode, "the gate decides the mode")

			cc.TripTurnRouted = true // what StreamChat sets before the pipeline
			require.NoError(t, l.ProcessUnifiedChatMessageStream(cc))
			evs := drainEvents(ch)
			require.Equal(t, 1, runs)
			require.True(t, ran.SuppressTripSave, "a trip-bound turn never creates a trip")
			require.Equal(t, cc.TripID, ran.TripID)
			require.Equal(t, 1, ed.callCount(), "the pipeline never asks the editor again")
			for _, ev := range evs {
				require.NotEqual(t, locitypes.EventTypeActionProposal, ev.Type)
				require.NotEqual(t, locitypes.EventTypeTripEdit, ev.Type)
			}
		})
	}
}

func TestUnboundTurn_NeverAsksTheEditor(t *testing.T) {
	l := newStreamService(t, &TestLLMClient{})
	ed := &fakeEditor{res: cards("must not be asked")}
	l.SetTripEditor(ed)
	l.runCityFn = func(cc common.ChatContext) (*locitypes.AiCityResponse, error) {
		require.False(t, cc.SuppressTripSave)
		return &locitypes.AiCityResponse{}, nil
	}
	ch := make(chan locitypes.StreamEvent, 10)
	cc := boundTurn(ch, "3 days in Lisbon")
	cc.TripID, cc.StopRun = uuid.Nil, true
	require.NoError(t, l.ProcessUnifiedChatMessageStream(cc))
	drainEvents(ch)
	require.Zero(t, ed.callCount())
}

// A trip-bound turn is about one trip: it never plans (and saves) a new
// multi-city trip, even when the message or the client names two cities.
func TestBoundTurn_NeverPlansMultiCity(t *testing.T) {
	l := newStreamService(t, &TestLLMClient{})
	l.SetTripEditor(&fakeEditor{})
	res := &countingResolver{}
	l.SetCityResolver(res)
	runs := 0
	l.runCityFn = func(cc common.ChatContext) (*locitypes.AiCityResponse, error) {
		runs++
		require.True(t, cc.SuppressTripSave)
		return &locitypes.AiCityResponse{}, nil
	}
	ch := make(chan locitypes.StreamEvent, 10)
	cc := boundTurn(ch, "dinner in Lisbon and Porto?")
	cc.MultiCityCapable = true
	cc.Stops = []common.TripStopRequest{{CityName: "Lisbon", Nights: 2}, {CityName: "Porto", Nights: 2}}
	require.NoError(t, l.ProcessUnifiedChatMessageStream(cc))
	drainEvents(ch)
	require.Zero(t, res.calls, "no multi-city planning on a bound turn")
	require.Equal(t, 1, runs)
}

func TestGenerateDays_RunsAPresetCityWithoutSaving(t *testing.T) {
	l := newStreamService(t, &TestLLMClient{})
	parent := uuid.New()
	l.runCityFn = func(cc common.ChatContext) (*locitypes.AiCityResponse, error) {
		require.Equal(t, parent, cc.ParentSessionID, "a re-plan hangs under the trip's thread")
		require.True(t, cc.StopRun)
		require.True(t, cc.SuppressTripSave)
		require.Equal(t, 2, cc.PresetTripDays)
		require.Equal(t, "Lisbon", cc.CityName)
		cc.EventCh <- locitypes.StreamEvent{Type: locitypes.EventTypeProgress} // nobody reads a re-plan's stream; must not block
		return &locitypes.AiCityResponse{PointsOfInterest: []locitypes.POIDetailedInfo{
			{Name: "Belém", Day: 1}, {Name: "Alfama", Day: 1}, {Name: "Sintra", Day: 2},
		}}, nil
	}
	days, err := l.GenerateDays(context.Background(), uuid.New(), parent, "Lisbon", 2)
	require.NoError(t, err)
	require.Len(t, days, 2)
	require.Len(t, days[0].Stops, 2)
}

func TestGenerateDays_NothingGenerated(t *testing.T) {
	l := newStreamService(t, &TestLLMClient{})
	l.runCityFn = func(common.ChatContext) (*locitypes.AiCityResponse, error) { return &locitypes.AiCityResponse{}, nil }
	_, err := l.GenerateDays(context.Background(), uuid.New(), uuid.Nil, "Lisbon", 2)
	require.Error(t, err)
}
