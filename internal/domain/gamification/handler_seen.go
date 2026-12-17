package gamification

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	gamificationv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/gamification"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (h *Handler) tripProgressOff() error {
	if h.tripProgress {
		return nil
	}
	return connect.NewError(connect.CodeUnimplemented, errors.New("trip progress is not enabled"))
}

func (h *Handler) GetTripProgress(ctx context.Context, req *connect.Request[gamificationv1.GetTripProgressRequest]) (*connect.Response[gamificationv1.GetTripProgressResponse], error) {
	if err := h.tripProgressOff(); err != nil {
		return nil, err
	}
	uid, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	p, err := h.svc.TripProgress(ctx, uid, req.Msg.GetTripId())
	if err != nil {
		return nil, h.connectErr(err)
	}
	out := &gamificationv1.GetTripProgressResponse{Earned: p.Earned}
	for _, st := range p.SeenBefore {
		out.SeenBefore = append(out.SeenBefore, &gamificationv1.SeenStop{
			StopId:    st.StopID.String(),
			VisitedAt: timestamppb.New(st.VisitedAt),
		})
	}
	return connect.NewResponse(out), nil
}

func (h *Handler) MarkSeenStops(ctx context.Context, req *connect.Request[gamificationv1.MarkSeenStopsRequest]) (*connect.Response[gamificationv1.MarkSeenStopsResponse], error) {
	if err := h.tripProgressOff(); err != nil {
		return nil, err
	}
	uid, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	ctx, got := collectUnlocks(ctx)
	res, err := h.svc.MarkSeenStops(ctx, uid, req.Msg.GetTripId(), req.Msg.GetStopIds(), req.Msg.GetTimezone())
	if err != nil {
		return nil, h.connectErr(err)
	}
	out := &gamificationv1.MarkSeenStopsResponse{
		DaysFinished: int32(res.DaysFinished),
		TripFinished: res.TripFinished,
		EveryStop:    res.EveryStop,
		Unlocked:     got.list(),
	}
	for _, id := range res.Marked {
		out.MarkedStopIds = append(out.MarkedStopIds, id.String())
	}
	return connect.NewResponse(out), nil
}
