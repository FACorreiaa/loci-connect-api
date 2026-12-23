package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"connectrpc.com/connect"
	"github.com/FACorreiaa/go-utils/pkg/util"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat/chatconnect"
	cityv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/city"
	commonpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/common"
	poiv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/poi"
	recommendationv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/recommendation"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/presenter"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/resumebuf"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/hotelcompare"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/runs"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

// ChatHandler implements the ChatServiceHandler interface.
type ChatHandler struct {
	chatconnect.UnimplementedChatServiceHandler
	service     service.LlmInteractiontService
	logger      *slog.Logger
	resumeBuf   *resumebuf.Buffer
	issuer      AttributionIssuer
	runs        runs.Store
	onRunFinish runs.FinishListener
	tripActions TripActions
	proposals   TripProposals
	taste       preference.POIScorer
	presentTrip TripPresenter
}

// TripPresenter is a trip as the trip API returns it to its owner: stops
// hydrated with their places, checks and pictures (trip.Handler.PresentTrip).
// Nil when viewer is not the trip's owner.
type TripPresenter func(ctx context.Context, viewer uuid.UUID, t *trip.Trip) *tripv1.TripDraft

// WithTripPresenter hydrates the trip a trip_edit carries to its owner. Nil
// (the default) sends the bare mapped trip.
func (h *ChatHandler) WithTripPresenter(p TripPresenter) *ChatHandler {
	h.presentTrip = p
	return h
}

// AttributionIssuer persists the exact traces emitted to an authenticated user.
type AttributionIssuer interface {
	IssueTraces(context.Context, uuid.UUID, []*recommendationv1.RecommendationTrace) error
}

// NewChatHandler creates a new ChatHandler.
func NewChatHandler(llmInteractionService service.LlmInteractiontService, logger *slog.Logger, issuer AttributionIssuer) *ChatHandler {
	return &ChatHandler{
		resumeBuf: resumebuf.New(),
		service:   llmInteractionService,
		logger:    logger,
		issuer:    issuer,
	}
}

// WithTasteScorer attaches a taste match to every place streamed to the caller.
func (h *ChatHandler) WithTasteScorer(s preference.POIScorer) *ChatHandler {
	h.taste = s
	return h
}

// WithRuns records each generation and announces its end to onFinish.
func (h *ChatHandler) WithRuns(store runs.Store, onFinish runs.FinishListener) *ChatHandler {
	h.runs = store
	h.onRunFinish = onFinish
	return h
}

func (h *ChatHandler) StartChat(
	ctx context.Context,
	req *connect.Request[chatv1.StartChatRequest],
) (*connect.Response[chatv1.ChatResponse], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	// Extract profileID if provided
	var profileID uuid.UUID
	if req.Msg.GetProfileId() != "" {
		if pid, err := uuid.Parse(req.Msg.GetProfileId()); err == nil {
			profileID = pid
		}
	}

	// Extract cityName from request
	cityName := req.Msg.GetCityName()

	// Extract userLocation if provided
	var userLoc *locitypes.UserLocation
	if loc := req.Msg.GetUserLocation(); loc != nil {
		userLoc = &locitypes.UserLocation{
			UserLat: loc.GetLatitude(),
			UserLon: loc.GetLongitude(),
		}
	}

	resp, err := h.service.StartChat(ctx, userID, profileID, cityName, req.Msg.GetInitialMessage(), userLoc)
	if err != nil {
		return nil, h.toConnectError(err)
	}

	return connect.NewResponse(presenter.ToChatResponse(resp)), nil
}

