package handler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat/chatconnect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/resumebuf"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/hotelcompare"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/runs"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// These tests drive the real StreamChat through the production interceptor
// order (auth, run cap, search quota) with the real RouteTripTurn: only the
// trip editor, the pipeline and the stores are fakes.

const meterHotelLinks = "what do you think about https://www.booking.com/Share-gpcrrRv 385 euros vs https://www.booking.com/Share-6nDTCI 349"

// meterEditor stands in for tripaction.Service.Edit, counting calls.
type meterEditor struct {
	mu    sync.Mutex
	res   *tripaction.EditResult
	err   error
	panic bool
	calls int
	got   tripaction.EditRequest
}

func (e *meterEditor) Edit(_ context.Context, req tripaction.EditRequest) (*tripaction.EditResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	e.got = req
	if e.panic {
		panic("simulated editor panic")
	}
	return e.res, e.err
}

func (e *meterEditor) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

func (e *meterEditor) request() tripaction.EditRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.got
}

// meterRouter stands in for tripaction.Service.Route, counting calls.
type meterRouter struct {
	mu    sync.Mutex
	route tripaction.Route
	err   error
	calls int
}

func (r *meterRouter) Route(context.Context, tripaction.RouteInput) (tripaction.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.route, r.err
}

func (r *meterRouter) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// routeWith switches routing on with r as the router, as the flags do.
func (m *meterHarness) routeWith(r *meterRouter) {
	m.svc.SetTripRouter(r)
	m.svc.SetTripEdit(service.TripEditConfig{Routing: true, AutoApply: true, SessionFollowUps: true})
}

var tripEditCapable = []chatv1.ClientCapability{chatv1.ClientCapability_CLIENT_CAPABILITY_TRIP_EDIT}

// capableRequest is an unbound message from a client that renders trip_edit and trip_pick.
func capableRequest(msg string) *chatv1.ChatRequest {
	return &chatv1.ChatRequest{Message: msg, CityName: proto.String("Lisbon"), Capabilities: tripEditCapable}
}

// writtenEdit is an edit-mode turn that wrote the trip, owned by owner.
func writtenEdit(owner uuid.UUID) *tripaction.EditResult {
	id := uuid.New()
	return &tripaction.EditResult{
		TripID: id, Trip: &trip.Trip{ID: id, UserID: owner, Title: "Lisbon · 3 days", CityName: "Lisbon"},
		PriorVersion: 3, AppliedVersion: 4, AddedStopIDs: []uuid.UUID{uuid.New()},
		Summary: "Added Belém Tower to day 2.",
	}
}

var tripEditEvents = []chatv1.StreamEventType{
	chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_EDIT,
	chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE,
}

func twoCards() *tripaction.EditResult {
	return &tripaction.EditResult{Proposals: []tripaction.Proposal{
		{ID: uuid.New(), Summary: "Set dates"}, {ID: uuid.New(), Summary: "Hotels"},
	}}
}

// unusedComparer only makes the router see a comparison; the pipeline is a fake.
type unusedComparer struct{}

func (unusedComparer) Compare(context.Context, hotelcompare.Request, func(string)) (*hotelcompare.Report, error) {
	return nil, errors.New("not in this test")
}

// meteringService is the real ServiceImpl's router with a fake pipeline that
// counts its runs and answers like a search does: start, then complete.
type meteringService struct {
	*service.ServiceImpl
	mu   sync.Mutex
	runs int
	// after, when set, runs on the pipeline goroutine once its events are sent.
	after func(cc common.ChatContext)
}

func (s *meteringService) ProcessUnifiedChatMessageStream(cc common.ChatContext) error {
	s.mu.Lock()
	s.runs++
	s.mu.Unlock()
	sid := uuid.New()
	cc.EventCh <- locitypes.StreamEvent{Type: locitypes.EventTypeStart, EventID: "p1", Data: map[string]any{
		"domain": "itinerary", "city": "Lisbon", "session_id": sid.String(),
	}}
	cc.EventCh <- locitypes.StreamEvent{Type: locitypes.EventTypeComplete, EventID: "p2", IsFinal: true}
	if s.after != nil {
		s.after(cc)
	}
	return nil
}

func (s *meteringService) pipelineRuns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs
}

// countingQuota is the search quota: it counts every unit asked for.
type countingQuota struct {
	mu        sync.Mutex
	calls     int
	exhausted bool
}

