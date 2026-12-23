//go:build integration

package geoplace

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

var testDB *pgxpool.Pool

func TestMain(m *testing.M) {
	testDB = testsupport.MustPool()
	testsupport.Main(m, nil)
}

func TestStore_Integration(t *testing.T) {
	ctx := context.Background()
	s := New(testDB)
	_, err := testDB.Exec(ctx, `DELETE FROM geo_places_version`)
	require.NoError(t, err)

	_, err = s.Place(ctx, 38.71, -9.14)
	require.ErrorIs(t, err, errNotLoaded, "an empty table is not the open sea")

	loaded, err := s.Sync(ctx)
	require.NoError(t, err)
	assert.True(t, loaded)
	loaded, err = s.Sync(ctx)
	require.NoError(t, err)
	assert.False(t, loaded, "the same files are not loaded twice")

	count := func() (towns, borders int) {
		require.NoError(t, testDB.QueryRow(ctx,
			`SELECT (SELECT COUNT(*) FROM geo_towns), (SELECT COUNT(*) FROM geo_borders)`).Scan(&towns, &borders))
		return towns, borders
	}
	towns, borders := count()
	assert.Greater(t, towns, 200_000)
	assert.Greater(t, borders, 1_000)

	_, err = testDB.Exec(ctx, `UPDATE geo_places_version SET version = 'older'`)
	require.NoError(t, err)
	loaded, err = s.Sync(ctx)
	require.NoError(t, err)
	assert.True(t, loaded, "other files replace what is there")
	townsAfter, bordersAfter := count()
	assert.Equal(t, towns, townsAfter)
	assert.Equal(t, borders, bordersAfter)

	for _, tc := range []struct {
		where         string
		lat, lon      float64
		town, country string
	}{
		{"Lisbon, Baixa", 38.71, -9.14, "Lisbon", "PT"},
		{"Lisbon, Parque das Nações", 38.768, -9.094, "Lisbon", "PT"},
		{"across the river from Lisbon", 38.678, -9.158, "Almada", "PT"},
		{"Sintra, which GeoNames puts elsewhere", 38.797, -9.390, "Sintra", "PT"},
		{"Porto, by the sea", 41.150, -8.675, "Porto", "PT"},
		{"across the river from Porto", 41.130, -8.612, "Vila Nova de Gaia", "PT"},
		{"Paris, Montmartre", 48.886, 2.343, "Paris", "FR"},
		{"London, Camden", 51.539, -0.143, "London", "GB"},
		{"Barcelona, Gràcia", 41.403, 2.157, "Barcelona", "ES"},
		// Borders.
		{"Badajoz", 38.878, -6.970, "Badajoz", "ES"},
		{"Elvas", 38.881, -7.163, "Elvas", "PT"},
		{"Tui", 42.047, -8.644, "Tui", "ES"},
		{"Valença, 2 km from Tui", 42.030, -8.644, "Valença", "PT"},
		{"Basel", 47.557, 7.589, "Basel", "CH"},
		{"Weil am Rhein, by Basel", 47.594, 7.611, "Weil am Rhein", "DE"},
		{"Vatican", 41.903, 12.453, "Vatican City", "VA"},
		{"Monaco", 43.738, 7.424, "Monaco", "MC"},
		// Towns the borders draw in the country next door, and their neighbours.
		{"Konstanz", 47.660, 9.175, "Konstanz", "DE"},
		{"Kreuzlingen, 2 km from Konstanz", 47.645, 9.178, "Kreuzlingen", "CH"},
		{"Irun", 43.338, -1.789, "Irun", "ES"},
		{"Hendaye, 3 km from Irun", 43.359, -1.774, "Hendaye", "FR"},
		{"Görlitz", 51.153, 14.987, "Görlitz", "DE"},
		{"Zgorzelec, across the river from Görlitz", 51.150, 15.008, "Zgorzelec", "PL"},
		{"Ferney-Voltaire", 46.256, 6.108, "Ferney-Voltaire", "FR"},
		// Overseas regions have codes of their own.
		{"Réunion", -20.882, 55.450, "Saint-Denis", "RE"},
		// None of the rows below were used to choose the rule.
		{"Coimbra", 40.208, -8.424, "Coimbra", "PT"},
		{"Faro", 37.016, -7.935, "Faro", "PT"},
		{"Braga", 41.550, -8.427, "Braga", "PT"},
		{"Ponta Delgada", 37.740, -25.668, "Ponta Delgada", "PT"},
		{"Seville, Triana", 37.383, -6.003, "Sevilla", "ES"},
		{"Valencia, the beach", 39.470, -0.325, "Valencia", "ES"},
		{"Naples", 40.851, 14.258, "Naples", "IT"},
		{"Florence", 43.773, 11.256, "Florence", "IT"},
		{"Munich, Schwabing", 48.163, 11.586, "Munich", "DE"},
		{"Vienna", 48.208, 16.372, "Vienna", "AT"},
		{"Prague, the castle", 50.090, 14.400, "Prague", "CZ"},
		{"Kraków", 50.061, 19.937, "Kraków", "PL"},
		{"Warsaw, Praga", 52.254, 21.036, "Warsaw", "PL"},
		{"Budapest, Buda", 47.497, 19.025, "Budapest", "HU"},
		{"Athens, Plaka", 37.972, 23.730, "Athens", "GR"},
		{"Dublin", 53.345, -6.264, "Dublin", "IE"},
		{"Edinburgh, Leith", 55.975, -3.170, "Edinburgh", "GB"},
		{"Stockholm", 59.325, 18.071, "Stockholm", "SE"},
		{"Marrakesh", 31.626, -7.989, "Marrakesh", "MA"},
		{"Kyoto, Gion", 35.004, 135.775, "Kyoto", "JP"},
		{"Bangkok", 13.750, 100.501, "Bangkok", "TH"},
		{"Rio, Copacabana", -22.971, -43.182, "Rio de Janeiro", "BR"},
		{"Chicago", 41.882, -87.628, "Chicago", "US"},
		{"Sydney, Bondi", -33.891, 151.277, "Sydney", "AU"},
	} {
		got, err := s.Place(ctx, tc.lat, tc.lon)
		require.NoError(t, err, tc.where)
		assert.Equal(t, tc.town, got.Locality, tc.where)
		assert.Equal(t, tc.country, got.CountryCode, tc.where)
		assert.NotEmpty(t, got.CountryName, tc.where)
		code, err := s.CountryCode(ctx, tc.lat, tc.lon)
		require.NoError(t, err, tc.where)
		assert.Equal(t, tc.country, code, tc.where)
	}

	lisbon, err := s.Place(ctx, 38.71, -9.14)
	require.NoError(t, err)
	assert.Equal(t, Place{Locality: "Lisbon", Region: "Lisbon", CountryCode: "PT", CountryName: "Portugal"}, lisbon)

	sea, err := s.Place(ctx, 38, -20)
	require.NoError(t, err)
	assert.Equal(t, Place{}, sea, "the open sea is nowhere, not an error")

	desert, err := s.Place(ctx, 25.5, 1.0)
	require.NoError(t, err)
	assert.Equal(t, Place{CountryCode: "DZ", CountryName: "Algeria"}, desert, "far from any town the country is still known")
}

