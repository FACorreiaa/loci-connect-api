package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/genai"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// TripEditor turns a message about a trip into changes to it
// (*tripaction.Service), charging one edit unit for a turn that asks for any.
type TripEditor interface {
	Edit(ctx context.Context, req tripaction.EditRequest) (*tripaction.EditResult, error)
}

// SetTripEditor lets RouteTripTurn answer a trip-bound turn as an edit. Nil
// (the default) answers every turn as a search.
func (l *ServiceImpl) SetTripEditor(e TripEditor) { l.tripEditor = e }

// TripEditConfig is the flags for routed turns, all off by default.
// Routing (TRIP_EDIT_ROUTING_ENABLED) routes the turns of clients that render
// trip_edit and trip_pick; AutoApply (TRIP_EDIT_AUTO_APPLY_ENABLED) lets such
// a turn write the owner's stop edits; SessionFollowUps
// (SESSION_FOLLOWUP_EDITS_ENABLED) lets a turn with no trip named edit the
// session's own trip.
type TripEditConfig struct{ Routing, AutoApply, SessionFollowUps bool }

// SetTripEdit sets the routed-turn flags.
func (l *ServiceImpl) SetTripEdit(cfg TripEditConfig) { l.tripEdit = cfg }

// TripRouter decides, without a model, which trip a message edits, if any
// (*tripaction.Service).
type TripRouter interface {
	Route(ctx context.Context, in tripaction.RouteInput) (tripaction.Route, error)
}

// SetTripRouter attaches the router routed turns use. Nil keeps every turn
// on the card branch.
func (l *ServiceImpl) SetTripRouter(r TripRouter) { l.tripRouter = r }

// TripFixer answers a typed or dictated "Fix my day" (*tripaction.Service).
type TripFixer interface {
	FixTurn(ctx context.Context, req trip.DayFixRequest) (*tripaction.EditResult, error)
}

// SetTripFixer lets a routed turn the router calls a fix (RouteFix) be
// answered as one. Nil (the default) answers such a turn as a search.
func (l *ServiceImpl) SetTripFixer(f TripFixer) { l.tripFixer = f }

// ActionLLM is the extraction call trip actions make: this service's model
// chain, behind the same LLM slots every generation takes.
func (l *ServiceImpl) ActionLLM() tripaction.Generator { return actionLLM{l} }

type actionLLM struct{ l *ServiceImpl }

func (a actionLLM) GenerateText(ctx context.Context, prompt string) (string, error) {
	release, err := a.l.acquireLLMSlot(ctx)
	if err != nil {
		return "", fmt.Errorf("LLM capacity exceeded: %w", err)
	}
	defer release()
	return a.l.aiClient.GenerateText(ctx, prompt, &genai.GenerateContentConfig{Temperature: genai.Ptr[float32](0.1)})
}

// proposeTimeout bounds the edit on a turn that came with a trip_id: a
// hanging free model must not hold the traveller's answer. Past it a card
// turn (not routed) is answered as a search, and a routed turn as an edit
// that changed nothing, with "Search instead" (routedTurn). A var so tests
// can shorten it.
var proposeTimeout = 20 * time.Second

// routeTimeout bounds extraction on a routed turn with no trip_id: the
// traveller did not open a trip, so a search may still be what they get.
var routeTimeout = 8 * time.Second

// inFlightMessage is shown to the client verbatim, hence a capitalized
// sentence rather than a Go error string.
const inFlightMessage = "Still working on your last message. Try again in a moment."

// editFailedMessage answers a routed turn whose edit failed. The client offers
// "Search instead", which re-sends with intent = SEARCH.
const editFailedMessage = "I couldn't work that change out. Nothing was changed."

// pickMessage asks which trip a routed turn means.
const pickMessage = "Which trip do you mean?"

// RouteTripTurn decides, before anything is charged, whether a turn is
// answered as an edit. Handled means it was, and Events are for the handler
// to send, ending with completion. Otherwise the turn is a search.
//
// A client that renders trip_edit and trip_pick, with routing on, has its
// turn routed (routedTurn). Every other bound turn takes the card branch:
// one action_proposal event per card, never in edit mode.
//
// Edit owns the edit unit (spent and refunded there), so the only errors that
// come back are a cap refusal (*tripaction.LimitError), a service built
// without a meter (tripaction.ErrNoMeter), and a re-send whose first attempt
// is still in flight (connect.CodeAborted). On the card branch any other
// trouble answers the turn as usual: extraction trouble never costs the
// traveller their answer.
func (l *ServiceImpl) RouteTripTurn(cc common.ChatContext) (common.TripTurn, error) {
	// A resume was routed the first time (its cards stand), "Search instead"
	// is never an edit, and hotel links are a comparison wherever they are.
	if l.tripEditor == nil || cc.ResumeToken != "" || cc.SearchOnly || l.isHotelComparison(cc) {
		return common.TripTurn{}, nil
	}
	if l.tripEdit.Routing && cc.TripEditCapable && l.tripRouter != nil {
		return l.routedTurn(cc)
	}
	if cc.TripID == uuid.Nil {
		return common.TripTurn{}, nil
	}
	ctx, cancel := context.WithTimeout(cc.Ctx, proposeTimeout)
	defer cancel()
	res, err := l.tripEditor.Edit(ctx, tripaction.EditRequest{
		UserID: cc.UserID, TripID: cc.TripID, SessionID: cc.RequestedSessionID,
		Message: cc.Message, RequestID: cc.RequestID,
	})
	switch {
	case refusal(err):
		return common.TripTurn{}, err
	case err != nil:
		l.logger.WarnContext(cc.Ctx, "trip edit failed; answering instead", slog.Any("error", err))
		return common.TripTurn{}, nil
	case res.Empty():
		return common.TripTurn{}, nil
	case res.InFlight:
		return common.TripTurn{}, inFlight()
	}
	return editTurn(res, false), nil
}