func (q *countingQuota) ConsumeQuota(context.Context, uuid.UUID, string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls++
	if q.exhausted {
		return &subscription.QuotaExceededError{Plan: subscription.PlanFree, Limit: 10}
	}
	return nil
}

func (q *countingQuota) count() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.calls
}

func (*countingQuota) EffectivePlan(context.Context, uuid.UUID) (string, error) {
	return subscription.PlanFree, nil
}

func (*countingQuota) InvalidatePlan(uuid.UUID) {}

// meterRunStore counts what happens to run rows. A released reservation was
// never claimed: the cap interceptor only releases unclaimed ones.
type meterRunStore struct {
	runs.Store
	mu                                  sync.Mutex
	owner                               uuid.UUID
	ownedSession                        uuid.UUID
	full                                bool
	reserved, released, attached, ended int
}

func (s *meterRunStore) Reserve(context.Context, uuid.UUID) (uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full {
		return uuid.Nil, runs.ErrAtCapacity
	}
	s.reserved++
	return uuid.New(), nil
}

func (s *meterRunStore) Release(context.Context, uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released++
	return nil
}

func (s *meterRunStore) Attach(context.Context, uuid.UUID, uuid.UUID, string, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attached++
	return nil
}

func (s *meterRunStore) Finish(_ context.Context, id uuid.UUID, st runs.Status, _ string) (runs.Run, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended++
	return runs.Run{ID: id, Status: st}, true, nil
}

func (s *meterRunStore) FindBySession(_ context.Context, userID, sessionID uuid.UUID) (runs.Run, bool, error) {
	if s.ownedSession == uuid.Nil || userID != s.owner || sessionID != s.ownedSession {
		return runs.Run{}, false, nil
	}
	return runs.Run{UserID: userID, SessionID: sessionID, Status: runs.StatusRunning}, true, nil
}

type runCounts struct{ reserved, released, attached, ended int }

func (s *meterRunStore) counts() runCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return runCounts{s.reserved, s.released, s.attached, s.ended}
}

type meterHarness struct {
	userID uuid.UUID
	editor *meterEditor
	quota  *countingQuota
	store  *meterRunStore
	svc    *meteringService
	h      *ChatHandler
	client chatconnect.ChatServiceClient
}

func newMeterHarness(t *testing.T, editor *meterEditor, quota *countingQuota, withRuns bool) *meterHarness {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	impl := &service.ServiceImpl{}
	impl.SetLogger(logger)
	impl.SetTripEditor(editor)
	impl.SetHotelCompare(unusedComparer{}, nil)
	svc := &meteringService{ServiceImpl: impl}
	m := &meterHarness{userID: uuid.New(), editor: editor, quota: quota, svc: svc}
	m.store = &meterRunStore{owner: m.userID}
	m.h = NewChatHandler(svc, logger, nil)
	m.h.resumeBuf = resumebuf.New()

	interceptors := []connect.Interceptor{claimsInjector{userID: m.userID.String()}}
	if withRuns {
		m.h = m.h.WithRuns(m.store, nil)
		interceptors = append(interceptors, runs.NewCapInterceptor(m.store, logger))
	}
	interceptors = append(interceptors, subscription.NewRateLimitInterceptor(quota))

	mux := http.NewServeMux()
	path, handler := chatconnect.NewChatServiceHandler(m.h, connect.WithInterceptors(interceptors...))
	mux.Handle(path, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	m.client = chatconnect.NewChatServiceClient(srv.Client(), srv.URL)
	return m
}

func (m *meterHarness) stream(t *testing.T, msg *chatv1.ChatRequest) ([]*chatv1.StreamEvent, error) {
	t.Helper()
	return receiveAll(t, m.client, connect.NewRequest(msg))
}

// releasedNotClaimed waits for the cap interceptor's deferred release.
func (m *meterHarness) releasedNotClaimed(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return m.store.counts().released == 1 }, 5*time.Second, 10*time.Millisecond,
		"the reservation is released, not claimed")
	c := m.store.counts()
	require.Equal(t, 1, c.reserved)
	require.Zero(t, c.attached)
	require.Zero(t, c.ended, "no run was tracked")
}

func boundRequest(msg string) *chatv1.ChatRequest {
	return &chatv1.ChatRequest{
		Message:  msg,
		CityName: proto.String("Lisbon"),
		TripId:   proto.String(uuid.NewString()),
	}
}

