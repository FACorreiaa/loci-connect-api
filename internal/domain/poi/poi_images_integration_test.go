//go:build integration

package poi

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The image search needs the city beside the name. Without it "Castelo de São
// Jorge" in Lisbon was given a photo of Elmina Castle in Ghana, which is also
// called São Jorge.
func TestPOIsWithoutImagesNamesTheCity(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)

	cityID := uuid.New()
	cityName := "ImageCity-" + uuid.NewString()[:8]
	insertTestCity(t, cityID, cityName)
	bare := insertRatedPOI(t, cityID, "Castelo de São Jorge", "castle", 10, false)
	pictured := insertRatedPOI(t, cityID, "Already Pictured", "museum", 10, false)
	insertCreditedImage(t, pictured, "https://img.example/pictured.jpg", 0)

	got, err := repo.POIsWithoutImages(ctx, cityID, 10)
	require.NoError(t, err)
	require.Len(t, got, 1, "a place that has a picture is not asked for again")
	assert.Equal(t, bare, got[0].ID)
	assert.Equal(t, "Castelo de São Jorge", got[0].Name)
	assert.Equal(t, cityName, got[0].City)
}
