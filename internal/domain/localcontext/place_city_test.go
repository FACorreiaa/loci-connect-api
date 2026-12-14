package localcontext

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"

	cityrepo "github.com/FACorreiaa/loci-connect-api/internal/domain/city"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/geocode"
)

type fillCall struct {
	id  uuid.UUID
	gid int64
	tz  string
}

type fakePlaceStore struct {
	nearest *cityrepo.PlaceCity
	byID    map[uuid.UUID]*cityrepo.PlaceCity
	byName  []cityrepo.PlaceCity
	err     error
	fills   []fillCall
}

func (f *fakePlaceStore) NearestCity(context.Context, float64, float64, float64) (*cityrepo.PlaceCity, error) {
	return f.nearest, f.err
}

func (f *fakePlaceStore) PlaceCityByID(_ context.Context, id uuid.UUID) (*cityrepo.PlaceCity, error) {
	return f.byID[id], f.err
}

func (f *fakePlaceStore) PlaceCitiesByName(context.Context, string, int) ([]cityrepo.PlaceCity, error) {
	return f.byName, f.err
}

func (f *fakePlaceStore) FillCityGeo(_ context.Context, id uuid.UUID, gid int64, tz string) error {
	f.fills = append(f.fills, fillCall{id, gid, tz})
	return nil
}

type fakeForward struct{ places []geocode.Place }

func (f *fakeForward) Search(context.Context, string, int) ([]geocode.Place, error) {
	return f.places, nil
}

type fakeCityResolver struct {
	calls []cityrepo.ResolveQuery
	res   *cityrepo.Resolved
}

func (f *fakeCityResolver) Resolve(_ context.Context, q cityrepo.ResolveQuery) (*cityrepo.Resolved, error) {
	f.calls = append(f.calls, q)
	return f.res, nil
}

func f64(v float64) *float64 { return &v }

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)) }

func newPlaceCityResolver(store PlaceCityStore, places []geocode.Place, res *cityrepo.Resolved) (*PlaceCityResolver, *fakeCityResolver) {
	cr := &fakeCityResolver{res: res}
	return NewPlaceCityResolver(store, &fakeForward{places: places}, cr, discardLogger()), cr
}

func TestPlaceCitySuburbFillsIDs(t *testing.T) {
	lisbon := uuid.New()
	store := &fakePlaceStore{nearest: &cityrepo.PlaceCity{ID: lisbon, Name: "Lisbon", Country: "Portugal", Lat: f64(38.7223), Lon: f64(-9.1393)}}
	r, _ := newPlaceCityResolver(store, []geocode.Place{
		{Name: "Lisbon", CountryCode: "PT", Lat: 38.7167, Lon: -9.1333, FeatureCode: "PPLC", GeoNamesID: 2267057, Timezone: "Europe/Lisbon"},
	}, nil)
	got, err := r.FromDevice(context.Background(), 38.75, -9.23, Place{Locality: "Amadora", CountryCode: "PT"})
	if err != nil || got == nil {
		t.Fatalf("got %v, %v", got, err)
	}
	if got.ID != lisbon || got.GeoNamesID != 2267057 || got.TimeZone != "Europe/Lisbon" || got.CountryCode != "PT" {
		t.Fatalf("unexpected result %+v", got)
	}
	if len(store.fills) != 1 || store.fills[0] != (fillCall{lisbon, 2267057, "Europe/Lisbon"}) {
		t.Fatalf("fills = %+v", store.fills)
	}
}

func sintraPlace(lat, lon float64) geocode.Place {
	return geocode.Place{Name: "Sintra", CountryCode: "PT", Lat: lat, Lon: lon, Population: 30000, FeatureCode: "PPLA2", GeoNamesID: 2263480, Timezone: "Europe/Lisbon"}
}

