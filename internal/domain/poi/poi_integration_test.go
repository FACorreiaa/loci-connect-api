//go:build integration

package poi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	cityrepo "github.com/FACorreiaa/loci-connect-api/internal/domain/city"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	"github.com/FACorreiaa/loci-connect-api/pkg/cachestore"
	"github.com/FACorreiaa/loci-connect-api/pkg/config"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	testDB      *pgxpool.Pool
	testService Service
)

// stubDiscover satisfies the discoverRepo dependency of NewServiceImpl.
type stubDiscover struct{}

func (stubDiscover) TrackSearch(_ context.Context, _ uuid.UUID, _, _, _ string, _ int) error {
	return nil
}

// offlineEmbedder stands in for the embedding provider, which these tests must
// never reach. Every call fails, as a real client with a dummy key would, so
// the semantic search lane errors and background embedding logs and moves on.
type offlineEmbedder struct{}

var errNoEmbeddings = errors.New("no embedding provider in tests")

func (offlineEmbedder) GenerateQueryEmbedding(context.Context, string) ([]float32, error) {
	return nil, errNoEmbeddings
}

func (offlineEmbedder) GeneratePOIEmbedding(context.Context, string, string, string) ([]float32, error) {
	return nil, errNoEmbeddings
}

func (offlineEmbedder) GenerateCityEmbedding(context.Context, string, string, string) ([]float32, error) {
	return nil, errNoEmbeddings
}

func (offlineEmbedder) GenerateUserPreferenceEmbedding(context.Context, []string, map[string]string) ([]float32, error) {
	return nil, errNoEmbeddings
}

func (offlineEmbedder) BatchGenerateEmbeddings(context.Context, []string) ([][]float32, error) {
	return nil, errNoEmbeddings
}

func (offlineEmbedder) Close() {}

func TestMain(m *testing.M) {
	testDB = testsupport.MustPool()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	realRepo := NewRepository(testDB, logger)
	cityRepo := cityrepo.NewCityRepository(testDB, logger)
	appCache, err := cachestore.New(cachestore.Config{}, logger)
	if err != nil {
		panic(fmt.Sprintf("failed to init test cache: %v", err))
	}
	// Nothing here may reach a provider. The key is a fixed dummy, never one
	// from the environment, and the embedder is a stub whose query lane fails:
	// with a nil embedder the service built a real Gemini client, and a search
	// test then sent a request to Google.
	testService = NewServiceImpl(realRepo, offlineEmbedder{}, cityRepo, stubDiscover{}, config.AIConfig{
		Provider:       config.AIProviderGemini,
		APIKey:         "test-key",
		Model:          "gemini-1.5-flash",
		EmbeddingModel: "gemini-embedding-exp-03-07",
		MaxRetries:     3,
	}, nil, appCache, logger)
	testsupport.Main(m, func() { _ = appCache.Close() })
}

func clearFavouritesTable(t *testing.T) {
	t.Helper()
	_, err := testDB.Exec(context.Background(), "DELETE FROM user_favorite_pois")
	require.NoError(t, err, "Failed to clear user_favorite_pois table")
}

func insertTestUser(t *testing.T, id uuid.UUID) {
	t.Helper()
	email := "poi-" + id.String() + "@example.com"
	_, err := testDB.Exec(context.Background(),
		"INSERT INTO users (id, email) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING", id, email)
	require.NoError(t, err)
}

func insertTestCity(t *testing.T, id uuid.UUID, name string) {
	t.Helper()
	_, err := testDB.Exec(context.Background(),
		"INSERT INTO cities (id, name, country) VALUES ($1, $2, $3) ON CONFLICT (id) DO NOTHING",
		id, name, "Testland")
	require.NoError(t, err)
}

// insertTestPOI seeds a minimal points_of_interest row (name + PostGIS location
// are the only NOT NULL columns without defaults).
func insertTestPOI(t *testing.T, id uuid.UUID, name string, cityID uuid.UUID, lat, lon float64) {
	t.Helper()
	_, err := testDB.Exec(context.Background(),
		"INSERT INTO points_of_interest (id, city_id, name, location) VALUES ($1, $2, $3, ST_SetSRID(ST_MakePoint($4, $5), 4326)) ON CONFLICT (id) DO NOTHING",
		id, cityID, name, lon, lat)
	require.NoError(t, err)
}

func TestPOIServiceImpl_Favourites_Integration(t *testing.T) {
	ctx := context.Background()
	userID := uuid.New()
	poiID := uuid.New()
	cityID := uuid.New()

	insertTestUser(t, userID)
	insertTestCity(t, cityID, "Fav City")
	insertTestPOI(t, poiID, "Favourite Test POI 1", cityID, 1.0, 1.0)

	t.Run("Add and Get Favourite POI", func(t *testing.T) {
		clearFavouritesTable(t)

		favID, err := testService.AddPoiToFavourites(ctx, userID, poiID, false)
		require.NoError(t, err)
		assert.NotEqual(t, uuid.Nil, favID)

		favourites, err := testService.GetFavouritePOIsByUserID(ctx, userID)
		require.NoError(t, err)
		require.Len(t, favourites, 1)
		assert.Equal(t, poiID, favourites[0].ID)
		assert.Equal(t, "Favourite Test POI 1", favourites[0].Name)
	})

	t.Run("Remove Favourite POI", func(t *testing.T) {
		clearFavouritesTable(t)
		_, err := testService.AddPoiToFavourites(ctx, userID, poiID, false)
		require.NoError(t, err)

		err = testService.RemovePoiFromFavourites(ctx, userID, poiID, false)
		require.NoError(t, err)

		favourites, err := testService.GetFavouritePOIsByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Empty(t, favourites)
	})

	t.Run("Get Favourites for user with no favourites", func(t *testing.T) {
		clearFavouritesTable(t)
		otherUserID := uuid.New()
		insertTestUser(t, otherUserID)

		favourites, err := testService.GetFavouritePOIsByUserID(ctx, otherUserID)
		require.NoError(t, err)
		assert.Empty(t, favourites)
	})
}

func TestPOIServiceImpl_GetPOIsByCityID_Integration(t *testing.T) {
	ctx := context.Background()
	cityID1 := uuid.New()
	cityID2 := uuid.New()

	insertTestCity(t, cityID1, "CityWithPOIs")
	insertTestCity(t, cityID2, "CityWithoutPOIs")

	poiA := uuid.New()
	poiB := uuid.New()
	insertTestPOI(t, poiA, "City1 POI A", cityID1, 10.0, 10.0)
	insertTestPOI(t, poiB, "City1 POI B", cityID1, 10.1, 10.1)

	t.Run("Get POIs for city with POIs", func(t *testing.T) {
		pois, err := testService.GetPOIsByCityID(ctx, cityID1)
		require.NoError(t, err)
		require.Len(t, pois, 2)

		found := map[uuid.UUID]bool{}
		for _, p := range pois {
			found[p.ID] = true
		}
		assert.True(t, found[poiA], "POI A should be found")
		assert.True(t, found[poiB], "POI B should be found")
	})

	t.Run("Get POIs for city with no POIs", func(t *testing.T) {
		pois, err := testService.GetPOIsByCityID(ctx, cityID2)
		require.NoError(t, err)
		assert.Empty(t, pois)
	})
}
