package trip

import (
	"context"
	"fmt"
	"testing"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func routePoint(id string, lat, lon float64) *tripv1.RoutePoint {
	return &tripv1.RoutePoint{Id: id, Position: &tripv1.RoutePosition{Latitude: lat, Longitude: lon}}
}

func barcelonaPoints() []*tripv1.RoutePoint {
	return []*tripv1.RoutePoint{
		routePoint("sagrada", 41.4036, 2.1744),
		routePoint("mila", 41.3953, 2.1619),
		routePoint("boqueria", 41.3817, 2.1716),
		routePoint("guell", 41.4145, 2.1527),
	}
}

// SuggestStopOrder reads no trip, so a handler with nothing behind it (no
// tracking, no plan service) answers.
func TestSuggestStopOrder(t *testing.T) {
	h := NewHandler(&memTrips{}, "", nil, nil)
	ctx := authed(context.Background(), uuid.New())

	res, err := h.SuggestStopOrder(ctx, connect.NewRequest(&tripv1.SuggestStopOrderRequest{Points: barcelonaPoints()}))
	require.NoError(t, err)
	assert.Equal(t, []string{"boqueria", "mila", "sagrada", "guell"}, res.Msg.GetOrderedIds())
	assert.Less(t, res.Msg.GetAfterMeters(), res.Msg.GetBeforeMeters())
	assert.InDelta(t, 7100, res.Msg.GetBeforeMeters(), 300, "straight-line metres of the order sent")

	// A locked stop stays where it is, and so does one with no position.
	points := barcelonaPoints()
	points[2].Fixed = true
	points = append(points, &tripv1.RoutePoint{Id: "dinner"})
	res, err = h.SuggestStopOrder(ctx, connect.NewRequest(&tripv1.SuggestStopOrderRequest{Points: points}))
	require.NoError(t, err)
	assert.Equal(t, "boqueria", res.Msg.GetOrderedIds()[2])
	assert.Equal(t, "dinner", res.Msg.GetOrderedIds()[4])
	assert.ElementsMatch(t, []string{"sagrada", "mila", "boqueria", "guell", "dinner"}, res.Msg.GetOrderedIds())

	// An origin and an end are taken into the route.
	hill := &tripv1.RoutePosition{Latitude: 41.4145, Longitude: 2.1527}
	res, err = h.SuggestStopOrder(ctx, connect.NewRequest(&tripv1.SuggestStopOrderRequest{Points: barcelonaPoints(), Origin: hill}))
	require.NoError(t, err)
	assert.Equal(t, "guell", res.Msg.GetOrderedIds()[0])

	// Nothing shorter: the order sent comes back, with equal lengths.
	best := []*tripv1.RoutePoint{barcelonaPoints()[2], barcelonaPoints()[1], barcelonaPoints()[0], barcelonaPoints()[3]}
	res, err = h.SuggestStopOrder(ctx, connect.NewRequest(&tripv1.SuggestStopOrderRequest{Points: best}))
	require.NoError(t, err)
	assert.Equal(t, []string{"boqueria", "mila", "sagrada", "guell"}, res.Msg.GetOrderedIds())
	assert.Equal(t, res.Msg.GetBeforeMeters(), res.Msg.GetAfterMeters())
}

func TestSuggestStopOrderRejects(t *testing.T) {
	h := NewHandler(&memTrips{}, "", nil, nil)
	ctx := authed(context.Background(), uuid.New())
	many := make([]*tripv1.RoutePoint, 26)
	for i := range many {
		many[i] = routePoint(fmt.Sprintf("p%d", i), 41.4+float64(i)/1000, 2.17)
	}
	dup := barcelonaPoints()
	dup[3].Id = "sagrada"
	noID := barcelonaPoints()
	noID[1].Id = ""
	offGlobe := barcelonaPoints()
	offGlobe[0].Position.Latitude = 91

	tests := []struct {
		name string
		ctx  context.Context
		req  *tripv1.SuggestStopOrderRequest
		want connect.Code
	}{
		{"signed out", context.Background(), &tripv1.SuggestStopOrderRequest{Points: barcelonaPoints()}, connect.CodeUnauthenticated},
		// Clients send this to find out whether the server can suggest an
		// order: InvalidArgument means it can, Unimplemented that it cannot.
		{"empty request", ctx, &tripv1.SuggestStopOrderRequest{}, connect.CodeInvalidArgument},
		{"one point", ctx, &tripv1.SuggestStopOrderRequest{Points: barcelonaPoints()[:1]}, connect.CodeInvalidArgument},
		{"too many points", ctx, &tripv1.SuggestStopOrderRequest{Points: many}, connect.CodeInvalidArgument},
		{"duplicate ids", ctx, &tripv1.SuggestStopOrderRequest{Points: dup}, connect.CodeInvalidArgument},
		{"a point without an id", ctx, &tripv1.SuggestStopOrderRequest{Points: noID}, connect.CodeInvalidArgument},
		{"a point off the globe", ctx, &tripv1.SuggestStopOrderRequest{Points: offGlobe}, connect.CodeInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.SuggestStopOrder(tt.ctx, connect.NewRequest(tt.req))
			assert.Equal(t, tt.want, connect.CodeOf(err))
		})
	}
}
