package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	assistantv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/assistant"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/pkg/anthropic"
)

// edit_trip is the one tool that changes something without a card, so it is
// the narrowest: it only adds stops, only on a trip the caller owns, and only
// places the caller typed in this very message. Whatever a tool returned or an
// earlier turn said can steer the model, but it cannot put a word in the
// message, so text somebody else wrote never becomes a stop without a confirm.
// Everything else stays a card, through propose_trip_change.

const (
	// maxEditPlaces matches the most stop edits one edit turn takes.
	maxEditPlaces = 8
	// minTypedPlace keeps a word like "to" or "my" from passing as a place.
	minTypedPlace = 3
	// editTripTimeout allows for eight lookups and a write.
	editTripTimeout = 10 * time.Second
)

// editTripPrompt follows systemPrompt only on an ask that lists edit_trip, so
// every other ask's system prompt stays today's, byte for byte.
const editTripPrompt = `

One exception to the above: edit_trip adds places the user typed in this message directly to a trip they own. Those changes are already made: once it says what was added, say plainly that it is done, with no card to tap. Everything else, including any place edit_trip could not add, still goes through propose_trip_change.`

// TripEditor is the trip action service's Edit: the same vetting, metering
// and rules on who may change what as an edit from chat.
type TripEditor interface {
	Edit(ctx context.Context, req tripaction.EditRequest) (*tripaction.EditResult, error)
}

// TripPresenter is a trip as the trip API returns it to its owner: stops
// hydrated with their places, checks and pictures (trip.Handler.PresentTrip).
// Nil when viewer is not the trip's owner.
type TripPresenter func(ctx context.Context, viewer uuid.UUID, t *trip.Trip) *tripv1.TripDraft

// askKey carries the ask's own text and capabilities to its tools, set once in
// Ask, so a tool never takes either from the model.
type askKey struct{}

type askInput struct {
	// text is what the caller sent this turn: not the history, not the
	// context block, not a tool result.
	text string
	// tripEdit: the client renders trip_edited.
	tripEdit bool
	// zone is the device's IANA zone (AskAssistantRequest.context.timezone),
	// "" when none. Never stored or logged.
	zone string
	// fixed is set once a fix_day call reaches the fixer, so the model cannot
	// fix the day twice in one message. Shared by every copy of the input.
	fixed *atomic.Bool
}

func withAsk(ctx context.Context, req *assistantv1.AskAssistantRequest) (context.Context, askInput) {
	in := askInput{
		text:     req.GetText(),
		tripEdit: slices.Contains(req.GetCapabilities(), assistantv1.AssistantCapability_ASSISTANT_CAPABILITY_TRIP_EDIT),
		zone:     req.GetContext().GetTimezone(),
		fixed:    new(atomic.Bool),
	}
	return context.WithValue(ctx, askKey{}, in), in
}

func askFrom(ctx context.Context) (askInput, bool) {
	in, ok := ctx.Value(askKey{}).(askInput)
	return in, ok
}

// typedPlace reports whether place is something the user typed this turn:
// after FoldName, at least 3 runes, and present in userText as whole words.
func typedPlace(userText, place string) bool {
	p := tripaction.FoldName(place)
	if utf8.RuneCountInString(p) < minTypedPlace {
		return false
	}
	return strings.Contains(" "+tripaction.FoldName(userText)+" ", " "+p+" ")
}

// editTools builds edit_trip, when it is switched on. Service.loop lists it
// only for a client that renders trip_edited.
func editTools(src Sources) []tool {
	if !src.TripEditEnabled || src.Edits == nil || src.Members == nil {
		return nil
	}
	return []tool{{
		def: anthropic.ToolDef{
			Name: "edit_trip",
			Description: "Add places to a trip the user owns, straight away and without a card. Only for places they named " +
				"themselves in this message, each as they typed it. Anything else goes through propose_trip_change: " +
				"a place they did not type, any other change, or a trip they do not own. This one does change the trip, " +
				"so when it says what was added, say that plainly.",
			Properties: map[string]any{
				"trip_id": objectProp("string", "The trip id."),
				"places": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "1 to 8 places to add, each in the user's own words from this message.",
				},
			},
			Required: []string{"trip_id", "places"},
		},
		status:   "Adding that to your trip",
		offers:   true,
		tripEdit: true,
		timeout:  editTripTimeout,
		run:      src.editTrip,
	}}
}

