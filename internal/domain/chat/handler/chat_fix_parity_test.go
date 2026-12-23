//go:build integration

package handler

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	assistantv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/assistant"
	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat/chatconnect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip/tripconnect"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/assistant"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/resumebuf"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	"github.com/FACorreiaa/loci-connect-api/pkg/anthropic"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
)

// These tests are "Fix my day" as a client built before it reads it: the
// real StreamChat over the real router, editor and fixer (tripaction.Service)
// on the real trip schema, wired as cmd/api wires them. Only the model (a
// stub Generator that asks for nothing) and the search pipeline are fakes.

// fixMessage is a typed fix: "drop one" ends the message, so it is a cut-one
// with no object.
const fixMessage = "too much today, drop one"

// recordingGen is the extraction model: it records every prompt and asks
// for no change.
type recordingGen struct {
	mu      sync.Mutex
	prompts []string
}

func (g *recordingGen) GenerateText(_ context.Context, prompt string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prompts = append(g.prompts, prompt)
	return `{"other_city":"","actions":[]}`, nil
}

func (g *recordingGen) all() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.prompts...)
}

// toolsModel is Ask Loci's model: it records the tools it was offered and
// answers in words.
type toolsModel struct {
	mu   sync.Mutex
	reqs []anthropic.ToolTurnRequest
}

func (m *toolsModel) ToolTurn(_ context.Context, req anthropic.ToolTurnRequest, onText func(string)) (*anthropic.ToolTurnResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reqs = append(m.reqs, req)
	onText("ok")
	return &anthropic.ToolTurnResult{
		Message:    anthropic.ToolMessage{Role: anthropic.RoleAssistant, Blocks: []anthropic.ToolBlock{{Type: anthropic.BlockText, Text: "ok"}}},
		StopReason: "end_turn", Model: "claude-haiku-5-5",
	}, nil
}

// ownTrips resolves the caller's own trips only.
type ownTrips struct{ repo trip.Repository }

func (o ownTrips) Resolve(ctx context.Context, viewer, tripID uuid.UUID) (*trip.Trip, trip.Role, error) {
	t, err := o.repo.GetTrip(ctx, tripID, viewer)
	if err != nil {
		return nil, 0, err
	}
	return t, trip.RoleOwner, nil
}

type fixParity struct {
	pool  *pgxpool.Pool
	uid   uuid.UUID
	trip  *trip.Trip
	gen   *recordingGen
	quota *countingQuota
	svc   *meteringService
	fixer *tripaction.Service
	repo  trip.TrackingRepository
	chat  chatconnect.ChatServiceClient
	trips tripconnect.TripServiceClient
	fix   tripaction.FixConfig
}

