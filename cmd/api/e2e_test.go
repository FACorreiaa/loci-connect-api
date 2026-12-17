//go:build e2e

package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	authpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/auth"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/auth/authconnect"
	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat/chatconnect"
	entitlementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/entitlement/v1"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/entitlement/v1/entitlementv1connect"
	gamificationv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/gamification"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/gamification/gamificationconnect"
	recommendationpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/recommendation"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/recommendation/recommendationconnect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip/tripconnect"
	userpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/user"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/user/userconnect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	"github.com/FACorreiaa/loci-connect-api/pkg/config"
)

// bootServer wires the full dependency graph against the ephemeral Postgres
// container and serves the assembled router (full interceptor chain) over an
// httptest server.
func bootServer(t *testing.T) (string, *Dependencies, func()) {
	t.Helper()
	return bootServerWith(t, nil)
}

// bootServerWith is bootServer with a hook on the hand-built config, for a
// test that needs a switch config.Load would read from the environment.
func bootServerWith(t *testing.T, adjust func(*config.Config)) (string, *Dependencies, func()) {
	t.Helper()
	host, port := testsupport.HostPort(t)

	cfg := &config.Config{
		Server: config.ServerConfig{
			Host:    "localhost",
			Port:    8080,
			BaseURL: "http://localhost:8080",
			// Non-zero so the rate-limit interceptor is constructed (the router
			// only builds it when both knobs are > 0); high enough not to trip.
			RateLimitPerSecond:   10000,
			RateLimitBurst:       10000,
			DefaultRPCTimeout:    30 * time.Second,
			ChatRPCTimeout:       3 * time.Minute,
			ChatStreamMaxTimeout: 10 * time.Minute,
		},
		Database: config.DatabaseConfig{
			Host:     host,
			Port:     port,
			User:     "postgres",
			Password: "postgres",
			Database: "loci_test",
			SSLMode:  "disable",
			// pgxpool rejects MaxConns < 1; the hand-built config skips
			// config.Load's defaults, so set the pool sizing explicitly.
			MaxConns: 10,
			MinConns: 2,
			// Likewise the lifetimes. Left at zero, pgxpool refuses every
			// acquisition ("too many failed attempts acquiring connection")
			// and InitDependencies fails with "database connection failed
			// after retries" — against a container that is up and already
			// migrated. Mirrors config.Load's defaults.
			MaxConnLifetime: 5 * time.Minute,
			MaxConnIdleTime: 10 * time.Minute,
		},
		Auth: config.AuthConfig{
			JWTSecret: "e2e-test-jwt-secret-0123456789abcdef",
			// A distinct refresh secret, because sharing one key lets an access
			// token verify as a refresh token — which production refuses to boot
			// with, and the e2e harness should not quietly differ on.
			JWTRefreshSecret: "e2e-test-refresh-secret-abcdef0123456789",
			// Token lifetimes, for the same reason as the pool lifetimes above:
			// this config is hand-built, so it gets none of config.Load's
			// defaults. Left at zero every token is issued already expired, and
			// the auth tests fail with "token has invalid claims: token is
			// expired" on a token minted a millisecond earlier.
			AccessTokenTTL:  time.Hour,
			RefreshTokenTTL: 30 * 24 * time.Hour,
			AdminEmail:      "",
		},
		Observability: config.ObservabilityConfig{MetricsEnabled: false},
		// Hand-built config, so no config.Load defaults: at zero every free
		// request is refused as over quota.
		Subscription: config.SubscriptionConfig{FreeDailyLLMLimit: 10, ProDailyLLMLimit: 100},
		// Dummy Gemini creds: genai.NewClient only builds a client (no network),
		// so InitDependencies boots; the e2e flow never calls LLM endpoints.
		AI: config.AIConfig{
			Provider:       config.AIProviderGemini,
			APIKey:         "e2e-dummy-key",
			Model:          "gemini-1.5-flash",
			EmbeddingModel: "gemini-embedding-exp-03-07",
			MaxRetries:     3,
		},
	}

	if adjust != nil {
		adjust(cfg)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	deps, err := InitDependencies(cfg, logger)
	require.NoError(t, err, "InitDependencies should boot against the test DB")

	srv := httptest.NewServer(SetupRouter(deps))

	cleanup := func() {
		srv.Close()
		deps.Cleanup()
	}
	return srv.URL, deps, cleanup
}

func TestE2E_HealthAndReady(t *testing.T) {
	baseURL, _, cleanup := bootServer(t)
	defer cleanup()

	for _, path := range []string{"/health", "/ready"} {
		resp, err := http.Get(baseURL + path)
		require.NoError(t, err, "GET %s", path)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode, "GET %s", path)
	}
}

