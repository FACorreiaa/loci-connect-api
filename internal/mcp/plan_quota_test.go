package mcp

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/apikey"
	chatservice "github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

type fakeKeys struct {
	apikey.Service
	key *apikey.Key
}

func (f fakeKeys) Authenticate(context.Context, string) (*apikey.Key, error) { return f.key, nil }

// fakeQuota is a free account's daily counter.
type fakeQuota struct {
	subscription.Service
	limit, used int
}

func (f *fakeQuota) ConsumeQuota(context.Context, uuid.UUID, string) error {
	if f.used >= f.limit {
		return &subscription.QuotaExceededError{Plan: subscription.PlanFree, Limit: f.limit}
	}
	f.used++
	return nil
}

func (f *fakeQuota) EffectivePlan(context.Context, uuid.UUID) (string, error) {
	return subscription.PlanFree, nil
}

// fakeChat answers like a "near me" plan: generation reaches the POI service,
// which meters again on a context that still carries a quota consumer.
type fakeChat struct {
	chatservice.LlmInteractiontService
	calls int
}

func (f *fakeChat) StartChat(ctx context.Context, _, _ uuid.UUID, _, _ string, _ *locitypes.UserLocation) (*locitypes.ChatResponse, error) {
	f.calls++
	if err := subscription.ConsumeQuotaFromContext(ctx); err != nil {
		return nil, err
	}
	return &locitypes.ChatResponse{SessionID: uuid.New(), Message: "Day 1: Alfama"}, nil
}

// planOverHTTP calls plan_itinerary through the mounted handler, so the auth
// middleware arms the quota exactly as it does in production.
func planOverHTTP(t *testing.T, quota *fakeQuota, chat *fakeChat, args string) string {
	t.Helper()
	h := Handler(Deps{
		APIKeyService: fakeKeys{key: &apikey.Key{ID: uuid.New(), UserID: uuid.New(), Scopes: apikey.AllScopes}},
		Subscription:  quota,
		ChatService:   chat,
		Logger:        slog.New(slog.DiscardHandler),
	})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"plan_itinerary","arguments":` + args + `}}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, Path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer loci_sk_test")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, out)
	}
	return string(out)
}

const lisbon = `{"city":"Lisbon","request":"3 relaxed days"}`

func TestFreeAccountPlansUntilTheDailyLimit(t *testing.T) {
	quota, chat := &fakeQuota{limit: 10}, &fakeChat{}

	for i := range 10 {
		if out := planOverHTTP(t, quota, chat, lisbon); !strings.Contains(out, "Alfama") {
			t.Fatalf("plan %d was refused: %s", i+1, out)
		}
	}
	out := planOverHTTP(t, quota, chat, lisbon)
	if !strings.Contains(out, "resets at midnight UTC") {
		t.Fatalf("the 11th plan should hit the daily limit, got: %s", out)
	}
	// Pro is not on sale, so an agent must not send its owner to buy it.
	if strings.Contains(strings.ToLower(out), "upgrade") {
		t.Fatalf("the limit message offers an upgrade: %s", out)
	}
	if chat.calls != 10 {
		t.Fatalf("generated %d plans, want 10: a refused call must not reach the model", chat.calls)
	}
}

func TestOnePlanSpendsOneRequest(t *testing.T) {
	quota := &fakeQuota{limit: 10}
	planOverHTTP(t, quota, &fakeChat{}, lisbon)
	if quota.used != 1 {
		t.Fatalf("one plan spent %d requests, want 1", quota.used)
	}
}

func TestAnIncompletePlanRequestIsFree(t *testing.T) {
	quota, chat := &fakeQuota{limit: 10}, &fakeChat{}
	planOverHTTP(t, quota, chat, `{"city":"Lisbon","request":""}`)
	if quota.used != 0 || chat.calls != 0 {
		t.Fatalf("spent %d requests and generated %d plans for an empty request", quota.used, chat.calls)
	}
}
