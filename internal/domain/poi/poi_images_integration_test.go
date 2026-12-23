//go:build integration

package poi

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// imageCity makes a city of its own for a test, so its queue is its own too.
func imageCity(t *testing.T) (uuid.UUID, string) {
	t.Helper()
	id, name := uuid.New(), "ImageCity-"+uuid.NewString()[:8]
	insertTestCity(t, id, name)
	return id, name
}

func ageImageCheck(t *testing.T, poiID uuid.UUID, age time.Duration) {
	t.Helper()
	tag, err := testDB.Exec(context.Background(),
		`UPDATE poi_image_checks SET checked_at = NOW() - make_interval(secs => $2) WHERE poi_id = $1`,
		poiID, age.Seconds())
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
}

func dueIDs(t *testing.T, repo *RepositoryImpl, cityID uuid.UUID, limit int) []uuid.UUID {
	t.Helper()
	due, err := repo.POIsDueForImageCheck(context.Background(), cityID, limit)
	require.NoError(t, err)
	ids := make([]uuid.UUID, 0, len(due))
	for _, d := range due {
		ids = append(ids, d.POIID)
	}
	return ids
}

func imageURLs(t *testing.T, repo *RepositoryImpl, poiID uuid.UUID) []string {
	t.Helper()
	images, err := repo.ImagesForPOI(context.Background(), poiID)
	require.NoError(t, err)
	urls := make([]string, 0, len(images))
	for _, img := range images {
		urls = append(urls, img.URL)
	}
	return urls
}

func foundImage(poiID uuid.UUID, url string) []POIImage {
	return []POIImage{{
		POIID: poiID, URL: url, Source: "wikimedia", Licence: "CC0",
		Attribution: "Someone", SourcePageURL: "https://commons.example/File:new",
	}}
}

// The image search needs the city beside the name. Without it "Castelo de São
// Jorge" in Lisbon was given a photo of Elmina Castle in Ghana, which is also
// called São Jorge.
func TestPOIsDueForImageCheckNamesTheCity(t *testing.T) {
	repo := NewRepository(testDB, nil)
	cityID, cityName := imageCity(t)
	bare := insertRatedPOI(t, cityID, "Castelo de São Jorge", "castle", 10, false)

	due, err := repo.POIsDueForImageCheck(context.Background(), cityID, 10)
	require.NoError(t, err)
	want := ImageCheck{POIID: bare, Name: "Castelo de São Jorge", City: cityName, Latitude: 38.72, Longitude: -9.14}
	assert.Equal(t, []ImageCheck{want}, due)

	t.Run("and the wikidata item, once the map check has matched it", func(t *testing.T) {
		_, err := testDB.Exec(context.Background(), `
			INSERT INTO place_verifications (poi_id, status, wikidata_id, lat, lon, checked_at, expires_at)
			VALUES ($1, 'matched', 'Q636780', 38.71, -9.13, NOW(), NOW())`, bare.String())
		require.NoError(t, err)
		due, err := repo.POIsDueForImageCheck(context.Background(), cityID, 10)
		require.NoError(t, err)
		want.WikidataID = "Q636780"
		assert.Equal(t, []ImageCheck{want}, due)
	})
}

// A photo that may show another place is on screen until its look-up works, so a
// failed one must not wait behind every place that has no photo.
func TestFailedCheckOfAStoredPhotoComesFirstTheNextNight(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)
	cityID, _ := imageCity(t)
	insertRatedPOI(t, cityID, "Never Looked Up", "bar", 0, false)
	castle := insertRatedPOI(t, cityID, "Castelo de São Jorge", "castle", 10, false)
	insertCreditedImage(t, castle, "https://img.example/elmina.jpg", 0)
	require.NoError(t, repo.RecordImageCheck(ctx, castle, ImageCheckFailed, nil))

	assert.NotContains(t, dueIDs(t, repo, cityID, 10), castle, "not twice in one night")
	ageImageCheck(t, castle, 24*time.Hour)
	assert.Equal(t, []uuid.UUID{castle}, dueIDs(t, repo, cityID, 1))
}