// StreamChat handles the streaming chat RPC.
func (h *ChatHandler) StreamChat(
	ctx context.Context,
	req *connect.Request[chatv1.ChatRequest],
	stream *connect.ServerStream[chatv1.StreamEvent],
) error {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	// Extract profileID if provided
	var profileID uuid.UUID
	if req.Msg.GetProfileId() != "" {
		if pid, err := uuid.Parse(req.Msg.GetProfileId()); err == nil {
			profileID = pid
		}
	}

	// Extract cityName from request
	cityName := req.Msg.GetCityName()

	// Extract userLocation if provided
	var userLoc *locitypes.UserLocation
	if loc := req.Msg.GetUserLocation(); loc != nil {
		userLoc = &locitypes.UserLocation{
			UserLat: loc.GetLatitude(),
			UserLon: loc.GetLongitude(),
		}
	}

	eventCh := make(chan locitypes.StreamEvent, 100)

	// Propagate trace/request IDs from the RPC context, but detach client cancel
	// so LLM work can finish after disconnect. The stream as a whole gets one
	// city's budget per possible city of a multi-city trip; each city's
	// generation is bounded to perCityBudget inside the pipeline.
	llmCtx, llmCancel := context.WithTimeout(context.WithoutCancel(ctx), streamBudget())
	// Every return before the pipeline goroutine takes llmCtx over cancels
	// it, panics included.
	handedOff := false
	defer func() {
		if !handedOff {
			llmCancel()
		}
	}()

	// Resume/trip context from the request. session_id asks the server to
	// continue an existing session rather than mint a new one.
	var requestedSessionID uuid.UUID
	if sid := req.Msg.GetSessionId(); sid != "" {
		if parsed, perr := uuid.Parse(sid); perr == nil {
			requestedSessionID = parsed
		}
	}
	var tripID uuid.UUID
	if tid := req.Msg.GetTripId(); tid != "" {
		if parsed, perr := uuid.Parse(tid); perr == nil {
			tripID = parsed
		}
	}

	var stops []common.TripStopRequest
	for _, st := range req.Msg.GetStops() {
		stops = append(stops, common.TripStopRequest{CityName: st.GetCityName(), Nights: int(st.GetNights()), CityID: st.GetCityId()})
	}
	// One stop is just a city.
	if len(stops) == 1 {
		if cityName == "" {
			cityName = stops[0].CityName
		}
		stops = nil
	}

	cc := common.ChatContext{
		MultiCityCapable:   len(stops) >= 2 || multiCityCapable(req.Header()),
		Stops:              stops,
		SuggestOrder:       req.Msg.GetSuggestOrder(),
		Ctx:                llmCtx,
		UserID:             userID,
		ProfileID:          profileID,
		CityName:           cityName,
		Message:            req.Msg.GetMessage(),
		UserLocation:       userLoc,
		EventCh:            eventCh,
		RequestedSessionID: requestedSessionID,
		ResumeToken:        req.Msg.GetResumeToken(),
		TripID:             tripID,
		HotelComparisonCapable: slices.Contains(req.Msg.GetCapabilities(),
			chatv1.ClientCapability_CLIENT_CAPABILITY_HOTEL_COMPARISON),
		TripEditCapable: slices.Contains(req.Msg.GetCapabilities(),
			chatv1.ClientCapability_CLIENT_CAPABILITY_TRIP_EDIT),
		SearchOnly: req.Msg.GetIntent() == chatv1.ChatIntent_CHAT_INTENT_SEARCH,
		RequestID:  req.Msg.GetRequestId(),
		Timezone:   req.Msg.GetTimezone(),
	}

	// bufSessionID keys the resume buffer. The start event names the session
	// the pipeline actually chose, and record always takes it from there. A
	// requested session_id is only adopted up front when there is no run store
	// to check ownership against (the old behaviour); with one, an owned
	// resume never reaches the generation below, so a fresh stream must not
	// write into a buffer keyed by someone else's id before the pipeline has
	// refused it.
	bufSessionID := ""
	if requestedSessionID != uuid.Nil && h.runs == nil {
		bufSessionID = requestedSessionID.String()
	}

	// Resume path: replay what the client missed, then follow the run live until
	// its terminal event instead of re-running the LLM. The original generation
	// goroutine keeps buffering after a disconnect, so the buffer holds events
	// produced while the client was gone and keeps receiving new ones.
	if cc.ResumeToken != "" && requestedSessionID != uuid.Nil {
		if handled, rErr := h.resume(ctx, stream, userID, requestedSessionID, cc.ResumeToken); handled {
			return rErr
		}
	}

	// The turn is decided before anything is charged: a trip turn answered
	// as an edit costs one edit unit (spent inside Edit) and no search.
	turn, err := h.routeTripTurn(cc)
	if err != nil {
		if ce := tripaction.LimitConnectError(err); ce != nil {
			return ce
		}
		// A re-send still in flight (Aborted) says what it is.
		var ce *connect.Error
		if errors.As(err, &ce) {
			return ce
		}
		// ErrNoMeter, or anything else: a missed wire is an outage, never
		// free edits.
		return connect.NewError(connect.CodeInternal, err)
	}
	if turn.Handled {
		// No run is claimed (the cap interceptor releases the reservation)
		// and nothing is buffered for resume: a re-send with the same
		// request_id replays the cards.
		return h.sendTripTurn(ctx, stream, userID, turn.Events)
	}

	// Everything from here generates. It needs a run slot, then one search,
	// in that order: a refusal at the run cap never charges. The search is
	// charged on the request's own context, which the quota interceptor armed.
	res, reserved := runs.ReservationFrom(ctx)
	ownRun := uuid.Nil
	if h.runs != nil && !reserved && cc.ResumeToken != "" {
		if ownRun, err = h.reserveResume(ctx, userID); err != nil {
			return err
		}
	}
	if err := subscription.ChargeSearch(ctx); err != nil {
		// An unclaimed interceptor reservation is released by the
		// interceptor; the resume's own is given back here.
		if ownRun != uuid.Nil {
			if rErr := h.runs.Release(context.WithoutCancel(ctx), ownRun); rErr != nil {
				h.logger.Warn("release resume run", "run_id", ownRun, "error", rErr)
			}
		}
		return err
	}
	// A session follow-up the edit path found nothing to change in refreshes
	// that trip when it regenerates, rather than leaving it stale.
	cc.FollowUpTripID = turn.SessionTripID

	var tracker *runs.Tracker
	switch {
	case h.runs != nil && reserved:
		res.Claim()
		tracker = runs.NewTracker(h.runs, res.RunID, h.onRunFinish, h.logger)
	case ownRun != uuid.Nil:
		tracker = runs.NewTracker(h.runs, ownRun, h.onRunFinish, h.logger)
	}

	// record observes each live event for the run tracker, then buffers it for
	// future resume under the session the start event names.
	record := func(ev locitypes.StreamEvent) {
		tracker.Observe(ev)
		if h.resumeBuf == nil {
			return
		}
		if ev.Type == locitypes.EventTypeStart {
			var sd locitypes.StreamStartData
			if decodeData(ev.Data, &sd) && sd.SessionID != "" {
				bufSessionID = sd.SessionID
			}
		}
		if bufSessionID != "" {
			h.resumeBuf.Append(bufSessionID, ev)
		}
	}

	handedOff = true
	go func() {
		defer func() {
			llmCancel()
			close(eventCh)
		}()
		// Registered after the cancel/close defer so it runs first (LIFO):
		// a panic anywhere in the pipeline becomes a terminal error event for
		// this stream instead of taking the whole process down.
		defer func() {
			if r := recover(); r != nil {
				h.logger.Error("chat stream pipeline panicked", "recover", r)
				select {
				case eventCh <- locitypes.StreamEvent{Type: locitypes.EventTypeError, Error: "internal error"}:
				case <-llmCtx.Done():
				}
			}
		}()
		err := h.service.ProcessUnifiedChatMessageStream(cc)
		if err != nil {
			select {
			case eventCh <- locitypes.StreamEvent{Type: locitypes.EventTypeError, Error: err.Error()}:
			case <-llmCtx.Done():
			}
		}
	}()

	for {
		select {
		case event, ok := <-eventCh:
			if !ok {
				h.logger.Info("Event channel closed, stream finished successfully")
				tracker.Close()
				return nil
			}

			record(event)

			resp, err := h.mapEventToProto(ctx, event, userID)
			if err != nil {
				h.logger.Error("Failed to map event", "error", err)
				continue
			}

			if err := stream.Send(resp); err != nil {
				// Client disconnected - let goroutine finish processing
				h.logger.Info("Client disconnected during streaming, LLM processing continues in background",
					"error", err)
				// Keep buffering the rest so a reconnect can resume from the buffer.
				go func() {
					for ev := range eventCh {
						record(ev)
					}
					tracker.Close()
				}()
				return nil
			}

			if event.IsTerminal() {
				h.logger.Info("Stream completed", "event_type", event.Type)
				// The pipeline goroutine still closes eventCh after this; keep
				// draining so any trailing events are recorded and the tracker
				// closes (a no-op if the terminal event already finished it).
				go func() {
					for ev := range eventCh {
						record(ev)
					}
					tracker.Close()
				}()
				return nil
			}

		case <-ctx.Done():
			// RPC context cancelled (client disconnected) but LLM processing continues
			h.logger.Info("Client disconnected, LLM processing continues in background")
			// Keep buffering so a reconnect can resume from the buffer.
			go func() {
				for ev := range eventCh {
					record(ev)
				}
				tracker.Close()
			}()
			return nil
		}
	}
}

