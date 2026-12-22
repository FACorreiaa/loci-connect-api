package poi

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types" // Ensure this path is correct
	"github.com/FACorreiaa/loci-connect-api/pkg/cachestore"
	"github.com/FACorreiaa/loci-connect-api/pkg/config"
)

func testGeminiConfig() config.AIConfig {
	apiKey := os.Getenv("GEMINI_API_KEY")
	if apiKey == "" {
		apiKey = "test-key"
	}
	model := os.Getenv("GEMINI_MODEL")
	if model == "" {
		model = "gemini-1.5-flash"
	}
	return config.AIConfig{
		Provider:       config.AIProviderGemini,
		APIKey:         apiKey,
		Model:          model,
		EmbeddingModel: "gemini-embedding-exp-03-07",
		MaxRetries:     3,
	}
}

type MockCityRepository struct {
	mock.Mock
}

func (m *MockCityRepository) GetCity(ctx context.Context, lat, lon float64) (uuid.UUID, string, error) {
	args := m.Called(ctx, lat, lon)
	return args.Get(0).(uuid.UUID), args.Get(1).(string), args.Error(2)
}

func (m *MockCityRepository) SaveCity(ctx context.Context, city locitypes.CityDetail) (uuid.UUID, error) {
	args := m.Called(ctx, city)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockCityRepository) FindCityByNameAndCountry(ctx context.Context, name, country string) (*locitypes.CityDetail, error) {
	args := m.Called(ctx, name, country)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.CityDetail), args.Error(1)
}

type stubDiscoverRepo struct{}

func (stubDiscoverRepo) TrackSearch(_ context.Context, _ uuid.UUID, _, _, _ string, _ int) error {
	return nil
}

type stubEmbeddingClient struct{}

// BatchGenerateEmbeddings implements genai_sdk.EmbeddingClient.
func (s stubEmbeddingClient) BatchGenerateEmbeddings(_ context.Context, _ []string) ([][]float32, error) {
	panic("unimplemented")
}

// Close implements genai_sdk.EmbeddingClient.
func (s stubEmbeddingClient) Close() {
	panic("unimplemented")
}

// GenerateCityEmbedding implements genai_sdk.EmbeddingClient.
func (s stubEmbeddingClient) GenerateCityEmbedding(_ context.Context, _, country, description string) ([]float32, error) {
	panic("unimplemented")
}

// GenerateUserPreferenceEmbedding implements genai_sdk.EmbeddingClient.
func (s stubEmbeddingClient) GenerateUserPreferenceEmbedding(ctx context.Context, interests []string, preferences map[string]string) ([]float32, error) {
	panic("unimplemented")
}

func (stubEmbeddingClient) GenerateQueryEmbedding(_ context.Context, _ string) ([]float32, error) {
	return nil, nil
}

func (stubEmbeddingClient) GeneratePOIEmbedding(_ context.Context, _, _, _ string) ([]float32, error) {
	return nil, nil
}

func (m *MockCityRepository) GetCityByID(ctx context.Context, cityID uuid.UUID) (*locitypes.CityDetail, error) {
	args := m.Called(ctx, cityID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.CityDetail), args.Error(1)
}

func (m *MockCityRepository) FindSimilarCities(ctx context.Context, queryEmbedding []float32, limit int) ([]locitypes.CityDetail, error) {
	args := m.Called(ctx, queryEmbedding, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.CityDetail), args.Error(1)
}

func (m *MockCityRepository) UpdateCityEmbedding(ctx context.Context, cityID uuid.UUID, embedding []float32) error {
	args := m.Called(ctx, cityID, embedding)
	return args.Error(0)
}

func (m *MockCityRepository) GetCitiesWithoutEmbeddings(ctx context.Context, limit int) ([]locitypes.CityDetail, error) {
	args := m.Called(ctx, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.CityDetail), args.Error(1)
}

func (m *MockCityRepository) GetCityIDByName(ctx context.Context, cityName string) (uuid.UUID, error) {
	args := m.Called(ctx, cityName)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockCityRepository) FindCityByFuzzyName(ctx context.Context, name string) (*locitypes.CityDetail, error) {
	args := m.Called(ctx, name)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.CityDetail), args.Error(1)
}

func (m *MockCityRepository) GetAllCities(ctx context.Context) ([]locitypes.CityDetail, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.CityDetail), args.Error(1)
}

func (m *MockCityRepository) SearchCitiesByName(ctx context.Context, query string, limit int) ([]locitypes.CityDetail, error) {
	args := m.Called(ctx, query, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.CityDetail), args.Error(1)
}

func (m *MockCityRepository) FindCityCandidates(ctx context.Context, name string, limit int) ([]locitypes.CityDetail, error) {
	args := m.Called(ctx, name, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.CityDetail), args.Error(1)
}