// The job used to take the oldest places without a photo and remember nothing,
// so it asked about the same ones every night and never reached the rest.
func TestPOIsDueForImageCheckMovesOn(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)
	cityID, _ := imageCity(t)
	first := insertRatedPOI(t, cityID, "First", "bar", 0, false)
	second := insertRatedPOI(t, cityID, "Second", "bar", 0, false)
	_, err := testDB.Exec(ctx, `UPDATE points_of_interest SET created_at = NOW() - INTERVAL '1 day' WHERE id = $1`, first)
	require.NoError(t, err)

	require.Equal(t, []uuid.UUID{first}, dueIDs(t, repo, cityID, 1))
	require.NoError(t, repo.RecordImageCheck(ctx, first, ImageCheckNone, nil))
	assert.Equal(t, []uuid.UUID{second}, dueIDs(t, repo, cityID, 1))
	require.NoError(t, repo.RecordImageCheck(ctx, second, ImageCheckFailed, nil))
	assert.Empty(t, dueIDs(t, repo, cityID, 10))

	t.Run("a failure is tried again the next night, a miss after months", func(t *testing.T) {
		ageImageCheck(t, first, 24*time.Hour)
		ageImageCheck(t, second, 24*time.Hour)
		assert.Equal(t, []uuid.UUID{second}, dueIDs(t, repo, cityID, 10))
		ageImageCheck(t, first, 91*24*time.Hour)
		assert.ElementsMatch(t, []uuid.UUID{first, second}, dueIDs(t, repo, cityID, 10))
	})

	t.Run("a place not asked about yet goes before a retry", func(t *testing.T) {
		third := insertRatedPOI(t, cityID, "Third", "bar", 0, false)
		assert.Equal(t, []uuid.UUID{third}, dueIDs(t, repo, cityID, 1))
	})
}

// Photos stored before the search used the city are each looked up once more.
func TestStoredPhotoIsCheckedOnceWithTheCity(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)
	cityID, _ := imageCity(t)
	insertRatedPOI(t, cityID, "No Photo", "bar", 0, false)
	castle := insertRatedPOI(t, cityID, "Castelo de São Jorge", "castle", 10, false)
	insertCreditedImage(t, castle, "https://img.example/elmina.jpg", 0)

	due, err := repo.POIsDueForImageCheck(ctx, cityID, 1)
	require.NoError(t, err)
	require.Len(t, due, 1)
	assert.Equal(t, castle, due[0].POIID, "a photo people see now is checked first")
	assert.True(t, due[0].HasImage)

	require.NoError(t, repo.RecordImageCheck(ctx, castle, ImageCheckFound, foundImage(castle, "https://img.example/lisbon.jpg")))
	assert.Equal(t, []string{"https://img.example/lisbon.jpg"}, imageURLs(t, repo, castle))
	ageImageCheck(t, castle, 365*24*time.Hour)
	assert.NotContains(t, dueIDs(t, repo, cityID, 10), castle)
}

// Only a better photo removes a stored one.
func TestStoredPhotoStaysWhenTheSearchFindsNothing(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)
	cityID, _ := imageCity(t)
	for _, outcome := range []ImageCheckOutcome{ImageCheckNone, ImageCheckFailed} {
		place := insertRatedPOI(t, cityID, "Café "+string(outcome), "cafe", 10, false)
		url := "https://img.example/" + string(outcome) + ".jpg"
		insertCreditedImage(t, place, url, 0)
		require.NoError(t, repo.RecordImageCheck(ctx, place, outcome, nil))
		assert.Equal(t, []string{url}, imageURLs(t, repo, place))
	}
}

func TestRecordImageCheckKeepsAPhotoFoundAgain(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)
	cityID, _ := imageCity(t)
	place := insertRatedPOI(t, cityID, "Same Again", "museum", 10, false)
	insertCreditedImage(t, place, "https://img.example/same.jpg", 0)

	require.NoError(t, repo.RecordImageCheck(ctx, place, ImageCheckFound, foundImage(place, "https://img.example/same.jpg")))
	assert.Equal(t, []string{"https://img.example/same.jpg"}, imageURLs(t, repo, place))
}

// A photo that cannot be stored must not cost the place the one it has.
func TestRecordImageCheckChangesNothingWhenTheSaveFails(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB, nil)
	cityID, _ := imageCity(t)
	place := insertRatedPOI(t, cityID, "Keeps Its Photo", "museum", 10, false)
	insertCreditedImage(t, place, "https://img.example/kept.jpg", 0)

	uncredited := foundImage(place, "https://img.example/uncredited.jpg")
	uncredited[0].Licence = ""
	require.Error(t, repo.RecordImageCheck(ctx, place, ImageCheckFound, uncredited))
	assert.Equal(t, []string{"https://img.example/kept.jpg"}, imageURLs(t, repo, place))
	assert.Equal(t, []uuid.UUID{place}, dueIDs(t, repo, cityID, 10))
}