// reserveResume holds a resume that is about to generate to the run cap,
// which the cap interceptor lets every resume through, and tracks it like any
// other run so its row finishes and its owner hears about it. uuid.Nil with
// no error is the interceptor's fail-open rule: a DB hiccup must not cost
// someone their search.
func (h *ChatHandler) reserveResume(ctx context.Context, userID uuid.UUID) (uuid.UUID, error) {
	runID, err := h.runs.Reserve(ctx, userID)
	switch {
	case errors.Is(err, runs.ErrAtCapacity):
		return uuid.Nil, connect.NewError(connect.CodeResourceExhausted, fmt.Errorf("%s", runs.CapMessage))
	case err != nil:
		h.logger.Error("run reservation failed; serving uncapped", "error", err)
		return uuid.Nil, nil
	}
	return runID, nil
}

// routeTripTurn is RouteTripTurn with a panic turned into an error. It runs
// on the RPC goroutine, outside the pipeline's recover, and a panic there
// must neither take the process down nor fall through to a search.
func (h *ChatHandler) routeTripTurn(cc common.ChatContext) (turn common.TripTurn, err error) {
	defer func() {
		if r := recover(); r != nil {
			h.logger.Error("trip turn routing panicked", "recover", r, "stack", string(debug.Stack()))
			turn, err = common.TripTurn{}, errors.New("internal error")
		}
	}()
	return h.service.RouteTripTurn(cc)
}

// sendTripTurn sends the events of a turn answered as an edit, in order.
func (h *ChatHandler) sendTripTurn(ctx context.Context, stream *connect.ServerStream[chatv1.StreamEvent], userID uuid.UUID, events []locitypes.StreamEvent) error {
	for _, ev := range events {
		resp, err := h.mapEventToProto(ctx, ev, userID)
		if err != nil {
			h.logger.Error("Failed to map event", "error", err)
			continue
		}
		if err := stream.Send(resp); err != nil {
			h.logger.Info("Client disconnected during a trip edit turn", "error", err)
			return nil
		}
	}
	return nil
}

// toConnectError converts an error to a Connect error.
func (h *ChatHandler) toConnectError(err error) error {
	switch {
	case errors.Is(err, common.ErrChatNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, common.ErrSessionNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, common.ErrInvalidInput):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, common.ErrUnauthorized):
		return connect.NewError(connect.CodeUnauthenticated, err)
	case errors.Is(err, common.ErrUserNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, common.ErrInvalidUUID):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, common.ErrItineraryNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	default:
		return connect.NewError(connect.CodeInternal, err)
	}
}

// resume answers a resume_token request without generating. handled is false
// when the caller should fall through to a fresh generation instead.
//
// With a run store, the session must have a run owned by the caller before the
// buffer is touched; otherwise anyone holding a session id could follow
// another person's stream. An owned session is always answered here: from the
// buffer, from the stored result once the run has ended, or with a retryable
// resume_lost while it is still running elsewhere (another pod, or before a
// restart) — regenerating would start a second, untracked run of the same turn.
func (h *ChatHandler) resume(
	ctx context.Context,
	stream *connect.ServerStream[chatv1.StreamEvent],
	userID, sessionID uuid.UUID,
	token string,
) (handled bool, err error) {
	key := sessionID.String()
	if h.runs == nil {
		if h.resumeBuf != nil {
			return h.followResume(ctx, stream, userID, sessionID, key, token)
		}
		return false, nil
	}
	if _, owned, fErr := h.runs.FindBySession(ctx, userID, sessionID); fErr != nil || !owned {
		if fErr != nil {
			h.logger.Warn("resume: ownership lookup failed; generating instead", "session_id", sessionID, "error", fErr)
		}
		return false, nil
	}
	if h.resumeBuf != nil {
		if handled, rErr := h.followResume(ctx, stream, userID, sessionID, key, token); handled {
			return true, rErr
		}
	}
	if run, found := h.finishedRun(ctx, userID, sessionID); found {
		return true, h.sendLoadFromSession(stream, run)
	}
	return true, sendResumeLost(stream)
}

// sendResumeLost tells a resuming client its run is still going but cannot be
// followed from here, so it should retry or load the stored result later.
func sendResumeLost(stream *connect.ServerStream[chatv1.StreamEvent]) error {
	return stream.Send(&chatv1.StreamEvent{
		Timestamp: timestamppb.Now(),
		EventId:   uuid.NewString(),
		IsFinal:   true,
		EventType: chatv1.StreamEventType_STREAM_EVENT_TYPE_ERROR,
		Payload: &chatv1.StreamEvent_Error{Error: &chatv1.StreamError{
			UserMessage:  "This search is still running. Try again in a moment.",
			InternalCode: "resume_lost",
			Retryable:    true,
		}},
	})
}

// maxResubscribes bounds how often one resume re-attaches to the buffer after
// its follower was closed without a terminal event (it fell behind, or the
// session was dropped), so a pathological run cannot spin the handler.
const maxResubscribes = 3

// followResume replays a session's buffered events after token and follows the
// run live until a terminal event reaches the client. handled is false when the
// buffer does not know the session, so the caller can try the run store.
//
// A live channel that closes before a COMPLETE or ERROR was sent means the
// follower was cut off, not that the run ended: re-subscribe from the last event
// actually sent. If the session has left the buffer, answer from the run store,
// and if that cannot say the run is over, tell the client to retry.
func (h *ChatHandler) followResume(
	ctx context.Context,
	stream *connect.ServerStream[chatv1.StreamEvent],
	userID, sessionID uuid.UUID,
	bufSessionID, token string,
) (handled bool, err error) {
	backlog, live, cancel, found := h.resumeBuf.Subscribe(bufSessionID, token)
	if !found {
		return false, nil
	}
	defer func() { cancel() }()

	lastSentID := token
	sentTerminal := false
	// send reports false once the client is gone. An event that fails to map
	// counts as not sent, so a lost terminal event still reaches the fallback.
	send := func(ev locitypes.StreamEvent) bool {
		resp, mErr := h.mapEventToProto(ctx, ev, userID)
		if mErr != nil {
			return true
		}
		if stream.Send(resp) != nil {
			return false
		}
		if ev.EventID != "" {
			lastSentID = ev.EventID
		}
		if ev.IsTerminal() {
			sentTerminal = true
		}
		return true
	}

	for attempt := 0; ; attempt++ {
		for _, ev := range backlog {
			if !send(ev) {
				return true, nil
			}
		}
	follow:
		for {
			select {
			case ev, open := <-live:
				if !open {
					break follow
				}
				if !send(ev) {
					return true, nil
				}
			case <-ctx.Done():
				return true, nil
			}
		}
		cancel()
		if sentTerminal {
			h.logger.Info("resumed stream to its end", "session_id", bufSessionID, "resubscribes", attempt)
			return true, nil
		}
		if attempt >= maxResubscribes {
			h.logger.Warn("resume kept losing its follower; giving up", "session_id", bufSessionID, "last_event_id", lastSentID)
			break
		}
		h.logger.Info("resume follower closed before the run ended; resubscribing",
			"session_id", bufSessionID, "last_event_id", lastSentID)
		backlog, live, cancel, found = h.resumeBuf.Subscribe(bufSessionID, lastSentID)
		if !found {
			break
		}
	}

	if run, ok := h.finishedRun(ctx, userID, sessionID); ok {
		return true, h.sendLoadFromSession(stream, run)
	}
	return true, sendResumeLost(stream)
}

