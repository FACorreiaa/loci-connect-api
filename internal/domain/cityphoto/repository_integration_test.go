//go:build integration

package cityphoto

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// seedCity inserts a city; geonames 0 leaves cities.geonames_id NULL.
func seedCity(t *testing.T, pool *pgxpool.Pool, geonames int64, wikidata string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	var gid, wid any
	if geonames != 0 {
		gid = geonames
	}
	if wikidata != "" {
		wid = wikidata
	}
	_, err := pool.Exec(context.Background(),
		`INSERT INTO cities (id, name, country, geonames_id, wikidata_id) VALUES ($1, $2, 'Testland', $3, $4)`,
		id, "City-"+id.String()[:8], gid, wid)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM cities WHERE id = $1`, id)
	})
	return id
}

func clearQueue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	// Rows of other tests may still be due; each claim test starts from none.
	_, err := pool.Exec(context.Background(), `DELETE FROM city_photos`)
	require.NoError(t, err)
}

func goodPhoto() Photo {
	return Photo{
		URL: "https://cdn.example.test/p.jpg", DominantColor: "#A1B2C3", Width: 1600, Height: 900,
		Author: "Jane Doe", Licence: "CC BY-SA 4.0", SourceURL: "https://commons.example.test/File:P.jpg",
	}
}

func countRows(t *testing.T, pool *pgxpool.Pool, city uuid.UUID) (n int, status string) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT count(*), COALESCE(max(status), '') FROM city_photos WHERE city_id = $1`, city).Scan(&n, &status))
	return n, status
}

func TestReadyOrQueueQueuesOnce(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	city := seedCity(t, pool, 1001, "")

	for range 2 {
		p, err := repo.ReadyOrQueue(context.Background(), city)
		require.NoError(t, err)
		require.Nil(t, p)
	}
	n, status := countRows(t, pool, city)
	require.Equal(t, 1, n)
	require.Equal(t, "pending", status)
}

