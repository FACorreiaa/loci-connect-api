//go:build integration

package tripaction

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

var testDB *pgxpool.Pool

func TestMain(m *testing.M) {
	testDB = testsupport.MustPool()
	os.Exit(m.Run())
}

func newUserAndTrip(t *testing.T) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	uid := uuid.New()
	_, err := testDB.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, $2)`, uid, "ta-"+uid.String()+"@loci.test")
	require.NoError(t, err)
	var tid uuid.UUID
	require.NoError(t, testDB.QueryRow(ctx,
		`INSERT INTO trips (user_id, city_name, title, constraints, version) VALUES ($1, 'Lisbon', 'Lisbon', '{}', 1) RETURNING id`,
		uid).Scan(&tid))
	return uid, tid
}

func TestStore_RoundTripAndOneShotTransitions(t *testing.T) {
	ctx := context.Background()
	store := NewStore(testDB)
	uid, tid := newUserAndTrip(t)

	p := &Proposal{
		UserID: uid, TripID: tid,
		Action:    Action{Kind: KindSearchHotels, City: "Lisbon", MinStars: 4, MaxStars: 4},
		Summary:   "4★ hotels in Lisbon",
		Options:   []Option{{Label: "Hotel Avenida · 4★", Stay: &trip.TripStay{CityName: "Lisbon", Name: "Hotel Avenida", StarRating: "4"}}},
		ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, store.Create(ctx, p))
	require.NotEqual(t, uuid.Nil, p.ID)
	require.Equal(t, StatusPending, p.Status)

	got, err := store.Get(ctx, p.ID, uid)
	require.NoError(t, err)
	require.Equal(t, p.Action, got.Action)
	require.Equal(t, "Hotel Avenida", got.Options[0].Stay.Name)
	require.Equal(t, uuid.Nil, got.SessionID, "no session stored as NULL, read back as Nil")

	_, err = store.Get(ctx, p.ID, uuid.New())
	require.ErrorIs(t, err, ErrNotFound, "someone else's proposal")

	require.NoError(t, store.Transition(ctx, p.ID, StatusPending, StatusApplied))
	require.ErrorIs(t, store.Transition(ctx, p.ID, StatusPending, StatusApplied), ErrNotPending, "applied once")
}

func TestBoard_SharedProposalsReactionsAndClosing(t *testing.T) {
	ctx := context.Background()
	store := NewStore(testDB)
	owner, tid := newUserAndTrip(t)
	member := uuid.New()
	_, err := testDB.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, $2)`, member, "ta-"+member.String()+"@loci.test")
	require.NoError(t, err)

	edit := &Proposal{
		UserID: member, TripID: tid, Source: SourceEditor, BaseVersion: 1,
		Action:    Action{Kind: KindAddStop, DayID: uuid.NewString(), Stop: &trip.TripStop{Name: "Pastéis de Belém"}},
		Summary:   "Add Pastéis de Belém to day 1.",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, store.Create(ctx, edit))
	chat := &Proposal{UserID: owner, TripID: tid, Action: Action{Kind: KindRegenerateDays, Days: 4}, ExpiresAt: time.Now().Add(time.Hour)}
	require.NoError(t, store.Create(ctx, chat))

	// Anyone on the trip reads a member's proposal by id; Get stays proposer-only.
	got, err := store.GetByID(ctx, edit.ID)
	require.NoError(t, err)
	require.Equal(t, SourceEditor, got.Source)
	require.Equal(t, int64(1), got.BaseVersion)
	require.Equal(t, "Pastéis de Belém", got.Action.Stop.Name)
	_, err = store.Get(ctx, edit.ID, owner)
	require.ErrorIs(t, err, ErrNotFound)
	gotChat, err := store.GetByID(ctx, chat.ID)
	require.NoError(t, err)
	require.Equal(t, SourceChat, gotChat.Source, "chat cards default to chat")
	require.Zero(t, gotChat.BaseVersion, "a chat card stores no base version")

	require.NoError(t, store.React(ctx, edit.ID, member, 1))
	require.NoError(t, store.React(ctx, edit.ID, owner, 1))
	require.NoError(t, store.React(ctx, edit.ID, owner, -1), "a second reaction replaces the first")
	tallies, err := store.Tallies(ctx, []uuid.UUID{edit.ID, chat.ID}, owner)
	require.NoError(t, err)
	require.Equal(t, Tally{Up: 1, Down: 1, Mine: -1}, tallies[edit.ID])
	require.Equal(t, Tally{}, tallies[chat.ID])
	require.NoError(t, store.React(ctx, edit.ID, owner, 0))
	tallies, err = store.Tallies(ctx, []uuid.UUID{edit.ID}, owner)
	require.NoError(t, err)
	require.Equal(t, Tally{Up: 1}, tallies[edit.ID])

	list, err := store.ListForTrip(ctx, tid, nil)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, chat.ID, list[0].ID, "newest first")

	require.NoError(t, store.Transition(ctx, edit.ID, StatusPending, StatusApplied))
	require.NoError(t, store.MarkApplied(ctx, edit.ID, owner))
	open, err := store.ListForTrip(ctx, tid, nil)
	require.NoError(t, err)
	require.Len(t, open, 1, "applied ones leave the open list")
	since := time.Now().Add(-time.Hour)
	all, err := store.ListForTrip(ctx, tid, &since)
	require.NoError(t, err)
	require.Len(t, all, 2)
	applied, err := store.GetByID(ctx, edit.ID)
	require.NoError(t, err)
	require.Equal(t, owner, applied.AppliedBy)

	var resolved *time.Time
	require.NoError(t, testDB.QueryRow(ctx, `SELECT resolved_at FROM trip_action_proposals WHERE id = $1`, edit.ID).Scan(&resolved))
	require.NotNil(t, resolved)
	require.NoError(t, store.Transition(ctx, edit.ID, StatusApplied, StatusPending))
	require.NoError(t, testDB.QueryRow(ctx, `SELECT resolved_at FROM trip_action_proposals WHERE id = $1`, edit.ID).Scan(&resolved))
	require.Nil(t, resolved, "giving a proposal back reopens it")
}