// newFixParity saves the caller one Lisbon trip with three stops today and
// an empty day tomorrow, and serves chat and trips as cmd/api wires them.
func newFixParity(t *testing.T, fix tripaction.FixConfig) *fixParity {
	t.Helper()
	pool, _ := testsupport.StartPostgres(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	uid := uuid.New()
	_, err := pool.Exec(ctx, "INSERT INTO users (id, email) VALUES ($1, $2)", uid, "fix-parity-"+uid.String()+"@loci.test")
	require.NoError(t, err)

	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	tomorrow := today.AddDate(0, 0, 1)
	// The city's zone is stored, as a fix needs (R-F2): UTC, so the dates
	// above are today in it.
	cityID := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO cities (id, name, country, timezone) VALUES ($1, 'Lisbon', 'PT', 'UTC')`, cityID)
	require.NoError(t, err)
	repo := trip.NewRepository(pool, log)
	saved, err := repo.SaveTrip(ctx, &trip.Trip{
		UserID: uid, CityID: &cityID, CityName: "Lisbon", Title: "Lisbon", ChangeSource: "editor",
		Days: []trip.TripDay{
			{DayNumber: 1, Date: &today, Stops: []trip.TripStop{{Name: "Alfama"}, {Name: "Sé de Lisboa"}, {Name: "LX Factory"}}},
			{DayNumber: 2, Date: &tomorrow},
		},
	}, 0)
	require.NoError(t, err)

	quota := &countingQuota{}
	gen := &recordingGen{}
	store := tripaction.NewStore(pool)
	fixer := tripaction.NewService(tripaction.Deps{
		LLM: gen,
		Meter: tripaction.NewMeter(pool, quota, tripaction.MeterLimits{
			EditFree: 20, EditPro: 100, ReplanFree: 3, ReplanPro: 15,
		}, log),
		EditLog: tripaction.NewEditLog(pool), Store: store, Board: store,
		Trips: repo, Owned: repo, SessionTrips: trip.NewSessionTrips(pool, log),
		Plans:    trip.NewService(repo, trip.NewPlanRepository(pool, log), flights.DeepLinks{}),
		Fix:      fix,
		FixStore: tripaction.NewFixStore(pool),
		Logger:   log,
		Now:      func() time.Time { return now },
	})

	trips := trip.NewHandler(repo, "https://api.example", nil, nil).WithTracking(repo).
		WithDayFixer(fixer, tripaction.LimitConnectError)

	impl := &service.ServiceImpl{}
	impl.SetLogger(log)
	impl.SetHotelCompare(unusedComparer{}, nil)
	impl.SetTripEditor(fixer)
	impl.SetTripRouter(fixer)
	impl.SetTripFixer(fixer)
	impl.SetTripEdit(service.TripEditConfig{Routing: true, AutoApply: true})
	svc := &meteringService{ServiceImpl: impl}
	h := NewChatHandler(svc, log, nil).WithTripActions(fixer).WithTripProposals(fixer).
		WithTripPresenter(trips.PresentTrip)
	h.resumeBuf = resumebuf.New()

	claims := claimsInjector{userID: uid.String()}
	mux := http.NewServeMux()
	mux.Handle(chatconnect.NewChatServiceHandler(h,
		connect.WithInterceptors(claims, subscription.NewRateLimitInterceptor(quota))))
	mux.Handle(tripconnect.NewTripServiceHandler(trips, connect.WithInterceptors(claims)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return &fixParity{
		pool: pool, uid: uid, trip: saved, gen: gen, quota: quota, svc: svc, fixer: fixer, repo: repo, fix: fix,
		chat:  chatconnect.NewChatServiceClient(srv.Client(), srv.URL),
		trips: tripconnect.NewTripServiceClient(srv.Client(), srv.URL),
	}
}

func (p *fixParity) stream(t *testing.T, msg *chatv1.ChatRequest) []*chatv1.StreamEvent {
	t.Helper()
	evs, err := receiveAll(t, p.chat, connect.NewRequest(msg))
	require.NoError(t, err)
	return evs
}

func (p *fixParity) edits(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, p.pool.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(edits), 0) FROM trip_edit_daily_usage WHERE user_id = $1`, p.uid).Scan(&n))
	return n
}

func (p *fixParity) version(t *testing.T) int64 {
	t.Helper()
	got, err := p.repo.GetTrip(context.Background(), p.trip.ID, p.uid)
	require.NoError(t, err)
	return got.Version
}

// askTools is the tool list Ask Loci offers a client that renders
// trip_edited, wired as cmd/api wires it: FixDayEnabled is the same
// FIX_MY_DAY_ENABLED as the fixer's.
func (p *fixParity) askTools(t *testing.T) []string {
	t.Helper()
	model := &toolsModel{}
	ask := assistant.NewService(assistant.Deps{
		Model: model, Store: assistant.NewStore(p.pool),
		Sources: assistant.Sources{
			Trips: p.repo, Members: ownTrips{p.repo},
			Edits: p.fixer, TripEditEnabled: true,
			Fixes: p.fixer, FixDayEnabled: p.fix.Enabled,
		},
	})
	require.NoError(t, ask.Ask(context.Background(), p.uid, &assistantv1.AskAssistantRequest{
		Text:         fixMessage,
		Capabilities: []assistantv1.AssistantCapability{assistantv1.AssistantCapability_ASSISTANT_CAPABILITY_TRIP_EDIT},
	}, func(*assistantv1.AssistantEvent) error { return nil }))
	model.mu.Lock()
	defer model.mu.Unlock()
	require.NotEmpty(t, model.reqs, "the model was asked")
	var names []string
	for _, def := range model.reqs[0].Tools {
		names = append(names, def.Name)
	}
	return names
}

