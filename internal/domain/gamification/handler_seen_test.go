package gamification

import (
	"context"
	"errors"
	"slices"
	"testing"

	"connectrpc.com/connect"
	achievementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/achievement"
	gamificationv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/gamification"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

func wantCode(t *testing.T, what string, err error, code connect.Code) {
	t.Helper()
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != code {
		t.Fatalf("%s: err = %v, want %v", what, err, code)
	}
}

func TestTripProgressRPCsFollowTheSwitch(t *testing.T) {
	repo := newFakeRepo()
	ach := &fakeAchiever{earned: []*achievementv1.AchievementSummary{{Id: "slow-burn"}}}
	svc := newTestService(repo, nil, nil).WithAchievements(ach)
	u := uuid.New()
	trip := newTrip(repo, u, nil, 2)
	stops := seeAll(repo, trip)
	me := context.WithValue(context.Background(), interceptors.UserIDKey, u.String())
	nobody := context.Background()
	progress := func(id string) *connect.Request[gamificationv1.GetTripProgressRequest] {
		return connect.NewRequest(&gamificationv1.GetTripProgressRequest{TripId: id})
	}
	seen := func(id string) *connect.Request[gamificationv1.MarkSeenStopsRequest] {
		return connect.NewRequest(&gamificationv1.MarkSeenStopsRequest{TripId: id, StopIds: strs(stops), Timezone: "UTC"})
	}

	off := NewHandler(svc, nil)
	_, err := off.GetTripProgress(me, progress(trip.ID.String()))
	wantCode(t, "progress, switch off", err, connect.CodeUnimplemented)
	_, err = off.MarkSeenStops(nobody, seen(trip.ID.String()))
	wantCode(t, "mark seen, switch off, no caller", err, connect.CodeUnimplemented)

	h := NewHandler(svc, nil).WithTripProgress(true)
	_, err = h.GetTripProgress(nobody, progress(trip.ID.String()))
	wantCode(t, "progress, no caller", err, connect.CodeUnauthenticated)
	_, err = h.GetTripProgress(me, progress(uuid.NewString()))
	wantCode(t, "progress, unknown trip", err, connect.CodeNotFound)
	_, err = h.MarkSeenStops(nobody, seen(trip.ID.String()))
	wantCode(t, "mark seen, no caller", err, connect.CodeUnauthenticated)
	_, err = h.MarkSeenStops(me, seen(uuid.NewString()))
	wantCode(t, "mark seen, unknown trip", err, connect.CodeNotFound)

	got, err := h.GetTripProgress(me, progress(trip.ID.String()))
	if err != nil {
		t.Fatal(err)
	}
	sb := got.Msg.GetSeenBefore()
	if len(sb) != 2 || sb[0].GetStopId() != stops[0].String() || !sb[0].GetVisitedAt().AsTime().Equal(noon.AddDate(0, -3, 0)) {
		t.Fatalf("seen_before = %v", sb)
	}
	if e := got.Msg.GetEarned(); len(e) != 1 || e[0].GetId() != "slow-burn" {
		t.Fatalf("earned = %v", e)
	}

	res, err := h.MarkSeenStops(me, seen(trip.ID.String()))
	if err != nil {
		t.Fatal(err)
	}
	m := res.Msg
	if !slices.Equal(m.GetMarkedStopIds(), strs(stops)) || m.GetDaysFinished() != 1 || !m.GetTripFinished() || !m.GetEveryStop() {
		t.Fatalf("response = %v", m)
	}
	if un := m.GetUnlocked(); len(un) != 1 || un[0].GetId() != "trailhead" {
		t.Fatalf("unlocked = %v, want what the call's judgement unlocked", un)
	}
}