// Every town's own position must come back in the country GeoNames gives it,
// whatever the coarse borders say.
func TestTownsAreInTheirCountry_Integration(t *testing.T) {
	ctx := context.Background()
	s := New(testDB)
	_, err := s.Sync(ctx)
	require.NoError(t, err)

	type town struct {
		ID       int64
		Name     string
		Country  string
		Lat, Lon float64
	}
	// One in a hundred, and a tenth of those on the wrong side of a border.
	rows, err := testDB.Query(ctx, `
        SELECT geonames_id, name, country_code, ST_Y(location::geometry), ST_X(location::geometry)
        FROM geo_towns WHERE geonames_id % CASE WHEN off_border THEN 10 ELSE 100 END = 0`)
	require.NoError(t, err)
	towns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[town])
	require.NoError(t, err)
	assert.Greater(t, len(towns), 2_000)

	var wrong []string
	start := time.Now()
	for _, x := range towns {
		code, err := s.CountryCode(ctx, x.Lat, x.Lon)
		require.NoError(t, err, x.Name)
		if code != x.Country {
			wrong = append(wrong, fmt.Sprintf("%s: %s, not %s", x.Name, code, x.Country))
		}
	}
	t.Logf("%d of %d towns in the wrong country; %s a lookup", len(wrong), len(towns), time.Since(start)/time.Duration(len(towns)))
	assert.LessOrEqual(t, len(wrong), len(towns)/200, wrong)
}