// finishedRun looks up the session's latest run and returns it when it has
// ended (done or failed). A lookup error is logged and treated as "unknown".
func (h *ChatHandler) finishedRun(ctx context.Context, userID, sessionID uuid.UUID) (runs.Run, bool) {
	if h.runs == nil || sessionID == uuid.Nil {
		return runs.Run{}, false
	}
	run, found, err := h.runs.FindBySession(ctx, userID, sessionID)
	if err != nil {
		h.logger.Warn("resume: run lookup failed", "session_id", sessionID, "error", err)
		return runs.Run{}, false
	}
	if !found || run.Status == runs.StatusRunning {
		return runs.Run{}, false
	}
	return run, true
}

// sendLoadFromSession ends a resume whose events are gone: the run finished,
// so its result is stored and GetChatSession / GetSessionPOIs can load it.
// Navigation carries the same relative path shape the live complete event does.
func (h *ChatHandler) sendLoadFromSession(stream *connect.ServerStream[chatv1.StreamEvent], run runs.Run) error {
	if run.Status == runs.StatusFailed {
		code := run.ErrorCode
		if code == "" {
			code = "internal" // StreamError.internal_code has min_len 1
		}
		return stream.Send(&chatv1.StreamEvent{
			Timestamp: timestamppb.Now(),
			EventId:   uuid.NewString(),
			IsFinal:   true,
			EventType: chatv1.StreamEventType_STREAM_EVENT_TYPE_ERROR,
			Payload: &chatv1.StreamEvent_Error{Error: &chatv1.StreamError{
				UserMessage:  "This search didn't finish. Try it again.",
				InternalCode: code,
				Retryable:    true,
			}},
		})
	}
	path, routeType, query := runs.ResultPath(run.Domain, run.SessionID, run.CityName, uuid.Nil)
	return stream.Send(&chatv1.StreamEvent{
		Timestamp:  timestamppb.Now(),
		EventId:    uuid.NewString(),
		IsFinal:    true,
		EventType:  chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE,
		Navigation: &chatv1.NavigationData{Url: path, RouteType: routeType, QueryParams: query},
		Payload: &chatv1.StreamEvent_Complete{Complete: &chatv1.CompletePayload{
			SessionId:       run.SessionID.String(),
			LoadFromSession: true,
		}},
	})
}

