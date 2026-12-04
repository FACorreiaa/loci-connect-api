//go:build integration

package handler

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/repository"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// A search leaves a chat session and an interaction behind; an edit turn,
// answered before the pipeline, leaves neither. The editor and router are
// fakes; the rows are counted in a real database, and the fake pipeline writes
// them through the real chat repository the way a search does, so the
// control turn proves the count would see a search.
func TestEditTurnsAreNotSearches(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	ctx := context.Background()
	repo := repository.NewRepositoryImpl(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))

	m := newMeterHarness(t, &meterEditor{res: twoCards()}, &countingQuota{}, true)
	_, err := pool.Exec(ctx, "INSERT INTO users (id, email) VALUES ($1, $2)", m.userID, m.userID.String()+"@loci.test")
	require.NoError(t, err)
	m.svc.after = func(cc common.ChatContext) {
		now := time.Now()
		sid := uuid.New()
		// The pipeline goroutine: t.Errorf, never FailNow.
		if err := repo.CreateSession(ctx, locitypes.ChatSession{
			ID: sid, UserID: cc.UserID, CityName: cc.CityName, CreatedAt: now, UpdatedAt: now,
			ExpiresAt: now.Add(time.Hour), Status: locitypes.StatusActive,
		}); err != nil {
			t.Errorf("create session: %v", err)
		}
		if _, err := repo.SaveInteraction(ctx, locitypes.LlmInteraction{
			UserID: cc.UserID, SessionID: sid, Prompt: cc.Message, ResponseText: "a plan", CityName: cc.CityName,
		}); err != nil {
			t.Errorf("save interaction: %v", err)
		}
	}
	counts := func() (interactions, sessions int) {
		require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM llm_interactions WHERE user_id = $1", m.userID).Scan(&interactions))
		require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM chat_sessions WHERE user_id = $1", m.userID).Scan(&sessions))
		return interactions, sessions
	}
	setEditor := func(res *tripaction.EditResult) {
		m.editor.mu.Lock()
		m.editor.res = res
		m.editor.mu.Unlock()
	}
	router := &meterRouter{}
	setRoute := func(r tripaction.Route) {
		router.mu.Lock()
		router.route = r
		router.mu.Unlock()
	}
	m.routeWith(router)
	i0, s0 := counts()

	// A card turn: bound, from a client that cannot render trip_edit.
	evs, err := m.stream(t, boundRequest("12 to 17 Nov, 4-star hotels"))
	require.NoError(t, err)
	require.Equal(t, cardTurnEvents, eventTypes(evs))

	// A trip_edit turn.
	edit := writtenEdit(m.userID)
	setEditor(edit)
	setRoute(tripaction.Route{Kind: tripaction.RouteEdit, TripID: edit.TripID})
	evs, err = m.stream(t, capableRequest("add Belém Tower to my trip"))
	require.NoError(t, err)
	require.Equal(t, tripEditEvents, eventTypes(evs))

	// A trip_pick turn.
	setRoute(tripaction.Route{Kind: tripaction.RoutePick, Candidates: []trip.TripSummary{
		{ID: uuid.New(), Title: "Lisbon · 3 days", CityName: "Lisbon", UpdatedAt: time.Now()},
		{ID: uuid.New(), Title: "Lisbon weekend", CityName: "Lisbon", UpdatedAt: time.Now()},
	}})
	evs, err = m.stream(t, capableRequest("add a museum to my Lisbon trip"))
	require.NoError(t, err)
	require.Equal(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_PICK, evs[0].GetEventType())

	i1, s1 := counts()
	require.Equal(t, i0, i1, "no interaction row for an edit turn")
	require.Equal(t, s0, s1, "no chat session for an edit turn")
	require.Zero(t, m.svc.pipelineRuns())
	require.Zero(t, m.quota.count())

	// The control: a search is counted.
	req := &chatv1.ChatRequest{Message: "3 days in Lisbon", CityName: proto.String("Lisbon"), Intent: chatv1.ChatIntent_CHAT_INTENT_SEARCH}
	evs, err = m.stream(t, req)
	require.NoError(t, err)
	require.Equal(t, searchEvents, eventTypes(evs))
	require.Eventually(t, func() bool {
		i, s := counts()
		return i == i0+1 && s == s0+1
	}, 5*time.Second, 20*time.Millisecond, "a search leaves one session and one interaction")
}