func TestE2E_RegisterLoginAndAuthInterceptor(t *testing.T) {
	baseURL, _, cleanup := bootServer(t)
	defer cleanup()

	ctx := context.Background()
	httpClient := &http.Client{Timeout: 30 * time.Second}
	authClient := authconnect.NewAuthServiceClient(httpClient, baseURL)
	userClient := userconnect.NewUserServiceClient(httpClient, baseURL)

	email := fmt.Sprintf("e2e-%s@example.com", uuid.NewString())
	const password = "Sup3rStr0ngP@ss!"
	username := "e2euser" + uuid.NewString()[:8]

	// 1. Register (public procedure).
	_, err := authClient.Register(ctx, connect.NewRequest(&authpb.RegisterRequest{
		Email:    email,
		Username: username,
		Password: password,
	}))
	require.NoError(t, err, "register should succeed")

	// 2. Login (public procedure) -> JWT.
	loginResp, err := authClient.Login(ctx, connect.NewRequest(&authpb.LoginRequest{
		Email:    email,
		Password: password,
	}))
	require.NoError(t, err, "login should succeed")
	token := loginResp.Msg.GetAccessToken()
	require.NotEmpty(t, token, "login must return an access token")

	// 3. Protected RPC without a token -> the auth interceptor rejects it.
	_, err = userClient.GetUserProfile(ctx, connect.NewRequest(&userpb.GetUserProfileRequest{}))
	require.Error(t, err, "protected RPC without token must fail")
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err),
		"missing token should yield Unauthenticated")

	// 4. Protected RPC with the minted token -> auth interceptor accepts it.
	//    The call may still fail downstream, but it must NOT be Unauthenticated.
	authedReq := connect.NewRequest(&userpb.GetUserProfileRequest{})
	authedReq.Header().Set("Authorization", "Bearer "+token)
	_, err = userClient.GetUserProfile(ctx, authedReq)
	if err != nil {
		assert.NotEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err),
			"valid token must pass the auth interceptor, got %v", err)
	}
}

// registerAndLogin creates a fresh user and returns its access + refresh tokens.
func registerAndLogin(t *testing.T, ctx context.Context, authClient authconnect.AuthServiceClient) (access, refresh string) {
	t.Helper()
	email := fmt.Sprintf("e2e-%s@example.com", uuid.NewString())
	const password = "Sup3rStr0ngP@ss!"
	_, err := authClient.Register(ctx, connect.NewRequest(&authpb.RegisterRequest{
		Email: email, Username: "e2e" + uuid.NewString()[:8], Password: password,
	}))
	require.NoError(t, err, "register")
	loginResp, err := authClient.Login(ctx, connect.NewRequest(&authpb.LoginRequest{
		Email: email, Password: password,
	}))
	require.NoError(t, err, "login")
	access = loginResp.Msg.GetAccessToken()
	refresh = loginResp.Msg.GetRefreshToken()
	require.NotEmpty(t, access, "access token")
	require.NotEmpty(t, refresh, "refresh token")
	return access, refresh
}

// authPasses returns true if a protected RPC with the given token is NOT
// rejected by the auth interceptor (it may still fail for other reasons).
func authPasses(ctx context.Context, userClient userconnect.UserServiceClient, token string) bool {
	req := connect.NewRequest(&userpb.GetUserProfileRequest{})
	if token != "" {
		req.Header().Set("Authorization", "Bearer "+token)
	}
	_, err := userClient.GetUserProfile(ctx, req)
	return err == nil || connect.CodeOf(err) != connect.CodeUnauthenticated
}

