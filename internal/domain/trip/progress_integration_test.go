//go:build integration

package trip

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/social"
)

// markWalked ticks a stop DONE the way a walk does, on a civil date.
func markWalked(t *testing.T, tripID, stopID uuid.UUID, on string) {
	t.Helper()
	_, err := testTripDB.Exec(context.Background(),
		`INSERT INTO trip_stop_marks (stop_id, trip_id, status, via, visited_on) VALUES ($1, $2, 2, 1, $3::date)`,
		stopID, tripID, on)
	require.NoError(t, err)
}

func markFromHistory(t *testing.T, tripID, stopID uuid.UUID) {
	t.Helper()
	_, err := testTripDB.Exec(context.Background(),
		`INSERT INTO trip_stop_marks (stop_id, trip_id, status, via) VALUES ($1, $2, 2, 2)`, stopID, tripID)
	require.NoError(t, err)
}

func stampFinished(t *testing.T, tripID uuid.UUID, at time.Time) {
	t.Helper()
	_, err := testTripDB.Exec(context.Background(), `UPDATE trips SET finished_at = $2 WHERE id = $1`, tripID, at)
	require.NoError(t, err)
}

// finishedTrip is trip A: finished, walked on 1, 2 and 9 October (two
// visits) and one stop ticked from history.
func finishedTrip(t *testing.T, repo Repository, uid uuid.UUID, seed time.Time) *Trip {
	t.Helper()
	a := saveTracked(t, repo, uid, []string{"A1", "A2", "A3", "A4"}, 0)
	st := a.Days[0].Stops
	markWalked(t, a.ID, st[0].ID, "2026-10-01")
	markWalked(t, a.ID, st[1].ID, "2026-10-02")
	markWalked(t, a.ID, st[2].ID, "2026-10-09")
	markFromHistory(t, a.ID, st[3].ID)
	stampFinished(t, a.ID, seed)
	return a
}

func TestTripReadsCarryProgress(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "progress-read-"+uuid.NewString()+"@loci.test")
	seed := time.Date(2026, 10, 9, 18, 0, 0, 0, time.UTC)
	a := finishedTrip(t, repo, uid, seed)
	b := saveTracked(t, repo, uid, []string{"B1"}, 0)
	markWalked(t, b.ID, b.Days[0].Stops[0].ID, "2026-10-03")
	c := saveTracked(t, repo, uid, []string{"C1"}, 0)

	got, err := repo.GetTrip(ctx, a.ID, uid)
	require.NoError(t, err)
	require.NotNil(t, got.FinishedAt)
	assert.True(t, seed.Equal(*got.FinishedAt))
	assert.EqualValues(t, 2, got.WalkVisits)
	var hist []string
	for _, s := range got.Days[0].Stops {
		if s.FromHistory {
			hist = append(hist, s.Name)
		}
	}
	assert.Equal(t, []string{"A4"}, hist)

	trips, _, err := repo.ListTripsFiltered(ctx, uid, ListAll, 10, 0)
	require.NoError(t, err)
	visits := map[uuid.UUID]int32{}
	for _, tr := range trips {
		visits[tr.ID] = tr.WalkVisits
	}
	assert.Equal(t, map[uuid.UUID]int32{a.ID: 2, b.ID: 1, c.ID: 0}, visits)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	viaShare, err := NewSharingRepository(testTripDB, log).TripByID(ctx, a.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 2, viaShare.WalkVisits)
	require.NotNil(t, viaShare.FinishedAt)
	assert.True(t, seed.Equal(*viaShare.FinishedAt))
}

func TestSaveTripKeepsTheFinishedStamp(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "progress-keep-"+uuid.NewString()+"@loci.test")
	seed := time.Date(2026, 10, 9, 18, 0, 0, 0, time.UTC)
	a := finishedTrip(t, repo, uid, seed)

	got, err := repo.GetTrip(ctx, a.ID, uid)
	require.NoError(t, err)
	got.ChangeSource = "editor"
	got.Days[0].Stops = append(got.Days[0].Stops, TripStop{Name: "New on day one"})
	got.Days = append(got.Days, TripDay{DayNumber: 2, Stops: []TripStop{{Name: "New day"}}})
	saved, err := repo.SaveTrip(ctx, got, got.Version)
	require.NoError(t, err)
	require.NotNil(t, saved.FinishedAt)
	assert.True(t, seed.Equal(*saved.FinishedAt))
	assert.EqualValues(t, 2, saved.WalkVisits)

	fresh, err := repo.GetTrip(ctx, a.ID, uid)
	require.NoError(t, err)
	require.NotNil(t, fresh.FinishedAt)
	assert.True(t, seed.Equal(*fresh.FinishedAt))
	assert.EqualValues(t, 2, fresh.WalkVisits)

	v1, err := repo.GetVersion(ctx, a.ID, uid, 1)
	require.NoError(t, err)
	v1.ChangeSource = "restore"
	_, err = repo.SaveTrip(ctx, v1, fresh.Version)
	require.NoError(t, err)
	var same bool
	require.NoError(t, testTripDB.QueryRow(ctx, `SELECT finished_at = $2 FROM trips WHERE id = $1`, a.ID, seed).Scan(&same))
	assert.True(t, same, "a restore keeps the stamp")

	var clean bool
	require.NoError(t, testTripDB.QueryRow(ctx,
		`SELECT NOT (data ? 'FinishedAt') AND NOT (data ? 'WalkVisits') FROM trip_snapshots
		 WHERE trip_id = $1 ORDER BY version DESC LIMIT 1`, a.ID).Scan(&clean))
	assert.True(t, clean, "a snapshot never carries progress")
}