func eventTypes(evs []*chatv1.StreamEvent) []chatv1.StreamEventType {
	out := make([]chatv1.StreamEventType, len(evs))
	for i, ev := range evs {
		out[i] = ev.GetEventType()
	}
	return out
}

var cardTurnEvents = []chatv1.StreamEventType{
	chatv1.StreamEventType_STREAM_EVENT_TYPE_ACTION_PROPOSAL,
	chatv1.StreamEventType_STREAM_EVENT_TYPE_ACTION_PROPOSAL,
	chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE,
}

var searchEvents = []chatv1.StreamEventType{
	chatv1.StreamEventType_STREAM_EVENT_TYPE_START,
	chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE,
}

// TestStreamChatCharges is the StreamChat charge matrix. The edit unit
// itself is spent (or, for a replay, not) inside Edit, whose own tests pin
// it; so wantEditorCalls here is how often the turn asked the editor, and a
// replayed turn asks it once for no unit. Searches is every unit asked of the
// quota. A row with a router runs with routing on, as the flags turn it on.
func TestStreamChatCharges(t *testing.T) {
	type row struct {
		editor          *meterEditor
		router          *meterRouter
		req             func(m *meterHarness) *chatv1.ChatRequest
		wantSearch      int
		wantEditorCalls int
		wantRun         bool
		wantUnclaimed   bool
		wantEvents      []chatv1.StreamEventType
	}
	cardReplay := twoCards()
	cardReplay.Replayed = true
	editReplay := writtenEdit(uuid.New())
	editReplay.Replayed = true
	rows := map[string]row{
		"1 resume replayed from the buffer": {
			editor: &meterEditor{res: twoCards()},
			req: func(m *meterHarness) *chatv1.ChatRequest {
				sid := uuid.New()
				m.store.ownedSession = sid
				m.h.resumeBuf.Append(sid.String(), locitypes.StreamEvent{Type: locitypes.EventTypeStart, EventID: "e1"})
				m.h.resumeBuf.Append(sid.String(), locitypes.StreamEvent{Type: locitypes.EventTypeComplete, EventID: "e2", IsFinal: true})
				r := boundRequest("resume")
				r.SessionId, r.ResumeToken = proto.String(sid.String()), proto.String("e1")
				return r
			},
			wantEvents: []chatv1.StreamEventType{chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE},
		},
		"2 resume the buffer cannot serve, which generates": {
			editor: &meterEditor{res: twoCards()},
			req: func(*meterHarness) *chatv1.ChatRequest {
				r := boundRequest("resume")
				r.SessionId, r.ResumeToken = proto.String(uuid.NewString()), proto.String("e1")
				return r
			},
			wantSearch: 1, wantRun: true, wantEvents: searchEvents,
		},
		"3 message with hotel links (comparison)": {
			editor: &meterEditor{res: twoCards()},
			req: func(*meterHarness) *chatv1.ChatRequest {
				r := boundRequest(meterHotelLinks)
				r.Capabilities = []chatv1.ClientCapability{chatv1.ClientCapability_CLIENT_CAPABILITY_HOTEL_COMPARISON}
				return r
			},
			wantSearch: 1, wantRun: true, wantEvents: searchEvents,
		},
		"4 unbound turn, not routed": {
			editor: &meterEditor{res: twoCards()},
			req: func(*meterHarness) *chatv1.ChatRequest {
				return &chatv1.ChatRequest{Message: "3 days in Lisbon", CityName: proto.String("Lisbon")}
			},
			wantSearch: 1, wantRun: true, wantEvents: searchEvents,
		},
		"5 trip turn answered as cards": {
			editor:          &meterEditor{res: twoCards()},
			req:             func(*meterHarness) *chatv1.ChatRequest { return boundRequest("12 to 17 Nov, 4-star hotels") },
			wantEditorCalls: 1,
			wantEvents:      cardTurnEvents,
		},
		"6 trip turn that falls through to a generated answer": {
			editor:     &meterEditor{res: &tripaction.EditResult{}},
			req:        func(*meterHarness) *chatv1.ChatRequest { return boundRequest("what's good for dinner?") },
			wantSearch: 1, wantEditorCalls: 1, wantRun: true, wantEvents: searchEvents,
		},
		"7 trip_pick turn (the server asks which trip)": {
			editor: &meterEditor{res: twoCards()},
			router: &meterRouter{route: tripaction.Route{Kind: tripaction.RoutePick, Candidates: []trip.TripSummary{
				{ID: uuid.New(), Title: "Lisbon · 3 days", CityName: "Lisbon", Days: 3, UpdatedAt: time.Now()},
				{ID: uuid.New(), Title: "Lisbon weekend", CityName: "Lisbon", Days: 2, UpdatedAt: time.Now()},
			}}},
			req:           func(*meterHarness) *chatv1.ChatRequest { return capableRequest("add a museum to my Lisbon trip") },
			wantUnclaimed: true,
			wantEvents: []chatv1.StreamEventType{
				chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_PICK,
				chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE,
			},
		},
		"8 card turn replayed for a repeated request_id": {
			editor: &meterEditor{res: cardReplay},
			req: func(*meterHarness) *chatv1.ChatRequest {
				r := boundRequest("12 to 17 Nov, 4-star hotels")
				r.RequestId = proto.String("r1")
				return r
			},
			wantEditorCalls: 1, wantUnclaimed: true, wantEvents: cardTurnEvents,
		},
		"8 trip_edit turn replayed for a repeated request_id": {
			editor: &meterEditor{res: editReplay},
			router: &meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: editReplay.TripID}},
			req: func(*meterHarness) *chatv1.ChatRequest {
				r := capableRequest("add Belém Tower to my trip")
				r.RequestId = proto.String("r1")
				return r
			},
			wantEditorCalls: 1, wantUnclaimed: true, wantEvents: tripEditEvents,
		},
		"routed trip turn answered as a trip_edit": {
			editor:          &meterEditor{res: writtenEdit(uuid.New())},
			router:          &meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: uuid.New()}},
			req:             func(*meterHarness) *chatv1.ChatRequest { return capableRequest("add Belém Tower to my trip") },
			wantEditorCalls: 1, wantUnclaimed: true, wantEvents: tripEditEvents,
		},
		"routed trip turn that falls through to a generated answer": {
			editor:     &meterEditor{res: &tripaction.EditResult{}},
			router:     &meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: uuid.New()}},
			req:        func(*meterHarness) *chatv1.ChatRequest { return capableRequest("what's good near my trip?") },
			wantSearch: 1, wantEditorCalls: 1, wantRun: true, wantEvents: searchEvents,
		},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			m := newMeterHarness(t, tc.editor, &countingQuota{}, true)
			if tc.router != nil {
				m.routeWith(tc.router)
			}
			evs, err := m.stream(t, tc.req(m))
			require.NoError(t, err)
			require.Equal(t, tc.wantEvents, eventTypes(evs))
			require.Equal(t, tc.wantSearch, m.quota.count(), "search units")
			require.Equal(t, tc.wantEditorCalls, m.editor.count(), "editor asked")
			require.Equal(t, tc.wantRun, m.svc.pipelineRuns() == 1, "pipeline ran")
			require.LessOrEqual(t, m.svc.pipelineRuns(), 1)
			if tc.router != nil && tc.wantEditorCalls == 1 {
				require.True(t, m.editor.request().EditMode, "a routed turn edits in edit mode")
				require.True(t, m.editor.request().AutoApply)
			}
			if tc.wantUnclaimed {
				m.releasedNotClaimed(t)
			}
		})
	}
}