func (m *MockCityRepository) EnrichCity(ctx context.Context, cityID uuid.UUID, lat, lon float64, country, stateProvince string) error {
	args := m.Called(ctx, cityID, lat, lon, country, stateProvince)
	return args.Error(0)
}

func (m *MockCityRepository) FindCityNear(ctx context.Context, lat, lon, radiusKm float64) (*locitypes.CityDetail, error) {
	args := m.Called(ctx, lat, lon, radiusKm)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.CityDetail), args.Error(1)
}

// MockPOIRepository is a mock implementation of POIRepository
type MockPOIRepository struct {
	mock.Mock
}

func (m *MockPOIRepository) GetPOIsByLocationAndDistanceWithCategory(_ context.Context, _, _, _ float64, _ string) ([]locitypes.POIDetailedInfo, error) {
	panic("implement me")
}

func (m *MockPOIRepository) SavePoi(ctx context.Context, poi locitypes.POIDetailedInfo, cityID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, poi, cityID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) UpsertPOIByIdentity(ctx context.Context, poi locitypes.POIDetailedInfo, cityID uuid.UUID) (uuid.UUID, bool, error) {
	args := m.Called(ctx, poi, cityID)
	return args.Get(0).(uuid.UUID), args.Bool(1), args.Error(2)
}

// PersistGeneratedPOIs is called on the LLM search fallback. It is best-effort by
// design, so the mock stays permissive: tests that do not care about POI identity
// should not have to set an expectation for it.
func (m *MockPOIRepository) PersistGeneratedPOIs(ctx context.Context, pois []locitypes.POIDetailedInfo, cityID uuid.UUID) PersistResult {
	for _, c := range m.ExpectedCalls {
		if c.Method == "PersistGeneratedPOIs" {
			args := m.Called(ctx, pois, cityID)
			return args.Get(0).(PersistResult)
		}
	}
	return PersistResult{}
}

func (m *MockPOIRepository) FindPoiByNameAndCity(ctx context.Context, name string, cityID uuid.UUID) (*locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, name, cityID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) GetPOIsByCityAndDistance(ctx context.Context, cityID uuid.UUID, userLocation locitypes.UserLocation) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, cityID, userLocation)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) GetPOIsByLocationAndDistance(ctx context.Context, lat, lon, radiusMeters float64) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, lat, lon, radiusMeters)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) GetPOIsByLocationAndDistanceWithFilters(ctx context.Context, lat, lon, radiusMeters float64, filters map[string]string) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, lat, lon, radiusMeters, filters)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) AddPoiToFavourites(ctx context.Context, userID, poiID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, userID, poiID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) AddLLMPoiToFavourite(ctx context.Context, userID, llmPoiID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, userID, llmPoiID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) CheckPoiExists(ctx context.Context, poiID uuid.UUID) (bool, error) {
	args := m.Called(ctx, poiID)
	return args.Get(0).(bool), args.Error(1)
}

func (m *MockPOIRepository) RemovePoiFromFavourites(ctx context.Context, userID, poiID uuid.UUID) error {
	args := m.Called(ctx, poiID, userID)
	return args.Error(0)
}

func (m *MockPOIRepository) CheckLlmPoiExists(ctx context.Context, llmPoiID uuid.UUID) (bool, error) {
	args := m.Called(ctx, llmPoiID)
	return args.Get(0).(bool), args.Error(1)
}

func (m *MockPOIRepository) RemoveLLMPoiFromFavourite(ctx context.Context, userID, llmPoiID uuid.UUID) error {
	args := m.Called(ctx, userID, llmPoiID)
	return args.Error(0)
}

func (m *MockPOIRepository) GetFavouritePOIsByUserID(ctx context.Context, userID uuid.UUID) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, userID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) GetFavouritePOIsByUserIDPaginated(ctx context.Context, userID uuid.UUID, limit, offset int) ([]locitypes.POIDetailedInfo, int, error) {
	args := m.Called(ctx, userID, limit, offset)
	if args.Get(0) == nil {
		return nil, 0, args.Error(2)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Get(1).(int), args.Error(2)
}

func (m *MockPOIRepository) GetPOIsByCityID(ctx context.Context, cityID uuid.UUID) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, cityID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) GetPOIByID(ctx context.Context, poiID uuid.UUID) (*locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, poiID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) FindPOIDetails(ctx context.Context, cityID uuid.UUID, lat, lon, tolerance float64) (*locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, cityID, lat, lon, tolerance)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) SavePOIDetails(ctx context.Context, poi locitypes.POIDetailedInfo, cityID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, poi, cityID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) SearchPOIs(ctx context.Context, filter locitypes.POIFilter) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, filter)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) FindSimilarPOIs(ctx context.Context, queryEmbedding []float32, limit int) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, queryEmbedding, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) FindSimilarPOIsByCity(ctx context.Context, queryEmbedding []float32, cityID uuid.UUID, limit int) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, queryEmbedding, cityID, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) SearchPOIsHybrid(ctx context.Context, filter locitypes.POIFilter, queryEmbedding []float32, semanticWeight float64) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, filter, queryEmbedding, semanticWeight)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) SearchPOIsLexical(ctx context.Context, cityID uuid.UUID, query string, limit int) ([]LexicalHit, error) {
	args := m.Called(ctx, cityID, query, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]LexicalHit), args.Error(1)
}

