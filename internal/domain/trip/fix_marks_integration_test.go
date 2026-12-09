//go:build integration

package trip

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// markStop records a tick the way gamification's MarkStop does, straight in
// trip_stop_marks: no version bump, no snapshot.
func markStop(t *testing.T, tripID, stopID uuid.UUID, status int16) {
	t.Helper()
	_, err := testTripDB.Exec(context.Background(),
		`INSERT INTO trip_stop_marks (stop_id, trip_id, status) VALUES ($1, $2, $3)`, stopID, tripID, status)
	require.NoError(t, err)
}

func storedMarks(t *testing.T, tripID uuid.UUID) map[uuid.UUID]int16 {
	t.Helper()
	rows, err := testTripDB.Query(context.Background(),
		`SELECT stop_id, status FROM trip_stop_marks WHERE trip_id = $1`, tripID)
	require.NoError(t, err)
	defer rows.Close()
	out := map[uuid.UUID]int16{}
	for rows.Next() {
		var (
			id     uuid.UUID
			status int16
		)
		require.NoError(t, rows.Scan(&id, &status))
		out[id] = status
	}
	require.NoError(t, rows.Err())
	return out
}

func skippedOnSnapshot(t *testing.T, tripID uuid.UUID, version int64) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	require.NoError(t, testTripDB.QueryRow(context.Background(),
		`SELECT skipped_stop_ids FROM trip_snapshots WHERE trip_id = $1 AND version = $2`, tripID, version).Scan(&ids))
	return ids
}

func TestSkipOnlyFixBumpsTheVersion(t *testing.T) {
	ctx := context.Background()
	svc, _, repo := editStopsService()
	uid := newTripUser(t, "fix-skip-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	before := snapshotCount(t, v1.ID)
	day, stop := v1.Days[0].ID, v1.Days[0].Stops[1].ID

	got, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: FixSource, Summary: "Skipped B", ActorID: uid},
		[]StopOp{{Kind: StopSkip, StopID: stop}})
	require.NoError(t, err)
	assert.Equal(t, v1.Version+1, got.Version)
	assert.Equal(t, before+1, snapshotCount(t, v1.ID))

	s, d := FindStop(got, stop)
	require.NotNil(t, s, "a skip never deletes the stop")
	assert.Equal(t, day, d.ID, "the skipped stop stays on its day")
	assert.Equal(t, StopStatusSkipped, s.Status)
	assert.NotNil(t, s.StatusAt)
	other, _ := FindStop(got, v1.Days[0].Stops[0].ID)
	assert.Zero(t, other.Status)
	assert.Nil(t, other.StatusAt)

	assert.Equal(t, map[uuid.UUID]int16{stop: StopStatusSkipped}, storedMarks(t, v1.ID))
	assert.Equal(t, []uuid.UUID{stop}, skippedOnSnapshot(t, v1.ID, got.Version))
	assert.Empty(t, got.skipIDs, "skip ids are per save")

	reloaded, err := repo.GetTrip(ctx, v1.ID, uid)
	require.NoError(t, err)
	rs, _ := FindStop(reloaded, stop)
	assert.Equal(t, StopStatusSkipped, rs.Status)
}

func TestSkipRefusedOutsideAFix(t *testing.T) {
	ctx := context.Background()
	svc, _, repo := editStopsService()
	uid := newTripUser(t, "fix-noskip-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A"}, 0)
	before := snapshotCount(t, v1.ID)

	_, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: "ai_edit"},
		[]StopOp{{Kind: StopSkip, StopID: v1.Days[0].Stops[0].ID}})
	require.ErrorIs(t, err, ErrInvalidEdit)
	assert.Empty(t, storedMarks(t, v1.ID))
	assert.Equal(t, before, snapshotCount(t, v1.ID))
	reloaded, err := repo.GetTrip(ctx, v1.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, v1.Version, reloaded.Version)
}

// Review Focus 2: a stop ticked DONE after the fix planned is refused when
// EditStops reloads the trip, not written over.
func TestSkipOfATickedStopIsRefused(t *testing.T) {
	ctx := context.Background()
	svc, _, repo := editStopsService()
	uid := newTripUser(t, "fix-ticked-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A"}, 0)
	stop := v1.Days[0].Stops[0].ID
	markStop(t, v1.ID, stop, StopStatusDone)
	before := snapshotCount(t, v1.ID)

	_, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: FixSource},
		[]StopOp{{Kind: StopSkip, StopID: stop}})
	require.ErrorIs(t, err, ErrStopNotOpen)
	assert.Equal(t, before, snapshotCount(t, v1.ID))
	assert.Equal(t, map[uuid.UUID]int16{stop: StopStatusDone}, storedMarks(t, v1.ID))
	reloaded, err := repo.GetTrip(ctx, v1.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, v1.Version, reloaded.Version)
}

// Review Focus 2: the tick that lands between EditStops' reload and the
// mark insert. It goes through SaveTrip directly, since EditStops would
// reload and refuse.
func TestSkipInsertLosesToATickInTheSameWindow(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "fix-race-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A"}, 0)
	stop := v1.Days[0].Stops[0].ID

	loaded, err := repo.GetTrip(ctx, v1.ID, uid)
	require.NoError(t, err)
	loaded.ChangeSource = FixSource
	loaded.skipIDs = []uuid.UUID{stop}
	s, _ := FindStop(loaded, stop)
	s.Status = StopStatusSkipped
	markStop(t, v1.ID, stop, StopStatusDone)

	got, err := repo.SaveTrip(ctx, loaded, loaded.Version)
	require.NoError(t, err)
	assert.Equal(t, map[uuid.UUID]int16{stop: StopStatusDone}, storedMarks(t, v1.ID), "an existing mark wins")
	gs, _ := FindStop(got, stop)
	assert.Equal(t, StopStatusDone, gs.Status)
	assert.Empty(t, skippedOnSnapshot(t, v1.ID, got.Version))
}

func TestSaveResponseCarriesStoredStatuses(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "fix-status-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	stop := v1.Days[0].Stops[0].ID
	markStop(t, v1.ID, stop, StopStatusDone)

	draft := *v1
	draft.ChangeSource = "editor"
	draft.Days = []TripDay{v1.Days[0]}
	draft.Days[0].Stops = append([]TripStop(nil), v1.Days[0].Stops...)
	draft.Days[0].Stops[0].Status, draft.Days[0].Stops[0].StatusAt = 0, nil

	got, err := repo.SaveTrip(ctx, &draft, v1.Version)
	require.NoError(t, err)
	gs, _ := FindStop(got, stop)
	assert.Equal(t, StopStatusDone, gs.Status, "the response says what trip_stop_marks holds")
	assert.NotNil(t, gs.StatusAt)
	assert.Empty(t, skippedOnSnapshot(t, v1.ID, got.Version))

	var data []byte
	require.NoError(t, testTripDB.QueryRow(ctx,
		`SELECT data FROM trip_snapshots WHERE trip_id = $1 AND version = $2`, v1.ID, got.Version).Scan(&data))
	var snap Trip
	require.NoError(t, json.Unmarshal(data, &snap))
	ss, _ := FindStop(&snap, stop)
	require.NotNil(t, ss)
	assert.Equal(t, StopStatusDone, ss.Status, "the snapshot says DONE too")
}
