package localcontext

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	cityrepo "github.com/FACorreiaa/loci-connect-api/internal/domain/city"
	"github.com/FACorreiaa/loci-connect-api/pkg/geo"
	"github.com/FACorreiaa/loci-connect-api/pkg/geocode"
)

const (
	// placeCityNearestKm is how far from a device a stored city still counts
	// as "where you are": Amadora is 12 km from Lisbon and belongs to it.
	placeCityNearestKm = 15.0
	// placeCityMaxKm bounds a geocoder match against a position or a stored
	// centre, so a namesake in another region is never accepted.
	placeCityMaxKm = 30.0
)

// PlaceCityStore is the part of the city repository the hero needs. Its
// methods never log a position.
type PlaceCityStore interface {
	NearestCity(ctx context.Context, lat2, lon2, maxKm float64) (*cityrepo.PlaceCity, error)
	PlaceCityByID(ctx context.Context, id uuid.UUID) (*cityrepo.PlaceCity, error)
	PlaceCitiesByName(ctx context.Context, name string, limit int) ([]cityrepo.PlaceCity, error)
	FillCityGeo(ctx context.Context, id uuid.UUID, geonamesID int64, timeZone string) error
}

// ResolvedPlaceCity is the city the hero is about.
type ResolvedPlaceCity struct {
	ID          uuid.UUID // uuid.Nil: transient, never written
	Name        string
	CountryCode string  // ISO alpha-2 or ""
	Lat, Lon    float64 // city centre, 2 dp
	HasCentre   bool
	TimeZone    string
	GeoNamesID  int64
}

// PlaceCities is what the handler consumes.
type PlaceCities interface {
	FromDevice(ctx context.Context, lat2, lon2 float64, place Place) (*ResolvedPlaceCity, error)
	ByID(ctx context.Context, id uuid.UUID) (*ResolvedPlaceCity, error)
	ByName(ctx context.Context, name, countryCode string) (*ResolvedPlaceCity, error)
}

// PlaceCityResolver resolves a device position, a trip city id or a home-city
// name to a city. A nil geocoder or resolver means the database only.
type PlaceCityResolver struct {
	store    PlaceCityStore
	fwd      geocode.Forward
	resolver CityResolver
	logger   *slog.Logger
}

var _ PlaceCities = (*PlaceCityResolver)(nil)

func NewPlaceCityResolver(store PlaceCityStore, fwd geocode.Forward, resolver CityResolver, logger *slog.Logger) *PlaceCityResolver {
	if logger == nil {
		logger = slog.Default()
	}
	return &PlaceCityResolver{store: store, fwd: fwd, resolver: resolver, logger: logger}
}

// usablePlace keeps settlements and drops sections, historical, abandoned and
// destroyed ones: rankPlaces keeps every PPL*, which is too loose here.
func usablePlace(p geocode.Place) bool {
	if !strings.HasPrefix(p.FeatureCode, "PPL") {
		return false
	}
	switch p.FeatureCode {
	case "PPLX", "PPLH", "PPLQ", "PPLW":
		return false
	}
	return true
}