// requireRefusal asserts a cap refusal with reason and returns its message.
func requireRefusal(t *testing.T, err error, reason string) string {
	t.Helper()
	var ce *connect.Error
	require.ErrorAs(t, err, &ce)
	require.Equal(t, connect.CodeResourceExhausted, ce.Code())
	require.Equal(t, reason, ce.Meta().Get(subscription.QuotaReasonHeader))
	return ce.Message()
}

func TestStreamChatCapsAreIndependent(t *testing.T) {
	editCap := func() *meterEditor {
		return &meterEditor{err: &tripaction.LimitError{Unit: tripaction.UnitEdit, Plan: subscription.PlanFree, Limit: 20}}
	}

	t.Run("search quota exhausted, a card turn still gets its cards", func(t *testing.T) {
		m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{exhausted: true}, true)
		evs, err := m.stream(t, boundRequest("12 to 17 Nov"))
		require.NoError(t, err)
		require.Equal(t, cardTurnEvents, eventTypes(evs))
		require.Zero(t, m.quota.count(), "no search unit asked for")
		require.Zero(t, m.svc.pipelineRuns())
	})

	t.Run("edit cap refuses with its own reason and copy", func(t *testing.T) {
		m := newMeterHarness(t, editCap(), &countingQuota{}, true)
		evs, err := m.stream(t, boundRequest("move dinner to day 2"))
		msg := requireRefusal(t, err, subscription.QuotaReasonEditDaily)
		require.Equal(t, "You've used today's 20 AI edits. Edit the trip by hand, or try again tomorrow.", msg)
		require.Empty(t, evs)
		require.Zero(t, m.quota.count(), "no search unit asked for")
		require.Zero(t, m.svc.pipelineRuns())
		m.releasedNotClaimed(t)
	})

	t.Run("both exhausted, a change is refused as an edit", func(t *testing.T) {
		m := newMeterHarness(t, editCap(), &countingQuota{exhausted: true}, true)
		evs, err := m.stream(t, boundRequest("move dinner to day 2"))
		requireRefusal(t, err, subscription.QuotaReasonEditDaily)
		require.Empty(t, evs)
		require.Zero(t, m.quota.count(), "the search quota was not asked")
	})

	t.Run("edit meter exhausted but no change asked, the search answers", func(t *testing.T) {
		// Edit charges nothing for a turn that asks for nothing, so a full
		// edit meter never sees it: the editor just answers empty.
		m := newMeterHarness(t, &meterEditor{res: &tripaction.EditResult{}}, &countingQuota{}, true)
		evs, err := m.stream(t, boundRequest("what's good for dinner?"))
		require.NoError(t, err)
		require.Equal(t, searchEvents, eventTypes(evs))
		require.Equal(t, 1, m.quota.count(), "exactly one search unit")
		require.Equal(t, 1, m.svc.pipelineRuns())
	})

	t.Run("a resume the buffer cannot serve, at the run cap, costs no search", func(t *testing.T) {
		m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{}, true)
		m.store.full = true
		req := boundRequest("resume")
		req.SessionId, req.ResumeToken = proto.String(uuid.NewString()), proto.String("e1")
		evs, err := m.stream(t, req)
		require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
		require.ErrorContains(t, err, runs.CapMessage)
		require.Empty(t, evs)
		require.Zero(t, m.quota.count(), "a refusal never charges")
		require.Zero(t, m.editor.count())
		require.Zero(t, m.svc.pipelineRuns())
	})

	t.Run("a resume that falls through, search quota exhausted, releases its own reservation", func(t *testing.T) {
		m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{exhausted: true}, true)
		req := boundRequest("resume")
		req.SessionId, req.ResumeToken = proto.String(uuid.NewString()), proto.String("e1")
		evs, err := m.stream(t, req)
		requireRefusal(t, err, subscription.QuotaReasonFreeDaily)
		require.Empty(t, evs)
		require.Equal(t, 1, m.quota.count())
		require.Zero(t, m.svc.pipelineRuns())
		// The cap interceptor reserves nothing for a resume: this is the
		// handler's own reservation, given back.
		m.releasedNotClaimed(t)
	})

	t.Run("search quota exhausted on an unbound turn", func(t *testing.T) {
		m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{exhausted: true}, true)
		evs, err := m.stream(t, &chatv1.ChatRequest{Message: "3 days in Lisbon", CityName: proto.String("Lisbon")})
		requireRefusal(t, err, subscription.QuotaReasonFreeDaily)
		require.Empty(t, evs)
		require.Equal(t, 1, m.quota.count())
		require.Zero(t, m.editor.count())
		require.Zero(t, m.svc.pipelineRuns())
		m.releasedNotClaimed(t)
	})
}

