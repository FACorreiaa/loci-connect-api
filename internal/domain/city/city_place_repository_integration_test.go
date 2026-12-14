//go:build integration

package city

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func placeRepo() *RepositoryImpl {
	return NewCityRepository(testCityDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// insertPlaceCity inserts a row directly, because SaveCity knows nothing of the
// new columns. A nil lat means no centre, as for a stub row.
func insertPlaceCity(t *testing.T, name string, lat, lon *float64, timezone *string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := testCityDB.QueryRow(context.Background(), `
        INSERT INTO cities (name, country, state_province, center_location, timezone)
        VALUES ($1, 'Portugal', $2,
                CASE WHEN $3::DOUBLE PRECISION IS NULL THEN NULL
                     ELSE ST_SetSRID(ST_MakePoint($4::DOUBLE PRECISION, $3::DOUBLE PRECISION), 4326) END,
                $5)
        RETURNING id`, name, uuid.NewString(), lat, lon, timezone).Scan(&id)
	require.NoError(t, err)
	return id
}

func fptr(f float64) *float64 { return &f }

func TestPlaceCity_NearestCity_Integration(t *testing.T) {
	ctx := context.Background()
	clearCityTables(t)
	t.Cleanup(func() { clearCityTables(t) })

	id := insertPlaceCity(t, "PlaceHeroTestCity Lisbon", fptr(38.7223), fptr(-9.1393), nil)

	got, err := placeRepo().NearestCity(ctx, 38.71, -9.13, 15)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, id, got.ID)
	assert.Equal(t, int64(0), got.GeoNamesID)
	assert.Equal(t, "", got.TimeZone)
	require.NotNil(t, got.Lat)
	assert.InDelta(t, 38.7223, *got.Lat, 0.0001)

	far, err := placeRepo().NearestCity(ctx, 40.00, -9.14, 15)
	require.NoError(t, err)
	assert.Nil(t, far)
}

func TestPlaceCity_FillCityGeo_Integration(t *testing.T) {
	ctx := context.Background()
	clearCityTables(t)
	t.Cleanup(func() { clearCityTables(t) })
	repo := placeRepo()

	id := insertPlaceCity(t, "PlaceHeroTestCity Fill", fptr(38.7223), fptr(-9.1393), nil)
	require.NoError(t, repo.FillCityGeo(ctx, id, 2267057, "Europe/Lisbon"))
	got, err := repo.PlaceCityByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, int64(2267057), got.GeoNamesID)
	assert.Equal(t, "Europe/Lisbon", got.TimeZone)

	// A second fill never overwrites.
	require.NoError(t, repo.FillCityGeo(ctx, id, 1, "Europe/Madrid"))
	got, err = repo.PlaceCityByID(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, int64(2267057), got.GeoNamesID)
	assert.Equal(t, "Europe/Lisbon", got.TimeZone)

	// A zone that tripaction set stays, while the missing id is still filled.
	zone := "Atlantic/Azores"
	set := insertPlaceCity(t, "PlaceHeroTestCity Azores", nil, nil, &zone)
	require.NoError(t, repo.FillCityGeo(ctx, set, 3372783, "Europe/Lisbon"))
	got, err = repo.PlaceCityByID(ctx, set)
	require.NoError(t, err)
	assert.Equal(t, "Atlantic/Azores", got.TimeZone)
	assert.Equal(t, int64(3372783), got.GeoNamesID)
	assert.Nil(t, got.Lat)

	missing, err := repo.PlaceCityByID(ctx, uuid.New())
	require.NoError(t, err)
	assert.Nil(t, missing)
}

func TestPlaceCity_PlaceCitiesByName_Integration(t *testing.T) {
	ctx := context.Background()
	clearCityTables(t)
	t.Cleanup(func() { clearCityTables(t) })

	// The stub is inserted first, so only the ordering can put the other first.
	stub := insertPlaceCity(t, "PlaceHeroTestCity Porto", nil, nil, nil)
	located := insertPlaceCity(t, "PlaceHeroTestCity Porto", fptr(41.1496), fptr(-8.6110), nil)

	got, err := placeRepo().PlaceCitiesByName(ctx, "placeherotestcity porto", 10)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, located, got[0].ID)
	assert.Equal(t, stub, got[1].ID)
}
