package gamification

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	gamificationv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/gamification"
	travelhistoryv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/travelhistory"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/travelhistory"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

// The handler carries device_location in and visit_recorded out.
func TestMarkStopHandlerCarriesTheFixAndTheVisit(t *testing.T) {
	at := func(d time.Duration) *timestamppb.Timestamp { return timestamppb.New(noon.Add(d)) }
	tests := []struct {
		name       string
		fix        *travelhistoryv1.DeviceFix
		wantSource travelhistory.Source
	}{
		{"no device location, as an older app sends", nil, travelhistory.SourceTrip},
		{
			"on the spot",
			&travelhistoryv1.DeviceFix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 12, ObservedAt: at(-time.Minute)},
			travelhistory.SourceVisitEvent,
		},
		{
			"a fix with no time is not a recent one",
			&travelhistoryv1.DeviceFix{Latitude: 41.8986, Longitude: 12.4769, AccuracyM: 12},
			travelhistory.SourceTrip,
		},
		{
			"across town",
			&travelhistoryv1.DeviceFix{Latitude: 41.9029, Longitude: 12.4534, AccuracyM: 12, ObservedAt: at(0)},
			travelhistory.SourceTrip,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newFakeRepo()
			visits := newFakeVisits()
			h := NewHandler(newTestService(repo, nil, nil).WithStopVisits(visits), nil)
			u := uuid.New()
			trip, stop := visitTrip(repo, u, 2)
			ctx := context.WithValue(context.Background(), interceptors.UserIDKey, u.String())

			req := &gamificationv1.MarkStopRequest{
				TripId: trip.ID.String(), StopId: stop.ID.String(),
				Status: tripv1.TripStopStatus(StopDone), Timezone: "UTC", DeviceLocation: tt.fix,
			}
			res, err := h.MarkStop(ctx, connect.NewRequest(req))
			if err != nil {
				t.Fatal(err)
			}
			if !res.Msg.GetVisitRecorded() {
				t.Fatal("visit_recorded = false for a done stop with a place")
			}
			if len(visits.recorded) != 1 || visits.recorded[0].Visit.Source != tt.wantSource {
				t.Fatalf("recorded %+v, want one visit with source %q", visits.recorded, tt.wantSource)
			}

			req.Status = tripv1.TripStopStatus(StopOpen)
			res, err = h.MarkStop(ctx, connect.NewRequest(req))
			if err != nil {
				t.Fatal(err)
			}
			if res.Msg.GetVisitRecorded() {
				t.Fatal("visit_recorded = true for a reopened stop")
			}
		})
	}
}