// TestE2E_AuthLifecycle exercises the full token lifecycle that the flaky
// "login -> navigate -> disconnected" reports hinge on: a fresh access token
// works, refresh rotates the token pair, the new access token works, and the
// OLD refresh token is rejected after rotation (so any client retry with a
// stale refresh token is a hard logout — the behaviour to design around).
func TestE2E_AuthLifecycle(t *testing.T) {
	baseURL, _, cleanup := bootServer(t)
	defer cleanup()

	ctx := context.Background()
	httpClient := &http.Client{Timeout: 30 * time.Second}
	authClient := authconnect.NewAuthServiceClient(httpClient, baseURL)
	userClient := userconnect.NewUserServiceClient(httpClient, baseURL)

	access1, refresh1 := registerAndLogin(t, ctx, authClient)

	// 1. Fresh access token passes auth.
	assert.True(t, authPasses(ctx, userClient, access1), "fresh access token should pass auth")

	// 2. Refresh rotates the pair.
	refreshResp, err := authClient.RefreshToken(ctx, connect.NewRequest(&authpb.RefreshTokenRequest{
		RefreshToken: refresh1,
	}))
	require.NoError(t, err, "refresh with a valid refresh token should succeed")
	access2 := refreshResp.Msg.GetAccessToken()
	refresh2 := refreshResp.Msg.GetRefreshToken()
	require.NotEmpty(t, access2, "refreshed access token")
	require.NotEmpty(t, refresh2, "refreshed refresh token")
	assert.NotEqual(t, refresh1, refresh2, "refresh token should rotate")

	// 3. New access token passes auth.
	assert.True(t, authPasses(ctx, userClient, access2), "refreshed access token should pass auth")

	// 4. The OLD refresh token is now dead (its session was deleted on rotation).
	_, err = authClient.RefreshToken(ctx, connect.NewRequest(&authpb.RefreshTokenRequest{
		RefreshToken: refresh1,
	}))
	require.Error(t, err, "a rotated/old refresh token must be rejected")

	// 5. The new refresh token still works (single rotation forward).
	_, err = authClient.RefreshToken(ctx, connect.NewRequest(&authpb.RefreshTokenRequest{
		RefreshToken: refresh2,
	}))
	require.NoError(t, err, "the current refresh token should still refresh")

	// 6. A garbage token is rejected.
	assert.False(t, authPasses(ctx, userClient, "not-a-jwt"), "garbage token must be Unauthenticated")
}

func recommendationVector(axis int, value float32) []float32 {
	vector := make([]float32, 768)
	vector[axis] = value
	return vector
}