func TestBoundSearchInsteadIsASearch(t *testing.T) {
	m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{}, true)
	req := boundRequest("12 to 17 Nov")
	req.Intent = chatv1.ChatIntent_CHAT_INTENT_SEARCH
	evs, err := m.stream(t, req)
	require.NoError(t, err)
	require.Equal(t, searchEvents, eventTypes(evs))
	require.Zero(t, m.editor.count(), "\"Search instead\" is never an edit")
	require.Equal(t, 1, m.svc.pipelineRuns())
	require.Equal(t, 1, m.quota.count())
}

func TestCardTurnWritesNoSearchRecord(t *testing.T) {
	t.Run("claims no run", func(t *testing.T) {
		m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{}, true)
		evs, err := m.stream(t, boundRequest("12 to 17 Nov"))
		require.NoError(t, err)
		require.Equal(t, cardTurnEvents, eventTypes(evs))
		require.Zero(t, m.svc.pipelineRuns())
		m.releasedNotClaimed(t)
	})

	t.Run("appends nothing to the resume buffer", func(t *testing.T) {
		// Without a run store the requested session keys the buffer from
		// the first event, so any event of this turn that went through the
		// live loop would land under sid.
		m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{}, false)
		sid := uuid.New()
		req := boundRequest("12 to 17 Nov")
		req.SessionId = proto.String(sid.String())
		evs, err := m.stream(t, req)
		require.NoError(t, err)
		require.Equal(t, cardTurnEvents, eventTypes(evs))
		require.Zero(t, m.svc.pipelineRuns())
		_, buffered := m.h.resumeBuf.Replay(sid.String(), "")
		require.False(t, buffered, "a card turn is not resumable; its request_id replays it")
	})
}