func (r *PlaceCityResolver) FromDevice(ctx context.Context, lat2, lon2 float64, place Place) (*ResolvedPlaceCity, error) {
	row, err := r.store.NearestCity(ctx, lat2, lon2, placeCityNearestKm)
	if err != nil {
		r.logger.WarnContext(ctx, "place city: nearest city lookup failed", slog.String("error", redactErr(err)))
		return nil, fmt.Errorf("place city: nearest city: %w", err)
	}
	if row != nil {
		return r.ensureGeo(ctx, row, place.CountryCode), nil
	}
	if place.Locality == "" || r.fwd == nil {
		return nil, nil
	}

	p := r.bestNearDevice(ctx, lat2, lon2, place)
	if p == nil {
		return nil, nil
	}
	transient := &ResolvedPlaceCity{
		Name:        p.Name,
		CountryCode: p.CountryCode,
		Lat:         roundCoord(p.Lat),
		Lon:         roundCoord(p.Lon),
		HasCentre:   true,
		TimeZone:    p.Timezone,
		GeoNamesID:  p.GeoNamesID,
	}
	if r.resolver == nil {
		return transient, nil
	}
	// The geocoder's canonical name and the city centre go in, never the
	// device position: Resolve logs coordinates it is given as Lat/Lon.
	res, err := r.resolver.Resolve(ctx, cityrepo.ResolveQuery{
		Name:        p.Name,
		CountryCode: p.CountryCode,
		NearLat:     p.Lat,
		NearLon:     p.Lon,
	})
	if err != nil || res == nil {
		if err != nil {
			r.logger.WarnContext(ctx, "place city: resolve failed", slog.String("error", redactErr(err)))
		}
		return transient, nil
	}
	// FindCityCandidates is fuzzy, so a row that is not where the geocoder
	// says the city is, is a different city.
	if geo.HaversineKm(p.Lat, p.Lon, res.Lat, res.Lon) > placeCityMaxKm {
		return transient, nil
	}
	id := res.City.ID
	if err := r.store.FillCityGeo(ctx, id, p.GeoNamesID, p.Timezone); err != nil {
		r.logger.WarnContext(ctx, "place city: fill geo failed",
			slog.String("city_id", id.String()), slog.String("error", redactErr(err)))
	}
	cc := countryCodeFromName(res.City.Country)
	if cc == "" {
		cc = p.CountryCode
	}
	return &ResolvedPlaceCity{
		ID:          id,
		Name:        res.City.Name,
		CountryCode: cc,
		Lat:         roundCoord(res.Lat),
		Lon:         roundCoord(res.Lon),
		HasCentre:   true,
		TimeZone:    p.Timezone,
		GeoNamesID:  p.GeoNamesID,
	}, nil
}

// bestNearDevice returns the most populous usable place named like the
// device's locality that lies within placeCityMaxKm of the device.
func (r *PlaceCityResolver) bestNearDevice(ctx context.Context, lat2, lon2 float64, place Place) *geocode.Place {
	places := r.search(ctx, place.Locality)
	var best *geocode.Place
	for i := range places {
		p := places[i]
		if !usablePlace(p) {
			continue
		}
		if place.CountryCode != "" && !strings.EqualFold(p.CountryCode, place.CountryCode) {
			continue
		}
		if geo.HaversineKm(lat2, lon2, p.Lat, p.Lon) > placeCityMaxKm {
			continue
		}
		if best == nil || p.Population > best.Population {
			best = &places[i]
		}
	}
	return best
}

func (r *PlaceCityResolver) search(ctx context.Context, name string) []geocode.Place {
	if r.fwd == nil {
		return nil
	}
	places, err := r.fwd.Search(ctx, name, 10)
	if err != nil {
		r.logger.WarnContext(ctx, "place city: geocoder failed", slog.String("error", redactErr(err)))
		return nil
	}
	return places
}

