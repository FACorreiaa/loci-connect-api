//go:build integration

package recents

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/FACorreiaa/go-utils/pkg/util"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

var testDB *pgxpool.Pool

func TestMain(m *testing.M) {
	testDB = testsupport.MustPool()
	os.Exit(m.Run())
}

func quietRepo() *RepositoryImpl {
	return NewRepository(testDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func newUser(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(context.Background(),
		"INSERT INTO users (id, email) VALUES ($1, $2)", id, id.String()+"@example.test")
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return id
}

func insertPrompt(t *testing.T, userID uuid.UUID, prompt string, intent *string, city string, at time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(context.Background(), `
		INSERT INTO llm_interactions (id, user_id, session_id, prompt, city_name, intent, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		id, userID, uuid.New(), prompt, city, intent, at)
	if err != nil {
		t.Fatalf("insert llm_interaction: %v", err)
	}
	return id
}

func insertSavedItinerary(t *testing.T, userID uuid.UUID, title string, at time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(context.Background(), `
		INSERT INTO user_saved_itineraries (id, user_id, title, markdown_content, created_at)
		VALUES ($1, $2, $3, '# trip', $4)`, id, userID, title, at)
	if err != nil {
		t.Fatalf("insert user_saved_itineraries: %v", err)
	}
	return id
}

func insertFavourite(t *testing.T, userID uuid.UUID, name, contentType string, at time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(context.Background(), `
		INSERT INTO user_favorites (id, user_id, item_id, item_name, content_type, city_name, added_at)
		VALUES ($1, $2, $3, $4, $5, 'Porto', $6)`,
		id, userID, uuid.New().String(), name, contentType, at)
	if err != nil {
		t.Fatalf("insert user_favorites: %v", err)
	}
	return id
}

func truncate(t *testing.T) {
	t.Helper()
	testsupport.Truncate(t, testDB, "trip_snapshots", "trips", "user_favorites", "user_saved_itineraries", "llm_interactions", "users")
}

func labels(entries []locitypes.ActivityEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Label)
	}
	return out
}

// The feed has to merge three tables into one timeline. Before it existed the
// recents page could only group llm_interactions by city, so a saved itinerary
// and a favourite were invisible and a chat turn was indistinguishable from a
// hotel search.
func TestActivityFeed_MergesThreeSourcesNewestFirst(t *testing.T) {
	truncate(t)
	user := newUser(t)
	base := time.Now().UTC().Truncate(time.Second)

	insertPrompt(t, user, "Unified Chat Stream - Domain: itinerary, Message: Three days in Porto", nil, "Porto", base.Add(-4*time.Hour))
	insertSavedItinerary(t, user, "Porto weekend", base.Add(-3*time.Hour))
	insertFavourite(t, user, "Livraria Lello", "poi", base.Add(-2*time.Hour))
	insertPrompt(t, user, "Unified Chat Stream - Domain: dining, Message: seafood in Cascais", util.Ptr("dining"), "Cascais", base.Add(-1*time.Hour))

	entries, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("GetUserActivityFeed: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("want 4 entries, got %d: %v", len(entries), labels(entries))
	}

	wantKinds := []locitypes.ActivityKind{
		locitypes.ActivityKindPrompt,
		locitypes.ActivityKindFavourite,
		locitypes.ActivityKindSavedItinerary,
		locitypes.ActivityKindPrompt,
	}
	for i, want := range wantKinds {
		if entries[i].Kind != want {
			t.Errorf("entry %d: want kind %q, got %q (%s)", i, want, entries[i].Kind, entries[i].Label)
		}
	}

	if entries[0].Detail != "dining" {
		t.Errorf("newest entry should carry its written intent, got %q", entries[0].Detail)
	}
	if entries[1].Detail != "poi" {
		t.Errorf("favourite should carry its content type, got %q", entries[1].Detail)
	}
	if entries[2].Detail != "itinerary" {
		t.Errorf("saved itinerary detail, got %q", entries[2].Detail)
	}
}

// Rows written before the intent column started being populated still have to
// be typed, or the feed is blank on the day it ships. The domain is recovered
// from the prompt prefix the chat service generates.
func TestActivityFeed_TypesRowsWithNoIntentFromThePromptPrefix(t *testing.T) {
	truncate(t)
	user := newUser(t)
	now := time.Now().UTC()

	insertPrompt(t, user, "Unified Chat Stream - Domain: activities, Message: kayaking near Sesimbra", nil, "Sesimbra", now)

	entries, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("GetUserActivityFeed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if entries[0].Detail != "activities" {
		t.Errorf("want detail recovered as %q, got %q", "activities", entries[0].Detail)
	}
}

// llm_interactions also holds the chat service's own model calls — POI detail
// lookups nobody asked for. They are not activities and must not reach the
// feed. The allowlist is the generated prompt prefix, so a new internal prompt
// is excluded without anyone remembering to exclude it.
func TestActivityFeed_ExcludesInternalModelCalls(t *testing.T) {
	truncate(t)
	user := newUser(t)
	now := time.Now().UTC()

	insertPrompt(t, user, `Return ONLY a JSON object for "Livraria Lello" in Porto.`, nil, "Porto", now)
	insertPrompt(t, user, "Unified Chat Stream - Domain: general, Message: what should I do in Porto", nil, "Porto", now.Add(-time.Minute))

	entries, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("GetUserActivityFeed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want only the user-facing row, got %d: %v", len(entries), labels(entries))
	}
	if entries[0].Detail != "general" {
		t.Errorf("want general, got %q", entries[0].Detail)
	}
}

// Favourites saved in one batch share added_at to the microsecond. Ordering by
// timestamp alone lets those ties reorder between page fetches, which shows one
// row twice and drops another entirely. The id tiebreaker is what stops it.
func TestActivityFeed_PagesWithoutOverlapAcrossTiedTimestamps(t *testing.T) {
	truncate(t)
	user := newUser(t)
	tied := time.Now().UTC().Truncate(time.Second)

	for i := 0; i < 6; i++ {
		insertFavourite(t, user, "tied", "poi", tied)
	}

	repo := quietRepo()
	page1, err := repo.GetUserActivityFeed(context.Background(), user, 3, 0, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	page2, err := repo.GetUserActivityFeed(context.Background(), user, 3, 3, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}

	seen := map[string]bool{}
	for _, e := range append(append([]locitypes.ActivityEntry{}, page1...), page2...) {
		if seen[e.ID] {
			t.Fatalf("id %s appeared on both pages", e.ID)
		}
		seen[e.ID] = true
	}
	if len(seen) != 6 {
		t.Fatalf("want 6 distinct rows across two pages, got %d", len(seen))
	}
}

// The type chips narrow by kind and by detail, and the two are independent: an
// "Itineraries" chip means itinerary searches, a "Saved" chip means kept trips,
// and they must not return each other.
func TestActivityFeed_FiltersByKindAndDetail(t *testing.T) {
	truncate(t)
	user := newUser(t)
	now := time.Now().UTC()

	insertPrompt(t, user, "Unified Chat Stream - Domain: itinerary, Message: two days in Braga", nil, "Braga", now)
	insertSavedItinerary(t, user, "Braga kept", now.Add(-time.Minute))
	insertFavourite(t, user, "Bom Jesus", "poi", now.Add(-2*time.Minute))

	repo := quietRepo()

	onlyPrompts, err := repo.GetUserActivityFeed(context.Background(), user, 10, 0,
		locitypes.ActivityFeedFilter{Kinds: []string{"prompt"}, Details: []string{"itinerary"}})
	if err != nil {
		t.Fatalf("filtered: %v", err)
	}
	if len(onlyPrompts) != 1 || onlyPrompts[0].Kind != locitypes.ActivityKindPrompt {
		t.Fatalf("want one itinerary prompt, got %v", labels(onlyPrompts))
	}

	onlySaved, err := repo.GetUserActivityFeed(context.Background(), user, 10, 0,
		locitypes.ActivityFeedFilter{Kinds: []string{"saved_itinerary"}})
	if err != nil {
		t.Fatalf("saved: %v", err)
	}
	if len(onlySaved) != 1 || onlySaved[0].Label != "Braga kept" {
		t.Fatalf("want the kept trip, got %v", labels(onlySaved))
	}

	searched, err := repo.GetUserActivityFeed(context.Background(), user, 10, 0,
		locitypes.ActivityFeedFilter{Search: "Bom"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(searched) != 1 || searched[0].Label != "Bom Jesus" {
		t.Fatalf("want the favourite, got %v", labels(searched))
	}
}

// One user must never see another's history.
func TestActivityFeed_IsScopedToTheUser(t *testing.T) {
	truncate(t)
	mine := newUser(t)
	theirs := newUser(t)
	now := time.Now().UTC()

	insertPrompt(t, mine, "Unified Chat Stream - Domain: general, Message: mine", nil, "Lisbon", now)
	insertPrompt(t, theirs, "Unified Chat Stream - Domain: general, Message: theirs", nil, "Lisbon", now)
	insertFavourite(t, theirs, "theirs too", "poi", now)

	entries, err := quietRepo().GetUserActivityFeed(context.Background(), mine, 10, 0, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("GetUserActivityFeed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want only my row, got %v", labels(entries))
	}
}

func insertTrip(t *testing.T, userID uuid.UUID, title, city string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(context.Background(),
		`INSERT INTO trips (id, user_id, city_name, title) VALUES ($1, $2, $3, $4)`, id, userID, city, title)
	if err != nil {
		t.Fatalf("insert trip: %v", err)
	}
	return id
}

func insertSnapshotAt(t *testing.T, tripID uuid.UUID, version int, source string, at time.Time) {
	t.Helper()
	_, err := testDB.Exec(context.Background(),
		`INSERT INTO trip_snapshots (trip_id, version, data, source, created_at) VALUES ($1, $2, '{}'::jsonb, $3, $4)`,
		tripID, version, source, at)
	if err != nil {
		t.Fatalf("insert snapshot: %v", err)
	}
}

var withEdits = locitypes.ActivityFeedFilter{IncludeTripEdits: true}

func TestFeedShowsEditedTripOnce(t *testing.T) {
	truncate(t)
	user := newUser(t)
	base := time.Now().UTC().Truncate(time.Second)

	edited := insertTrip(t, user, "Lisbon · 3 days", "Lisbon")
	insertSnapshotAt(t, edited, 1, "save", base.Add(-5*time.Hour))
	insertSnapshotAt(t, edited, 2, "ai_edit", base.Add(-4*time.Hour))
	insertSnapshotAt(t, edited, 3, "ai_edit", base.Add(-3*time.Hour))
	insertSnapshotAt(t, edited, 4, "ai_edit", base.Add(-2*time.Hour))
	insertSnapshotAt(t, edited, 5, "editor", base.Add(-1*time.Hour))

	untouched := insertTrip(t, user, "Porto", "Porto")
	insertSnapshotAt(t, untouched, 1, "save", base.Add(-3*time.Hour))
	insertSnapshotAt(t, untouched, 2, "editor", base.Add(-2*time.Hour))

	entries, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, withEdits)
	if err != nil {
		t.Fatalf("GetUserActivityFeed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want exactly one entry, got %v", labels(entries))
	}
	e := entries[0]
	if e.Kind != locitypes.ActivityKindTripEdit || e.ID != edited.String() || e.RefID != edited.String() ||
		e.Label != "Lisbon · 3 days" || e.CityName != "Lisbon" || e.Detail != "trip" {
		t.Errorf("unexpected entry %+v", e)
	}
	if !e.OccurredAt.Equal(base.Add(-2 * time.Hour)) {
		t.Errorf("occurred_at = %v, want the newest ai_edit %v", e.OccurredAt, base.Add(-2*time.Hour))
	}
}

func TestFeedHidesTripEditsFromOlderClients(t *testing.T) {
	truncate(t)
	user := newUser(t)
	now := time.Now().UTC().Truncate(time.Second)
	insertPrompt(t, user, "Unified Chat Stream - Domain: general, Message: hi", nil, "Lisbon", now.Add(-time.Hour))
	insertFavourite(t, user, "Lello", "poi", now.Add(-2*time.Hour))

	before, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("before: %v", err)
	}

	trip := insertTrip(t, user, "Lisbon · 3 days", "Lisbon")
	insertSnapshotAt(t, trip, 1, "ai_edit", now)

	after, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, locitypes.ActivityFeedFilter{})
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("an old client saw %v, want %v", labels(after), labels(before))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("row %d changed: %+v -> %+v", i, before[i], after[i])
		}
	}
	// Asking for trip kind without the flag still returns nothing.
	only, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}})
	if err != nil {
		t.Fatalf("kind without flag: %v", err)
	}
	if len(only) != 0 {
		t.Fatalf("trip_edit without the flag returned %v", labels(only))
	}
}

func TestFeedTripEditFiltersAndDeletes(t *testing.T) {
	truncate(t)
	user := newUser(t)
	other := newUser(t)
	base := time.Now().UTC().Truncate(time.Second)

	lisbon := insertTrip(t, user, "Lisbon · 3 days", "Lisbon")
	insertSnapshotAt(t, lisbon, 1, "ai_edit", base.Add(-48*time.Hour))
	porto := insertTrip(t, user, "Porto weekend", "Porto")
	insertSnapshotAt(t, porto, 1, "ai_edit", base.Add(-1*time.Hour))
	gone := insertTrip(t, user, "Deleted trip", "Faro")
	insertSnapshotAt(t, gone, 1, "ai_edit", base)
	if _, err := testDB.Exec(context.Background(), `UPDATE trips SET deleted_at = NOW() WHERE id = $1`, gone); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	theirs := insertTrip(t, other, "Their trip", "Lisbon")
	insertSnapshotAt(t, theirs, 1, "ai_edit", base)
	insertPrompt(t, user, "Unified Chat Stream - Domain: general, Message: hi", nil, "Lisbon", base.Add(-time.Minute))

	run := func(f locitypes.ActivityFeedFilter) []string {
		t.Helper()
		f.IncludeTripEdits = true
		entries, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, f)
		if err != nil {
			t.Fatalf("GetUserActivityFeed: %v", err)
		}
		return labels(entries)
	}
	eq := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v", name, got, want)
			}
		}
	}

	all := run(locitypes.ActivityFeedFilter{})
	if len(all) != 3 {
		t.Fatalf("want the prompt and two trips, got %v", all)
	}
	eq("kind", run(locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}}), "Porto weekend", "Lisbon · 3 days")
	eq("prompt kind", run(locitypes.ActivityFeedFilter{Kinds: []string{"prompt"}}), "Unified Chat Stream - Domain: general, Message: hi")
	if got := run(locitypes.ActivityFeedFilter{Kinds: []string{"saved_itinerary"}}); len(got) != 0 {
		t.Fatalf("saved_itinerary returned %v", got)
	}
	eq("detail", run(locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}, Details: []string{"trip"}}), "Porto weekend", "Lisbon · 3 days")
	if got := run(locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}, Details: []string{"itinerary"}}); len(got) != 0 {
		t.Fatalf("detail itinerary returned %v", got)
	}
	eq("search", run(locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}, Search: "porto"}), "Porto weekend")
	eq("city", run(locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}, CityName: "lisbon"}), "Lisbon · 3 days")
	eq("since", run(locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}, Since: base.Add(-24 * time.Hour)}), "Porto weekend")
	eq("until", run(locitypes.ActivityFeedFilter{Kinds: []string{"trip_edit"}, Until: base.Add(-24 * time.Hour)}), "Lisbon · 3 days")
}

func TestActivityFeedShowsAFixedTrip(t *testing.T) {
	truncate(t)
	user := newUser(t)
	base := time.Now().UTC().Truncate(time.Second)

	fixed := insertTrip(t, user, "Lisbon · 3 days", "Lisbon")
	insertSnapshotAt(t, fixed, 1, "save", base.Add(-3*time.Hour))
	insertSnapshotAt(t, fixed, 2, "fix_day", base.Add(-2*time.Hour))

	entries, err := quietRepo().GetUserActivityFeed(context.Background(), user, 10, 0, withEdits)
	if err != nil {
		t.Fatalf("GetUserActivityFeed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want one trip_edit row, got %v", labels(entries))
	}
	e := entries[0]
	if e.Kind != locitypes.ActivityKindTripEdit || e.ID != fixed.String() {
		t.Errorf("unexpected entry %+v", e)
	}
	if !e.OccurredAt.Equal(base.Add(-2 * time.Hour)) {
		t.Errorf("occurred_at = %v, want the fix_day snapshot", e.OccurredAt)
	}
}