// A trip service built without a meter is an outage, never free edits.
func TestStreamChatNoMeterIsAnOutage(t *testing.T) {
	m := newMeterHarness(t, &meterEditor{err: tripaction.ErrNoMeter}, &countingQuota{}, true)
	evs, err := m.stream(t, boundRequest("move dinner to day 2"))
	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
	require.Empty(t, evs)
	require.Zero(t, m.quota.count())
	require.Zero(t, m.svc.pipelineRuns())
	m.releasedNotClaimed(t)
}

// Edit answers a turn whose later card writes failed with the cards it
// stored and no error: that is a card turn, never a search on top.
func TestStreamChatPartialEditIsACardTurn(t *testing.T) {
	partial := &tripaction.EditResult{Proposals: []tripaction.Proposal{{ID: uuid.New(), Summary: "Add custard tarts"}}}
	m := newMeterHarness(t, &meterEditor{res: partial}, &countingQuota{}, true)
	evs, err := m.stream(t, boundRequest("custard tarts on day 1, and drop Belém Tower"))
	require.NoError(t, err)
	require.Equal(t, []chatv1.StreamEventType{
		chatv1.StreamEventType_STREAM_EVENT_TYPE_ACTION_PROPOSAL,
		chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE,
	}, eventTypes(evs))
	require.Zero(t, m.quota.count(), "no search unit")
	require.Equal(t, 1, m.editor.count())
	require.Zero(t, m.svc.pipelineRuns())
	m.releasedNotClaimed(t)
}

// A panic while routing runs on the RPC goroutine, outside the pipeline's
// recover: the client gets Internal and nothing is charged.
func TestStreamChatRoutingPanicIsInternal(t *testing.T) {
	m := newMeterHarness(t, &meterEditor{panic: true}, &countingQuota{}, true)
	evs, err := m.stream(t, boundRequest("move dinner to day 2"))
	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
	require.Empty(t, evs)
	m.releasedNotClaimed(t)
	require.Equal(t, 1, m.editor.count())
	require.Zero(t, m.quota.count(), "no search unit")
	require.Zero(t, m.svc.pipelineRuns())
}

// A re-send that lands while its first attempt is still running is told to
// try again: never a blank turn, never a search, never an edit unit.
func TestStreamChatInFlightReSendIsAborted(t *testing.T) {
	m := newMeterHarness(t, &meterEditor{res: &tripaction.EditResult{Replayed: true, InFlight: true}}, &countingQuota{}, true)
	req := boundRequest("move dinner to day 2")
	req.RequestId = proto.String("r1")
	evs, err := m.stream(t, req)
	var ce *connect.Error
	require.ErrorAs(t, err, &ce)
	require.Equal(t, connect.CodeAborted, ce.Code())
	require.Equal(t, "Still working on your last message. Try again in a moment.", ce.Message())
	require.Empty(t, evs)
	require.Zero(t, m.quota.count(), "no search unit")
	require.Equal(t, 1, m.editor.count(), "the editor replayed; a replay spends no edit unit")
	require.Zero(t, m.svc.pipelineRuns())
	m.releasedNotClaimed(t)
}

// The pipeline's context is detached from the RPC: it outlives the
// handler's return, so a generation finishes after the client has gone.
func TestStreamChatPipelineOutlivesTheHandler(t *testing.T) {
	m := newMeterHarness(t, &meterEditor{}, &countingQuota{}, true)
	returned := make(chan struct{})
	ctxErr := make(chan error, 1)
	m.svc.after = func(cc common.ChatContext) {
		<-returned
		ctxErr <- cc.Ctx.Err()
	}
	evs, err := m.stream(t, &chatv1.ChatRequest{Message: "3 days in Lisbon", CityName: proto.String("Lisbon")})
	require.NoError(t, err)
	require.Equal(t, searchEvents, eventTypes(evs))
	close(returned) // the stream has ended, so the handler has returned
	select {
	case got := <-ctxErr:
		require.NoError(t, got, "the pipeline's context is still live after the handler returned")
	case <-time.After(5 * time.Second):
		t.Fatal("the pipeline never reported")
	}
}