func (m *MockPOIRepository) UpdatePOIEmbedding(ctx context.Context, poiID uuid.UUID, embedding []float32) error {
	args := m.Called(ctx, poiID, embedding)
	return args.Error(0)
}

func (m *MockPOIRepository) GetPOIsWithoutEmbeddings(ctx context.Context, limit int) ([]locitypes.POIDetailedInfo, error) {
	args := m.Called(ctx, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.POIDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) FindHotelDetails(ctx context.Context, cityID uuid.UUID, lat, lon, tolerance float64) ([]locitypes.HotelDetailedInfo, error) {
	args := m.Called(ctx, cityID, lat, lon, tolerance)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.HotelDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) SaveHotelDetails(ctx context.Context, hotel locitypes.HotelDetailedInfo, cityID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, hotel, cityID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) GetHotelByID(ctx context.Context, hotelID uuid.UUID) (*locitypes.HotelDetailedInfo, error) {
	args := m.Called(ctx, hotelID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.HotelDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) FindRestaurantDetails(ctx context.Context, cityID uuid.UUID, lat, lon, tolerance float64, preferences *locitypes.RestaurantUserPreferences) ([]locitypes.RestaurantDetailedInfo, error) {
	args := m.Called(ctx, cityID, lat, lon, tolerance, preferences)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.RestaurantDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) SaveRestaurantDetails(ctx context.Context, restaurant locitypes.RestaurantDetailedInfo, cityID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, restaurant, cityID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) GetRestaurantByID(ctx context.Context, restaurantID uuid.UUID) (*locitypes.RestaurantDetailedInfo, error) {
	args := m.Called(ctx, restaurantID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.RestaurantDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) GetItinerary(ctx context.Context, userID, itineraryID uuid.UUID) (*locitypes.UserSavedItinerary, error) {
	args := m.Called(ctx, userID, itineraryID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.UserSavedItinerary), args.Error(1)
}

func (m *MockPOIRepository) GetItineraries(ctx context.Context, userID uuid.UUID, page, pageSize int) ([]locitypes.UserSavedItinerary, int, error) {
	args := m.Called(ctx, userID, page, pageSize)
	if args.Get(0) == nil {
		return nil, 0, args.Error(2)
	}
	return args.Get(0).([]locitypes.UserSavedItinerary), args.Get(1).(int), args.Error(2)
}

func (m *MockPOIRepository) GetItineraryByUserIDAndCityID(ctx context.Context, userID, cityID uuid.UUID) (*locitypes.UserSavedItinerary, error) {
	args := m.Called(ctx, userID, cityID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.UserSavedItinerary), args.Error(1)
}

func (m *MockPOIRepository) UpdateItinerary(ctx context.Context, userID, itineraryID uuid.UUID, updates locitypes.UpdateItineraryRequest) (*locitypes.UserSavedItinerary, error) {
	args := m.Called(ctx, userID, itineraryID, updates)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*locitypes.UserSavedItinerary), args.Error(1)
}

func (m *MockPOIRepository) SaveItinerary(ctx context.Context, userID, cityID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, userID, cityID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) SaveItineraryPOIs(ctx context.Context, itineraryID uuid.UUID, pois []locitypes.POIDetailedInfo) error {
	args := m.Called(ctx, itineraryID, pois)
	return args.Error(0)
}

func (m *MockPOIRepository) SavePOItoPointsOfInterest(ctx context.Context, poi locitypes.POIDetailedInfo, cityID uuid.UUID) (uuid.UUID, error) {
	args := m.Called(ctx, poi, cityID)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) CityExists(ctx context.Context, cityID uuid.UUID) (bool, error) {
	args := m.Called(ctx, cityID)
	return args.Get(0).(bool), args.Error(1)
}

func (m *MockPOIRepository) CalculateDistancePostGIS(ctx context.Context, userLat, userLon, poiLat, poiLon float64) (float64, error) {
	args := m.Called(ctx, userLat, userLon, poiLat, poiLon)
	return args.Get(0).(float64), args.Error(1)
}

func (m *MockPOIRepository) SaveLlmPoisToDatabase(ctx context.Context, userID uuid.UUID, pois []locitypes.POIDetailedInfo, genAIResponse *locitypes.GenAIResponse, llmInteractionID uuid.UUID) error {
	args := m.Called(ctx, userID, pois, genAIResponse, llmInteractionID)
	return args.Error(0)
}

func (m *MockPOIRepository) SaveLlmInteraction(ctx context.Context, interaction *locitypes.LlmInteraction) (uuid.UUID, error) {
	args := m.Called(ctx, interaction)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) CreateLLMPOI(ctx context.Context, poiData *locitypes.POIDetailedInfo) (uuid.UUID, error) {
	args := m.Called(ctx, poiData)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) FindLLMPOIByNameAndCity(ctx context.Context, name, city string) (uuid.UUID, error) {
	args := m.Called(ctx, name, city)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) FindLLMPOIByName(ctx context.Context, name string) (uuid.UUID, error) {
	args := m.Called(ctx, name)
	return args.Get(0).(uuid.UUID), args.Error(1)
}

func (m *MockPOIRepository) RemoveLLMPoiFromFavouriteByName(ctx context.Context, userID uuid.UUID, poiName string) error {
	args := m.Called(ctx, userID, poiName)
	return args.Error(0)
}

func (m *MockPOIRepository) POIsDueForImageCheck(ctx context.Context, cityID uuid.UUID, limit int) ([]ImageCheck, error) {
	args := m.Called(ctx, cityID, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]ImageCheck), args.Error(1)
}

func (m *MockPOIRepository) RecordImageCheck(ctx context.Context, poiID uuid.UUID, outcome ImageCheckOutcome, images []POIImage) error {
	args := m.Called(ctx, poiID, outcome, images)
	return args.Error(0)
}

func (m *MockPOIRepository) ImagesForPOI(ctx context.Context, poiID uuid.UUID) ([]POIImage, error) {
	args := m.Called(ctx, poiID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]POIImage), args.Error(1)
}