// phase4View is the payload as a client built before "Fix my day" reads it:
// fields 1 to 9 only. Anything later is an unknown field to that client.
func phase4View(t *testing.T, p *chatv1.TripEditPayload) *chatv1.TripEditPayload {
	t.Helper()
	raw, err := proto.Marshal(p)
	require.NoError(t, err)
	var kept []byte
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		require.GreaterOrEqual(t, n, 0)
		m := protowire.ConsumeFieldValue(num, typ, raw[n:])
		require.GreaterOrEqual(t, m, 0)
		if num <= 9 {
			kept = append(kept, raw[:n+m]...)
		}
		raw = raw[n+m:]
	}
	var out chatv1.TripEditPayload
	require.NoError(t, proto.Unmarshal(kept, &out))
	return &out
}

// stopIn is the stop with id in the draft, and the id of its day.
func stopIn(d *tripv1.TripDraft, id string) (*tripv1.TripStop, string) {
	for _, day := range d.GetDays() {
		for _, s := range day.GetStops() {
			if s.GetId() == id {
				return s, day.GetId()
			}
		}
	}
	return nil, ""
}

func statusesOf(d *tripv1.TripDraft) map[string]tripv1.TripStopStatus {
	out := map[string]tripv1.TripStopStatus{}
	for _, day := range d.GetDays() {
		for _, s := range day.GetStops() {
			out[s.GetId()] = s.GetStatus()
		}
	}
	return out
}

func TestPhase4ClientReadsAFixAndUndoesIt(t *testing.T) {
	p := newFixParity(t, tripaction.FixConfig{Enabled: true})
	ctx := context.Background()
	day := p.trip.Days[0]
	skipped := day.Stops[2]
	ids := []string{day.Stops[0].ID.String(), day.Stops[1].ID.String(), skipped.ID.String()}

	evs := p.stream(t, capableRequest(fixMessage))
	require.Equal(t, tripEditEvents, eventTypes(evs), "one trip_edit, then completion")

	got := phase4View(t, evs[0].GetTripEdit())
	require.Empty(t, got.ProtoReflect().GetUnknown(), "nothing past field 9 is read")
	require.Equal(t, p.trip.ID.String(), got.GetTripId())
	require.NotNil(t, got.GetTrip(), "the trip is set")
	require.Equal(t, p.trip.Version, got.GetPriorVersion())
	require.Equal(t, got.GetPriorVersion()+1, got.GetAppliedVersion())
	require.Equal(t, []string{skipped.ID.String()}, got.GetChangedStopIds())
	require.Empty(t, got.GetAddedStopIds())
	require.Equal(t, "Skipped "+skipped.Name+".", got.GetSummary())
	require.False(t, got.GetAwaitsOwner())

	s, dayID := stopIn(got.GetTrip(), skipped.ID.String())
	require.NotNil(t, s, "the skipped stop is still in the trip")
	require.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_SKIPPED, s.GetStatus())
	require.Equal(t, day.ID.String(), dayID, "and still on its day")

	undo, err := p.trips.RestoreTripVersion(ctx, connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: p.trip.ID.String(), Version: got.GetPriorVersion(), BaseVersion: got.GetAppliedVersion(),
	}))
	require.NoError(t, err)
	open := tripv1.TripStopStatus_TRIP_STOP_STATUS_OPEN
	require.Equal(t, map[string]tripv1.TripStopStatus{ids[0]: open, ids[1]: open, ids[2]: open}, statusesOf(undo.Msg),
		"open again, every stop id as before")

	require.Equal(t, 1, p.edits(t), "one edit unit")
	require.Zero(t, p.quota.count(), "no search was charged")
	require.Zero(t, p.svc.pipelineRuns(), "and none ran")

	// The flags-on contrast to TestFixFlagsOffIsToday's Ask Loci check.
	require.Contains(t, p.askTools(t), "fix_day")
}