// "Search instead" re-sends the same message with intent = SEARCH: a search,
// whatever the router would have made of it.
func TestSearchInsteadIsASearch(t *testing.T) {
	m := newMeterHarness(t, &meterEditor{res: writtenEdit(uuid.New())}, &countingQuota{}, true)
	r := &meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: uuid.New()}}
	m.routeWith(r)
	req := capableRequest("add Belém Tower to my trip")
	req.Intent = chatv1.ChatIntent_CHAT_INTENT_SEARCH
	evs, err := m.stream(t, req)
	require.NoError(t, err)
	require.Equal(t, searchEvents, eventTypes(evs))
	require.Zero(t, r.count(), "never routed")
	require.Zero(t, m.editor.count())
	require.Equal(t, 1, m.svc.pipelineRuns())
	require.Equal(t, 1, m.quota.count(), "exactly one search")
}

// On a routed turn an edit that fails is answered as an edit that changed
// nothing, never as a search: with trip_id or without, it costs nothing.
func TestRoutedEditFailureIsAnEditReply(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(map[bool]string{false: "unbound", true: "with trip_id"}[bound], func(t *testing.T) {
			m := newMeterHarness(t, &meterEditor{err: errors.New("extraction failed: upstream 500")}, &countingQuota{}, true)
			req := capableRequest("add Belém Tower to my trip")
			target := uuid.New()
			if bound {
				req.TripId = proto.String(target.String())
			}
			m.routeWith(&meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: target}})
			evs, err := m.stream(t, req)
			require.NoError(t, err)
			require.Equal(t, tripEditEvents, eventTypes(evs))
			require.Equal(t, "I couldn't work that change out. Nothing was changed.", evs[0].GetMessage())
			p := evs[0].GetTripEdit()
			require.Equal(t, target.String(), p.GetTripId())
			require.Equal(t, p.GetPriorVersion(), p.GetAppliedVersion())
			require.Empty(t, p.GetSummary())
			require.Nil(t, p.GetTrip())
			require.Zero(t, m.quota.count(), "no search unit")
			require.Zero(t, m.svc.pipelineRuns())
			m.releasedNotClaimed(t)
		})
	}
}

// The trip rides on a trip_edit only for its owner, hydrated the way GetTrip
// hydrates it; a co-planner gets the id and the summary.
func TestRoutedTripEditCarriesTheTripOnlyForItsOwner(t *testing.T) {
	presenter := func(calls *int) TripPresenter {
		// Like trip.Handler.PresentTrip, it refuses a viewer who is not the
		// owner, so the owner case shows the handler passes the right one.
		return func(_ context.Context, viewer uuid.UUID, tr *trip.Trip) *tripv1.TripDraft {
			*calls++
			if viewer != tr.UserID {
				return nil
			}
			return &tripv1.TripDraft{Id: tr.ID.String(), Title: "hydrated " + tr.Title}
		}
	}
	t.Run("owner", func(t *testing.T) {
		calls := 0
		m := newMeterHarness(t, &meterEditor{}, &countingQuota{}, true)
		m.editor.res = writtenEdit(m.userID)
		m.h = m.h.WithTripPresenter(presenter(&calls))
		m.routeWith(&meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: m.editor.res.TripID}})
		evs, err := m.stream(t, capableRequest("add Belém Tower to my trip"))
		require.NoError(t, err)
		require.Equal(t, tripEditEvents, eventTypes(evs))
		require.Equal(t, "hydrated Lisbon · 3 days", evs[0].GetTripEdit().GetTrip().GetTitle())
		require.Equal(t, 1, calls)
	})
	t.Run("co-planner", func(t *testing.T) {
		calls := 0
		m := newMeterHarness(t, &meterEditor{res: writtenEdit(uuid.New())}, &countingQuota{}, true)
		m.h = m.h.WithTripPresenter(presenter(&calls))
		m.routeWith(&meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: m.editor.res.TripID}})
		evs, err := m.stream(t, capableRequest("add Belém Tower to our trip"))
		require.NoError(t, err)
		require.Equal(t, tripEditEvents, eventTypes(evs))
		p := evs[0].GetTripEdit()
		require.Nil(t, p.GetTrip(), "a co-planner never gets the owner's trip")
		require.Equal(t, m.editor.res.TripID.String(), p.GetTripId())
		require.Equal(t, "Added Belém Tower to day 2.", p.GetSummary())
		require.Zero(t, calls, "the presenter runs only past the owner gate")
	})
	t.Run("without a presenter the owner gets the bare trip", func(t *testing.T) {
		m := newMeterHarness(t, &meterEditor{}, &countingQuota{}, true)
		m.editor.res = writtenEdit(m.userID)
		m.routeWith(&meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: m.editor.res.TripID}})
		evs, err := m.stream(t, capableRequest("add Belém Tower to my trip"))
		require.NoError(t, err)
		require.Equal(t, "Lisbon · 3 days", evs[0].GetTripEdit().GetTrip().GetTitle())
	})
}