// The checker's offers: one open per stop however often it is asked for, and
// only its own open offers can be taken away.
func TestStore_CheckerOffers(t *testing.T) {
	ctx := context.Background()
	store := NewStore(testDB)
	uid, tid := newUserAndTrip(t)
	stop, other := uuid.NewString(), uuid.NewString()
	offer := func(stopID, toDay string) *Proposal {
		return &Proposal{
			UserID: uid, TripID: tid, Summary: "Move it.", ExpiresAt: time.Now().Add(time.Hour),
			Action: Action{Kind: KindMoveStop, StopID: stopID, ToDayID: toDay},
		}
	}

	first := offer(stop, "tue")
	created, err := store.CreateChecker(ctx, first)
	require.NoError(t, err)
	require.True(t, created)
	require.NotEqual(t, uuid.Nil, first.ID)

	// The same stop again, even for another day: the open one stands.
	created, err = store.CreateChecker(ctx, offer(stop, "wed"))
	require.NoError(t, err)
	require.False(t, created)

	// Another stop of the same trip is its own offer.
	created, err = store.CreateChecker(ctx, offer(other, "tue"))
	require.NoError(t, err)
	require.True(t, created)

	got, err := store.GetByID(ctx, first.ID)
	require.NoError(t, err)
	require.Equal(t, SourceChecker, got.Source)
	require.Equal(t, uuid.Nil, got.SessionID)
	require.Equal(t, "tue", got.Action.ToDayID)

	// Somebody else's proposal for the same stop is not the checker's to delete.
	chat := offer(stop, "tue")
	require.NoError(t, store.Create(ctx, chat))
	require.NoError(t, store.DeleteChecker(ctx, chat.ID))
	_, err = store.GetByID(ctx, chat.ID)
	require.NoError(t, err)

	// Taken away, the stop is free to be offered again.
	require.NoError(t, store.DeleteChecker(ctx, first.ID))
	_, err = store.GetByID(ctx, first.ID)
	require.ErrorIs(t, err, ErrNotFound)
	again := offer(stop, "wed")
	created, err = store.CreateChecker(ctx, again)
	require.NoError(t, err)
	require.True(t, created)

	// Once the owner has answered, it is kept: no deleting a dismissed offer,
	// and the stop can be offered a different move.
	require.NoError(t, store.Transition(ctx, again.ID, StatusPending, StatusDismissed))
	require.NoError(t, store.DeleteChecker(ctx, again.ID))
	kept, err := store.GetByID(ctx, again.ID)
	require.NoError(t, err)
	require.Equal(t, StatusDismissed, kept.Status)
	created, err = store.CreateChecker(ctx, offer(stop, "thu"))
	require.NoError(t, err)
	require.True(t, created)
}