func TestMarkReadyThenReadyOrQueueReturnsPhoto(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	city := seedCity(t, pool, 1002, "")

	_, err := repo.ReadyOrQueue(ctx, city)
	require.NoError(t, err)
	want := goodPhoto()
	require.NoError(t, repo.MarkReady(ctx, city, want, "city-photos/x.jpg", "Q597", "File:P.jpg"))

	got, err := repo.ReadyOrQueue(ctx, city)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, want, *got)

	var key, qid, file string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT object_key, wikidata_id, commons_file FROM city_photos WHERE city_id = $1`, city).Scan(&key, &qid, &file))
	require.Equal(t, "city-photos/x.jpg", key)
	require.Equal(t, "Q597", qid)
	require.Equal(t, "File:P.jpg", file)
}

func TestMarkReadyWithoutAuthorFailsTheCheck(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	city := seedCity(t, pool, 1003, "")
	_, err := repo.ReadyOrQueue(ctx, city)
	require.NoError(t, err)

	p := goodPhoto()
	p.Author = ""
	require.Error(t, repo.MarkReady(ctx, city, p, "k", "", ""))
	p = goodPhoto()
	p.Licence = "  "
	require.Error(t, repo.MarkReady(ctx, city, p, "k", "", ""))

	_, status := countRows(t, pool, city)
	require.Equal(t, "pending", status)
}

// A CHECK passes when its expression is NULL, so a NULL credit must be
// rejected by the constraint itself, not only an empty string.
func TestReadyRowWithNullCreditIsRejected(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	ctx := context.Background()

	for _, col := range []string{"author", "licence", "width", "height"} {
		t.Run(col, func(t *testing.T) {
			city := seedCity(t, pool, 0, "")
			cols := map[string]string{"author": "'a'", "licence": "'l'", "width": "10", "height": "10"}
			cols[col] = "NULL"
			_, err := pool.Exec(ctx, `INSERT INTO city_photos (city_id, status, url, dominant_color, author, licence, width, height)
				VALUES ($1, 'ready', 'u', '#AABBCC', `+cols["author"]+`, `+cols["licence"]+`, `+cols["width"]+`, `+cols["height"]+`)`, city)
			require.Error(t, err, "insert with NULL %s", col)

			_, err = pool.Exec(ctx, `INSERT INTO city_photos (city_id) VALUES ($1)`, city)
			require.NoError(t, err)
			_, err = pool.Exec(ctx, `UPDATE city_photos SET status = 'ready', url = 'u', dominant_color = '#AABBCC',
				author = `+cols["author"]+`, licence = `+cols["licence"]+`, width = `+cols["width"]+`, height = `+cols["height"]+`
				WHERE city_id = $1`, city)
			require.Error(t, err, "mark ready with NULL %s", col)
		})
	}
}

func TestClaimDueLeasesRows(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	clearQueue(t, pool)

	a := seedCity(t, pool, 2001, "Q1")
	b := seedCity(t, pool, 2002, "")
	c := seedCity(t, pool, 2003, "")
	noGeo := seedCity(t, pool, 0, "")
	for _, id := range []uuid.UUID{a, b, c, noGeo} {
		_, err := repo.ReadyOrQueue(ctx, id)
		require.NoError(t, err)
	}
	now := time.Now().Add(time.Minute)
	lease := 10 * time.Minute

	first, err := repo.ClaimDue(ctx, now, 2, lease)
	require.NoError(t, err)
	require.Len(t, first, 2)
	claimed := map[uuid.UUID]Due{}
	for _, d := range first {
		claimed[d.CityID] = d
		require.Equal(t, 1, d.Attempts)
		require.NotEmpty(t, d.Name)
		require.NotZero(t, d.GeoNamesID)
		var retry time.Time
		var attempts int
		require.NoError(t, pool.QueryRow(ctx, `SELECT retry_after, attempts FROM city_photos WHERE city_id = $1`, d.CityID).Scan(&retry, &attempts))
		require.WithinDuration(t, now.Add(lease), retry, time.Second)
		require.Equal(t, 1, attempts)
	}
	if d, ok := claimed[a]; ok {
		require.Equal(t, "Q1", d.WikidataID, "wikidata id comes from cities at claim time")
	}
	require.NotContains(t, claimed, noGeo)

	second, err := repo.ClaimDue(ctx, now, 10, lease)
	require.NoError(t, err)
	require.Len(t, second, 1)
	require.NotContains(t, claimed, second[0].CityID)
	require.NotEqual(t, noGeo, second[0].CityID)
}

func TestClaimDueConcurrentClaimersNeverShareACity(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	clearQueue(t, pool)
	for i := range 20 {
		_, err := repo.ReadyOrQueue(ctx, seedCity(t, pool, int64(3000+i), ""))
		require.NoError(t, err)
	}
	now := time.Now().Add(time.Minute)

	var wg sync.WaitGroup
	results := make([][]Due, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = repo.ClaimDue(ctx, now, 10, time.Hour)
		}()
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])

	seen := map[uuid.UUID]bool{}
	total := 0
	for _, r := range results {
		for _, d := range r {
			require.False(t, seen[d.CityID], "city %s claimed twice", d.CityID)
			seen[d.CityID] = true
			total++
		}
	}
	require.Equal(t, 20, total)
}

func TestMarkNoneParksTheCityUntilRetryAfter(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	clearQueue(t, pool)
	city := seedCity(t, pool, 4001, "")
	_, err := repo.ReadyOrQueue(ctx, city)
	require.NoError(t, err)

	now := time.Now().Add(time.Minute)
	got, err := repo.ClaimDue(ctx, now, 10, time.Minute)
	require.NoError(t, err)
	require.Len(t, got, 1)

	require.NoError(t, repo.MarkNone(ctx, city, now.Add(30*24*time.Hour)))
	n, status := countRows(t, pool, city)
	require.Equal(t, 1, n)
	require.Equal(t, "none", status)

	got, err = repo.ClaimDue(ctx, now.Add(29*24*time.Hour), 10, time.Minute)
	require.NoError(t, err)
	require.Empty(t, got)

	got, err = repo.ClaimDue(ctx, now.Add(31*24*time.Hour), 10, time.Minute)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, 1, got[0].Attempts, "a none verdict resets attempts, so the next claim is attempt 1")
}

func TestMarkReadyResetsAttempts(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	clearQueue(t, pool)
	city := seedCity(t, pool, 4002, "")
	_, err := repo.ReadyOrQueue(ctx, city)
	require.NoError(t, err)
	_, err = repo.ClaimDue(ctx, time.Now().Add(time.Minute), 10, time.Minute)
	require.NoError(t, err)

	require.NoError(t, repo.MarkReady(ctx, city, goodPhoto(), "k", "", ""))
	var attempts int
	require.NoError(t, pool.QueryRow(ctx, `SELECT attempts FROM city_photos WHERE city_id = $1`, city).Scan(&attempts))
	require.Zero(t, attempts)
}

func TestSetCityWikidataIDNeverOverwrites(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	city := seedCity(t, pool, 4003, "")

	require.NoError(t, repo.SetCityWikidataID(ctx, city, "Q1"))
	require.NoError(t, repo.SetCityWikidataID(ctx, city, "Q2"))
	var qid string
	require.NoError(t, pool.QueryRow(ctx, `SELECT wikidata_id FROM cities WHERE id = $1`, city).Scan(&qid))
	require.Equal(t, "Q1", qid)
}

// readOnlyPool opens a second pool on the test database whose transactions are
// all read-only, so any write a repository call attempts fails.
func readOnlyPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// M7: every brief calls ReadyOrQueue, so a city that already has a row,
// pending or ready, must be answered by a read alone, with no INSERT attempt.
func TestReadyOrQueueOnAnExistingRowOnlyReads(t *testing.T) {
	pool, dsn := testsupport.StartPostgres(t)
	ctx := context.Background()
	repo := NewRepository(pool)
	pending := seedCity(t, pool, 5001, "")
	ready := seedCity(t, pool, 5002, "")
	for _, c := range []uuid.UUID{pending, ready} {
		_, err := repo.ReadyOrQueue(ctx, c)
		require.NoError(t, err)
	}
	want := goodPhoto()
	require.NoError(t, repo.MarkReady(ctx, ready, want, "k", "", ""))

	ro := NewRepository(readOnlyPool(t, dsn))
	got, err := ro.ReadyOrQueue(ctx, pending)
	require.NoError(t, err, "a pending row must be read, not re-inserted")
	require.Nil(t, got)
	got, err = ro.ReadyOrQueue(ctx, ready)
	require.NoError(t, err, "a ready row must be read, not re-inserted")
	require.NotNil(t, got)
	require.Equal(t, want, *got)

	// The read-only pool does refuse writes, so the two calls above prove
	// that no write was attempted.
	_, err = ro.ReadyOrQueue(ctx, seedCity(t, pool, 5003, ""))
	require.Error(t, err)
}

// M1: a row that became ready (another run finished it) is never parked over.
func TestMarkNoneLeavesAReadyRowReady(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	city := seedCity(t, pool, 5101, "")
	_, err := repo.ReadyOrQueue(ctx, city)
	require.NoError(t, err)
	require.NoError(t, repo.MarkReady(ctx, city, goodPhoto(), "k", "", ""))

	require.NoError(t, repo.MarkNone(ctx, city, time.Now().Add(30*24*time.Hour)))
	_, status := countRows(t, pool, city)
	require.Equal(t, "ready", status)
	got, err := repo.ReadyOrQueue(ctx, city)
	require.NoError(t, err)
	require.NotNil(t, got)

	require.Error(t, repo.MarkNone(ctx, uuid.New(), time.Now()), "a city with no row is still an error")
}

// M3: Release puts claimed rows back at once and gives back the claim's
// attempt; a ready row is left alone.
func TestReleaseReturnsRowsAndTheirAttempt(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	clearQueue(t, pool)
	city := seedCity(t, pool, 5201, "")
	ready := seedCity(t, pool, 5202, "")
	for _, c := range []uuid.UUID{city, ready} {
		_, err := repo.ReadyOrQueue(ctx, c)
		require.NoError(t, err)
	}
	require.NoError(t, repo.MarkReady(ctx, ready, goodPhoto(), "k", "", ""))

	now := time.Now().Add(time.Minute)
	got, err := repo.ClaimDue(ctx, now, 10, time.Hour)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, 1, got[0].Attempts)

	require.NoError(t, repo.Release(ctx, []uuid.UUID{city, ready}, now))
	got, err = repo.ClaimDue(ctx, now, 10, time.Hour)
	require.NoError(t, err)
	require.Len(t, got, 1, "a released row is due again at once, not after the lease")
	require.Equal(t, 1, got[0].Attempts, "the interrupted claim's attempt was given back")

	var attempts int
	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT attempts, status FROM city_photos WHERE city_id = $1`, ready).Scan(&attempts, &status))
	require.Equal(t, "ready", status)
	require.Zero(t, attempts)

	require.NoError(t, repo.Release(ctx, nil, now), "nothing to release is not an error")
}
