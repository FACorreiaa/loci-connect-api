package service

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

func poisNamed(names ...string) []locitypes.POIDetailedInfo {
	pois := make([]locitypes.POIDetailedInfo, len(names))
	for i, name := range names {
		pois[i] = locitypes.POIDetailedInfo{ID: uuid.New(), Name: name}
	}
	return pois
}

func poiNames(pois []locitypes.POIDetailedInfo) []string {
	names := make([]string, len(pois))
	for i, poi := range pois {
		names[i] = poi.Name
	}
	return names
}

// reversed stands in for a taste ranking: any list it touches comes back
// visibly reordered.
func reversed(pois []locitypes.POIDetailedInfo) []locitypes.POIDetailedInfo {
	out := slices.Clone(pois)
	slices.Reverse(out)
	return out
}

func TestRankListsByTasteKeepsThePlanInWalkingOrder(t *testing.T) {
	kept, ranked := []string{"a", "b", "c"}, []string{"c", "b", "a"}

	tests := []struct {
		name          string
		domain        locitypes.DomainType
		noItinerary   bool
		wantItinerary []string
		wantGeneral   []string
	}{
		{name: "itinerary", domain: locitypes.DomainItinerary, wantItinerary: kept, wantGeneral: ranked},
		{name: "general", domain: locitypes.DomainGeneral, wantItinerary: kept, wantGeneral: ranked},
		// The default branch of the stream sends an itinerary for these too.
		{name: "unset domain", domain: "", wantItinerary: kept, wantGeneral: ranked},
		{
			name:   "the general list is the plan when there is no itinerary",
			domain: locitypes.DomainItinerary, noItinerary: true,
			wantItinerary: []string{}, wantGeneral: kept,
		},
		{name: "dining has no plan to keep", domain: locitypes.DomainDining, wantItinerary: ranked, wantGeneral: ranked},
		{name: "activities have no plan to keep", domain: locitypes.DomainActivities, wantItinerary: ranked, wantGeneral: ranked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := &locitypes.AiCityResponse{PointsOfInterest: poisNamed("a", "b", "c"), Activities: poisNamed("a", "b", "c")}
			if !tt.noItinerary {
				data.AIItineraryResponse.PointsOfInterest = poisNamed("a", "b", "c")
			}
			data.AIItineraryResponse.Restaurants = poisNamed("a", "b", "c")
			data.AIItineraryResponse.Bars = poisNamed("a", "b", "c")

			rankListsByTaste(tt.domain, data, reversed)

			for _, check := range []struct {
				list string
				got  []locitypes.POIDetailedInfo
				want []string
			}{
				{"itinerary stops", data.AIItineraryResponse.PointsOfInterest, tt.wantItinerary},
				{"general places", data.PointsOfInterest, tt.wantGeneral},
				{"restaurants", data.AIItineraryResponse.Restaurants, ranked},
				{"bars", data.AIItineraryResponse.Bars, ranked},
				{"activities", data.Activities, ranked},
			} {
				if got := poiNames(check.got); !slices.Equal(got, check.want) {
					t.Errorf("%s = %v, want %v", check.list, got, check.want)
				}
			}
		})
	}
}

// A model may list a day's places apart from each other. The trip's days still
// come out in order, each keeping the order its places were listed in.
func TestBuildTripOrdersDaysAndKeepsStopOrder(t *testing.T) {
	pois := poisNamed("2a", "1a", "2b", "1b")
	for i, day := range []int{2, 1, 2, 1} {
		pois[i].Day = day
	}
	cc := &common.ChatContext{UserID: uuid.New(), SessionID: uuid.New(), CityName: "Barcelona", TripDays: 2}
	data := &locitypes.AiCityResponse{AIItineraryResponse: locitypes.AIItineraryResponse{PointsOfInterest: pois}}

	tr := buildTripFromCityResponse(cc, data, "run")
	if tr == nil {
		t.Fatal("expected a trip")
	}
	got := map[int32][]string{}
	var days []int32
	for _, day := range tr.Days {
		days = append(days, day.DayNumber)
		for _, stop := range day.Stops {
			got[day.DayNumber] = append(got[day.DayNumber], stop.Name)
		}
	}
	if !slices.Equal(days, []int32{1, 2}) {
		t.Fatalf("days = %v, want [1 2]", days)
	}
	if !slices.Equal(got[1], []string{"1a", "1b"}) || !slices.Equal(got[2], []string{"2a", "2b"}) {
		t.Fatalf("stops per day = %v", got)
	}
	if pois[0].Name != "2a" {
		t.Fatal("the caller's list must not be reordered")
	}
}