func (s Sources) editTrip(ctx context.Context, userID uuid.UUID, input json.RawMessage) (any, error) {
	ask, ok := askFrom(ctx)
	if !ok || !ask.tripEdit {
		return nil, modelError("no such tool")
	}
	in, err := parseInput[struct {
		TripID string   `json:"trip_id"`
		Places []string `json:"places"`
	}](input)
	if err != nil {
		return nil, err
	}
	tripID, err := parseID(in.TripID)
	if err != nil {
		return nil, err
	}
	if len(in.Places) == 0 || len(in.Places) > maxEditPlaces {
		return nil, modelError(fmt.Sprintf("give 1 to %d places", maxEditPlaces))
	}
	places, untyped := typedPlaces(ask.text, in.Places)
	if len(untyped) > 0 {
		return nil, modelError(fmt.Sprintf(
			"nothing was added: the user did not type %s in this message. Use propose_trip_change for it instead.",
			strings.Join(untyped, ", ")))
	}
	t, _, err := s.readableTrip(ctx, userID, tripID)
	if err != nil {
		return nil, err
	}
	if t.UserID != userID {
		return nil, modelError("nothing was added: only the trip's owner can have places added straight away. Use propose_trip_change to suggest them instead.")
	}

	actions := make([]tripaction.Action, len(places))
	for i, p := range places {
		actions[i] = tripaction.Action{Kind: tripaction.KindAddStop, PlaceQuery: p, Named: true}
	}
	res, err := s.Edits.Edit(ctx, tripaction.EditRequest{
		UserID: userID, TripID: tripID,
		// No session: an edit from here belongs to no chat, as a card does.
		SessionID: uuid.Nil,
		Message:   ask.text,
		// The ask has no request id to dedupe a re-send by. A place a re-sent
		// ask adds again comes back skipped, as already on the trip.
		EditMode: true, AutoApply: true, Actions: actions,
		// Typed is not enough: the stored place must be exactly the name
		// asked for, so "Lisbon" never writes "Lisbon Story Centre".
		StrictNames: true,
	})
	var limit *tripaction.LimitError
	if errors.As(err, &limit) {
		return nil, modelError(limit.Error())
	}
	if err != nil {
		return nil, err
	}
	// Only what a trip_edit in chat would show counts as an answer.
	if res == nil || (res.AppliedVersion == res.PriorVersion && len(res.Skipped) == 0 && len(res.Unresolved) == 0) {
		return nil, modelError("nothing was added: those places could not be added here. Use propose_trip_change for them instead.")
	}

	// Unresolved places go to cards; trip_edited shows only what was written
	// or found already there. The unit is spent either way, as in chat.
	if res.AppliedVersion == res.PriorVersion && len(res.Skipped) == 0 {
		return offer{reply: editReply(res)}, nil
	}
	payload := tripaction.EditToProto(res, userID)
	// EditToProto set the trip only for its owner; only then is it
	// hydrated, and the presenter checks the owner again.
	if payload.Trip != nil && s.PresentTrip != nil {
		payload.Trip = s.PresentTrip(ctx, userID, res.Trip)
	}
	return offer{
		reply: editReply(res),
		event: &assistantv1.AssistantEvent{Event: &assistantv1.AssistantEvent_TripEdited{TripEdited: payload}},
	}, nil
}

// typedPlaces is places trimmed, each asked for once by its folded name, and
// those the user did not type.
func typedPlaces(userText string, raw []string) (places, untyped []string) {
	seen := make(map[string]bool, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if !typedPlace(userText, p) {
			untyped = append(untyped, fmt.Sprintf("%q", p))
			continue
		}
		if key := tripaction.FoldName(p); !seen[key] {
			seen[key] = true
			places = append(places, p)
		}
	}
	return places, untyped
}

// editReply tells the model what the edit did, by the names the trip has.
func editReply(res *tripaction.EditResult) string {
	var b strings.Builder
	var added []string
	for _, id := range res.AddedStopIDs {
		if res.Trip == nil {
			break
		}
		if stop, _ := trip.FindStop(res.Trip, id); stop != nil {
			added = append(added, fmt.Sprintf("%q", stop.Name))
		}
	}
	switch {
	case len(added) > 0:
		fmt.Fprintf(&b, "Done, the trip is changed: added %s.", strings.Join(added, ", "))
	case res.AppliedVersion != res.PriorVersion:
		fmt.Fprintf(&b, "Done, the trip is changed: %s", res.Summary)
	default:
		b.WriteString("Nothing was added.")
	}
	if len(res.Skipped) > 0 {
		quoted := make([]string, len(res.Skipped))
		for i, name := range res.Skipped {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		fmt.Fprintf(&b, " Already on the trip, so not added again: %s.", strings.Join(quoted, ", "))
	}
	if len(res.Unresolved) > 0 {
		quoted := make([]string, len(res.Unresolved))
		for i, u := range res.Unresolved {
			quoted[i] = fmt.Sprintf("%q", u.Query)
		}
		fmt.Fprintf(&b, " Not found among Lugarly's places by exactly that name, so not added: %s.", strings.Join(quoted, ", "))
		fmt.Fprintf(&b, " Offer %s with propose_trip_change instead, one add_stop card a place.", strings.Join(quoted, ", "))
	}
	if res.AppliedVersion != res.PriorVersion {
		b.WriteString(" Say in one short sentence what was added: that is already done, with no card to confirm.")
	} else if len(res.Skipped) > 0 {
		b.WriteString(" Say so in one short sentence.")
	}
	return b.String()
}
