package handler

import (
	"context"
	"testing"
	"time"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

func TestMapTripEvents(t *testing.T) {
	ctx := context.Background()
	h := &ChatHandler{}
	owner := uuid.New()

	t.Run("trip_edit", func(t *testing.T) {
		r := &tripaction.EditResult{
			TripID: uuid.New(), Trip: &trip.Trip{ID: uuid.New(), UserID: owner, Title: "Lisbon"},
			PriorVersion: 1, AppliedVersion: 2, Summary: "Added a stop",
		}
		resp, err := h.mapEventToProto(ctx,
			locitypes.StreamEvent{Type: locitypes.EventTypeTripEdit, EventID: "e1", Message: "Added a stop", Data: r}, owner)
		require.NoError(t, err)
		require.Equal(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_EDIT, resp.GetEventType())
		require.Equal(t, "Added a stop", resp.GetMessage())
		p := resp.GetTripEdit()
		require.Equal(t, r.TripID.String(), p.GetTripId())
		require.Equal(t, int64(2), p.GetAppliedVersion())
		require.Equal(t, "Lisbon", p.GetTrip().GetTitle())
	})

	t.Run("trip_pick", func(t *testing.T) {
		in := []trip.TripSummary{{ID: uuid.New(), Title: "A", CityName: "Porto", Days: 3, UpdatedAt: time.Now()}}
		resp, err := h.mapEventToProto(ctx,
			locitypes.StreamEvent{Type: locitypes.EventTypeTripPick, EventID: "e2", Data: in}, owner)
		require.NoError(t, err)
		require.Equal(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_PICK, resp.GetEventType())
		require.Len(t, resp.GetTripPick().GetCandidates(), 1)
		require.Equal(t, in[0].ID.String(), resp.GetTripPick().GetCandidates()[0].GetTripId())
	})

	t.Run("undecodable data is an error", func(t *testing.T) {
		for _, typ := range []string{locitypes.EventTypeTripEdit, locitypes.EventTypeTripPick} {
			_, err := h.mapEventToProto(ctx, locitypes.StreamEvent{Type: typ, EventID: "bad", Data: "not a result"}, owner)
			require.Error(t, err, typ)
			_, err = h.mapEventToProto(ctx, locitypes.StreamEvent{Type: typ, EventID: "nil"}, owner)
			require.Error(t, err, typ+" nil")
		}
	})
}
