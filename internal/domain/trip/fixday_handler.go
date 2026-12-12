package trip

import (
	"context"
	"errors"
	"math"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
)

// DayFixer fixes the owner's day; tripaction.Service satisfies it.
type DayFixer interface {
	FixDay(ctx context.Context, req DayFixRequest) (*DayFixResult, error)
}

// WithDayFixer attaches the fixer. limitErr turns a cap refusal into its
// Connect error (tripaction.LimitConnectError); nil when err is not one.
// Without a fixer FixDay answers Unimplemented.
func (h *Handler) WithDayFixer(f DayFixer, limitErr func(error) *connect.Error) *Handler {
	h.dayFixer, h.limitErr = f, limitErr
	return h
}

// FixDay applies one "Fix my day" chip. It logs nothing about the request:
// the position never leaves the request.
func (h *Handler) FixDay(ctx context.Context, req *connect.Request[tripv1.FixDayRequest]) (*connect.Response[tripv1.FixDayResponse], error) {
	if h.dayFixer == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("fix my day is not enabled"))
	}
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	tripID, err := uuid.Parse(m.GetTripId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid trip ID"))
	}
	if m.GetReason() < tripv1.FixReason_FIX_REASON_RUNNING_LATE || m.GetReason() > tripv1.FixReason_FIX_REASON_CUT_ONE {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unknown fix reason"))
	}
	if m.StopId != nil && *m.StopId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("stop ID must not be empty"))
	}
	r := DayFixRequest{
		UserID:      uid,
		TripID:      tripID,
		Reason:      fixReasonFromProto(m.GetReason()),
		Timezone:    m.GetTimezone(),
		BaseVersion: m.GetBaseVersion(),
		RequestID:   m.GetRequestId(),
	}
	if s := m.GetDayId(); s != "" {
		if r.DayID, err = uuid.Parse(s); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid day ID"))
		}
	}
	if s := m.GetStopId(); s != "" {
		if r.StopID, err = uuid.Parse(s); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid stop ID"))
		}
	}
	if m.Latitude != nil && m.Longitude != nil && usablePosition(*m.Latitude, *m.Longitude) {
		lat, lon := *m.Latitude, *m.Longitude
		r.Lat, r.Lon = &lat, &lon
	}
	res, err := h.dayFixer.FixDay(ctx, r)
	if err != nil {
		return nil, h.fixDayErr(err)
	}
	out := &tripv1.FixDayResponse{
		Changes:        FixChangesToProto(res.Changes),
		Summary:        res.Summary,
		PriorVersion:   res.PriorVersion,
		AppliedVersion: res.AppliedVersion,
		NothingToDo:    res.NothingToDo,
		Finish:         DayFinishToProto(res.Finish),
	}
	if res.Trip != nil {
		out.Trip = h.respond(ctx, res.Trip)
	}
	return connect.NewResponse(out), nil
}

// usablePosition reports whether lat and lon are a position a fix may use:
// finite, within ±90 and ±180, and not (0,0), which is what a client with
// no position sends. Anything else is no position, not an error: the
// position is optional (ruling R-F1). The values are never logged.
func usablePosition(lat, lon float64) bool {
	finite := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
	return finite(lat) && finite(lon) && math.Abs(lat) <= 90 && math.Abs(lon) <= 180 && (lat != 0 || lon != 0)
}

// fixDayErr maps a fixer error: a cap refusal, a fix that is off, a Connect
// error as it is, then the trip errors.
func (h *Handler) fixDayErr(err error) error {
	if h.limitErr != nil {
		if ce := h.limitErr(err); ce != nil {
			return ce
		}
	}
	if errors.Is(err, ErrFixOff) {
		return connect.NewError(connect.CodeUnimplemented, err)
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce
	}
	return toConnectErr(err)
}
