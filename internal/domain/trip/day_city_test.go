package trip

import (
	"context"
	"testing"

	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

func pinnedDay(city string, pins ...[2]float64) *tripv1.TripDay {
	day := &tripv1.TripDay{CityName: city}
	for _, p := range pins {
		lat, lon := p[0], p[1]
		day.Stops = append(day.Stops, &tripv1.TripStop{Latitude: &lat, Longitude: &lon})
	}
	return day
}

func requireCityAt(t *testing.T, day *tripv1.TripDay, lat, lon float64) {
	t.Helper()
	require.NotNil(t, day.CityLat)
	require.NotNil(t, day.CityLon)
	require.InDelta(t, lat, day.GetCityLat(), 1e-9)
	require.InDelta(t, lon, day.GetCityLon(), 1e-9)
}

// Chat stores no city position for a one-city trip. The reply works it out
// from the city's places, the same for every day there, and one place put
// kilometres off does not drag it away.
func TestPlaceDayCitiesUsesTheMiddleOfTheCitysStops(t *testing.T) {
	draft := &tripv1.TripDraft{CityName: "Barcelona", Days: []*tripv1.TripDay{
		pinnedDay("", [2]float64{41.38, 2.17}, [2]float64{41.39, 2.18}),
		pinnedDay("barcelona ", [2]float64{48.85, 2.35}),
		pinnedDay(""),
	}}

	placeDayCities(draft)

	for _, day := range draft.Days {
		requireCityAt(t, day, 41.39, 2.18)
	}
}

// A stored position is the truth: it is kept, and the city's other days use it.
func TestPlaceDayCitiesPrefersAStoredPosition(t *testing.T) {
	stored := pinnedDay("Porto", [2]float64{41.20, -8.60})
	lat, lon := 41.15, -8.61
	stored.CityLat, stored.CityLon = &lat, &lon
	draft := &tripv1.TripDraft{CityName: "Lisbon", Days: []*tripv1.TripDay{
		pinnedDay("", [2]float64{38.71, -9.14}),
		pinnedDay("Porto", [2]float64{41.30, -8.50}),
		stored,
	}}

	placeDayCities(draft)

	requireCityAt(t, draft.Days[0], 38.71, -9.14)
	requireCityAt(t, draft.Days[1], 41.15, -8.61)
	requireCityAt(t, draft.Days[2], 41.15, -8.61)
}

// 0,0 means "no position", and a city nothing is known about stays without one.
func TestPlaceDayCitiesLeavesAnUnknownCityAlone(t *testing.T) {
	zero := 0.0
	day := pinnedDay("Faro", [2]float64{0, 0})
	day.Stops = append(day.Stops, &tripv1.TripStop{Name: "Lunch"})
	day.CityLat, day.CityLon = &zero, &zero
	bare := pinnedDay("")
	draft := &tripv1.TripDraft{CityName: "Lisbon", Days: []*tripv1.TripDay{day, bare}}

	placeDayCities(draft)

	require.Zero(t, day.GetCityLat())
	require.Zero(t, day.GetCityLon())
	require.Nil(t, bare.CityLat)
	require.Nil(t, bare.CityLon)
}

// Listing or opening a trip answers with the position, from the places behind
// its stops.
func TestRespondPlacesTheDaysCity(t *testing.T) {
	id := uuid.New()
	h := NewHandler(nil, "", nil, nil).WithPlaces(&fakePlaceLookup{places: map[uuid.UUID]*locitypes.POIDetailedInfo{
		id: {ID: id, Name: "Arc de Triomf", Latitude: 41.391, Longitude: 2.1806},
	}})

	out := h.respondAll(context.Background(), []*Trip{{
		CityName: "Barcelona",
		Days:     []TripDay{{DayNumber: 1, Stops: []TripStop{{POIID: id.String(), Name: "Arc de Triomf"}}}},
	}})

	requireCityAt(t, out[0].Days[0], 41.391, 2.1806)
}
