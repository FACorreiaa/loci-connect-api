package trip

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	"connectrpc.com/connect"
	achievementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/achievement"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

func TestFixDayWithoutAFixerIsUnimplemented(t *testing.T) {
	h := NewHandler(&fakeTripRepo{}, "", nil, nil)
	_, err := h.FixDay(context.Background(), connect.NewRequest(&tripv1.FixDayRequest{}))
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnimplemented {
		t.Fatalf("want CodeUnimplemented, got %v", err)
	}
}

type fakeDayFixer struct {
	got DayFixRequest
	res *DayFixResult
	err error
}

func (f *fakeDayFixer) FixDay(_ context.Context, r DayFixRequest) (*DayFixResult, error) {
	f.got = r
	return f.res, f.err
}

func fixCtx(uid uuid.UUID) context.Context {
	return context.WithValue(context.Background(), interceptors.UserIDKey, uid.String())
}

func fixHandler(f *fakeDayFixer, limit func(error) *connect.Error) *Handler {
	return NewHandler(&fakeTripRepo{}, "", nil, nil).WithDayFixer(f, limit)
}

func TestFixDayMapsTheRequest(t *testing.T) {
	uid, tripID, dayID, stopID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	lat, lon := 38.7, -9.1
	f := &fakeDayFixer{res: &DayFixResult{}}
	h := fixHandler(f, nil)
	_, err := h.FixDay(fixCtx(uid), connect.NewRequest(&tripv1.FixDayRequest{
		TripId: tripID.String(), DayId: dayID.String(), Reason: tripv1.FixReason_FIX_REASON_CLOSED,
		StopId: ptr(stopID.String()), Latitude: &lat, Longitude: &lon,
		Timezone: "Europe/Lisbon", BaseVersion: 7, RequestId: "req-1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	g := f.got
	if g.UserID != uid || g.TripID != tripID || g.DayID != dayID || g.StopID != stopID ||
		g.Reason != FixClosed || g.Timezone != "Europe/Lisbon" || g.BaseVersion != 7 || g.RequestID != "req-1" {
		t.Fatalf("request not mapped: %+v", g)
	}
	if g.Lat == nil || g.Lon == nil || *g.Lat != lat || *g.Lon != lon {
		t.Fatalf("position not passed: %v %v", g.Lat, g.Lon)
	}

	_, err = h.FixDay(fixCtx(uid), connect.NewRequest(&tripv1.FixDayRequest{TripId: tripID.String(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE, Latitude: &lat}))
	if err != nil {
		t.Fatal(err)
	}
	if f.got.Lat != nil || f.got.Lon != nil || f.got.DayID != uuid.Nil || f.got.StopID != uuid.Nil {
		t.Fatalf("a lone latitude must pass no position: %+v", f.got)
	}

	for _, bad := range []*tripv1.FixDayRequest{
		{TripId: "nope", Reason: tripv1.FixReason_FIX_REASON_CUT_ONE},
		{TripId: tripID.String(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE, DayId: "nope"},
		{TripId: tripID.String(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE, StopId: ptr("nope")},
		{TripId: tripID.String(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE, StopId: ptr("")},
		{TripId: tripID.String()},
		{TripId: tripID.String(), Reason: tripv1.FixReason(5)},
	} {
		_, err = h.FixDay(fixCtx(uid), connect.NewRequest(bad))
		var ce *connect.Error
		if !errors.As(err, &ce) || ce.Code() != connect.CodeInvalidArgument {
			t.Fatalf("want InvalidArgument for %+v, got %v", bad, err)
		}
	}
	_, err = h.FixDay(context.Background(), connect.NewRequest(&tripv1.FixDayRequest{TripId: tripID.String(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE}))
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnauthenticated {
		t.Fatalf("want Unauthenticated, got %v", err)
	}
}

// R-F1: a position is used only when both halves are set, finite, in
// range and not (0,0); otherwise the fix runs with none, and no error.
func TestFixDayDropsAnUnusablePosition(t *testing.T) {
	uid, tripID := uuid.New(), uuid.New()
	f := &fakeDayFixer{res: &DayFixResult{}}
	h := fixHandler(f, nil)
	call := func(lat, lon float64) DayFixRequest {
		t.Helper()
		f.got = DayFixRequest{}
		_, err := h.FixDay(fixCtx(uid), connect.NewRequest(&tripv1.FixDayRequest{
			TripId: tripID.String(), Reason: tripv1.FixReason_FIX_REASON_RUNNING_LATE, Latitude: &lat, Longitude: &lon,
		}))
		if err != nil {
			t.Fatalf("(%v, %v): want no error, got %v", lat, lon, err)
		}
		return f.got
	}
	for _, p := range [][2]float64{
		{math.NaN(), -9.1},
		{38.7, math.NaN()},
		{math.Inf(1), -9.1},
		{38.7, math.Inf(-1)},
		{90.0001, -9.1},
		{-90.5, -9.1},
		{38.7, 180.5},
		{38.7, -181},
		{0, 0},
	} {
		if g := call(p[0], p[1]); g.Lat != nil || g.Lon != nil {
			t.Errorf("(%v, %v): want no position, got %v %v", p[0], p[1], g.Lat, g.Lon)
		}
	}
	for _, p := range [][2]float64{{38.7, -9.1}, {90, 180}, {-90, -180}, {0, 12.5}, {51.5, 0}} {
		if g := call(p[0], p[1]); g.Lat == nil || g.Lon == nil || *g.Lat != p[0] || *g.Lon != p[1] {
			t.Errorf("(%v, %v): want the position, got %v %v", p[0], p[1], g.Lat, g.Lon)
		}
	}
}

func TestFixDayMapsTheResponse(t *testing.T) {
	uid := uuid.New()
	sid, dayID, newID := uuid.New(), uuid.New(), uuid.New()
	from, to := int32(600), int32(625)
	f := &fakeDayFixer{res: &DayFixResult{
		Trip: &Trip{ID: uuid.New()},
		Changes: []FixChange{
			{Kind: FixRetimed, StopID: sid, StopName: "Museum", FromStart: &from, ToStart: &to, Why: "late"},
			{
				Kind: FixReplaced, StopID: sid, StopName: "Park", NewStopID: newID, NewStopName: "Aquarium",
				ToDayID: dayID, ToDayNumber: 2, HoursUnverified: true, Why: "rain",
			},
		},
		Summary: "done", PriorVersion: 3, AppliedVersion: 4, NothingToDo: true,
		Finish: &DayFinish{
			PointsAwarded: 50, DayFinished: true, TripFinished: true,
			Unlocked: []*achievementv1.Achievement{{Id: "a1"}},
		},
	}}
	resp, err := fixHandler(f, nil).FixDay(fixCtx(uid), connect.NewRequest(&tripv1.FixDayRequest{TripId: uuid.NewString(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE}))
	if err != nil {
		t.Fatal(err)
	}
	m := resp.Msg
	if m.GetTrip() == nil || m.GetSummary() != "done" || m.GetPriorVersion() != 3 || m.GetAppliedVersion() != 4 || !m.GetNothingToDo() {
		t.Fatalf("envelope not carried: %+v", m)
	}
	if len(m.Changes) != 2 {
		t.Fatalf("changes: %d", len(m.Changes))
	}
	r := m.Changes[0]
	if r.Kind != tripv1.FixChangeKind_FIX_CHANGE_KIND_RETIMED || r.StopId != sid.String() || r.StopName != "Museum" ||
		r.FromStartMinute == nil || *r.FromStartMinute != 600 || r.ToStartMinute != 625 || r.Why != "late" ||
		r.ToDayId != "" || r.NewStopId != "" || r.HoursUnverified {
		t.Fatalf("retimed: %+v", r)
	}
	p := m.Changes[1]
	if p.Kind != tripv1.FixChangeKind_FIX_CHANGE_KIND_REPLACED || p.FromStartMinute != nil || p.ToStartMinute != 0 ||
		p.FromDurationMinutes != 0 || p.ToDurationMinutes != 0 ||
		p.ToDayId != dayID.String() || p.ToDayNumber != 2 || p.NewStopId != newID.String() ||
		p.NewStopName != "Aquarium" || !p.HoursUnverified || p.Why != "rain" {
		t.Fatalf("replaced: %+v", p)
	}
	d := m.GetFinish()
	if d == nil || d.PointsAwarded != 50 || !d.DayFinished || !d.TripFinished || len(d.Unlocked) != 1 || d.Unlocked[0].GetId() != "a1" {
		t.Fatalf("finish: %+v", d)
	}

	f.res = &DayFixResult{}
	resp, err = fixHandler(f, nil).FixDay(fixCtx(uid), connect.NewRequest(&tripv1.FixDayRequest{TripId: uuid.NewString(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE}))
	if err != nil || resp.Msg.Trip != nil {
		t.Fatalf("nil trip must stay unset: %v", err)
	}

	f.res = &DayFixResult{Trip: &Trip{ID: uuid.New()}}
	resp, err = fixHandler(f, nil).FixDay(fixCtx(uid), connect.NewRequest(&tripv1.FixDayRequest{TripId: uuid.NewString(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE}))
	if err != nil || resp.Msg.Finish != nil {
		t.Fatalf("no finish must stay unset: %v %+v", err, resp.Msg.Finish)
	}
}

type quotaErr struct{}

func (quotaErr) Error() string { return "cap" }

func TestFixDayErrorCodes(t *testing.T) {
	limit := func(err error) *connect.Error {
		if !errors.As(err, new(quotaErr)) {
			return nil
		}
		ce := connect.NewError(connect.CodeResourceExhausted, err)
		ce.Meta().Set(subscription.QuotaReasonHeader, subscription.QuotaReasonEditDaily)
		return ce
	}
	for _, tc := range []struct {
		name string
		err  error
		code connect.Code
	}{
		{"off", ErrFixOff, connect.CodeUnimplemented},
		{"not found", fmt.Errorf("x: %w", ErrNotFound), connect.CodeNotFound},
		{"conflict", ErrVersionConflict, connect.CodeFailedPrecondition},
		{"invalid", ErrInvalidEdit, connect.CodeInvalidArgument},
		{"limit", quotaErr{}, connect.CodeResourceExhausted},
		{"connect passes through", connect.NewError(connect.CodeDeadlineExceeded, errors.New("slow")), connect.CodeDeadlineExceeded},
		{"other", errors.New("boom"), connect.CodeInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := fixHandler(&fakeDayFixer{err: tc.err}, limit).FixDay(fixCtx(uuid.New()),
				connect.NewRequest(&tripv1.FixDayRequest{TripId: uuid.NewString(), Reason: tripv1.FixReason_FIX_REASON_CUT_ONE}))
			var ce *connect.Error
			if !errors.As(err, &ce) || ce.Code() != tc.code {
				t.Fatalf("want %v, got %v", tc.code, err)
			}
			if tc.name == "limit" && ce.Meta().Get(subscription.QuotaReasonHeader) != "edit_daily_limit" {
				t.Fatalf("quota header: %v", ce.Meta())
			}
		})
	}
}
