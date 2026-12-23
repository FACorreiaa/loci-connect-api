package localcontext

import (
	"context"

	"github.com/FACorreiaa/loci-connect-api/pkg/geoplace"
)

// CountryResolver turns coordinates into an ISO-3166-1 alpha-2 country code.
//
// It exists for one reason: holiday and advisory data is published per country,
// but GetLocalContext is called with coordinates. Declared as a narrow
// interface so the holiday source depends on "something that knows the
// country", not on a particular geocoder.
type CountryResolver interface {
	CountryCode(ctx context.Context, lat, lon float64) (string, error)
}

// Place is a coordinate named at town level. Any field may be empty.
type Place = geoplace.Place

// PlaceResolver names the town a coordinate sits in.
type PlaceResolver interface {
	Place(ctx context.Context, lat, lon float64) (Place, error)
}

var (
	_ CountryResolver = (*geoplace.Store)(nil)
	_ PlaceResolver   = (*geoplace.Store)(nil)
)