// routedTurn is a turn from a client that renders trip_edit and trip_pick.
// The router picks the trip (or asks which, or leaves it a search), and an
// edit runs in edit mode. Once an edit is under way the turn stays an edit:
// a failure or a timeout is answered as an edit that changed nothing, never
// as a search, and the client offers "Search instead". A turn that asks for
// no change, or is about another city, is a search.
func (l *ServiceImpl) routedTurn(cc common.ChatContext) (common.TripTurn, error) {
	route, err := l.tripRouter.Route(cc.Ctx, tripaction.RouteInput{
		UserID: cc.UserID, TripID: cc.TripID, SessionID: cc.RequestedSessionID,
		Message: cc.Message, SessionFollowUps: l.tripEdit.SessionFollowUps,
	})
	if err != nil {
		// Routing reads only the database and has spent nothing yet.
		l.logger.WarnContext(cc.Ctx, "trip routing failed; answering as a search", slog.Any("error", err))
		return common.TripTurn{}, nil
	}
	switch route.Kind {
	case tripaction.RoutePick:
		// Free: the re-send with the chosen trip_id is the edit.
		return common.TripTurn{Handled: true, Events: []locitypes.StreamEvent{
			stampEvent(locitypes.StreamEvent{Type: locitypes.EventTypeTripPick, Message: pickMessage, Data: route.Candidates}),
			completeEvent(),
		}}, nil
	case tripaction.RouteFix:
		if l.tripFixer == nil {
			return common.TripTurn{}, nil
		}
		return l.fixTurn(cc, route)
	case tripaction.RouteEdit:
	default:
		return common.TripTurn{}, nil
	}

	lat, lon := position(cc)
	timeout := routeTimeout
	if cc.TripID != uuid.Nil {
		timeout = proposeTimeout
	}
	ctx, cancel := context.WithTimeout(cc.Ctx, timeout)
	defer cancel()
	res, err := l.tripEditor.Edit(ctx, tripaction.EditRequest{
		UserID: cc.UserID, TripID: route.TripID, SessionID: cc.RequestedSessionID,
		Message: cc.Message, RequestID: cc.RequestID,
		// AutoApply only ever comes with EditMode.
		EditMode: true, AutoApply: l.tripEdit.AutoApply,
		// For a fix the extractor finds; never stored or logged.
		Lat: lat, Lon: lon,
	})
	switch {
	case refusal(err):
		return common.TripTurn{}, err
	case err != nil:
		// Edit refunded and released: the turn costs nothing.
		l.logger.WarnContext(cc.Ctx, "routed trip edit failed; answering as an unchanged edit",
			slog.String("trip_id", route.TripID.String()), slog.Any("error", err))
		return common.TripTurn{Handled: true, Events: []locitypes.StreamEvent{
			stampEvent(locitypes.StreamEvent{
				Type: locitypes.EventTypeTripEdit, Message: editFailedMessage,
				Data: &tripaction.EditResult{TripID: route.TripID},
			}),
			completeEvent(),
		}}, nil
	case res.Empty():
		turn := common.TripTurn{}
		if route.FromSession {
			turn.SessionTripID = route.TripID
		}
		return turn, nil
	case res.InFlight:
		return common.TripTurn{}, inFlight()
	}
	return editTurn(res, true), nil
}