func TestPlaceCityGeocodedCityResolves(t *testing.T) {
	id := uuid.New()
	store := &fakePlaceStore{}
	res := &cityrepo.Resolved{City: locitypes.CityDetail{ID: id, Name: "Sintra", Country: "Portugal"}, Lat: 38.80, Lon: -9.38}
	r, cr := newPlaceCityResolver(store, []geocode.Place{sintraPlace(38.80, -9.38)}, res)
	got, err := r.FromDevice(context.Background(), 38.82, -9.36, Place{Locality: "Sintra", CountryCode: "PT"})
	if err != nil || got == nil || got.ID != id {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(cr.calls) != 1 {
		t.Fatalf("resolve calls = %d", len(cr.calls))
	}
	q := cr.calls[0]
	if q.Name != "Sintra" || q.CountryCode != "PT" || q.Lat != 0 || q.Lon != 0 {
		t.Fatalf("query = %+v", q)
	}
	if q.NearLat != 38.80 || q.NearLon != -9.38 {
		t.Fatalf("near = %v,%v, want the city centre", q.NearLat, q.NearLon)
	}
	if len(store.fills) != 1 || store.fills[0] != (fillCall{id, 2263480, "Europe/Lisbon"}) {
		t.Fatalf("fills = %+v", store.fills)
	}
}

func TestPlaceCityRejectsSectionPlace(t *testing.T) {
	r, cr := newPlaceCityResolver(&fakePlaceStore{}, []geocode.Place{
		{Name: "Baixa", CountryCode: "PT", Lat: 38.71, Lon: -9.13, FeatureCode: "PPLX"},
	}, nil)
	got, err := r.FromDevice(context.Background(), 38.71, -9.13, Place{Locality: "Baixa", CountryCode: "PT"})
	if err != nil || got != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(cr.calls) != 0 {
		t.Fatal("Resolve must not be called")
	}
}

func TestPlaceCityRejectsMoreThan30Km(t *testing.T) {
	// 0.28 degrees of latitude is about 31 km.
	r, _ := newPlaceCityResolver(&fakePlaceStore{}, []geocode.Place{sintraPlace(38.50+0.28, -9.0)}, nil)
	got, err := r.FromDevice(context.Background(), 38.50, -9.0, Place{Locality: "Sintra", CountryCode: "PT"})
	if err != nil || got != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestPlaceCityFuzzyRowTooFarIsTransient(t *testing.T) {
	res := &cityrepo.Resolved{City: locitypes.CityDetail{ID: uuid.New(), Name: "Sintra do Norte", Country: "Portugal"}, Lat: 40.6, Lon: -8.4}
	store := &fakePlaceStore{}
	r, _ := newPlaceCityResolver(store, []geocode.Place{sintraPlace(38.80, -9.38)}, res)
	got, err := r.FromDevice(context.Background(), 38.82, -9.36, Place{Locality: "Sintra", CountryCode: "PT"})
	if err != nil || got == nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got.ID != uuid.Nil || got.Name != "Sintra" {
		t.Fatalf("want transient Sintra, got %+v", got)
	}
	if len(store.fills) != 0 {
		t.Fatalf("fills = %+v", store.fills)
	}
}

func TestPlaceCityByID(t *testing.T) {
	id := uuid.New()
	store := &fakePlaceStore{byID: map[uuid.UUID]*cityrepo.PlaceCity{
		id: {ID: id, Name: "Lisbon", Country: "PT", Lat: f64(38.72), Lon: f64(-9.14)},
	}}
	r, _ := newPlaceCityResolver(store, []geocode.Place{
		{Name: "Lisbon", CountryCode: "PT", Lat: 38.7167, Lon: -9.1333, FeatureCode: "PPLC", GeoNamesID: 2267057, Timezone: "Europe/Lisbon"},
	}, nil)
	got, err := r.ByID(context.Background(), uuid.New())
	if err != nil || got != nil {
		t.Fatalf("unknown id: got %+v, %v", got, err)
	}
	got, err = r.ByID(context.Background(), id)
	if err != nil || got == nil || got.GeoNamesID != 2267057 || got.TimeZone != "Europe/Lisbon" {
		t.Fatalf("known id: got %+v, %v", got, err)
	}
}

func TestPlaceCityByName(t *testing.T) {
	ptID, brID := uuid.New(), uuid.New()
	rows := []cityrepo.PlaceCity{
		{ID: brID, Name: "Porto", Country: "Brazil"},
		{ID: ptID, Name: "Porto", Country: "Portugal"},
	}
	t.Run("country filter picks the Portuguese row", func(t *testing.T) {
		r, _ := newPlaceCityResolver(&fakePlaceStore{byName: rows}, nil, nil)
		got, err := r.ByName(context.Background(), "Porto", "PT")
		if err != nil || got == nil || got.ID != ptID {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("no country and two countries is ambiguous", func(t *testing.T) {
		r, _ := newPlaceCityResolver(&fakePlaceStore{byName: rows}, nil, nil)
		got, err := r.ByName(context.Background(), "Porto", "")
		if err != nil || got != nil {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("geocoder fallback is transient and writes nothing", func(t *testing.T) {
		store := &fakePlaceStore{}
		r, cr := newPlaceCityResolver(store, []geocode.Place{
			{Name: "Évora", CountryCode: "PT", Lat: 38.57, Lon: -7.91, Population: 56000, FeatureCode: "PPLA", GeoNamesID: 2268339, Timezone: "Europe/Lisbon"},
		}, nil)
		got, err := r.ByName(context.Background(), "Évora", "PT")
		if err != nil || got == nil || got.ID != uuid.Nil || got.GeoNamesID != 2268339 {
			t.Fatalf("got %+v, %v", got, err)
		}
		if len(store.fills) != 0 || len(cr.calls) != 0 {
			t.Fatalf("fills=%v resolves=%v", store.fills, cr.calls)
		}
	})
	t.Run("geocoder with two countries is ambiguous", func(t *testing.T) {
		r, _ := newPlaceCityResolver(&fakePlaceStore{}, []geocode.Place{
			{Name: "Springfield", CountryCode: "US", Lat: 39.8, Lon: -89.6, Population: 100000, FeatureCode: "PPLA"},
			{Name: "Springfield", CountryCode: "GB", Lat: 51.7, Lon: 0.5, Population: 1000, FeatureCode: "PPL"},
		}, nil)
		got, err := r.ByName(context.Background(), "Springfield", "")
		if err != nil || got != nil {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
}

func TestPlaceCityNeverLogsCoordinates(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r := NewPlaceCityResolver(&fakePlaceStore{err: errors.New("boom")}, nil, nil, logger)
	if _, err := r.FromDevice(context.Background(), 38.72, -9.14, Place{Locality: "Lisbon"}); err == nil {
		t.Fatal("want the store error")
	}
	out := buf.String()
	if out == "" {
		t.Fatal("expected the failure to be logged")
	}
	if strings.Contains(out, "38.72") || strings.Contains(out, "-9.14") {
		t.Fatalf("log leaks coordinates: %s", out)
	}
}