// mapEventToProto translates an internal StreamEvent onto the typed proto
// StreamEvent (event_type enum + payload oneof). It decodes event.Data through a
// JSON round-trip so both the typed payload structs and legacy map shapes map
// cleanly onto the concrete payload for each event type.
func (h *ChatHandler) mapEventToProto(ctx context.Context, event locitypes.StreamEvent, userID uuid.UUID) (*chatv1.StreamEvent, error) {
	resp := &chatv1.StreamEvent{
		Message:   event.Message,
		Timestamp: timestamppb.New(event.Timestamp),
		EventId:   event.EventID,
		IsFinal:   event.IsFinal,
		EventType: eventTypeToProto(event.Type),
	}

	if event.Navigation != nil {
		resp.Navigation = &chatv1.NavigationData{
			Url:         event.Navigation.URL,
			RouteType:   event.Navigation.RouteType,
			QueryParams: event.Navigation.QueryParams,
		}
	}

	if event.StopIndex != nil {
		idx := int32(*event.StopIndex)
		resp.StopIndex = &idx
	}

	switch event.Type {
	case locitypes.EventTypeRoute:
		var rd locitypes.StreamRouteData
		decodeData(event.Data, &rd)
		resp.Payload = &chatv1.StreamEvent_Route{Route: routeToProto(rd)}

	case locitypes.EventTypeError:
		resp.Payload = &chatv1.StreamEvent_Error{Error: streamErrorFromEvent(event)}

	case locitypes.EventTypeComplete:
		cp := &chatv1.CompletePayload{}
		var cr locitypes.AiCityResponse
		if decodeData(event.Data, &cr) && cr.SessionID != uuid.Nil {
			cp.SessionId = cr.SessionID.String()
			// The completion event usually carries only navigation data
			// ({session_id, trip_id}); an empty Result would make the client
			// treat a zero-valued struct as the final payload and wipe the
			// data it already rendered.
			if aiCityResponseHasContent(&cr) {
				cp.Result = presenter.ToAiCityResponse(&cr)
			}
		}
		resp.Payload = &chatv1.StreamEvent_Complete{Complete: cp}

	case locitypes.EventTypeStart:
		var sd locitypes.StreamStartData
		decodeData(event.Data, &sd)
		resp.Payload = &chatv1.StreamEvent_Start{Start: &chatv1.StartPayload{
			SessionId: sd.SessionID,
			Domain:    runs.DomainToProto(sd.Domain),
			CityName:  util.StrZeroPtr(sd.City),
		}}

	case locitypes.EventTypeItinerary:
		var cr locitypes.AiCityResponse
		if !decodeData(event.Data, &cr) {
			return nil, fmt.Errorf("itinerary event %q: undecodable data", event.EventID)
		}
		cityResponse := presenter.ToAiCityResponse(&cr)
		attributeCityResponse(cityResponse, event, userID)
		preference.AnnotatePOIs(ctx, h.taste, userID, cityResponsePOIs(cityResponse)...)
		resp.Payload = &chatv1.StreamEvent_Itinerary{Itinerary: &chatv1.ItineraryPayload{CityResponse: cityResponse}}

	case locitypes.EventTypeCityData:
		var gcd locitypes.GeneralCityData
		decodeData(event.Data, &gcd)
		resp.Payload = &chatv1.StreamEvent_CityData{CityData: &chatv1.CityDataPayload{
			GeneralCityData: presenter.ToGeneralCityData(gcd),
		}}

	case locitypes.EventTypeHotels:
		pois, gcd, sid := decodeDomainList(event.Data)
		attributePOIs(pois, event, userID)
		preference.AnnotatePOIs(ctx, h.taste, userID, pois)
		resp.Payload = &chatv1.StreamEvent_Hotels{Hotels: &chatv1.HotelsPayload{
			Pois: pois, GeneralCityData: gcd, SessionId: sid,
		}}

	case locitypes.EventTypeRestaurants:
		pois, gcd, sid := decodeDomainList(event.Data)
		attributePOIs(pois, event, userID)
		preference.AnnotatePOIs(ctx, h.taste, userID, pois)
		resp.Payload = &chatv1.StreamEvent_Restaurants{Restaurants: &chatv1.RestaurantsPayload{
			Pois: pois, GeneralCityData: gcd, SessionId: sid,
		}}

	case locitypes.EventTypeAccessibleRoute:
		var rd locitypes.StreamAccessibleRouteData
		if !decodeData(event.Data, &rd) {
			return nil, fmt.Errorf("accessible route event %q: undecodable data", event.EventID)
		}
		resp.Payload = &chatv1.StreamEvent_AccessibleRoute{AccessibleRoute: accessibleRouteToProto(rd)}

	case locitypes.EventTypeGastronomy:
		var gd locitypes.StreamGastronomyData
		if !decodeData(event.Data, &gd) {
			return nil, fmt.Errorf("gastronomy event %q: undecodable data", event.EventID)
		}
		resp.Payload = &chatv1.StreamEvent_Gastronomy{Gastronomy: &chatv1.GastronomyPayload{
			Gastronomy: presenter.ToCityGastronomy(&gd.Gastronomy),
			SessionId:  gd.SessionID,
		}}

	case locitypes.EventTypeHotelComparison:
		var ev hotelcompare.Event
		if !decodeData(event.Data, &ev) || ev.Report == nil {
			return nil, fmt.Errorf("hotel comparison event %q: undecodable data", event.EventID)
		}
		resp.Payload = &chatv1.StreamEvent_HotelComparison{HotelComparison: &chatv1.HotelComparisonPayload{
			Report: hotelcompare.ToProto(ev.Report, ev.StayProposalID),
		}}

	case locitypes.EventTypeActionProposal:
		var p tripaction.Proposal
		if !decodeData(event.Data, &p) {
			return nil, fmt.Errorf("action proposal event %q: undecodable data", event.EventID)
		}
		resp.Payload = &chatv1.StreamEvent_ActionProposal{ActionProposal: &chatv1.ActionProposalPayload{
			Proposal: tripaction.ToProto(&p),
		}}

	case locitypes.EventTypeTripEdit:
		var r tripaction.EditResult
		if !decodeData(event.Data, &r) {
			return nil, fmt.Errorf("trip edit event %q: undecodable data", event.EventID)
		}
		p := tripaction.EditToProto(&r, userID)
		// EditToProto set the trip only for its owner; only then is it
		// hydrated, and the presenter checks the owner again.
		if p.Trip != nil && h.presentTrip != nil {
			p.Trip = h.presentTrip(ctx, userID, r.Trip)
		}
		resp.Payload = &chatv1.StreamEvent_TripEdit{TripEdit: p}

	case locitypes.EventTypeTripPick:
		var picks []trip.TripSummary
		if !decodeData(event.Data, &picks) {
			return nil, fmt.Errorf("trip pick event %q: undecodable data", event.EventID)
		}
		resp.Payload = &chatv1.StreamEvent_TripPick{TripPick: tripaction.PicksToProto(picks)}

	case "activities":
		pois, gcd, sid := decodeDomainList(event.Data)
		attributePOIs(pois, event, userID)
		preference.AnnotatePOIs(ctx, h.taste, userID, pois)
		resp.Payload = &chatv1.StreamEvent_Activities{Activities: &chatv1.ActivitiesPayload{
			Activities: pois, GeneralCityData: gcd, SessionId: sid,
		}}

	case "nearby", locitypes.EventTypeGeneralPOI, locitypes.EventTypePersonalizedPOI:
		pois, gcd, sid := decodeDomainList(event.Data)
		attributePOIs(pois, event, userID)
		preference.AnnotatePOIs(ctx, h.taste, userID, pois)
		resp.Payload = &chatv1.StreamEvent_GeneralPois{GeneralPois: &chatv1.GeneralPoisPayload{
			Pois: pois, GeneralCityData: gcd, SessionId: sid,
		}}

	case "poi_detail_complete":
		var poi locitypes.POIDetailedInfo
		if decodeData(event.Data, &poi) {
			pois := presenter.ToPOIDetailedInfoSlice([]locitypes.POIDetailedInfo{poi})
			attributePOIs(pois, event, userID)
			preference.AnnotatePOIs(ctx, h.taste, userID, pois)
			resp.Payload = &chatv1.StreamEvent_GeneralPois{GeneralPois: &chatv1.GeneralPoisPayload{
				Pois: pois,
			}}
		} else {
			resp.Payload = &chatv1.StreamEvent_Progress{Progress: progressPayload(event)}
		}

	case locitypes.EventTypeChunk, "poi_detail_chunk":
		var cd locitypes.StreamChunkData
		decodeData(event.Data, &cd)
		token := &chatv1.TokenPayload{Text: cd.Text}
		// Three workers stream into one channel; without the part a client
		// cannot tell whose text a chunk is, which is why no client renders
		// tokens today.
		if data, ok := event.Data.(map[string]any); ok {
			if part, ok := data["part"].(string); ok {
				if index, known := tokenPartIndex[part]; known {
					token.Part = proto.Int32(index)
				}
			}
		}
		resp.Payload = &chatv1.StreamEvent_Token{Token: token}

	default:
		// progress + developer/status events (session_validated, intent_classified,
		// domain_detected, prompt_generated, parsing_response, …) collapse to progress.
		resp.Payload = &chatv1.StreamEvent_Progress{Progress: progressPayload(event)}
	}

	if h.issuer != nil {
		traces := recommendationTraces(resp)
		if len(traces) > 0 {
			if err := h.issuer.IssueTraces(ctx, userID, traces); err != nil {
				return nil, fmt.Errorf("issue recommendation attribution: %w", err)
			}
		}
	}
	return resp, nil
}

