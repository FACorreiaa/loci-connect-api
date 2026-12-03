package poi

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// failingEmbedder is an embedding client whose query lane is down.
type failingEmbedder struct{ stubEmbeddingClient }

func (failingEmbedder) GenerateQueryEmbedding(context.Context, string) ([]float32, error) {
	return nil, errors.New("embedding provider down")
}

type findFixture struct {
	svc    *ServiceImpl
	repo   *MockPOIRepository
	cities *MockCityRepository
	llm    *fakeChatClient
	cityID uuid.UUID
}

// newFindFixture wires a service whose LLM client records every Generate call,
// so a test can prove the lookup never reached it.
func newFindFixture(emb *failingEmbedder) *findFixture {
	f := &findFixture{
		repo:   new(MockPOIRepository),
		cities: new(MockCityRepository),
		llm:    &fakeChatClient{},
		cityID: uuid.New(),
	}
	f.svc = &ServiceImpl{
		poiRepository: f.repo,
		cityRepo:      f.cities,
		aiClient:      f.llm,
		logger:        slog.New(slog.DiscardHandler),
	}
	if emb != nil {
		f.svc.embeddingService = *emb
	} else {
		f.svc.embeddingService = stubEmbeddingClient{}
	}
	return f
}

func (f *findFixture) knownCity() {
	f.cities.On("FindCityByNameAndCountry", mock.Anything, "Seville", "").
		Return(&locitypes.CityDetail{ID: f.cityID, Name: "Seville"}, nil)
}

func (f *findFixture) requireNothingGenerated(t *testing.T) {
	t.Helper()
	require.Zero(t, f.llm.callCount(), "FindPOIsInCity reached the LLM")
	f.repo.AssertNotCalled(t, "PersistGeneratedPOIs", mock.Anything, mock.Anything, mock.Anything)
	f.repo.AssertNotCalled(t, "SavePoi", mock.Anything, mock.Anything, mock.Anything)
	f.repo.AssertNotCalled(t, "UpsertPOIByIdentity", mock.Anything, mock.Anything, mock.Anything)
	f.cities.AssertNotCalled(t, "SaveCity", mock.Anything, mock.Anything)
}

func TestFindPOIsInCityNeverGenerates(t *testing.T) {
	ctx := context.Background()

	t.Run("unknown city", func(t *testing.T) {
		f := newFindFixture(nil)
		f.cities.On("FindCityByNameAndCountry", mock.Anything, "Atlantis", "").Return(nil, nil)

		got, err := f.svc.FindPOIsInCity(ctx, "El Rinconcillo", "Atlantis")
		require.NoError(t, err)
		require.Empty(t, got)
		f.requireNothingGenerated(t)
	})

	t.Run("known city, no match", func(t *testing.T) {
		f := newFindFixture(nil)
		f.knownCity()
		f.repo.On("SearchPOIsLexical", mock.Anything, f.cityID, "Nowhere Bar", 20).Return(nil, nil)
		f.repo.On("FindSimilarPOIsByCity", mock.Anything, mock.Anything, f.cityID, 20).Return(nil, nil)

		got, err := f.svc.FindPOIsInCity(ctx, "Nowhere Bar", "Seville")
		require.NoError(t, err)
		require.Empty(t, got)
		f.requireNothingGenerated(t)
	})

	t.Run("semantic lane error", func(t *testing.T) {
		f := newFindFixture(&failingEmbedder{})
		f.knownCity()
		f.repo.On("SearchPOIsLexical", mock.Anything, f.cityID, "Nowhere Bar", 20).Return(nil, nil)

		got, err := f.svc.FindPOIsInCity(ctx, "Nowhere Bar", "Seville")
		require.NoError(t, err)
		require.Empty(t, got)
		f.requireNothingGenerated(t)
	})
}

func TestFindPOIsInCityLexicalThenSemantic(t *testing.T) {
	ctx := context.Background()
	named := locitypes.POIDetailedInfo{ID: uuid.New(), Name: "Bar El Rinconcillo"}
	other := locitypes.POIDetailedInfo{ID: uuid.New(), Name: "Quiet Corner Cafe"}
	sem := locitypes.POIDetailedInfo{ID: uuid.New(), Name: "Semantic Pick"}

	t.Run("a lexical hit that names the query skips the semantic lane", func(t *testing.T) {
		f := newFindFixture(nil)
		f.knownCity()
		f.repo.On("SearchPOIsLexical", mock.Anything, f.cityID, "Rinconcillo", 20).
			Return([]LexicalHit{{POI: named}}, nil)

		got, err := f.svc.FindPOIsInCity(ctx, "Rinconcillo", "Seville")
		require.NoError(t, err)
		require.Equal(t, []locitypes.POIDetailedInfo{named}, got)
		f.repo.AssertNotCalled(t, "FindSimilarPOIsByCity", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("semantic results beat a lexical hit that does not name the query", func(t *testing.T) {
		f := newFindFixture(nil)
		f.knownCity()
		f.repo.On("SearchPOIsLexical", mock.Anything, f.cityID, "a quiet cafe", 20).
			Return([]LexicalHit{{POI: other}}, nil)
		f.repo.On("FindSimilarPOIsByCity", mock.Anything, mock.Anything, f.cityID, 20).
			Return([]locitypes.POIDetailedInfo{sem}, nil)

		got, err := f.svc.FindPOIsInCity(ctx, "a quiet cafe", "Seville")
		require.NoError(t, err)
		require.Equal(t, []locitypes.POIDetailedInfo{sem}, got)
	})

	t.Run("lexical results are used when semantic is empty", func(t *testing.T) {
		f := newFindFixture(nil)
		f.knownCity()
		f.repo.On("SearchPOIsLexical", mock.Anything, f.cityID, "a quiet cafe", 20).
			Return([]LexicalHit{{POI: other}}, nil)
		f.repo.On("FindSimilarPOIsByCity", mock.Anything, mock.Anything, f.cityID, 20).Return(nil, nil)

		got, err := f.svc.FindPOIsInCity(ctx, "a quiet cafe", "Seville")
		require.NoError(t, err)
		require.Equal(t, []locitypes.POIDetailedInfo{other}, got)
	})
}