// A re-send with the same request_id replays what the first reply said:
// the same trip_edit on the wire.
func TestRoutedReplayIsTheSameTripEdit(t *testing.T) {
	m := newMeterHarness(t, &meterEditor{}, &countingQuota{}, true)
	first := writtenEdit(m.userID)
	first.ChangedStopIDs = []uuid.UUID{uuid.New()}
	first.Skipped = []string{"Alfama"}
	first.Unresolved = []tripaction.Unresolved{{Query: "unicorn bar", City: "Lisbon", Day: 2}}
	m.editor.res = first
	m.routeWith(&meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: first.TripID}})
	req := capableRequest("add Belém Tower to my trip")
	req.RequestId = proto.String("r1")
	a, err := m.stream(t, req)
	require.NoError(t, err)

	replay := *first
	replay.Replayed = true
	m.editor.mu.Lock()
	m.editor.res = &replay
	m.editor.mu.Unlock()
	b, err := m.stream(t, req)
	require.NoError(t, err)

	require.Equal(t, tripEditEvents, eventTypes(a))
	require.Equal(t, eventTypes(a), eventTypes(b))
	require.Equal(t, a[0].GetMessage(), b[0].GetMessage())
	require.True(t, proto.Equal(a[0].GetTripEdit(), b[0].GetTripEdit()), "the replay is the first reply")
	require.Zero(t, m.quota.count())
}

// placesByID is the POI store the trip handler hydrates stops from.
type placesByID map[uuid.UUID]*locitypes.POIDetailedInfo

func (p placesByID) GetPOIByID(_ context.Context, id uuid.UUID) (*locitypes.POIDetailedInfo, error) {
	if poi, ok := p[id]; ok {
		return poi, nil
	}
	return nil, errors.New("not found")
}

// The trip_edit event's trip goes through the event's JSON round-trip before
// the real trip handler hydrates it: the stop still names its place, and the
// owner's phone gets the pin.
func TestRoutedTripEditHydratesThroughTheTripHandler(t *testing.T) {
	belem := uuid.New()
	th := trip.NewHandler(nil, "", nil, nil).WithPlaces(placesByID{
		belem: {ID: belem, Name: "Belém Tower", Latitude: 38.6916, Longitude: -9.2160},
	})
	m := newMeterHarness(t, &meterEditor{}, &countingQuota{}, true)
	res := writtenEdit(m.userID)
	res.Trip.Days = []trip.TripDay{{ID: uuid.New(), DayNumber: 1, Stops: []trip.TripStop{
		{ID: res.AddedStopIDs[0], POIID: belem.String(), Name: "Belém Tower"},
	}}}
	m.editor.res = res
	m.h = m.h.WithTripPresenter(th.PresentTrip)
	m.routeWith(&meterRouter{route: tripaction.Route{Kind: tripaction.RouteEdit, TripID: res.TripID}})

	evs, err := m.stream(t, capableRequest("add Belém Tower to my trip"))
	require.NoError(t, err)
	require.Equal(t, tripEditEvents, eventTypes(evs))
	stop := evs[0].GetTripEdit().GetTrip().GetDays()[0].GetStops()[0]
	require.Equal(t, belem.String(), stop.GetPoiId())
	require.NotNil(t, stop.GetPoi(), "hydrated with its place")
	require.InDelta(t, 38.6916, stop.GetPoi().GetLatitude(), 1e-6)
	require.Equal(t, tripv1.TripRole_TRIP_ROLE_OWNER, evs[0].GetTripEdit().GetTrip().GetViewerRole())
}