func recommendationTraces(event *chatv1.StreamEvent) []*recommendationv1.RecommendationTrace {
	if event == nil {
		return nil
	}
	var pois []*poiv1.POIDetailedInfo
	switch {
	case event.GetGeneralPois() != nil:
		pois = event.GetGeneralPois().GetPois()
	case event.GetHotels() != nil:
		pois = event.GetHotels().GetPois()
	case event.GetRestaurants() != nil:
		pois = event.GetRestaurants().GetPois()
	case event.GetActivities() != nil:
		pois = event.GetActivities().GetActivities()
	case event.GetItinerary() != nil:
		response := event.GetItinerary().GetCityResponse()
		if response != nil {
			pois = append(pois, response.GetPointsOfInterest()...)
			if itinerary := response.GetItineraryResponse(); itinerary != nil {
				pois = append(pois, itinerary.GetPointsOfInterest()...)
				pois = append(pois, itinerary.GetRestaurants()...)
				pois = append(pois, itinerary.GetBars()...)
			}
		}
	}
	traces := make([]*recommendationv1.RecommendationTrace, 0, len(pois))
	for _, poi := range pois {
		if poi != nil && poi.GetRecommendationTrace() != nil {
			traces = append(traces, poi.GetRecommendationTrace())
		}
	}
	return traces
}

// cityResponsePOIs lists every place group in a city response, for one
// batched taste scoring call.
func cityResponsePOIs(response *chatv1.AiCityResponse) [][]*poiv1.POIDetailedInfo {
	if response == nil {
		return nil
	}
	groups := [][]*poiv1.POIDetailedInfo{response.GetPointsOfInterest()}
	if itinerary := response.GetItineraryResponse(); itinerary != nil {
		groups = append(groups, itinerary.GetPointsOfInterest(), itinerary.GetRestaurants(), itinerary.GetBars())
	}
	return groups
}

func attributeCityResponse(response *chatv1.AiCityResponse, event locitypes.StreamEvent, userID uuid.UUID) {
	if response == nil {
		return
	}
	attributePOIs(response.GetPointsOfInterest(), event, userID)
	if itinerary := response.GetItineraryResponse(); itinerary != nil {
		attributePOIs(itinerary.GetPointsOfInterest(), event, userID)
		attributePOIs(itinerary.GetRestaurants(), event, userID)
		attributePOIs(itinerary.GetBars(), event, userID)
	}
}

func attributePOIs(pois []*poiv1.POIDetailedInfo, event locitypes.StreamEvent, userID uuid.UUID) {
	if event.EventID == "" {
		return
	}
	variant := preference.ExperimentVariant(userID)
	surface, algorithm := attributionForEvent(event.Type, variant)
	for rank, poi := range pois {
		if poi == nil || poi.GetId() == "" || poi.GetId() == uuid.Nil.String() {
			continue
		}
		poi.RecommendationTrace = &recommendationv1.RecommendationTrace{
			RunId:             event.EventID,
			ItemId:            poi.GetId(),
			Rank:              int32(rank),
			AlgorithmVersion:  algorithm,
			ExperimentVariant: variant,
			Surface:           surface,
			Channel:           recommendationv1.RecommendationChannel_RECOMMENDATION_CHANNEL_WEB,
		}
	}
}

func attributionForEvent(eventType, variant string) (recommendationv1.RecommendationSurface, string) {
	switch eventType {
	case "nearby":
		return recommendationv1.RecommendationSurface_RECOMMENDATION_SURFACE_NEARBY, "nearby-hybrid-v1"
	case locitypes.EventTypeItinerary:
		if variant != "control" {
			return recommendationv1.RecommendationSurface_RECOMMENDATION_SURFACE_TRIP, "itinerary-preference-rerank-v1"
		}
		return recommendationv1.RecommendationSurface_RECOMMENDATION_SURFACE_TRIP, "itinerary-gemini-v1"
	case "poi_detail_complete":
		return recommendationv1.RecommendationSurface_RECOMMENDATION_SURFACE_PLACE, "place-detail-v1"
	default:
		if variant != "control" {
			return recommendationv1.RecommendationSurface_RECOMMENDATION_SURFACE_DISCOVER, "discover-preference-rerank-v1"
		}
		return recommendationv1.RecommendationSurface_RECOMMENDATION_SURFACE_DISCOVER, "discover-gemini-v1"
	}
}

// decodeData re-encodes a stream event's Data (a typed struct or a legacy map)
// into target via JSON. Best-effort: false if Data is nil or does not decode.
// aiCityResponseHasContent reports whether a decoded AiCityResponse carries
// anything beyond identifiers, i.e. whether it is worth sending as a result.
func aiCityResponseHasContent(cr *locitypes.AiCityResponse) bool {
	if cr == nil {
		return false
	}
	return cr.GeneralCityData.City != "" ||
		len(cr.PointsOfInterest) > 0 ||
		len(cr.AIItineraryResponse.PointsOfInterest) > 0 ||
		len(cr.Hotels) > 0 ||
		len(cr.Restaurants) > 0 ||
		len(cr.Activities) > 0
}

func decodeData(data, target any) bool {
	if data == nil {
		return false
	}
	b, err := json.Marshal(data)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, target) == nil
}

// decodeDomainList decodes a StreamDomainListData payload into proto POIs +
// city context, tolerating the legacy map shape.
func decodeDomainList(data any) ([]*poiv1.POIDetailedInfo, *cityv1.GeneralCityData, string) {
	var d locitypes.StreamDomainListData
	decodeData(data, &d)
	return presenter.ToPOIDetailedInfoSlice(d.POIs), presenter.ToGeneralCityData(d.GeneralCityData), d.SessionID
}

func eventTypeToProto(t string) chatv1.StreamEventType {
	switch t {
	case locitypes.EventTypeStart:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_START
	case locitypes.EventTypeChunk, "poi_detail_chunk":
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_TOKEN
	case locitypes.EventTypeCityData:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_CITY_DATA
	case locitypes.EventTypeItinerary:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_ITINERARY
	case locitypes.EventTypeHotels:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_HOTELS
	case locitypes.EventTypeRestaurants:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_RESTAURANTS
	case "activities":
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_ACTIVITIES
	case "nearby", locitypes.EventTypeGeneralPOI, locitypes.EventTypePersonalizedPOI, "poi_detail_complete":
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_GENERAL_POIS
	case locitypes.EventTypeError:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_ERROR
	case locitypes.EventTypeComplete:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE
	case locitypes.EventTypeRoute:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_ROUTE
	case locitypes.EventTypeGastronomy:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_GASTRONOMY
	case locitypes.EventTypeActionProposal:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_ACTION_PROPOSAL
	case locitypes.EventTypeTripEdit:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_EDIT
	case locitypes.EventTypeTripPick:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_PICK
	case locitypes.EventTypeAccessibleRoute:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_ACCESSIBLE_ROUTE
	case locitypes.EventTypeHotelComparison:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_HOTEL_COMPARISON
	default:
		return chatv1.StreamEventType_STREAM_EVENT_TYPE_PROGRESS
	}
}

