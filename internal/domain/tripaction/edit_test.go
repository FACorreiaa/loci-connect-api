package tripaction

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type memEditLog struct {
	rows     map[string]*EditRecord
	claims   int
	releases int
}

func newMemEditLog() *memEditLog { return &memEditLog{rows: map[string]*EditRecord{}} }

func (m *memEditLog) Claim(_ context.Context, u uuid.UUID, id string, tripID uuid.UUID) (*EditRecord, bool, error) {
	m.claims++
	k := u.String() + id
	if r, ok := m.rows[k]; ok {
		cp := *r
		return &cp, false, nil
	}
	m.rows[k] = &EditRecord{TripID: tripID}
	return nil, true, nil
}

func (m *memEditLog) Finish(_ context.Context, u uuid.UUID, id string, rec EditRecord) error {
	rec.Finished = true
	m.rows[u.String()+id] = &rec
	return nil
}

func (m *memEditLog) Release(_ context.Context, u uuid.UUID, id string) {
	m.releases++
	delete(m.rows, u.String()+id)
}

type failMeter struct{ t *testing.T }

func (m failMeter) Spend(context.Context, uuid.UUID, Unit) error {
	m.t.Error("Spend must not be called")
	return nil
}

func (m failMeter) Refund(context.Context, uuid.UUID, Unit) { m.t.Error("Refund must not be called") }

type failLog struct{ t *testing.T }

func (l failLog) Claim(context.Context, uuid.UUID, string, uuid.UUID) (*EditRecord, bool, error) {
	l.t.Error("the edit log must not be touched")
	return nil, true, nil
}

func (l failLog) Finish(context.Context, uuid.UUID, string, EditRecord) error {
	l.t.Error("the edit log must not be touched")
	return nil
}

func (l failLog) Release(context.Context, uuid.UUID, string) {
	l.t.Error("the edit log must not be touched")
}

const twoStops = `{"actions":[
	{"kind":"add_stop","day":1,"place":"custard tarts"},
	{"kind":"remove_stop","day":1,"stop_name":"Belém Tower"}]}`

func TestEditCardsCostOneUnit(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	m := newCountingMeter()
	f.svc.d.Meter = m
	res, err := f.svc.Edit(context.Background(), EditRequest{UserID: f.uid, TripID: f.tid, Message: "the lot"})
	require.NoError(t, err)
	require.Len(t, res.Proposals, 4)
	require.Len(t, f.store.byID, 4)
	require.Equal(t, 1, m.spends[UnitEdit])
	require.Zero(t, m.refunds[UnitEdit])
	require.False(t, res.Empty())
	require.Equal(t, res.PriorVersion, res.AppliedVersion)
	require.Nil(t, res.Trip)
}

func TestEditWithActionsSkipsExtraction(t *testing.T) {
	f := newFixture(t, `{"actions":[]}`, nil)
	llm := f.svc.d.LLM.(*scripted)
	m := newCountingMeter()
	f.svc.d.Meter = m
	res, err := f.svc.Edit(context.Background(), EditRequest{
		UserID: f.uid, TripID: f.tid, Actions: []Action{{Kind: KindSetDates, StartDate: "2026-11-12", EndDate: "2026-11-17"}},
	})
	require.NoError(t, err)
	require.Len(t, res.Proposals, 1)
	require.Empty(t, llm.prompts)
	require.Equal(t, 1, m.spends[UnitEdit])
}

func TestEditAtTheCapLooksNothingUp(t *testing.T) {
	g := newTogether(t)
	_, spots := g.chat(twoStops)
	m := newCountingMeter()
	m.refuse[UnitEdit] = &LimitError{Unit: UnitEdit, Limit: 20}
	log := newMemEditLog()
	g.svc.d.Meter, g.svc.d.EditLog = m, log
	_, err := g.svc.Edit(context.Background(), EditRequest{UserID: g.co, TripID: g.tid, Message: "x", RequestID: "r1"})
	var le *LimitError
	require.ErrorAs(t, err, &le)
	require.Empty(t, spots.asked, "no place was looked up")
	require.Empty(t, g.store.byID)
	require.Empty(t, g.notify.sent)
	require.Empty(t, log.rows, "the claim was released")
	require.Equal(t, 1, log.releases)
	require.Zero(t, m.refunds[UnitEdit], "nothing was taken, so nothing is given back")
}

