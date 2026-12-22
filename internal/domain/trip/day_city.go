package trip

import (
	"strings"

	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"

	"github.com/FACorreiaa/loci-connect-api/pkg/transit"
)

// placeDayCities gives every day without a city position the one its city has:
// the position stored on another day there, otherwise the middle of all the
// trip's stops in that city. Chat stores a position only for multi-city trips,
// so without this a one-city trip has none and clients cannot map it or ask
// for its weather.
//
// It runs after hydrateStops, which is what gives stops their positions, and
// after checkStops, whose search centre stays the day's own (dayCentre).
// Reading stores nothing. A client that saves the whole trip sends the
// position back, and it is then kept like any other.
func placeDayCities(draft *tripv1.TripDraft) {
	type city struct {
		at         transit.LatLon
		placed     bool
		lats, lons []float64
	}
	cities := map[string]*city{}
	// A day with no city of its own is spent in the trip's.
	cityOf := func(day *tripv1.TripDay) *city {
		name := day.GetCityName()
		if strings.TrimSpace(name) == "" {
			name = draft.GetCityName()
		}
		key := strings.ToLower(strings.TrimSpace(name))
		if cities[key] == nil {
			cities[key] = &city{}
		}
		return cities[key]
	}

	for _, day := range draft.GetDays() {
		c := cityOf(day)
		if hasCityPosition(day) {
			if !c.placed {
				c.at, c.placed = transit.LatLon{Lat: day.GetCityLat(), Lon: day.GetCityLon()}, true
			}
			continue
		}
		for _, stop := range day.GetStops() {
			if stop.Latitude == nil || stop.Longitude == nil || (stop.GetLatitude() == 0 && stop.GetLongitude() == 0) {
				continue
			}
			c.lats = append(c.lats, stop.GetLatitude())
			c.lons = append(c.lons, stop.GetLongitude())
		}
	}
	for _, c := range cities {
		if !c.placed && len(c.lats) > 0 {
			c.at, c.placed = transit.LatLon{Lat: median(c.lats), Lon: median(c.lons)}, true
		}
	}
	for _, day := range draft.GetDays() {
		if c := cityOf(day); c.placed && !hasCityPosition(day) {
			lat, lon := c.at.Lat, c.at.Lon
			day.CityLat, day.CityLon = &lat, &lon
		}
	}
}

// hasCityPosition reports whether the day carries a usable city position. 0,0
// means there is none.
func hasCityPosition(day *tripv1.TripDay) bool {
	return day.CityLat != nil && day.CityLon != nil && (day.GetCityLat() != 0 || day.GetCityLon() != 0)
}