// progressPayload builds a ProgressPayload whose stage is a short, human verb
// phrase ("searching places") that reads after the assistant's name in the
// chat header: "Loci is searching places". Raw event types and status codes
// never reach the client; see progressStage.
func progressPayload(event locitypes.StreamEvent) *chatv1.ProgressPayload {
	return &chatv1.ProgressPayload{Stage: progressStage(event)}
}

// streamErrorFromEvent maps an error event onto a typed StreamError, classifying
// capacity/quota conditions into retry hints.
// infrastructureErrorMarkers are the fingerprints of an error that was
// written for an operator, not a person: driver and network failures wrapped
// with %w all the way up to the stream. The chat service emits err.Error()
// from many sites; rather than audit each one, everything is scrubbed here,
// the single point every error event passes through. On 2026-09-10 a Postgres
// restart put the production DB user, database name, host and port on
// people's screens as the "user message".
var infrastructureErrorMarkers = []string{
	"sqlstate", "failed to connect", "user=", "database=", "dial tcp",
	"connection refused", "connection reset", "no such host", "i/o timeout",
	"context deadline exceeded", "context canceled", "begin transaction",
	"tls:", "x509", "eof", "broken pipe", "does not exist", "relation ",
}

const infrastructureUserMessage = "Lugarly is restarting a service. Try again in a minute."

// providerErrorMarkers fingerprint an error from the model chain rather than
// from us: a provider's own prose, a model slug, or genai.APIError's
// "Error 404, Message: …" rendering. Which model or provider served a turn is
// never the user's business, least of all on the free tier, and the chat
// service still forwards unclassified chain errors as "<part> worker failed:
// %v", so they are scrubbed here with the infrastructure ones.
var providerErrorMarkers = []string{
	"openrouter", "nvidia", "nemotron", "gemma", "qwen", "gemini", "genai",
	":free", "upstream error", "stream event", "model id", "api key",
	"message:", "error 4", "error 5",
}

const providerUserMessage = "The AI service is temporarily unavailable. Please try again in a moment."

// looksLikeProviderError reports whether a message names or quotes the model
// chain.
func looksLikeProviderError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, m := range providerErrorMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// looksLikeInfrastructureError reports whether a message carries the kind of
// detail a person cannot act on and an attacker can.
func looksLikeInfrastructureError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, m := range infrastructureErrorMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	// host:port — an address of ours is never a user's business.
	if strings.Contains(lower, ":5432") || strings.Contains(lower, ":6379") || strings.Contains(lower, ":8080") {
		return true
	}
	return false
}

func streamErrorFromEvent(event locitypes.StreamEvent) *chatv1.StreamError {
	msg := event.Error
	if msg == "" {
		msg = event.Message
	}
	if msg == "" {
		msg = "An error occurred while processing your request."
	}
	se := &chatv1.StreamError{
		UserMessage:  msg,
		InternalCode: "stream_error",
		Retryable:    false,
	}
	switch {
	case looksLikeInfrastructureError(msg):
		se.UserMessage = infrastructureUserMessage
		se.InternalCode = "internal"
		se.Retryable = true
	case looksLikeProviderError(msg):
		se.UserMessage = providerUserMessage
		se.InternalCode = "provider_unavailable"
		se.Retryable = true
		ra := int32(30000)
		se.RetryAfterMs = &ra
	}
	// Prefer the producer's classification. Text matching stays as a
	// fallback for events emitted without one, but it must not override
	// an explicit code: the prose is user-facing copy and changing a
	// sentence should never change a retry hint.
	switch event.ErrorCode {
	case locitypes.StreamErrorCapacity:
		se.InternalCode = "capacity"
		se.Retryable = true
		ra := int32(5000)
		se.RetryAfterMs = &ra
		return se
	case locitypes.StreamErrorQuotaExceeded:
		se.InternalCode = "quota_exceeded"
		se.Retryable = true
		return se
	case locitypes.StreamErrorProviderUnavailable:
		se.InternalCode = "provider_unavailable"
		se.Retryable = true
		ra := int32(30000)
		se.RetryAfterMs = &ra
		return se
	case locitypes.StreamErrorNoResults:
		se.InternalCode = "no_results"
		se.Retryable = true
		return se
	}

	switch lower := strings.ToLower(msg); {
	case strings.Contains(lower, "high traffic"), strings.Contains(lower, "capacity"):
		se.InternalCode = "capacity"
		se.Retryable = true
		ra := int32(5000)
		se.RetryAfterMs = &ra
	case strings.Contains(lower, "quota"), strings.Contains(lower, "rate limit"):
		se.InternalCode = "quota_exceeded"
		se.Retryable = true
	}
	return se
}

func (h *ChatHandler) ContinueChat(
	ctx context.Context,
	req *connect.Request[chatv1.ContinueChatRequest],
) (*connect.Response[chatv1.ChatResponse], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	sessionID, err := uuid.Parse(req.Msg.GetSessionId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid session ID"))
	}

	resp, err := h.service.ContinueChat(ctx, userID, sessionID, req.Msg.GetMessage(), req.Msg.GetCityName())
	if err != nil {
		return nil, h.toConnectError(err)
	}

	return connect.NewResponse(presenter.ToChatResponse(resp)), nil
}

func (h *ChatHandler) GetChatSession(
	ctx context.Context,
	req *connect.Request[chatv1.GetChatSessionRequest],
) (*connect.Response[chatv1.GetChatSessionResponse], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	sessionID, err := uuid.Parse(req.Msg.GetSessionId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid session ID"))
	}

	session, err := h.service.GetChatSession(ctx, userID, sessionID)
	if err != nil {
		return nil, h.toConnectError(err)
	}

	return connect.NewResponse(&chatv1.GetChatSessionResponse{
		Session: presenter.ToChatSession(session),
	}), nil
}