func TestEditWithNoChangeIsFree(t *testing.T) {
	t.Run("nothing asked", func(t *testing.T) {
		f := newFixture(t, `{"actions":[]}`, nil)
		m := newCountingMeter()
		m.refuse[UnitEdit] = &LimitError{Unit: UnitEdit, Limit: 1}
		f.svc.d.Meter = m
		res, err := f.svc.Edit(context.Background(), EditRequest{UserID: f.uid, TripID: f.tid, Message: "what's good for dinner?"})
		require.NoError(t, err)
		require.True(t, res.Empty())
		require.Zero(t, m.spends[UnitEdit])
	})
	t.Run("place not found", func(t *testing.T) {
		g := newTogether(t)
		_, spots := g.chat(`{"actions":[{"kind":"add_stop","day":1,"place":"unicorn bar"}]}`)
		spots.found = nil
		m := newCountingMeter()
		g.svc.d.Meter, g.svc.d.EditLog = m, newMemEditLog()
		res, err := g.svc.Edit(context.Background(), EditRequest{UserID: g.uid, TripID: g.tid, Message: "x", RequestID: "r"})
		require.NoError(t, err)
		require.True(t, res.Empty())
		require.Equal(t, 1, m.spends[UnitEdit])
		require.Equal(t, 1, m.refunds[UnitEdit])
		require.True(t, m.refundCtxOK)
		require.Empty(t, g.svc.d.EditLog.(*memEditLog).rows, "released, so a retry may claim again")
	})
}

func TestEditNilMeterFailsClosed(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	f.svc.d.Meter = nil
	_, err := f.svc.Edit(context.Background(), EditRequest{UserID: f.uid, TripID: f.tid, Message: "x"})
	require.ErrorIs(t, err, ErrNoMeter)
	require.Empty(t, f.store.byID)
}

func TestEditExtractionErrorReleasesTheClaim(t *testing.T) {
	f := newFixture(t, `{"actions":[]}`, nil)
	f.svc.d.LLM.(*scripted).err = errors.New("model down")
	log := newMemEditLog()
	f.svc.d.EditLog = log
	_, err := f.svc.Edit(context.Background(), EditRequest{UserID: f.uid, TripID: f.tid, Message: "x", RequestID: "r"})
	require.ErrorContains(t, err, "model down")
	require.Empty(t, log.rows)
}

func TestEditCardTurnReplays(t *testing.T) {
	setup := func(t *testing.T) (*together, *countingMeter, *scripted, *memEditLog) {
		g := newTogether(t)
		llm, _ := g.chat(twoStops)
		m := newCountingMeter()
		log := newMemEditLog()
		g.svc.d.Meter, g.svc.d.EditLog = m, log
		return g, m, llm, log
	}
	ctx := context.Background()

	t.Run("a re-send carries the cards and charges nothing", func(t *testing.T) {
		g, m, llm, _ := setup(t)
		req := EditRequest{UserID: g.uid, TripID: g.tid, Message: "x", RequestID: "r1"}
		first, err := g.svc.Edit(ctx, req)
		require.NoError(t, err)
		require.Len(t, first.Proposals, 2)

		second, err := g.svc.Edit(ctx, req)
		require.NoError(t, err)
		require.True(t, second.Replayed)
		require.False(t, second.Empty())
		require.Equal(t, g.tid, second.TripID)
		require.Equal(t, first.AppliedVersion, second.AppliedVersion)
		require.Len(t, second.Proposals, 2)
		require.Equal(t, first.Proposals[0].ID, second.Proposals[0].ID)
		require.Len(t, llm.prompts, 1, "the generator ran once")
		require.Equal(t, 1, m.spends[UnitEdit])
		require.Len(t, g.store.byID, 2, "Store.Create ran twice in total")

		require.NoError(t, g.svc.Dismiss(ctx, g.uid, first.Proposals[0].ID))
		third, err := g.svc.Edit(ctx, req)
		require.NoError(t, err)
		require.Len(t, third.Proposals, 1)
		require.Equal(t, first.Proposals[1].ID, third.Proposals[0].ID)
	})
	t.Run("an empty request id never dedupes", func(t *testing.T) {
		g, m, _, log := setup(t)
		g.svc.d.LLM = &scripted{replies: []string{twoStops, twoStops}}
		for range 2 {
			res, err := g.svc.Edit(ctx, EditRequest{UserID: g.uid, TripID: g.tid, Message: "x"})
			require.NoError(t, err)
			require.False(t, res.Replayed)
		}
		require.Equal(t, 2, m.spends[UnitEdit])
		require.Zero(t, log.claims)
	})
	t.Run("an unfinished run is in flight", func(t *testing.T) {
		g, m, llm, log := setup(t)
		log.rows[g.uid.String()+"r1"] = &EditRecord{TripID: g.tid}
		res, err := g.svc.Edit(ctx, EditRequest{UserID: g.uid, TripID: g.tid, Message: "x", RequestID: "r1"})
		require.NoError(t, err)
		require.True(t, res.Replayed)
		require.True(t, res.InFlight, "the first attempt has not finished")
		require.False(t, res.Empty())
		require.Empty(t, res.Proposals)
		require.Empty(t, llm.prompts)
		require.Zero(t, m.spends[UnitEdit])
	})
	t.Run("a record for another trip leaks no cards", func(t *testing.T) {
		g, m, _, log := setup(t)
		other := &Proposal{UserID: g.uid, TripID: uuid.New(), Action: Action{Kind: KindSetDates}, ExpiresAt: g.now.Add(proposalTTL)}
		require.NoError(t, g.store.Create(ctx, other))
		log.rows[g.uid.String()+"r1"] = &EditRecord{TripID: other.TripID, ProposalIDs: []uuid.UUID{other.ID}, Finished: true, PriorVersion: 7, AppliedVersion: 7}
		res, err := g.svc.Edit(ctx, EditRequest{UserID: g.uid, TripID: g.tid, Message: "x", RequestID: "r1"})
		require.NoError(t, err)
		require.True(t, res.Replayed)
		require.False(t, res.InFlight)
		require.Equal(t, g.tid, res.TripID)
		require.Empty(t, res.Proposals)
		require.Zero(t, res.AppliedVersion)
		require.Zero(t, m.spends[UnitEdit])
	})
}

