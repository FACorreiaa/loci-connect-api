package trip

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
)

// The bounds SuggestStopOrderRequest.points declares. They are checked here
// as well as by request validation: a client asks whether this server can
// suggest an order by sending an empty request and looking for
// InvalidArgument, and that answer must not depend on how the handler is
// mounted.
const (
	minRoutePoints = 2
	maxRoutePoints = 25
)

// SuggestStopOrder finds a shorter order for a day's stops. It only answers:
// it reads no trip and writes nothing, so it is not behind trackingReady and
// the ids are whatever the caller chose. The caller accepts the answer with
// ReorderStops. Like the rest of TripService it needs a signed-in caller.
func (h *Handler) SuggestStopOrder(ctx context.Context, req *connect.Request[tripv1.SuggestStopOrderRequest]) (*connect.Response[tripv1.SuggestStopOrderResponse], error) {
	if _, err := userID(ctx); err != nil {
		return nil, err
	}
	in := req.Msg.GetPoints()
	if len(in) < minRoutePoints {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("at least two points are needed to suggest an order"))
	}
	if len(in) > maxRoutePoints {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("at most 25 points can be put in order"))
	}
	points := make([]routeorder.Point, 0, len(in))
	for _, p := range in {
		if p.GetId() == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("every point needs an id"))
		}
		points = append(points, routeorder.Point{
			ID:       p.GetId(),
			Position: routePosition(p.GetPosition()),
			Fixed:    p.GetFixed(),
		})
	}
	res, err := routeorder.Suggest(points, routePosition(req.Msg.GetOrigin()), routePosition(req.Msg.GetEnd()))
	if err != nil {
		// Everything routeorder refuses is something wrong with the request:
		// a repeated id, or a position that is not on the globe.
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	return connect.NewResponse(&tripv1.SuggestStopOrderResponse{
		OrderedIds:   res.Order,
		BeforeMeters: res.BeforeMeters,
		AfterMeters:  res.AfterMeters,
	}), nil
}

// routePosition is nil for an absent position, which is how a stop with no
// known place and a day with no set start or end are told apart from 0,0.
func routePosition(p *tripv1.RoutePosition) *routeorder.Position {
	if p == nil {
		return nil
	}
	return &routeorder.Position{Lat: p.GetLatitude(), Lon: p.GetLongitude()}
}