func TestFixFlagsOffIsToday(t *testing.T) {
	p := newFixParity(t, tripaction.FixConfig{})
	ctx := context.Background()
	before := p.version(t)

	t.Run("the fix message is a search", func(t *testing.T) {
		evs := p.stream(t, capableRequest(fixMessage))
		require.Equal(t, searchEvents, eventTypes(evs))
		require.Equal(t, 1, p.svc.pipelineRuns())
		require.Equal(t, 1, p.quota.count(), "one search charged")
		require.Equal(t, before, p.version(t), "today untouched")
		require.Zero(t, p.edits(t))
	})

	t.Run("FixDay is unimplemented", func(t *testing.T) {
		_, err := p.trips.FixDay(ctx, connect.NewRequest(&tripv1.FixDayRequest{
			TripId: p.trip.ID.String(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE,
		}))
		require.Equal(t, connect.CodeUnimplemented, connect.CodeOf(err), "%v", err)
		require.Equal(t, before, p.version(t))
	})

	t.Run("a fix_day suggestion is refused", func(t *testing.T) {
		_, err := p.chat.ProposeTripChange(ctx, connect.NewRequest(&chatv1.ProposeTripChangeRequest{
			TripId: p.trip.ID.String(), BaseVersion: before,
			Action: &chatv1.TripAction{Kind: &chatv1.TripAction_FixDay{FixDay: &chatv1.FixDayAction{
				Reason: tripv1.FixReason_FIX_REASON_CUT_ONE, DayId: p.trip.Days[0].ID.String(),
			}}},
		}))
		require.Equal(t, connect.CodeUnimplemented, connect.CodeOf(err), "%v", err)
	})

	t.Run("Ask Lugarly has no fix_day", func(t *testing.T) {
		names := p.askTools(t)
		require.Contains(t, names, "edit_trip", "trip edits are on for this client")
		require.NotContains(t, names, "fix_day")
	})

	t.Run("the extract prompts offer no fix_day", func(t *testing.T) {
		n := len(p.gen.all())
		// A bound turn from a client that renders no trip_edit: the card
		// branch, on the default prompt (its bytes are pinned by
		// tripaction's TestDefaultPromptUnchanged).
		bound := &chatv1.ChatRequest{Message: "add a rooftop bar on day 2", CityName: proto.String("Lisbon"), TripId: proto.String(p.trip.ID.String())}
		p.stream(t, bound)
		// The same fix message, bound, from a client that does: edit mode.
		capable := capableRequest(fixMessage)
		capable.TripId = proto.String(p.trip.ID.String())
		p.stream(t, capable)

		prompts := p.gen.all()[n:]
		require.Len(t, prompts, 2, "both turns asked the extractor")
		require.True(t, strings.HasPrefix(prompts[0], "You turn a traveller's chat message into changes to the trip they are editing."),
			"the default prompt")
		for _, pr := range prompts {
			require.NotContains(t, pr, "fix_day")
		}
		require.Equal(t, before, p.version(t))
		require.Zero(t, p.edits(t), "an empty extraction refunds its unit")
	})
}

// A typed fix on a trip whose city has no stored zone, and no forecast to fill
// one (the harness has no Hourly), takes the request's: without it, or with
// one that is no zone at all, the message is a search as today; with a real
// one it is a fix. The request's zone is never written to the city.
func TestChatFixTakesTheRequestZoneWhenTheCityHasNone(t *testing.T) {
	p := newFixParity(t, tripaction.FixConfig{Enabled: true})
	ctx := context.Background()
	_, err := p.pool.Exec(ctx, `UPDATE cities SET timezone = NULL`)
	require.NoError(t, err)
	prior := p.version(t)

	cityZone := func(t *testing.T) *string {
		t.Helper()
		var zone *string
		require.NoError(t, p.pool.QueryRow(ctx,
			`SELECT timezone FROM cities WHERE id = $1`, *p.trip.CityID).Scan(&zone))
		return zone
	}

	t.Run("no zone is a search, as today", func(t *testing.T) {
		evs := p.stream(t, capableRequest(fixMessage))
		require.Equal(t, searchEvents, eventTypes(evs))
		require.Equal(t, prior, p.version(t), "today untouched")
		require.Zero(t, p.edits(t))
	})

	t.Run("a zone that is none is the same, with no error", func(t *testing.T) {
		req := capableRequest(fixMessage)
		req.Timezone = "Mars/Olympus"
		evs := p.stream(t, req)
		require.Equal(t, searchEvents, eventTypes(evs))
		require.Equal(t, prior, p.version(t), "today untouched")
		require.Zero(t, p.edits(t))
	})

	t.Run("the request's zone fixes the day", func(t *testing.T) {
		req := capableRequest(fixMessage)
		req.Timezone = "UTC"
		evs := p.stream(t, req)
		require.Equal(t, tripEditEvents, eventTypes(evs))
		edit := evs[0].GetTripEdit()
		require.Equal(t, prior, edit.GetPriorVersion())
		require.Equal(t, prior+1, edit.GetAppliedVersion())
		require.Equal(t, prior+1, p.version(t))
		require.Equal(t, 1, p.edits(t), "one edit unit")
		require.Nil(t, cityZone(t), "the request's zone is not stored on the city")
	})
}