func TestE2E_RecommendationFlywheel(t *testing.T) {
	baseURL, deps, cleanup := bootServer(t)
	defer cleanup()

	ctx := context.Background()
	httpClient := &http.Client{Timeout: 30 * time.Second}
	authClient := authconnect.NewAuthServiceClient(httpClient, baseURL)
	recommendationClient := recommendationconnect.NewRecommendationServiceClient(httpClient, baseURL)

	email := fmt.Sprintf("flywheel-%s@example.com", uuid.NewString())
	const password = "Sup3rStr0ngP@ss!"
	_, err := authClient.Register(ctx, connect.NewRequest(&authpb.RegisterRequest{
		Email: email, Username: "flywheel" + uuid.NewString()[:8], Password: password,
	}))
	require.NoError(t, err)
	login, err := authClient.Login(ctx, connect.NewRequest(&authpb.LoginRequest{Email: email, Password: password}))
	require.NoError(t, err)
	userID, err := uuid.Parse(login.Msg.GetUserId())
	require.NoError(t, err)

	cityID := uuid.New()
	likedPOI := uuid.New()
	otherPOI := uuid.New()
	oppositePOI := uuid.New()
	_, err = deps.DB.Pool.Exec(ctx, `
		INSERT INTO cities (id, name, country) VALUES ($1, 'Flywheel City', 'PT')`, cityID)
	require.NoError(t, err)
	for index, fixture := range []struct {
		id        uuid.UUID
		name      string
		embedding []float32
	}{
		{id: likedPOI, name: "Hidden Garden", embedding: recommendationVector(0, 1)},
		{id: otherPOI, name: "Night Market", embedding: recommendationVector(1, 1)},
		{id: oppositePOI, name: "Busy Plaza", embedding: recommendationVector(0, -1)},
	} {
		_, err = deps.DB.Pool.Exec(ctx, `
			INSERT INTO points_of_interest (
				id, name, description, location, city_id, category, embedding
			) VALUES ($1, $2, 'E2E recommendation candidate',
				ST_SetSRID(ST_MakePoint($3, $4), 4326), $5, 'attraction', $6::vector)`,
			fixture.id, fixture.name, -9.14+float64(index)/100, 38.72+float64(index)/100,
			cityID, preference.FormatVector(fixture.embedding))
		require.NoError(t, err)
	}

	trace := &recommendationpb.RecommendationTrace{
		RunId: "e2e-flywheel-run", ItemId: likedPOI.String(), Rank: 2,
		AlgorithmVersion:  "discover-preference-rerank-v1",
		ExperimentVariant: preference.ExperimentVariant(userID),
		Surface:           recommendationpb.RecommendationSurface_RECOMMENDATION_SURFACE_DISCOVER,
		Channel:           recommendationpb.RecommendationChannel_RECOMMENDATION_CHANNEL_WEB,
	}
	require.NoError(t, deps.RecommendationHandler.IssueTraces(ctx, userID, []*recommendationpb.RecommendationTrace{trace}))

	poiID := likedPOI.String()
	events := []*recommendationpb.RecommendationEvent{
		{
			ClientEventId: uuid.NewString(), EventType: recommendationpb.RecommendationEventType_RECOMMENDATION_EVENT_TYPE_FAVORITED,
			Trace: trace, OccurredAt: timestamppb.Now(), PoiId: &poiID,
		},
		{
			ClientEventId: uuid.NewString(), EventType: recommendationpb.RecommendationEventType_RECOMMENDATION_EVENT_TYPE_FAVORITED,
			Trace: trace, OccurredAt: timestamppb.Now(), PoiId: &poiID,
		},
	}
	authedEvents := connect.NewRequest(&recommendationpb.RecordEventsRequest{Events: events})
	authedEvents.Header().Set("Authorization", "Bearer "+login.Msg.GetAccessToken())
	recorded, err := recommendationClient.RecordEvents(ctx, authedEvents)
	require.NoError(t, err)
	assert.Equal(t, int32(1), recorded.Msg.GetAccepted())
	assert.Equal(t, int32(1), recorded.Msg.GetDuplicates())

	otherAccess, _ := registerAndLogin(t, ctx, authClient)
	forged := connect.NewRequest(&recommendationpb.RecordEventsRequest{Events: []*recommendationpb.RecommendationEvent{{
		ClientEventId: uuid.NewString(), EventType: recommendationpb.RecommendationEventType_RECOMMENDATION_EVENT_TYPE_FAVORITED,
		Trace: trace, OccurredAt: timestamppb.Now(), PoiId: &poiID,
	}}})
	forged.Header().Set("Authorization", "Bearer "+otherAccess)
	_, err = recommendationClient.RecordEvents(ctx, forged)
	require.Error(t, err)
	assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))

	var feedbackCount int
	require.NoError(t, deps.DB.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM preference_feedback WHERE user_id = $1 AND poi_id = $2`, userID, poiID).Scan(&feedbackCount))
	assert.Equal(t, 1, feedbackCount, "logical retry must create one learning signal")

	reranker := preference.NewReranker(deps.DB.Pool, deps.PreferenceVectors, deps.Logger)
	stats, err := reranker.Run(ctx, 0)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, stats.UsersUpdated, 1)
	learned, found, err := deps.PreferenceVectors.GetEmbedding(ctx, userID)
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, learned, 768)
	assert.InDelta(t, 1, learned[0], 0.0001)

	ranker, ok := deps.POIRepo.(interface {
		RankPOIsByPreference(context.Context, uuid.UUID, []uuid.UUID) ([]uuid.UUID, error)
	})
	require.True(t, ok)
	ranked, err := ranker.RankPOIsByPreference(ctx, userID, []uuid.UUID{otherPOI, oppositePOI, likedPOI})
	require.NoError(t, err)
	require.Len(t, ranked, 3)
	assert.Equal(t, likedPOI, ranked[0], "learned taste must move the liked place to rank one")
}

// loopbackOnly stands in for http.DefaultTransport while a test must not
// reach the internet: a request to a loopback host goes through, any other is
// refused and recorded, so the test can show nothing left the machine.
type loopbackOnly struct {
	next    http.RoundTripper
	mu      sync.Mutex
	refused []string
}

func (l *loopbackOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return l.next.RoundTrip(r)
	}
	l.mu.Lock()
	l.refused = append(l.refused, r.URL.Host)
	l.mu.Unlock()
	return nil, fmt.Errorf("e2e: %s is off the machine", r.URL.Host)
}

func (l *loopbackOnly) hosts() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.refused)
}

// keepLocal makes http.DefaultTransport loopback-only for the rest of t, and
// fails t if anything asked for another host. Call it before bootServer, so
// every client the server builds sees it.
func keepLocal(t *testing.T) {
	t.Helper()
	guard := &loopbackOnly{next: http.DefaultTransport}
	http.DefaultTransport = guard
	t.Cleanup(func() {
		http.DefaultTransport = guard.next
		assert.Empty(t, guard.hosts(), "no request leaves the machine")
	})
}

// geminiStub points the Gemini clients the server builds at a local server
// that refuses every call with a 400 (not retried), so a pipeline that
// reaches for a model fails at once, here. It counts the calls. Call it
// before bootServer: genai reads GOOGLE_GEMINI_BASE_URL when a client is
// built.
func geminiStub(t *testing.T) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":400,"message":"e2e stub: no model here","status":"INVALID_ARGUMENT"}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL+"/")
	return &calls
}

// fixMyDayEntitlement is what GetEntitlements answers for the logged-in user.
func fixMyDayEntitlement(t *testing.T, baseURL, accessToken string) bool {
	t.Helper()
	client := entitlementv1connect.NewEntitlementServiceClient(&http.Client{Timeout: 30 * time.Second}, baseURL)
	req := connect.NewRequest(&entitlementv1.GetEntitlementsRequest{})
	req.Header().Set("Authorization", "Bearer "+accessToken)
	res, err := client.GetEntitlements(context.Background(), req)
	require.NoError(t, err)
	return res.Msg.GetFixMyDay()
}

// tripProgressEntitlement is what GetEntitlements answers for trip_progress.
func tripProgressEntitlement(t *testing.T, baseURL, accessToken string) bool {
	t.Helper()
	client := entitlementv1connect.NewEntitlementServiceClient(&http.Client{Timeout: 30 * time.Second}, baseURL)
	req := connect.NewRequest(&entitlementv1.GetEntitlementsRequest{})
	req.Header().Set("Authorization", "Bearer "+accessToken)
	res, err := client.GetEntitlements(context.Background(), req)
	require.NoError(t, err)
	return res.Msg.GetTripProgress()
}

// TestEditEngineIsWired proves the trip edit engine's meters are attached in
// the fully built server. A missed meter is already loud (ErrNoMeter), but
// only when something asks; this asks. The harness has no model (geminiStub
// refuses every call, and keepLocal fails the test if anything leaves the
// machine), so the bound half runs against the built tripaction.Service with
// the actions already decided.
func TestEditEngineIsWired(t *testing.T) {
	keepLocal(t)
	modelCalls := geminiStub(t)
	baseURL, deps, cleanup := bootServer(t)
	defer cleanup()

	ctx := context.Background()
	httpClient := &http.Client{Timeout: 30 * time.Second}
	authClient := authconnect.NewAuthServiceClient(httpClient, baseURL)
	chatClient := chatconnect.NewChatServiceClient(httpClient, baseURL)

	email := fmt.Sprintf("edit-wired-%s@example.com", uuid.NewString())
	const password = "Sup3rStr0ngP@ss!"
	_, err := authClient.Register(ctx, connect.NewRequest(&authpb.RegisterRequest{
		Email: email, Username: "wired" + uuid.NewString()[:8], Password: password,
	}))
	require.NoError(t, err)
	login, err := authClient.Login(ctx, connect.NewRequest(&authpb.LoginRequest{Email: email, Password: password}))
	require.NoError(t, err)
	userID, err := uuid.Parse(login.Msg.GetUserId())
	require.NoError(t, err)

	assert.False(t, fixMyDayEntitlement(t, baseURL, login.Msg.GetAccessToken()), "FIX_MY_DAY_ENABLED is unset")

	t.Run("an unbound StreamChat costs one search", func(t *testing.T) {
		// The handler spends the unit through ChargeSearch once it knows the
		// turn is a search, before the pipeline starts. The pipeline's model
		// is geminiStub, which refuses, so the stream's own outcome is not
		// what is asserted.
		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req := connect.NewRequest(&chatv1.ChatRequest{Message: "add Belém Tower to my latest saved itinerary", CityName: proto.String("Lisbon")})
		req.Header().Set("Authorization", "Bearer "+login.Msg.GetAccessToken())
		stream, err := chatClient.StreamChat(callCtx, req)
		require.NoError(t, err)
		stream.Receive() // the first event or the failure: the unit is already spent
		_ = stream.Close()
		require.Eventually(t, func() bool { return modelCalls.Load() > 0 }, 15*time.Second, 50*time.Millisecond,
			"the pipeline asked the local stub, not Gemini")

		var searches int
		require.NoError(t, deps.DB.Pool.QueryRow(ctx,
			`SELECT COALESCE(SUM(request_count), 0) FROM user_daily_usage WHERE user_id = $1`, userID).Scan(&searches))
		assert.Equal(t, 1, searches, "an unbound turn adds one to user_daily_usage")
		var edits int
		require.NoError(t, deps.DB.Pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM trip_edit_daily_usage WHERE user_id = $1`, userID).Scan(&edits))
		assert.Zero(t, edits, "and nothing to trip_edit_daily_usage")
	})

	t.Run("a bound edit is metered by the built service", func(t *testing.T) {
		require.NotNil(t, deps.tripActions, "the chat is wired to a trip edit service")
		var tripID uuid.UUID
		require.NoError(t, deps.DB.Pool.QueryRow(ctx,
			`INSERT INTO trips (user_id, city_name, title, constraints, version) VALUES ($1, 'Lisbon', 'Lisbon', '{}', 1) RETURNING id`,
			userID).Scan(&tripID))

		res, err := deps.tripActions.Edit(ctx, tripaction.EditRequest{
			UserID: userID, TripID: tripID, RequestID: "wired-1",
			Actions: []tripaction.Action{{Kind: tripaction.KindSetDates, StartDate: "2030-11-12", EndDate: "2030-11-17"}},
		})
		require.NotErrorIs(t, err, tripaction.ErrNoMeter, "Deps.Meter is set")
		require.NoError(t, err)
		require.Len(t, res.Proposals, 1, "the turn was answered as a card")

		var edits, replans int
		require.NoError(t, deps.DB.Pool.QueryRow(ctx,
			`SELECT edits, replans FROM trip_edit_daily_usage WHERE user_id = $1 AND day = CURRENT_DATE`, userID).Scan(&edits, &replans))
		assert.Equal(t, 1, edits, "one edit unit")
		assert.Zero(t, replans)
		var logged int
		require.NoError(t, deps.DB.Pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM trip_edit_requests WHERE user_id = $1 AND request_id = 'wired-1' AND finished_at IS NOT NULL`, userID).Scan(&logged))
		assert.Equal(t, 1, logged, "the turn is in the edit log, so a re-send replays")
	})
}

// TestFixMyDayIsWired proves "Fix my day" is attached in the fully built
// server once FIX_MY_DAY_ENABLED is on: FixDay on a day that is not today
// answers InvalidArgument from the fixer, where an unattached handler or a
// fixer with the flag off answers Unimplemented; a typed fix is routed to
// the trip with a day today, which only the fix store can find; and over
// StreamChat that fix is answered as a trip_edit, which only the chat's
// fixer (SetTripFixer) can do. The trips' city has its zone stored (UTC, as
// the dates are), so no forecast is asked: without a zone, stored or from
// the forecast, a fix never guesses one (R-F2).
func TestFixMyDayIsWired(t *testing.T) {
	keepLocal(t)
	modelCalls := geminiStub(t)
	t.Setenv("FIX_MY_DAY_ENABLED", "true")
	t.Setenv("TRIP_EDIT_ROUTING_ENABLED", "true")
	baseURL, deps, cleanup := bootServer(t)
	defer cleanup()

	ctx := context.Background()
	httpClient := &http.Client{Timeout: 30 * time.Second}
	authClient := authconnect.NewAuthServiceClient(httpClient, baseURL)
	tripClient := tripconnect.NewTripServiceClient(httpClient, baseURL)
	chatClient := chatconnect.NewChatServiceClient(httpClient, baseURL)

	email := fmt.Sprintf("fix-wired-%s@example.com", uuid.NewString())
	const password = "Sup3rStr0ngP@ss!"
	_, err := authClient.Register(ctx, connect.NewRequest(&authpb.RegisterRequest{
		Email: email, Username: "fixwired" + uuid.NewString()[:8], Password: password,
	}))
	require.NoError(t, err)
	login, err := authClient.Login(ctx, connect.NewRequest(&authpb.LoginRequest{Email: email, Password: password}))
	require.NoError(t, err)
	userID, err := uuid.Parse(login.Msg.GetUserId())
	require.NoError(t, err)

	assert.True(t, fixMyDayEntitlement(t, baseURL, login.Msg.GetAccessToken()), "fix_my_day follows the switch that gates FixDay")

	cityID := uuid.New()
	_, err = deps.DB.Pool.Exec(ctx,
		`INSERT INTO cities (id, name, country, timezone) VALUES ($1, 'Fix Wired City', 'PT', 'UTC')`, cityID)
	require.NoError(t, err)

	// One day, a month from now: never today anywhere.
	var tripID, dayID uuid.UUID
	require.NoError(t, deps.DB.Pool.QueryRow(ctx,
		`INSERT INTO trips (user_id, city_id, city_name, title, constraints, version) VALUES ($1, $2, 'Lisbon', 'Lisbon', '{}', 1) RETURNING id`,
		userID, cityID).Scan(&tripID))
	require.NoError(t, deps.DB.Pool.QueryRow(ctx,
		`INSERT INTO trip_days (trip_id, day_number, date) VALUES ($1, 1, now() + interval '30 days') RETURNING id`,
		tripID).Scan(&dayID))

	req := connect.NewRequest(&tripv1.FixDayRequest{
		TripId: tripID.String(), DayId: dayID.String(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE,
	})
	req.Header().Set("Authorization", "Bearer "+login.Msg.GetAccessToken())
	_, err = tripClient.FixDay(ctx, req)
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "%v", err)

	// The fix store: a typed fix finds the trip with a day today through it
	// (routeFix answers nothing without one).
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var todayTrip, todayDay, lastStop uuid.UUID
	require.NoError(t, deps.DB.Pool.QueryRow(ctx,
		`INSERT INTO trips (user_id, city_id, city_name, title, constraints, version) VALUES ($1, $2, 'Lisbon', 'Lisbon', '{}', 1) RETURNING id`,
		userID, cityID).Scan(&todayTrip))
	require.NoError(t, deps.DB.Pool.QueryRow(ctx,
		`INSERT INTO trip_days (trip_id, day_number, date) VALUES ($1, 1, $2) RETURNING id`, todayTrip, today).Scan(&todayDay))
	_, err = deps.DB.Pool.Exec(ctx, `INSERT INTO trip_stops (day_id, order_index, name) VALUES ($1, 0, 'Alfama')`, todayDay)
	require.NoError(t, err)
	require.NoError(t, deps.DB.Pool.QueryRow(ctx,
		`INSERT INTO trip_stops (day_id, order_index, name) VALUES ($1, 1, 'LX Factory') RETURNING id`, todayDay).Scan(&lastStop))
	require.NotNil(t, deps.tripActions)
	route, err := deps.tripActions.Route(ctx, tripaction.RouteInput{UserID: userID, Message: "too much today, drop one"})
	require.NoError(t, err)
	require.Equal(t, tripaction.Route{Kind: tripaction.RouteFix, TripID: todayTrip, Reason: trip.FixCutOne}, route)

	// The chat's fixer: the same message, typed by a client that renders
	// trip_edit, is the fix (TRIP_EDIT_ROUTING_ENABLED routes it).
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	chatReq := connect.NewRequest(&chatv1.ChatRequest{
		Message: "too much today, drop one", CityName: proto.String("Lisbon"),
		Capabilities: []chatv1.ClientCapability{chatv1.ClientCapability_CLIENT_CAPABILITY_TRIP_EDIT},
	})
	chatReq.Header().Set("Authorization", "Bearer "+login.Msg.GetAccessToken())
	stream, err := chatClient.StreamChat(callCtx, chatReq)
	require.NoError(t, err)
	var events []*chatv1.StreamEvent
	for stream.Receive() {
		events = append(events, proto.Clone(stream.Msg()).(*chatv1.StreamEvent))
	}
	require.NoError(t, stream.Err())
	require.NoError(t, stream.Close())
	require.NotEmpty(t, events)
	edit := events[0]
	require.Equal(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_EDIT, edit.GetEventType(), "the fix answers first")
	require.Equal(t, todayTrip.String(), edit.GetTripEdit().GetTripId())
	require.Equal(t, []string{lastStop.String()}, edit.GetTripEdit().GetChangedStopIds(), "the last stop is skipped")
	require.Equal(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE, events[len(events)-1].GetEventType())
	require.Zero(t, modelCalls.Load(), "no model, no search")
}

// TestTripProgressIsWired proves the switch reaches everything it gates in the
// fully built server: the entitlement, GetTripProgress (Unimplemented off, a
// trip that is not there NotFound on) and the three trip achievements in the
// list (79 off, 85 on). The hand-built config stands in for config.Load, which
// reads TRIP_PROGRESS_ENABLED.
func TestTripProgressIsWired(t *testing.T) {
	run := func(t *testing.T, on bool) (entitlement bool, progress error, total int32) {
		t.Helper()
		baseURL, _, cleanup := bootServerWith(t, func(cfg *config.Config) {
			cfg.Social.GamificationEnabled = true
			cfg.Social.AchievementsEnabled = true
			cfg.Social.TripProgressEnabled = on
		})
		defer cleanup()

		ctx := context.Background()
		httpClient := &http.Client{Timeout: 30 * time.Second}
		authClient := authconnect.NewAuthServiceClient(httpClient, baseURL)
		gamClient := gamificationconnect.NewGamificationServiceClient(httpClient, baseURL)

		email := fmt.Sprintf("tp-wired-%s@example.com", uuid.NewString())
		const password = "Sup3rStr0ngP@ss!"
		_, err := authClient.Register(ctx, connect.NewRequest(&authpb.RegisterRequest{
			Email: email, Username: "tpwired" + uuid.NewString()[:8], Password: password,
		}))
		require.NoError(t, err)
		login, err := authClient.Login(ctx, connect.NewRequest(&authpb.LoginRequest{Email: email, Password: password}))
		require.NoError(t, err)
		token := login.Msg.GetAccessToken()

		entitlement = tripProgressEntitlement(t, baseURL, token)

		pReq := connect.NewRequest(&gamificationv1.GetTripProgressRequest{TripId: uuid.NewString()})
		pReq.Header().Set("Authorization", "Bearer "+token)
		_, progress = gamClient.GetTripProgress(ctx, pReq)

		lReq := connect.NewRequest(&gamificationv1.ListAchievementsRequest{})
		lReq.Header().Set("Authorization", "Bearer "+token)
		list, err := gamClient.ListAchievements(ctx, lReq)
		require.NoError(t, err)
		return entitlement, progress, list.Msg.GetTotal()
	}

	var offTotal int32
	t.Run("off by default", func(t *testing.T) {
		ent, progress, total := run(t, false)
		assert.False(t, ent, "trip_progress is off")
		require.Error(t, progress)
		assert.Equal(t, connect.CodeUnimplemented, connect.CodeOf(progress), "%v", progress)
		assert.Equal(t, int32(79), total)
		offTotal = total
	})
	t.Run("on", func(t *testing.T) {
		ent, progress, total := run(t, true)
		assert.True(t, ent, "trip_progress follows the switch")
		require.Error(t, progress)
		assert.Equal(t, connect.CodeNotFound, connect.CodeOf(progress), "%v", progress)
		assert.Equal(t, int32(85), total)
		assert.Equal(t, int32(6), total-offTotal, "the trip achievements and their tiers are listed only when on")
	})
}
