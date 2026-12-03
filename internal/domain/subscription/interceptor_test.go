package subscription

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat/chatconnect"
	"github.com/google/uuid"
)

// stubService lets interceptor tests drive consumeQuota outcomes directly.
type stubService struct {
	consumeErr error
	calls      int
}

func (s *stubService) ConsumeQuota(_ context.Context, _ uuid.UUID, _ string) error {
	s.calls++
	return s.consumeErr
}

func (s *stubService) InvalidatePlan(_ uuid.UUID) {}

func (s *stubService) EffectivePlan(_ context.Context, _ uuid.UUID) (string, error) {
	return PlanFree, nil
}

func TestIsMeteredProcedure(t *testing.T) {
	cases := map[string]bool{
		"/loci.chat.ChatService/StartChat":               true,
		"/loci.chat.ChatService/ContinueChat":            true,
		"/loci.chat.ChatService/StreamChat":              false, // deferred to the handler
		"/loci.chat.ChatService/GetChatSession":          false,
		"/loci.chat.ChatService/ContinueSessionStreamed": false, // no such RPC in the proto
		"/loci.user.UserService/GetUser":                 false,
		"/loci.poi.POIService/SearchPOI":                 false,
		"":                                               false,
	}
	for proc, want := range cases {
		if got := isMeteredProcedure(proc); got != want {
			t.Errorf("isMeteredProcedure(%q) = %v, want %v", proc, got, want)
		}
	}
}

func ctxWithUser(t *testing.T, email string) (context.Context, uuid.UUID) {
	t.Helper()
	id := uuid.New()
	ctx := interceptors.ContextWithClaims(context.Background(), &interceptors.Claims{
		UserID: id.String(),
		Email:  email,
	})
	return ctx, id
}

func TestExtractUser(t *testing.T) {
	ctx, id := ctxWithUser(t, "user@example.com")
	got, err := extractUser(ctx)
	if err != nil {
		t.Fatalf("extractUser: %v", err)
	}
	if got != id {
		t.Fatalf("extractUser id mismatch: got %s want %s", got, id)
	}
}

func TestExtractUser_NoClaims(t *testing.T) {
	if _, err := extractUser(context.Background()); err == nil {
		t.Fatal("extractUser without claims should error")
	}
}

func TestExtractEmail(t *testing.T) {
	ctx, _ := ctxWithUser(t, "person@example.com")
	if got := extractEmail(ctx); got != "person@example.com" {
		t.Fatalf("extractEmail = %q, want person@example.com", got)
	}
	if got := extractEmail(context.Background()); got != "" {
		t.Fatalf("extractEmail without claims = %q, want empty", got)
	}
}

func TestConsumeQuota_Unauthenticated(t *testing.T) {
	i := NewRateLimitInterceptor(&stubService{})
	err := i.consumeQuota(context.Background())
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("expected Unauthenticated, got %v (%v)", connect.CodeOf(err), err)
	}
}

func TestConsumeQuota_FreeDenialMapsToResourceExhaustedWithReason(t *testing.T) {
	ctx, _ := ctxWithUser(t, "user@example.com")
	i := NewRateLimitInterceptor(&stubService{
		consumeErr: &QuotaExceededError{Plan: PlanFree, Limit: 10},
	})

	err := i.consumeQuota(ctx)
	if connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("expected ResourceExhausted, got %v (%v)", connect.CodeOf(err), err)
	}
	var cerr *connect.Error
	if !errors.As(err, &cerr) {
		t.Fatalf("expected *connect.Error, got %T", err)
	}
	if got := cerr.Meta().Get(QuotaReasonHeader); got != QuotaReasonFreeDaily {
		t.Fatalf("quota reason = %q, want %q", got, QuotaReasonFreeDaily)
	}
}

func TestConsumeQuota_ProDenialCarriesFairUseReason(t *testing.T) {
	ctx, _ := ctxWithUser(t, "user@example.com")
	i := NewRateLimitInterceptor(&stubService{
		consumeErr: &QuotaExceededError{Plan: PlanPremiumMonthly, Limit: 300},
	})

	err := i.consumeQuota(ctx)
	if connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("expected ResourceExhausted, got %v (%v)", connect.CodeOf(err), err)
	}
	var cerr *connect.Error
	if !errors.As(err, &cerr) {
		t.Fatalf("expected *connect.Error, got %T", err)
	}
	if got := cerr.Meta().Get(QuotaReasonHeader); got != QuotaReasonFairUse {
		t.Fatalf("quota reason = %q, want %q", got, QuotaReasonFairUse)
	}
}

func TestConsumeQuota_OtherErrorMapsToInternal(t *testing.T) {
	ctx, _ := ctxWithUser(t, "user@example.com")
	i := NewRateLimitInterceptor(&stubService{consumeErr: errors.New("boom")})
	err := i.consumeQuota(ctx)
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("expected Internal, got %v (%v)", connect.CodeOf(err), err)
	}
}