func (m *MockPOIRepository) ImagesForPOIs(ctx context.Context, poiIDs []uuid.UUID) (map[uuid.UUID][]POIImage, error) {
	args := m.Called(ctx, poiIDs)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(map[uuid.UUID][]POIImage), args.Error(1)
}

func (m *MockPOIRepository) POIIDsMissingEmbeddings(ctx context.Context, poiIDs []uuid.UUID) ([]uuid.UUID, error) {
	args := m.Called(ctx, poiIDs)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]uuid.UUID), args.Error(1)
}

// Helper to setup service with mock repository
func setupPOIServiceTest(t *testing.T) (*ServiceImpl, *MockPOIRepository, *MockCityRepository) {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug})) // or io.Discard
	mockRepo := new(MockPOIRepository)
	mockCityRepo := new(MockCityRepository)
	embeddingService := stubEmbeddingClient{}
	appCache, err := cachestore.New(cachestore.Config{}, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = appCache.Close() })
	service := NewServiceImpl(mockRepo, embeddingService, mockCityRepo, stubDiscoverRepo{}, testGeminiConfig(), nil, appCache, logger)
	return service, mockRepo, mockCityRepo
}

func TestPOIServiceImpl_AddPoiToFavourites(t *testing.T) {
	if os.Getenv("RUN_FULL_TESTS") == "" {
		t.Skip("Skipping POI service tests until external dependencies are configured")
	}
	service, mockRepo, _ := setupPOIServiceTest(t)
	ctx := context.Background()
	userID := uuid.New()
	poiID := uuid.New()
	expectedFavouriteID := uuid.New()

	t.Run("success", func(t *testing.T) {
		mockRepo.On("AddPoiToFavourites", ctx, userID, poiID).Return(expectedFavouriteID, nil).Once()

		favID, err := service.AddPoiToFavourites(ctx, userID, poiID, true)
		require.NoError(t, err)
		assert.Equal(t, expectedFavouriteID, favID)
		mockRepo.AssertExpectations(t)
	})

	t.Run("repository error", func(t *testing.T) {
		expectedErr := errors.New("db error")
		mockRepo.On("AddPoiToFavourites", ctx, userID, poiID).Return(uuid.Nil, expectedErr).Once()

		_, err := service.AddPoiToFavourites(ctx, userID, poiID, true)
		require.Error(t, err)
		assert.EqualError(t, err, expectedErr.Error()) // Service just passes through the error
		mockRepo.AssertExpectations(t)
	})
}

func (m *MockPOIRepository) FindHotelsNear(ctx context.Context, lat, lon, radiusMeters float64, limit int) ([]locitypes.HotelDetailedInfo, error) {
	args := m.Called(ctx, lat, lon, radiusMeters, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.HotelDetailedInfo), args.Error(1)
}

func (m *MockPOIRepository) FindRestaurantsNear(ctx context.Context, lat, lon, radiusMeters float64, limit int) ([]locitypes.RestaurantDetailedInfo, error) {
	args := m.Called(ctx, lat, lon, radiusMeters, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]locitypes.RestaurantDetailedInfo), args.Error(1)
}