func TestProposeSpendsNothing(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	f.svc.d.Meter, f.svc.d.EditLog = failMeter{t}, failLog{t}
	got, err := f.svc.Propose(context.Background(), f.uid, f.tid, uuid.Nil, "the lot")
	require.NoError(t, err)
	require.Len(t, got, 4)
	got, err = f.svc.ProposeActions(context.Background(), f.uid, f.tid, uuid.Nil,
		[]Action{{Kind: KindSetDates, StartDate: "2026-11-12", EndDate: "2026-11-17"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
}

func TestEditByCoPlannerAwaitsOwner(t *testing.T) {
	g := newTogether(t)
	g.chat(twoStops)
	res, err := g.svc.Edit(context.Background(), EditRequest{UserID: g.co, TripID: g.tid, Message: "x"})
	require.NoError(t, err)
	require.True(t, res.AwaitsOwner)
	require.NotEmpty(t, res.Proposals)
	for _, p := range res.Proposals {
		require.Equal(t, g.co, p.UserID)
		require.Equal(t, g.now.Add(memberProposalTTL), p.ExpiresAt)
	}
	require.Len(t, g.notify.sent, 1)

	owner, err := g.svc.Edit(context.Background(), EditRequest{UserID: g.uid, TripID: g.tid, Message: "x"})
	require.NoError(t, err)
	require.False(t, owner.AwaitsOwner)
}

func TestEditViewerGetsAnEmptyResult(t *testing.T) {
	g := newTogether(t)
	llm, _ := g.chat(twoStops)
	res, err := g.svc.Edit(context.Background(), EditRequest{UserID: g.viewer, TripID: g.tid, Message: "x"})
	require.NoError(t, err)
	require.True(t, res.Empty())
	require.Empty(t, llm.prompts)
}

// failNthStore fails the nth Create, running onFail first (a deadline landing
// between two card writes cancels the context, then the write fails).
type failNthStore struct {
	Store
	n, creates int
	onFail     func()
}

func (s *failNthStore) Create(ctx context.Context, p *Proposal) error {
	s.creates++
	if s.creates == s.n {
		if s.onFail != nil {
			s.onFail()
		}
		return errors.New("store down")
	}
	return s.Store.Create(ctx, p)
}

// ctxNotify records whether the push went out on a live context.
type ctxNotify struct {
	*fakeNotify
	deadCtx bool
}

func (n *ctxNotify) TripChanged(ctx context.Context, to []uuid.UUID, tripID uuid.UUID, title, body string) {
	if ctx.Err() != nil {
		n.deadCtx = true
	}
	n.fakeNotify.TripChanged(ctx, to, tripID, title, body)
}

// Once a card is stored the turn has been answered: it keeps its one unit,
// tells the owner about what was stored, and a re-send replays it. Never an
// error, which would make the chat charge a search on top.
func TestEditPartialStoreAnswersWithTheStoredCards(t *testing.T) {
	for name, deadline := range map[string]bool{"store error": false, "deadline between writes": true} {
		t.Run(name, func(t *testing.T) {
			g := newTogether(t)
			llm, _ := g.chat(twoStops)
			m := newCountingMeter()
			log := newMemEditLog()
			notify := &ctxNotify{fakeNotify: g.notify}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := &failNthStore{Store: g.store, n: 2}
			if deadline {
				store.onFail = cancel
			}
			g.svc.d.Meter, g.svc.d.EditLog, g.svc.d.Store, g.svc.d.Notify = m, log, store, notify

			req := EditRequest{UserID: g.co, TripID: g.tid, Message: "x", RequestID: "r1"}
			res, err := g.svc.Edit(ctx, req)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Len(t, res.Proposals, 1)
			require.False(t, res.Empty())
			require.Equal(t, 1, m.spends[UnitEdit])
			require.Zero(t, m.refunds[UnitEdit], "the stored card keeps the unit")
			require.Len(t, notify.sent, 1, "the owner hears about the stored card")
			require.NotContains(t, notify.sent[0].body, "more", "one card, not two")
			require.False(t, notify.deadCtx, "the push survives the deadline")

			again, err := g.svc.Edit(context.Background(), req)
			require.NoError(t, err)
			require.True(t, again.Replayed)
			require.Len(t, again.Proposals, 1)
			require.Equal(t, res.Proposals[0].ID, again.Proposals[0].ID)
			require.Len(t, llm.prompts, 1, "the re-send ran no model")
			require.Equal(t, 1, m.spends[UnitEdit])
		})
	}
}
