package localcontext

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	lcv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/localcontext"
	"github.com/google/uuid"
)

// The place hero is behind PLACE_HERO_ENABLED. A handler built without
// WithPlaceHero must answer Unimplemented for both RPCs, so a deploy with the
// switch off exposes nothing new. This pins that off state.
func TestPlaceHeroRPCsAreUnimplementedWhenOff(t *testing.T) {
	h := NewHandler(StubWeather{}, true, quietLogger())

	_, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(&lcv1.GetPlaceBriefRequest{
		Where: &lcv1.GetPlaceBriefRequest_CityName{CityName: "Lisbon"},
	}))
	if got := connect.CodeOf(err); got != connect.CodeUnimplemented {
		t.Fatalf("GetPlaceBrief code = %v, want %v (err %v)", got, connect.CodeUnimplemented, err)
	}

	_, err = h.GetPlaceHighlights(context.Background(), connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{
		Where: &lcv1.GetPlaceHighlightsRequest_CityId{CityId: uuid.NewString()},
	}))
	if got := connect.CodeOf(err); got != connect.CodeUnimplemented {
		t.Fatalf("GetPlaceHighlights code = %v, want %v (err %v)", got, connect.CodeUnimplemented, err)
	}
}