// fixTurn answers a turn the router called a fix on route.TripID. It is
// always handled: one trip_edit (the fix's summary, "nothing to do"
// included), then its cards if any, then completion. A cap refusal or a
// missing meter is the error, a re-send still in flight is aborted, and any
// other failure is the unchanged-edit reply.
func (l *ServiceImpl) fixTurn(cc common.ChatContext, route tripaction.Route) (common.TripTurn, error) {
	ctx, cancel := context.WithTimeout(cc.Ctx, proposeTimeout)
	defer cancel()
	lat, lon := position(cc)
	// ChatRequest carries no time zone: the fix uses the city's, and with
	// none known says it cannot tell the local time (R-F2).
	res, err := l.tripFixer.FixTurn(ctx, trip.DayFixRequest{
		UserID: cc.UserID, TripID: route.TripID, Reason: route.Reason,
		Message: cc.Message, RequestID: cc.RequestID, Lat: lat, Lon: lon,
	})
	switch {
	case refusal(err):
		return common.TripTurn{}, err
	case connect.CodeOf(err) == connect.CodeAborted:
		return common.TripTurn{}, inFlight()
	case err != nil || res == nil:
		l.logger.WarnContext(cc.Ctx, "routed trip fix failed; answering as an unchanged edit",
			slog.String("trip_id", route.TripID.String()), slog.Any("error", err))
		return common.TripTurn{Handled: true, Events: []locitypes.StreamEvent{
			stampEvent(locitypes.StreamEvent{
				Type: locitypes.EventTypeTripEdit, Message: editFailedMessage,
				Data: &tripaction.EditResult{TripID: route.TripID},
			}),
			completeEvent(),
		}}, nil
	}
	return editTurn(res, true), nil
}

// position is the turn's position as a fix takes it; nil without one.
func position(cc common.ChatContext) (lat, lon *float64) {
	loc := cc.UserLocation
	if loc == nil || (loc.UserLat == 0 && loc.UserLon == 0) {
		return nil, nil
	}
	la, lo := loc.UserLat, loc.UserLon
	return &la, &lo
}

// refusal is an error the handler answers itself: a cap, or no meter.
func refusal(err error) bool {
	var limit *tripaction.LimitError
	return errors.As(err, &limit) || errors.Is(err, tripaction.ErrNoMeter)
}

// inFlight answers a re-send whose first attempt is still running (or was
// abandoned, which the edit log heals after two minutes): never a blank
// turn, never a search.
func inFlight() error {
	return connect.NewError(connect.CodeAborted, fmt.Errorf("%s", inFlightMessage))
}

// editTurn is the events of an answered edit: with withEdit, a trip_edit when
// anything was written, skipped or unresolved, or the turn was a fix (always
// answered, "nothing to do" included); then one action_proposal per
// card; then completion. Only fields a replay restores decide, so a re-send
// gets the same events as the first reply.
func editTurn(res *tripaction.EditResult, withEdit bool) common.TripTurn {
	turn := common.TripTurn{Handled: true}
	if withEdit && (res.Fix || res.AppliedVersion != res.PriorVersion || len(res.Skipped) > 0 || len(res.Unresolved) > 0) {
		turn.Events = append(turn.Events, stampEvent(locitypes.StreamEvent{
			Type: locitypes.EventTypeTripEdit, Message: res.Summary, Data: res,
		}))
	}
	for _, p := range res.Proposals {
		turn.Events = append(turn.Events, stampEvent(locitypes.StreamEvent{
			Type: locitypes.EventTypeActionProposal, Message: p.Summary, Data: p,
		}))
	}
	turn.Events = append(turn.Events, completeEvent())
	return turn
}

func completeEvent() locitypes.StreamEvent {
	return stampEvent(locitypes.StreamEvent{Type: locitypes.EventTypeComplete, Data: "Turn completed.", IsFinal: true})
}

// stampEvent gives an event the id and time sendEvent would: these go out
// from the handler, not through the event channel.
func stampEvent(ev locitypes.StreamEvent) locitypes.StreamEvent {
	ev.EventID, ev.Timestamp = uuid.NewString(), time.Now()
	return ev
}

// GenerateDays plans days for city without saving a trip, for a confirmed
// "re-plan as N days". It runs the same per-city generation a multi-city stop
// does (runStop): city preset, trip length preset, no trip save.
func (l *ServiceImpl) GenerateDays(ctx context.Context, userID, parentSessionID uuid.UUID, cityName string, days int) ([]trip.TripDay, error) {
	ch := make(chan locitypes.StreamEvent, 100)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for range ch { //nolint:revive // nobody watches a re-plan's stream
		}
	}()
	cc := common.ChatContext{
		Ctx: ctx, UserID: userID, CityName: cityName,
		Message: fmt.Sprintf("Plan a %d-day itinerary in %s", days, cityName),
		EventCh: ch, StopRun: true, PresetTripDays: days, SuppressTripSave: true,
		// Hidden under the trip's thread, as multi-city stops are, so a
		// re-plan never shows up as a search of its own.
		ParentSessionID: parentSessionID,
	}
	data, err := l.runCity(cc)
	close(ch)
	<-drained
	if err != nil {
		return nil, err
	}
	cc.TripDays = days
	tr := buildTripFromCityResponse(&cc, data, "")
	if tr == nil || len(tr.Days) == 0 {
		return nil, errors.New("the re-plan produced no days")
	}
	return tr.Days, nil
}