// A replace_plan card keeps its whole plan, every field of every day and
// stop, and DismissPending closes only the trip's pending cards of that kind.
func TestStore_ReplacePlanRoundTripAndDismissPending(t *testing.T) {
	ctx := context.Background()
	store := NewStore(testDB)
	uid, tid := newUserAndTrip(t)
	date := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	i32 := func(v int32) *int32 { return &v }
	f64 := func(v float64) *float64 { return &v }
	str := func(v string) *string { return &v }
	cityID := uuid.New()
	days := []trip.TripDay{{
		ID: uuid.New(), DayNumber: 2, Date: &date, CityID: &cityID, CityName: "Lisbon", CityLat: f64(38.7), CityLon: f64(-9.1), TravelDay: true,
		Stops: []trip.TripStop{{
			ID: uuid.New(), POIID: "poi-1", OrderIndex: 3, Name: "Alfama", StartMinute: i32(540), DurationMinutes: i32(90),
			Notes: "n", BookingURL: str("https://x"), Lat: f64(1.5), Lon: f64(2.5), Address: str("addr"),
			RecommendationTrace: &trip.RecommendationTrace{RunID: "r", ItemID: "i", Rank: 2, Surface: 1, Channel: 2},
			UserNote:            "u",
		}},
	}, {DayNumber: 3}}
	first := &Proposal{UserID: uid, TripID: tid, Action: Action{Kind: KindReplacePlan, PlanDays: days}, Summary: "x", ExpiresAt: time.Now().Add(time.Hour)}
	require.NoError(t, store.Create(ctx, first))
	got, err := store.Get(ctx, first.ID, uid)
	require.NoError(t, err)
	require.Equal(t, days, got.Action.PlanDays, "the plan round-trips whole")

	_, otherTrip := newUserAndTrip(t)
	card := func(tripID uuid.UUID, k Kind) *Proposal {
		q := &Proposal{UserID: uid, TripID: tripID, Action: Action{Kind: k, PlanDays: days}, Summary: "x", ExpiresAt: time.Now().Add(time.Hour)}
		require.NoError(t, store.Create(ctx, q))
		return q
	}
	second := card(tid, KindReplacePlan)
	otherKind := card(tid, KindSetDates)
	elsewhere := card(otherTrip, KindReplacePlan)
	applied := card(tid, KindReplacePlan)
	require.NoError(t, store.Transition(ctx, applied.ID, StatusPending, StatusApplied))

	require.NoError(t, store.DismissPending(ctx, tid, KindReplacePlan))
	status := func(id uuid.UUID) (Status, bool) {
		var st Status
		var resolved *time.Time
		require.NoError(t, testDB.QueryRow(ctx, `SELECT status, resolved_at FROM trip_action_proposals WHERE id=$1`, id).Scan(&st, &resolved))
		return st, resolved != nil
	}
	for _, c := range []struct {
		name     string
		id       uuid.UUID
		want     Status
		resolved bool
	}{
		{"the first pending replace_plan", first.ID, StatusDismissed, true},
		{"the second pending replace_plan", second.ID, StatusDismissed, true},
		{"another kind on the trip", otherKind.ID, StatusPending, false},
		{"a replace_plan on another trip", elsewhere.ID, StatusPending, false},
		{"an applied replace_plan", applied.ID, StatusApplied, true},
	} {
		st, resolved := status(c.id)
		require.Equal(t, c.want, st, c.name)
		require.Equal(t, c.resolved, resolved, c.name)
	}
	require.NoError(t, store.DismissPending(ctx, tid, KindReplacePlan), "nothing left to dismiss is not an error")
}
