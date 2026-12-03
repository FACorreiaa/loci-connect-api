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

// proposeTimeout bounds extraction: a hanging free model must not hold the
// traveller's answer. Past it the turn is answered as usual. A var so tests
// can shorten it.
var proposeTimeout = 20 * time.Second

// inFlightMessage is shown to the client verbatim, hence a capitalized
// sentence rather than a Go error string.
const inFlightMessage = "Still working on your last message. Try again in a moment."

// RouteTripTurn decides, before anything is charged, whether a turn is
// answered as an edit of its bound trip. Handled means it was: one
// action_proposal event per card, then completion, for the handler to send.
// Otherwise the turn is a search.
//
// Edit owns the edit unit (spent and refunded there), so the only errors that
// come back are a cap refusal (*tripaction.LimitError), a service built
// without a meter (tripaction.ErrNoMeter), and a re-send whose first attempt
// is still in flight (connect.CodeAborted). Any other trouble answers the turn
// as usual: extraction trouble never costs the traveller their answer.
func (l *ServiceImpl) RouteTripTurn(cc common.ChatContext) (common.TripTurn, error) {
	// A resume was routed the first time (its cards stand), "Search instead"
	// is never an edit, and hotel links are a comparison wherever they are.
	if l.tripEditor == nil || cc.ResumeToken != "" || cc.SearchOnly || l.isHotelComparison(cc) || cc.TripID == uuid.Nil {
		return common.TripTurn{}, nil
	}
	ctx, cancel := context.WithTimeout(cc.Ctx, proposeTimeout)
	defer cancel()
	res, err := l.tripEditor.Edit(ctx, tripaction.EditRequest{
		UserID: cc.UserID, TripID: cc.TripID, SessionID: cc.RequestedSessionID,
		Message: cc.Message, RequestID: cc.RequestID,
	})
	var limit *tripaction.LimitError
	switch {
	case errors.As(err, &limit), errors.Is(err, tripaction.ErrNoMeter):
		return common.TripTurn{}, err
	case err != nil:
		l.logger.WarnContext(cc.Ctx, "trip edit failed; answering instead", slog.Any("error", err))
		return common.TripTurn{}, nil
	case res.Empty():
		return common.TripTurn{}, nil
	case res.InFlight:
		// The first attempt is still running (or was abandoned, which the
		// edit log heals after two minutes): never a blank turn, never a search.
		return common.TripTurn{}, connect.NewError(connect.CodeAborted, fmt.Errorf("%s", inFlightMessage))
	}
	turn := common.TripTurn{Handled: true}
	for _, p := range res.Proposals {
		turn.Events = append(turn.Events, stampEvent(locitypes.StreamEvent{
			Type: locitypes.EventTypeActionProposal, Message: p.Summary, Data: p,
		}))
	}
	turn.Events = append(turn.Events, stampEvent(locitypes.StreamEvent{
		Type: locitypes.EventTypeComplete, Data: "Turn completed.", IsFinal: true,
	}))
	return turn, nil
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
