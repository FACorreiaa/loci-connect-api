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

// marked_at dates the walk: the day it is recorded under and the visit's time.
func TestMarkStopHandlerCarriesMarkedAt(t *testing.T) {
	tests := []struct {
		name     string
		markedAt *timestamppb.Timestamp
		wantDay  time.Time
		wantAt   time.Time
	}{
		{
			"a stop ticked a day later", timestamppb.New(noon.Add(-26 * time.Hour)),
			time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC), noon.Add(-26 * time.Hour),
		},
		{"an older app sends none", nil, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), noon},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newFakeRepo()
			visits := newFakeVisits()
			h := NewHandler(newTestService(repo, nil, nil).WithStopVisits(visits), nil)
			u := uuid.New()
			trip, stop := visitTrip(repo, u, 2)
			ctx := context.WithValue(context.Background(), interceptors.UserIDKey, u.String())

			if _, err := h.MarkStop(ctx, connect.NewRequest(&gamificationv1.MarkStopRequest{
				TripId: trip.ID.String(), StopId: stop.ID.String(),
				Status: tripv1.TripStopStatus(StopDone), Timezone: "UTC", MarkedAt: tt.markedAt,
			})); err != nil {
				t.Fatal(err)
			}
			got := repo.visitedOn[stop.ID]
			if got == nil || !got.Equal(tt.wantDay) {
				t.Fatalf("visited_on = %v, want %v", got, tt.wantDay)
			}
			if len(visits.recorded) != 1 || !visits.recorded[0].Visit.VisitedAt.Equal(tt.wantAt) {
				t.Fatalf("recorded %+v, want one visit at %v", visits.recorded, tt.wantAt)
			}
		})
	}
}

// every_stop reaches the client.
func TestMarkStopHandlerReportsEveryStop(t *testing.T) {
	repo := newFakeRepo()
	h := NewHandler(newTestService(repo, nil, nil), nil)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 1)
	ctx := context.WithValue(context.Background(), interceptors.UserIDKey, u.String())

	res, err := h.MarkStop(ctx, connect.NewRequest(&gamificationv1.MarkStopRequest{
		TripId: trip.ID.String(), StopId: trip.Days[0].Stops[0].ID.String(),
		Status: tripv1.TripStopStatus(StopDone), Timezone: "UTC",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Msg.GetEveryStop() {
		t.Fatalf("response = %+v; want every_stop", res.Msg)
	}
}