// ensureGeo returns the row as a ResolvedPlaceCity, filling the GeoNames id
// and time zone from the geocoder when the row lacks them. A row without a
// centre cannot be matched, so it stays as it is.
func (r *PlaceCityResolver) ensureGeo(ctx context.Context, row *cityrepo.PlaceCity, hintCC string) *ResolvedPlaceCity {
	out := &ResolvedPlaceCity{
		ID:          row.ID,
		Name:        row.Name,
		CountryCode: countryCodeFromName(row.Country),
		TimeZone:    row.TimeZone,
		GeoNamesID:  row.GeoNamesID,
	}
	if out.CountryCode == "" {
		out.CountryCode = hintCC
	}
	if row.Lat != nil && row.Lon != nil {
		out.Lat, out.Lon, out.HasCentre = roundCoord(*row.Lat), roundCoord(*row.Lon), true
	}
	if (row.GeoNamesID != 0 && row.TimeZone != "") || !out.HasCentre || r.fwd == nil {
		return out
	}

	ctx, cancel := context.WithTimeout(ctx, herePlaceTimeout)
	defer cancel()
	var nearest *geocode.Place
	var nearestKm float64
	places := r.search(ctx, row.Name)
	for i := range places {
		if !usablePlace(places[i]) {
			continue
		}
		km := geo.HaversineKm(*row.Lat, *row.Lon, places[i].Lat, places[i].Lon)
		if km > placeCityMaxKm {
			continue
		}
		if nearest == nil || km < nearestKm {
			nearest, nearestKm = &places[i], km
		}
	}
	if nearest == nil {
		return out
	}
	if err := r.store.FillCityGeo(ctx, row.ID, nearest.GeoNamesID, nearest.Timezone); err != nil {
		r.logger.WarnContext(ctx, "place city: fill geo failed",
			slog.String("city_id", row.ID.String()), slog.String("error", redactErr(err)))
	}
	if nearest.GeoNamesID != 0 {
		out.GeoNamesID = nearest.GeoNamesID
	}
	if nearest.Timezone != "" {
		out.TimeZone = nearest.Timezone
	}
	return out
}

func (r *PlaceCityResolver) ByID(ctx context.Context, id uuid.UUID) (*ResolvedPlaceCity, error) {
	row, err := r.store.PlaceCityByID(ctx, id)
	if err != nil {
		r.logger.WarnContext(ctx, "place city: lookup by id failed",
			slog.String("city_id", id.String()), slog.String("error", redactErr(err)))
		return nil, fmt.Errorf("place city: by id: %w", err)
	}
	if row == nil {
		return nil, nil
	}
	return r.ensureGeo(ctx, row, ""), nil
}

// ByName never writes a row: a home city is a label the user typed, and the
// hero must not mint cities from it.
func (r *PlaceCityResolver) ByName(ctx context.Context, name, countryCode string) (*ResolvedPlaceCity, error) {
	cc := strings.ToUpper(strings.TrimSpace(countryCode))
	rows, err := r.store.PlaceCitiesByName(ctx, name, 20)
	if err != nil {
		r.logger.WarnContext(ctx, "place city: lookup by name failed", slog.String("error", redactErr(err)))
		return nil, fmt.Errorf("place city: by name: %w", err)
	}
	var matches []cityrepo.PlaceCity
	countries := map[string]struct{}{}
	for _, row := range rows {
		rc := countryCodeFromName(row.Country)
		if cc != "" && rc != cc {
			continue
		}
		matches = append(matches, row)
		if rc != "" {
			countries[rc] = struct{}{}
		}
	}
	if len(matches) > 0 {
		// Several countries and no hint: guessing would put the wrong city's
		// weather on someone's home screen.
		if cc == "" && len(countries) > 1 {
			return nil, nil
		}
		return r.ensureGeo(ctx, &matches[0], cc), nil
	}

	var best *geocode.Place
	places := r.search(ctx, name)
	found := map[string]struct{}{}
	for i := range places {
		p := places[i]
		if !usablePlace(p) || !strings.EqualFold(p.Name, name) {
			continue
		}
		if cc != "" && !strings.EqualFold(p.CountryCode, cc) {
			continue
		}
		found[strings.ToUpper(p.CountryCode)] = struct{}{}
		if best == nil || p.Population > best.Population {
			best = &places[i]
		}
	}
	if best == nil || (cc == "" && len(found) > 1) {
		return nil, nil
	}
	return &ResolvedPlaceCity{
		Name:        best.Name,
		CountryCode: best.CountryCode,
		Lat:         roundCoord(best.Lat),
		Lon:         roundCoord(best.Lon),
		HasCentre:   true,
		TimeZone:    best.Timezone,
		GeoNamesID:  best.GeoNamesID,
	}, nil
}
