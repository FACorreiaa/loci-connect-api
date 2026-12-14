package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	assistantv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/assistant"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/pkg/anthropic"
)

// fix_day is edit_trip's sibling: it changes today without a card, so it is as
// narrow. The user must have asked for that very fix in this message
// (tripaction.FixPhrase); whatever a tool result or an earlier turn said can
// steer the model, but it cannot put a phrase in the message.

// fixDayTimeout allows for a weather call, the plan and a write.
const fixDayTimeout = 10 * time.Second

// TripFixer is the trip action service's FixTurn: an owner gets the fix, a
// co-planner a card for the owner.
type TripFixer interface {
	FixTurn(ctx context.Context, req trip.DayFixRequest) (*tripaction.EditResult, error)
}

// fixDayReasons are the tool's reasons, as the fix's.
var fixDayReasons = map[string]trip.FixReason{
	"running_late": trip.FixRunningLate,
	"raining":      trip.FixRaining,
	"closed":       trip.FixClosed,
	"cut_one":      trip.FixCutOne,
}

// fixTools builds fix_day, when it is switched on. Like edit_trip it is listed
// only for a client that renders trip_edited.
func fixTools(src Sources) []tool {
	if !src.FixDayEnabled || !src.TripEditEnabled || src.Fixes == nil || src.Members == nil {
		return nil
	}
	return []tool{{
		def: anthropic.ToolDef{
			Name: "fix_day",
			Description: "Fix today on a trip, straight away and without a card, when the user asked for it in this message: " +
				"they are running late, it is raining, a stop is closed, or they want to cut one stop. " +
				"It only works on today, and only when the user's own words say so. Anything else goes through " +
				"propose_trip_change. This one does change the trip, so when it says what changed, say that plainly.",
			Properties: map[string]any{
				"trip_id": objectProp("string", "The trip id."),
				"reason": map[string]any{
					"type":        "string",
					"enum":        []string{"running_late", "raining", "closed", "cut_one"},
					"description": "Why today needs fixing, as the user said in this message.",
				},
			},
			Required: []string{"trip_id", "reason"},
		},
		status:   "Fixing your day",
		offers:   true,
		tripEdit: true,
		timeout:  fixDayTimeout,
		run:      src.fixDay,
	}}
}

func (s Sources) fixDay(ctx context.Context, userID uuid.UUID, input json.RawMessage) (any, error) {
	ask, ok := askFrom(ctx)
	if !ok || !ask.tripEdit {
		return nil, modelError("no such tool")
	}
	in, err := parseInput[struct {
		TripID string `json:"trip_id"`
		Reason string `json:"reason"`
	}](input)
	if err != nil {
		return nil, err
	}
	tripID, err := parseID(in.TripID)
	if err != nil {
		return nil, err
	}
	reason, ok := fixDayReasons[in.Reason]
	if !ok {
		return nil, modelError("reason must be running_late, raining, closed or cut_one")
	}
	said, hit := tripaction.FixPhrase(ask.text)
	if !hit || said != reason {
		return nil, modelError("nothing was changed: the user did not ask for that fix in this message.")
	}
	if _, _, err := s.readableTrip(ctx, userID, tripID); err != nil {
		return nil, err
	}

	// One fix per message: a second call would be a second FixTurn, and two
	// stops skipped for one request. Only a call that reaches the fixer counts.
	if ask.fixed != nil && !ask.fixed.CompareAndSwap(false, true) {
		return nil, modelError("the day was already fixed in this message.")
	}

	// No position or day: the service reads today in the city's own zone,
	// else the ask's (ClientContext.timezone), and the model never chooses
	// the day. No RequestID either: AskAssistantRequest carries no request or
	// turn id to replay on.
	res, err := s.Fixes.FixTurn(ctx, trip.DayFixRequest{
		UserID: userID, TripID: tripID, Reason: reason, Message: ask.text, Timezone: ask.zone,
	})
	var limit *tripaction.LimitError
	if errors.As(err, &limit) {
		return nil, modelError(limit.Error())
	}
	if errors.Is(err, trip.ErrNotFound) {
		return nil, modelError("no trip with that id")
	}
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, modelError("nothing was changed: the fix could not be made here.")
	}

	wrote := res.AppliedVersion != res.PriorVersion
	prefix := "Nothing was changed: "
	if wrote {
		prefix = "Done, the trip is changed: "
	}
	out := offer{reply: prefix + res.Summary}
	if !wrote && !res.AwaitsOwner {
		return out, nil
	}
	payload := tripaction.EditToProto(res, userID)
	if payload.Trip != nil && s.PresentTrip != nil {
		payload.Trip = s.PresentTrip(ctx, userID, res.Trip)
	}
	out.event = &assistantv1.AssistantEvent{Event: &assistantv1.AssistantEvent_TripEdited{TripEdited: payload}}
	return out, nil
}