func TestConsumeQuota_Pass(t *testing.T) {
	ctx, _ := ctxWithUser(t, "user@example.com")
	i := NewRateLimitInterceptor(&stubService{})
	if err := i.consumeQuota(ctx); err != nil {
		t.Fatalf("consumeQuota should pass, got %v", err)
	}
}

// specConn is a StreamingHandlerConn that only knows its procedure.
type specConn struct {
	connect.StreamingHandlerConn
	proc string
}

func (c specConn) Spec() connect.Spec { return connect.Spec{Procedure: c.proc} }

// reasonOf returns the quota reason header of a Connect error.
func reasonOf(t *testing.T, err error) string {
	t.Helper()
	var cerr *connect.Error
	if !errors.As(err, &cerr) {
		t.Fatalf("expected *connect.Error, got %T (%v)", err, err)
	}
	return cerr.Meta().Get(QuotaReasonHeader)
}

func TestStreamChatIsDeferredNotMetered(t *testing.T) {
	ctx, _ := ctxWithUser(t, "user@example.com")
	svc := &stubService{}
	i := NewRateLimitInterceptor(svc)

	var seen context.Context
	h := i.WrapStreamingHandler(func(c context.Context, _ connect.StreamingHandlerConn) error {
		if svc.calls != 0 {
			t.Errorf("quota consumed before next: %d calls", svc.calls)
		}
		seen = c
		return nil
	})
	conn := specConn{proc: chatconnect.ChatServiceStreamChatProcedure}
	if err := h(ctx, conn); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if svc.calls != 0 {
		t.Fatalf("interceptor consumed %d, want 0", svc.calls)
	}
	if err := ChargeSearch(seen); err != nil {
		t.Fatalf("ChargeSearch: %v", err)
	}
	if svc.calls != 1 {
		t.Fatalf("ChargeSearch consumed %d, want 1", svc.calls)
	}

	for _, tc := range []struct {
		plan, reason string
	}{{PlanFree, QuotaReasonFreeDaily}, {PlanPremiumMonthly, QuotaReasonFairUse}} {
		svc := &stubService{consumeErr: &QuotaExceededError{Plan: tc.plan, Limit: 10}}
		var armed context.Context
		h := NewRateLimitInterceptor(svc).WrapStreamingHandler(func(c context.Context, _ connect.StreamingHandlerConn) error {
			armed = c
			return nil
		})
		if err := h(ctx, conn); err != nil {
			t.Fatalf("handler at limit must not refuse up front: %v", err)
		}
		err := ChargeSearch(armed)
		if connect.CodeOf(err) != connect.CodeResourceExhausted {
			t.Fatalf("%s: code = %v (%v)", tc.plan, connect.CodeOf(err), err)
		}
		if got := reasonOf(t, err); got != tc.reason {
			t.Fatalf("%s: reason = %q, want %q", tc.plan, got, tc.reason)
		}
	}
}

func TestUnaryChatIsStillMeteredUpFront(t *testing.T) {
	ctx, _ := ctxWithUser(t, "user@example.com")
	for _, proc := range []string{
		chatconnect.ChatServiceStartChatProcedure,
		chatconnect.ChatServiceContinueChatProcedure,
	} {
		svc := &stubService{}
		var callsAtNext int
		next := NewRateLimitInterceptor(svc).WrapUnary(func(_ context.Context, _ connect.AnyRequest) (connect.AnyResponse, error) {
			callsAtNext = svc.calls
			return nil, nil
		})
		if _, err := next(ctx, specRequest{proc: proc}); err != nil {
			t.Fatalf("%s: %v", proc, err)
		}
		if callsAtNext != 1 {
			t.Errorf("%s: %d charges before next, want 1", proc, callsAtNext)
		}
	}

	if err := ChargeSearch(context.Background()); err != nil {
		t.Fatalf("ChargeSearch on unarmed context = %v, want nil", err)
	}

	svc := &stubService{}
	var seen context.Context
	h := NewRateLimitInterceptor(svc).WrapStreamingHandler(func(c context.Context, _ connect.StreamingHandlerConn) error {
		seen = c
		return nil
	})
	if err := h(ctx, specConn{proc: chatconnect.ChatServiceStreamChatProcedure}); err != nil {
		t.Fatal(err)
	}
	if err := ConsumeQuotaFromContext(seen); err != nil {
		t.Fatalf("ConsumeQuotaFromContext: %v", err)
	}
	if svc.calls != 0 {
		t.Fatalf("MCP key must stay unarmed on StreamChat; %d charges", svc.calls)
	}
}

// specRequest is an AnyRequest that only knows its procedure.
type specRequest struct {
	connect.AnyRequest
	proc string
}

func (r specRequest) Spec() connect.Spec { return connect.Spec{Procedure: r.proc} }
