package handler

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

func TestMapEventToProto_ActionProposal(t *testing.T) {
	p := tripaction.Proposal{
		ID: uuid.New(), TripID: uuid.New(), Summary: "Set dates",
		Action:    tripaction.Action{Kind: tripaction.KindSetDates, StartDate: "2026-11-12", EndDate: "2026-11-17"},
		ExpiresAt: time.Now(),
	}
	resp, err := (&ChatHandler{}).mapEventToProto(context.Background(),
		locitypes.StreamEvent{Type: locitypes.EventTypeActionProposal, EventID: "e1", Data: p}, uuid.New())
	require.NoError(t, err)
	require.Equal(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_ACTION_PROPOSAL, resp.GetEventType())
	got := resp.GetActionProposal().GetProposal()
	require.Equal(t, p.ID.String(), got.GetId())
	require.Equal(t, "2026-11-12", got.GetAction().GetSetDates().GetStartDate())
}

type fakeTripActions struct {
	err   error
	owner uuid.UUID // uuid.Nil: the caller owns the trip
	zone  *string   // when set, records the zone Apply was given
}

func (f fakeTripActions) ApplyInZone(_ context.Context, userID, _ uuid.UUID, _ *int, _ int64, zone string) (*trip.Trip, *locitypes.ConversationMessage, error) {
	if f.zone != nil {
		*f.zone = zone
	}
	if f.err != nil {
		return nil, nil, f.err
	}
	owner := f.owner
	if owner == uuid.Nil {
		owner = userID
	}
	return &trip.Trip{ID: uuid.New(), UserID: owner, Title: "Lisbon", Version: 4}, &locitypes.ConversationMessage{Content: "Dates set"}, nil
}

func (f fakeTripActions) Dismiss(context.Context, uuid.UUID, uuid.UUID) error { return f.err }

func signedIn() context.Context {
	return context.WithValue(context.Background(), interceptors.UserIDKey, uuid.NewString())
}

func TestApplyTripAction(t *testing.T) {
	h := (&ChatHandler{}).WithTripActions(fakeTripActions{})
	res, err := h.ApplyTripAction(signedIn(), connect.NewRequest(&chatv1.ApplyTripActionRequest{ProposalId: uuid.NewString(), BaseVersion: 3}))
	require.NoError(t, err)
	require.EqualValues(t, 4, res.Msg.GetTrip().GetVersion())
	require.Equal(t, "Dates set", res.Msg.GetConfirmation().GetContent())

	// A co-planner who applied does not get the owner's view of the trip.
	h = (&ChatHandler{}).WithTripActions(fakeTripActions{owner: uuid.New()})
	res, err = h.ApplyTripAction(signedIn(), connect.NewRequest(&chatv1.ApplyTripActionRequest{ProposalId: uuid.NewString(), BaseVersion: 3}))
	require.NoError(t, err)
	require.Nil(t, res.Msg.GetTrip())
	require.Equal(t, "Dates set", res.Msg.GetConfirmation().GetContent())
}

// The card confirm carries the request's zone (ApplyTripActionRequest.timezone).
func TestApplyTripActionPassesTheZone(t *testing.T) {
	zone := "unset"
	h := (&ChatHandler{}).WithTripActions(fakeTripActions{zone: &zone})
	_, err := h.ApplyTripAction(signedIn(), connect.NewRequest(&chatv1.ApplyTripActionRequest{
		ProposalId: uuid.NewString(), BaseVersion: 3, Timezone: "Asia/Tokyo",
	}))
	require.NoError(t, err)
	require.Equal(t, "Asia/Tokyo", zone)

	_, err = h.ApplyTripAction(signedIn(), connect.NewRequest(&chatv1.ApplyTripActionRequest{ProposalId: uuid.NewString(), BaseVersion: 3}))
	require.NoError(t, err)
	require.Empty(t, zone)
}

func TestTripActionErrorCodes(t *testing.T) {
	for err, code := range map[error]connect.Code{
		tripaction.ErrNotFound:    connect.CodeNotFound,
		trip.ErrNotFound:          connect.CodeNotFound,
		tripaction.ErrNotPending:  connect.CodeFailedPrecondition,
		tripaction.ErrExpired:     connect.CodeFailedPrecondition,
		trip.ErrVersionConflict:   connect.CodeFailedPrecondition,
		tripaction.ErrNoOption:    connect.CodeInvalidArgument,
		trip.ErrInvalidEdit:       connect.CodeInvalidArgument,
		tripaction.ErrInvalid:     connect.CodeInvalidArgument,
		tripaction.ErrForbidden:   connect.CodePermissionDenied,
		tripaction.ErrTogetherOff: connect.CodeUnimplemented,
		trip.ErrFixOff:            connect.CodeUnimplemented,
	} {
		h := (&ChatHandler{}).WithTripActions(fakeTripActions{err: err})
		_, got := h.ApplyTripAction(signedIn(), connect.NewRequest(&chatv1.ApplyTripActionRequest{ProposalId: uuid.NewString()}))
		require.Equal(t, code, connect.CodeOf(got), err.Error())
	}
	_, err := (&ChatHandler{}).ApplyTripAction(signedIn(), connect.NewRequest(&chatv1.ApplyTripActionRequest{ProposalId: uuid.NewString()}))
	require.Equal(t, connect.CodeUnimplemented, connect.CodeOf(err))
	_, err = (&ChatHandler{}).WithTripActions(fakeTripActions{}).DismissTripAction(context.Background(),
		connect.NewRequest(&chatv1.DismissTripActionRequest{ProposalId: uuid.NewString()}))
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

func TestApplyTripActionReplanLimit(t *testing.T) {
	h := (&ChatHandler{}).WithTripActions(fakeTripActions{err: &tripaction.LimitError{Unit: tripaction.UnitReplan, Limit: 3}})
	_, err := h.ApplyTripAction(signedIn(), connect.NewRequest(&chatv1.ApplyTripActionRequest{ProposalId: uuid.NewString()}))
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
	var ce *connect.Error
	require.ErrorAs(t, err, &ce)
	require.Equal(t, "replan_daily_limit", ce.Meta().Get("X-Loci-Quota-Reason"))
	require.Equal(t, "resource_exhausted: You've used today's 3 AI re-plans. Try again tomorrow.", ce.Error())
}