func (h *ChatHandler) GetChatSessions(
	ctx context.Context,
	req *connect.Request[chatv1.GetChatSessionsRequest],
) (*connect.Response[chatv1.GetChatSessionsResponse], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	page := int(req.Msg.GetPagination().GetPage())
	limit := int(req.Msg.GetPagination().GetPageSize())
	if page <= 0 {
		page = 1
	}
	if limit <= 0 {
		limit = 10
	}

	result, err := h.service.GetUserChatSessions(ctx, userID, page, limit)
	if err != nil {
		return nil, h.toConnectError(err)
	}

	return connect.NewResponse(presenter.ToGetChatSessionsResponse(result)), nil
}

func (h *ChatHandler) GetRecentInteractions(
	ctx context.Context,
	req *connect.Request[chatv1.GetRecentInteractionsRequest],
) (*connect.Response[chatv1.GetRecentInteractionsResponse], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	resp, err := h.service.GetRecentInteractions(ctx, userID, req.Msg.GetPagination())
	if err != nil {
		return nil, h.toConnectError(err)
	}

	return connect.NewResponse(resp), nil
}

func (h *ChatHandler) EndSession(
	ctx context.Context,
	req *connect.Request[chatv1.GetChatSessionRequest],
) (*connect.Response[commonpb.Response], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	sessionID, err := uuid.Parse(req.Msg.GetSessionId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid session ID"))
	}

	if err := h.service.EndSession(ctx, userID, sessionID); err != nil {
		return nil, h.toConnectError(err)
	}

	msg := "session ended"
	return connect.NewResponse(&commonpb.Response{Success: true, Message: &msg}), nil
}

// GetRunStatus reports the caller's runs among session_ids.
func (h *ChatHandler) GetRunStatus(
	ctx context.Context,
	req *connect.Request[chatv1.GetRunStatusRequest],
) (*connect.Response[chatv1.GetRunStatusResponse], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}

	if h.runs == nil {
		return connect.NewResponse(&chatv1.GetRunStatusResponse{}), nil
	}

	ids := make([]uuid.UUID, 0, len(req.Msg.GetSessionIds()))
	for _, s := range req.Msg.GetSessionIds() {
		if id, pErr := uuid.Parse(s); pErr == nil {
			ids = append(ids, id)
		}
	}

	found, err := h.runs.Statuses(ctx, userID, ids)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&chatv1.GetRunStatusResponse{Runs: runs.StatusesToProto(found)}), nil
}

// tokenPartIndex maps a generation part to TokenPayload.part, "the producing
// worker". Fixed so clients can rely on the numbers.
var tokenPartIndex = map[string]int32{
	"city_data":    0,
	"general_pois": 1,
	"itinerary":    2,
	"hotels":       3,
	"restaurants":  4,
	"activities":   5,
	"gastronomy":   6,
}

// streamBudget bounds a whole stream. A multi-city trip runs its cities one
// after another and shares its budget between them (service.multiCityBudget),
// so the stream gets nearly all of the run store's staleness window — past it
// the run is recorded as failed however the stream ends. A single city is
// still bounded to its own three minutes inside the pipeline.
func streamBudget() time.Duration { return runs.StaleAfter - 30*time.Second }

// routeToProto converts a multi-city route to the wire shape.
func routeToProto(rd locitypes.StreamRouteData) *chatv1.RoutePayload {
	out := &chatv1.RoutePayload{
		Outline:         rd.Outline,
		Warnings:        rd.Warnings,
		TotalTravelMins: int32(rd.TotalTravelMins),
	}
	if rd.TripID != "" {
		id := rd.TripID
		out.TripId = &id
	}
	for _, st := range rd.Stops {
		days := make([]int32, len(st.DayNumbers))
		for i, d := range st.DayNumbers {
			days[i] = int32(d)
		}
		out.Stops = append(out.Stops, &chatv1.StopRef{
			Index: int32(st.Index), CityName: st.CityName, CityId: st.CityID, SessionId: st.SessionID, DayNumbers: days,
		})
	}
	for _, l := range rd.Legs {
		out.Legs = append(out.Legs, &tripv1.TripLeg{
			AfterDay: int32(l.AfterDay), FromName: l.FromName, ToName: l.ToName,
			FromLat: l.FromLat, FromLon: l.FromLon, ToLat: l.ToLat, ToLon: l.ToLon,
			DistanceKm: l.DistanceKm, DurationMins: int32(l.DurationMins), Mode: l.Mode,
		})
	}
	for _, d := range rd.Dropped {
		out.Dropped = append(out.Dropped, &chatv1.DroppedStop{CityName: d.CityName, Reason: d.Reason})
	}
	return out
}

// featuresHeader is how a client says what it can render. A client that
// lists "multi-city" gets multi-city trips from free text; one that does not
// — an app already in people's hands — keeps a single-city answer.
const featuresHeader = "Loci-Features"

func multiCityCapable(h http.Header) bool {
	for _, v := range h.Values(featuresHeader) {
		for _, f := range strings.Split(v, ",") {
			if strings.TrimSpace(f) == "multi-city" {
				return true
			}
		}
	}
	return false
}

// accessibleRouteToProto maps one day's walking legs onto the wire, clamped to
// the payload's validation limits.
func accessibleRouteToProto(rd locitypes.StreamAccessibleRouteData) *chatv1.AccessibleRoutePayload {
	out := &chatv1.AccessibleRoutePayload{
		Day:              int32(min(max(rd.Day, 1), 60)),
		TotalWalkMinutes: int32(max(rd.TotalWalkMinutes, 0)),
	}
	for i, w := range rd.Warnings {
		if i == 10 {
			break
		}
		if r := []rune(w); len(r) > 300 {
			w = string(r[:300])
		}
		out.Warnings = append(out.Warnings, w)
	}
	for i, leg := range rd.Legs {
		if i == 50 {
			break
		}
		pl := &chatv1.WalkingLeg{
			FromPoiId:   truncateRunes(leg.FromPOIID, 100),
			ToPoiId:     truncateRunes(leg.ToPOIID, 100),
			DistanceM:   int32(max(leg.DistanceM, 0)),
			DurationMin: int32(max(leg.DurationMin, 0)),
			AscentM:     int32(max(leg.AscentM, 0)),
			Routed:      leg.Routed,
			Notes:       presenter.ToProtoAccessibilityNotes(leg.Notes),
		}
		if leg.SuggestMode == "taxi" || leg.SuggestMode == "transit" {
			mode := leg.SuggestMode
			pl.SuggestMode = &mode
		}
		out.Legs = append(out.Legs, pl)
	}
	return out
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
