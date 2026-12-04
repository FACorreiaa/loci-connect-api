package subscription

import (
	"context"
	"errors"

	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/place/placeconnect"

	"connectrpc.com/connect"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat/chatconnect"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/gastronomy/gastronomyconnect"
	"github.com/google/uuid"
)

// QuotaReasonHeader is set on ResourceExhausted responses so the client can
// distinguish a free-tier denial (show upgrade CTA) from a Pro fair-use
// denial (show retry-tomorrow copy, never an upgrade CTA).
const (
	QuotaReasonHeader    = "X-Loci-Quota-Reason"
	QuotaReasonFreeDaily = "free_daily_limit"
	QuotaReasonFairUse   = "fair_use"
	// The trip edit engine's own daily caps (tripaction.Meter).
	QuotaReasonEditDaily   = "edit_daily_limit"
	QuotaReasonReplanDaily = "replan_daily_limit"
)

// meteredProcedures are the LLM-backed RPCs that consume daily quota.
// Cheap reads (sessions, bookmarks, POI search) stay unmetered; POI semantic
// search only makes an embedding call, which is negligible next to chat
// generation. Uses generated procedure constants so renames fail the build.
var meteredProcedures = map[string]struct{}{
	chatconnect.ChatServiceStartChatProcedure:    {},
	chatconnect.ChatServiceContinueChatProcedure: {},
	// Metered on every call, cached or not: the quota is taken before the
	// handler runs, so a hit cannot be told from a miss here.
	gastronomyconnect.GastronomyServiceGetCityGastronomyProcedure: {},
	// One extraction call, plus a generation per place search has to create.
	placeconnect.PlaceIntelligenceServiceImportPlacesProcedure: {},
}

// deferredProcedures are metered too, but the handler decides the price: a
// StreamChat turn that is answered from a replay or as a trip edit costs no
// search. The interceptor arms the context instead of charging; the handler
// calls ChargeSearch when it knows it will generate.
var deferredProcedures = map[string]struct{}{
	chatconnect.ChatServiceStreamChatProcedure: {},
}

// searchChargerKey is private to this file on purpose: WithQuotaConsumer is
// the MCP path's key and poi_service.go reads it at its generation sites, so
// sharing it would charge a StreamChat turn twice.
type searchChargerKey struct{}

// ChargeSearch spends one daily request for a procedure whose handler decides
// the price. Same errors and header as the interceptor. A no-op when the
// context was not armed by the interceptor (unit tests, other transports).
func ChargeSearch(ctx context.Context) error {
	fn, ok := ctx.Value(searchChargerKey{}).(func(context.Context) error)
	if !ok || fn == nil {
		return nil
	}
	return fn(ctx)
}

func isDeferredProcedure(proc string) bool {
	_, ok := deferredProcedures[proc]
	return ok
}

func isMeteredProcedure(proc string) bool {
	_, ok := meteredProcedures[proc]
	return ok
}

type RateLimitInterceptor struct {
	service Service
}

func NewRateLimitInterceptor(service Service) *RateLimitInterceptor {
	return &RateLimitInterceptor{service: service}
}

func (i *RateLimitInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return connect.UnaryFunc(func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if isMeteredProcedure(req.Spec().Procedure) {
			if err := i.consumeQuota(ctx); err != nil {
				return nil, err
			}
		}
		return next(ctx, req)
	})
}

func (i *RateLimitInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i *RateLimitInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return connect.StreamingHandlerFunc(func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		if isMeteredProcedure(conn.Spec().Procedure) {
			if err := i.consumeQuota(ctx); err != nil {
				return err
			}
		}
		if isDeferredProcedure(conn.Spec().Procedure) {
			ctx = context.WithValue(ctx, searchChargerKey{}, i.consumeQuota)
		}
		return next(ctx, conn)
	})
}

// consumeQuota spends one daily request, before the handler runs for a
// metered procedure and when the handler calls ChargeSearch for a deferred
// one (token-bucket style: a failed downstream call still costs a token,
// which keeps parallel spam from outrunning the counter), and maps service
// errors to Connect codes.
func (i *RateLimitInterceptor) consumeQuota(ctx context.Context) error {
	userID, err := extractUser(ctx)
	if err != nil {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("unauthenticated"))
	}

	err = i.service.ConsumeQuota(ctx, userID, extractEmail(ctx))
	if err == nil {
		return nil
	}

	var quotaErr *QuotaExceededError
	if errors.As(err, &quotaErr) {
		cerr := connect.NewError(connect.CodeResourceExhausted, err)
		if IsProPlan(quotaErr.Plan) {
			cerr.Meta().Set(QuotaReasonHeader, QuotaReasonFairUse)
		} else {
			cerr.Meta().Set(QuotaReasonHeader, QuotaReasonFreeDaily)
		}
		return cerr
	}
	return connect.NewError(connect.CodeInternal, err)
}

func extractUser(ctx context.Context) (uuid.UUID, error) {
	uidStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok {
		return uuid.Nil, errors.New("no user id in context")
	}
	return uuid.Parse(uidStr)
}

func extractEmail(ctx context.Context) string {
	claims, err := interceptors.GetClaimsFromContext(ctx)
	if err != nil || claims == nil {
		return ""
	}
	return claims.Email
}