func TestSaveTripNeverFinishes(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "progress-never-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"One", "Two"}, 0)
	markStop(t, tr.ID, tr.Days[0].Stops[0].ID, 2)

	got, err := repo.GetTrip(ctx, tr.ID, uid)
	require.NoError(t, err)
	got.ChangeSource = "editor"
	got.Days[0].Stops = got.Days[0].Stops[:1]
	_, err = repo.SaveTrip(ctx, got, got.Version)
	require.NoError(t, err)

	var dayDone, tripDone bool
	require.NoError(t, testTripDB.QueryRow(ctx,
		`SELECT (SELECT completed_at IS NOT NULL FROM trip_days WHERE trip_id = $1),
		        (SELECT finished_at IS NOT NULL FROM trips WHERE id = $1)`, tr.ID).Scan(&dayDone, &tripDone))
	assert.False(t, dayDone)
	assert.False(t, tripDone)
}

func TestACopyStartsUnfinished(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "progress-copy-"+uuid.NewString()+"@loci.test")
	a := finishedTrip(t, repo, uid, time.Date(2026, 10, 9, 18, 0, 0, 0, time.UTC))
	src, err := repo.GetTrip(ctx, a.ID, uid)
	require.NoError(t, err)

	cp, err := repo.SaveTrip(ctx, copyOf(src, uid), 0)
	require.NoError(t, err)
	assert.Nil(t, cp.FinishedAt)
	assert.EqualValues(t, 0, cp.WalkVisits)
	for _, d := range cp.Days {
		for _, s := range d.Stops {
			assert.Zero(t, s.Status)
			assert.False(t, s.FromHistory)
		}
	}
}

// A member sees the plan, not the owner's travel history: from_history is
// cleared on the member's GetTrip and on the member list, kept for the owner.
func TestMemberReadsHideHistoryTicks(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	socialSvc := social.NewService(social.NewRepository(testTripDB), nil, log)
	h, repo := trackingHandler()
	h = h.WithSharing(NewSharingRepository(testTripDB, log), socialSvc).WithMembers(NewMembersRepository(testTripDB, log), socialSvc)
	ana := newTripUser(t, "prog-mem-ana-"+uuid.NewString()+"@loci.test")
	rui := newTripUser(t, "prog-mem-rui-"+uuid.NewString()+"@loci.test")
	a := finishedTrip(t, repo, ana, time.Date(2026, 10, 9, 18, 0, 0, 0, time.UTC))
	_, err := testTripDB.Exec(ctx, `INSERT INTO trip_members (trip_id, user_id, role) VALUES ($1, $2, 'co_planner')`, a.ID, rui)
	require.NoError(t, err)

	history := func(p *tripv1.TripDraft) int {
		n := 0
		for _, d := range p.GetDays() {
			for _, s := range d.GetStops() {
				if s.GetFromHistory() {
					n++
				}
			}
		}
		return n
	}
	get := func(viewer uuid.UUID) *tripv1.TripDraft {
		resp, err := h.GetTrip(as(viewer), connect.NewRequest(&tripv1.GetTripRequest{TripId: a.ID.String()}))
		require.NoError(t, err)
		return resp.Msg
	}
	list := func(viewer uuid.UUID) *tripv1.TripDraft {
		resp, err := h.ListTrips(as(viewer), connect.NewRequest(&tripv1.ListTripsRequest{
			Pagination: trackingPage, IncludeMember: true,
		}))
		require.NoError(t, err)
		for _, p := range resp.Msg.GetTrips() {
			if p.GetId() == a.ID.String() {
				return p
			}
		}
		require.FailNow(t, "trip not in the list")
		return nil
	}

	assert.Equal(t, 1, history(get(ana)), "the owner keeps the tick")
	assert.Equal(t, 1, history(list(ana)))
	assert.Equal(t, 0, history(get(rui)), "a member's read hides it")
	assert.Equal(t, 0, history(list(rui)), "a member's list hides it")
}
