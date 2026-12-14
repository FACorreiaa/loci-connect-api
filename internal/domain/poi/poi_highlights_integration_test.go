//go:build integration

package poi

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func insertRatedPOI(t *testing.T, cityID uuid.UUID, name, category string, ratingCount int, verified bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(context.Background(), `
		INSERT INTO points_of_interest (id, city_id, name, category, rating_count, is_verified, location)
		VALUES ($1, $2, $3, $4, $5, $6, ST_SetSRID(ST_MakePoint(-9.14, 38.72), 4326))`,
		id, cityID, name, category, ratingCount, verified)
	require.NoError(t, err)
	return id
}

func insertCreditedImage(t *testing.T, poiID uuid.UUID, url string, position int) {
	t.Helper()
	_, err := testDB.Exec(context.Background(), `
		INSERT INTO poi_images (poi_id, url, licence, attribution, source_page_url, position)
		VALUES ($1, $2, 'CC BY-SA 4.0', 'An Author', 'https://commons.example/File:x', $3)`,
		poiID, url, position)
	require.NoError(t, err)
}

func TestHighlightsByCity(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)

	cityID := uuid.New()
	insertTestCity(t, cityID, "HighlightCity-"+uuid.NewString()[:8])
	otherCity := uuid.New()
	insertTestCity(t, otherCity, "HighlightOther-"+uuid.NewString()[:8])

	m50 := insertRatedPOI(t, cityID, "Museum 50", "museum", 50, false)
	m40 := insertRatedPOI(t, cityID, "Museum 40", "Museum", 40, false) // same category, other case
	m30 := insertRatedPOI(t, cityID, "Museum 30", "museum", 30, false)
	m20 := insertRatedPOI(t, cityID, "Museum 20", "museum", 20, false)
	insertRatedPOI(t, cityID, "Park Without Image", "park", 99, false)
	for i, id := range []uuid.UUID{m50, m40, m30, m20} {
		insertCreditedImage(t, id, "https://img.example/m"+string(rune('a'+i))+".jpg", 0)
	}
	foreign := insertRatedPOI(t, otherCity, "Elsewhere", "museum", 500, true)
	insertCreditedImage(t, foreign, "https://img.example/elsewhere.jpg", 0)

	t.Run("three per category, best first, with the credit", func(t *testing.T) {
		got, err := repo.HighlightsByCity(ctx, cityID, 12)
		require.NoError(t, err)
		require.Len(t, got, 3)
		assert.Equal(t, []uuid.UUID{m50, m40, m30}, []uuid.UUID{got[0].POIID, got[1].POIID, got[2].POIID})
		assert.Equal(t, "Museum 50", got[0].Name)
		assert.Equal(t, "museum", got[0].Category)
		assert.InDelta(t, 38.72, got[0].Lat, 1e-6)
		assert.InDelta(t, -9.14, got[0].Lon, 1e-6)
		assert.Equal(t, "https://img.example/ma.jpg", got[0].ImageURL)
		assert.Equal(t, "An Author", got[0].ImageAuthor)
		assert.Equal(t, "CC BY-SA 4.0", got[0].ImageLicence)
		assert.Equal(t, "https://commons.example/File:x", got[0].ImageSourceURL)
	})

	t.Run("limit applies", func(t *testing.T) {
		got, err := repo.HighlightsByCity(ctx, cityID, 2)
		require.NoError(t, err)
		require.Len(t, got, 2)
	})

	t.Run("a verified place ranks first", func(t *testing.T) {
		v := insertRatedPOI(t, cityID, "Verified New", "museum", 0, true)
		insertCreditedImage(t, v, "https://img.example/v.jpg", 0)
		got, err := repo.HighlightsByCity(ctx, cityID, 12)
		require.NoError(t, err)
		require.NotEmpty(t, got)
		assert.Equal(t, v, got[0].POIID)
	})

	t.Run("the first image by position is the one shown", func(t *testing.T) {
		c := uuid.New()
		insertTestCity(t, c, "HighlightImg-"+uuid.NewString()[:8])
		id := insertRatedPOI(t, c, "Two Pictures", "castle", 1, false)
		insertCreditedImage(t, id, "https://img.example/second.jpg", 2)
		insertCreditedImage(t, id, "https://img.example/first.jpg", 1)
		got, err := repo.HighlightsByCity(ctx, c, 12)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "https://img.example/first.jpg", got[0].ImageURL)
	})

	// uniq_poi_city_name makes two places with one name in one city
	// impossible, so id is a last resort that cannot be reached by a tie on
	// name. This pins what can be: places equal on every quality column come
	// back in name order, the same on every call, and the cut at three per
	// category keeps the same ones.
	t.Run("equal quality is ordered by name, every time", func(t *testing.T) {
		c := uuid.New()
		insertTestCity(t, c, "HighlightTie-"+uuid.NewString()[:8])
		for _, n := range []string{"Delta", "Bravo", "Echo", "Alpha", "Charlie"} {
			insertCreditedImage(t, insertRatedPOI(t, c, n, "museum", 5, false), "https://img.example/"+n+".jpg", 0)
		}
		for range 5 {
			got, err := repo.HighlightsByCity(ctx, c, 12)
			require.NoError(t, err)
			require.Len(t, got, 3)
			assert.Equal(t, []string{"Alpha", "Bravo", "Charlie"}, []string{got[0].Name, got[1].Name, got[2].Name})
		}
	})

	t.Run("a city with nothing is an empty slice", func(t *testing.T) {
		c := uuid.New()
		insertTestCity(t, c, "HighlightEmpty-"+uuid.NewString()[:8])
		got, err := repo.HighlightsByCity(ctx, c, 12)
		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})
}
