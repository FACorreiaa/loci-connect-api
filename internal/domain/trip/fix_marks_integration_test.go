//go:build integration

package trip

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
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

// A fix's skip aimed at a stop the same batch then removes, or at a stop the
// batch adds (saved under another id), marks nothing: a mark is only written
// for a stop the save keeps.
func TestSkipOfAStopTheBatchRemovesMarksNothing(t *testing.T) {
	ctx := context.Background()
	svc, _, repo := editStopsService()
	uid := newTripUser(t, "fix-skiprm-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	stop := v1.Days[0].Stops[0].ID

	got, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: FixSource, Summary: "Cut A"},
		[]StopOp{{Kind: StopSkip, StopID: stop}, {Kind: StopRemove, StopID: stop}})
	require.NoError(t, err)
	s, _ := FindStop(got, stop)
	assert.Nil(t, s, "the remove took the stop off")
	assert.Empty(t, storedMarks(t, v1.ID), "no mark for a stop the save removed")
	assert.Equal(t, []uuid.UUID{}, skippedOnSnapshot(t, v1.ID, got.Version))
}

func TestSkipOfAStopTheBatchAddsMarksNothing(t *testing.T) {
	ctx := context.Background()
	svc, _, repo := editStopsService()
	uid := newTripUser(t, "fix-skipadd-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A"}, 0)
	added := uuid.New()

	got, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: FixSource, Summary: "Added X"},
		[]StopOp{
			{Kind: StopAdd, DayID: v1.Days[0].ID, Stop: TripStop{ID: added, Name: "X"}},
			{Kind: StopSkip, StopID: added},
		})
	require.NoError(t, err)
	require.Len(t, got.Days[0].Stops, 2)
	x := got.Days[0].Stops[1]
	assert.NotEqual(t, added, x.ID, "the added stop is saved under a new id")
	assert.Zero(t, x.Status, "the added stop comes back open")
	assert.Empty(t, storedMarks(t, v1.ID))
	assert.Equal(t, []uuid.UUID{}, skippedOnSnapshot(t, v1.ID, got.Version))
}

// fixSkip is a "Fix my day" save that skips stops.
func fixSkip(t *testing.T, svc *Service, uid uuid.UUID, tr *Trip, stops ...uuid.UUID) *Trip {
	t.Helper()
	ops := make([]StopOp, 0, len(stops))
	for _, id := range stops {
		ops = append(ops, StopOp{Kind: StopSkip, StopID: id})
	}
	got, err := svc.EditStops(context.Background(), uid, tr.ID, tr.Version,
		EditMeta{Source: FixSource, Summary: "Fixed my day", ActorID: uid}, ops)
	require.NoError(t, err)
	return got
}

func restoreTo(t *testing.T, h *Handler, uid, tripID uuid.UUID, version, base int64) *tripv1.TripDraft {
	t.Helper()
	resp, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: tripID.String(), Version: version, BaseVersion: base,
	}))
	require.NoError(t, err)
	return resp.Msg
}

// statusesOf is each stop's status in a response, by stop id.
func statusesOf(p *tripv1.TripDraft) map[string]tripv1.TripStopStatus {
	out := map[string]tripv1.TripStopStatus{}
	for _, d := range p.GetDays() {
		for _, s := range d.GetStops() {
			out[s.GetId()] = s.GetStatus()
		}
	}
	return out
}

func setMark(t *testing.T, stopID uuid.UUID, status int16) {
	t.Helper()
	ct, err := testTripDB.Exec(context.Background(),
		`UPDATE trip_stop_marks SET status = $2 WHERE stop_id = $1`, stopID, status)
	require.NoError(t, err)
	require.EqualValues(t, 1, ct.RowsAffected())
}

func TestUndoReopensSkippedStops(t *testing.T) {
	svc, h, repo := editStopsService()
	uid := newTripUser(t, "fix-undo-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B", "C"}, 0)
	a, b, c := v1.Days[0].Stops[0].ID, v1.Days[0].Stops[1].ID, v1.Days[0].Stops[2].ID
	v2 := fixSkip(t, svc, uid, v1, a, b)
	require.Equal(t, map[uuid.UUID]int16{a: StopStatusSkipped, b: StopStatusSkipped}, storedMarks(t, v1.ID))

	got := restoreTo(t, h, uid, v1.ID, v1.Version, v2.Version)
	open := tripv1.TripStopStatus_TRIP_STOP_STATUS_OPEN
	assert.Equal(t, map[string]tripv1.TripStopStatus{a.String(): open, b.String(): open, c.String(): open},
		statusesOf(got), "the undo answers with the stops open, under their own ids")
	assert.Empty(t, storedMarks(t, v1.ID), "the fix's marks are gone")
	assert.Equal(t, []uuid.UUID{}, skippedOnSnapshot(t, v1.ID, got.GetVersion()))

	reloaded, err := repo.GetTrip(context.Background(), v1.ID, uid)
	require.NoError(t, err)
	for _, id := range []uuid.UUID{a, b} {
		s, _ := FindStop(reloaded, id)
		require.NotNil(t, s)
		assert.True(t, s.Open())
	}
}

// Review Focus 2: a stop ticked DONE after the fix keeps its tick through Undo.
func TestUndoKeepsALaterTick(t *testing.T) {
	svc, h, repo := editStopsService()
	uid := newTripUser(t, "fix-undotick-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	a, b := v1.Days[0].Stops[0].ID, v1.Days[0].Stops[1].ID
	v2 := fixSkip(t, svc, uid, v1, a, b)
	setMark(t, a, StopStatusDone)

	got := restoreTo(t, h, uid, v1.ID, v1.Version, v2.Version)
	assert.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_DONE, statusesOf(got)[a.String()])
	assert.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_OPEN, statusesOf(got)[b.String()])
	assert.Equal(t, map[uuid.UUID]int16{a: StopStatusDone}, storedMarks(t, v1.ID))
}

// Decision 6: Undo re-opens stops; it does not un-finish a day.
func TestUndoKeepsDayCompletion(t *testing.T) {
	ctx := context.Background()
	svc, h, repo := editStopsService()
	uid := newTripUser(t, "fix-undoday-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	a := v1.Days[0].Stops[0].ID
	v2 := fixSkip(t, svc, uid, v1, a)
	_, err := testTripDB.Exec(ctx, `UPDATE trip_days SET completed_at = NOW() WHERE id = $1`, v1.Days[0].ID)
	require.NoError(t, err)

	got := restoreTo(t, h, uid, v1.ID, v1.Version, v2.Version)
	assert.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_OPEN, statusesOf(got)[a.String()])
	var completed *time.Time
	require.NoError(t, testTripDB.QueryRow(ctx,
		`SELECT completed_at FROM trip_days WHERE id = $1`, v1.Days[0].ID).Scan(&completed))
	assert.NotNil(t, completed, "the day stays finished")
}

// Only the Undo of the fix itself (restoring the version just before it)
// takes its marks back.
func TestOlderRestoreLeavesMarksAlone(t *testing.T) {
	ctx := context.Background()
	svc, h, repo := editStopsService()
	uid := newTripUser(t, "fix-older-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	a := v1.Days[0].Stops[0].ID
	v2 := fixSkip(t, svc, uid, v1, a)
	v3, err := svc.EditStops(ctx, uid, v1.ID, v2.Version, EditMeta{Source: "ai_edit", Summary: "Added X"},
		[]StopOp{{Kind: StopAdd, DayID: v1.Days[0].ID, Stop: TripStop{Name: "X"}}})
	require.NoError(t, err)

	got := restoreTo(t, h, uid, v1.ID, v1.Version, v3.Version)
	assert.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_SKIPPED, statusesOf(got)[a.String()])
	assert.Equal(t, map[uuid.UUID]int16{a: StopStatusSkipped}, storedMarks(t, v1.ID))
}

// The latest version is the fix, but the restore goes further back than the
// version before it: that is not the fix's Undo, so its marks stay.
func TestOlderRestorePastAFixLeavesMarksAlone(t *testing.T) {
	ctx := context.Background()
	svc, h, repo := editStopsService()
	uid := newTripUser(t, "fix-pastfix-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	a := v1.Days[0].Stops[0].ID
	v2, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: "ai_edit", Summary: "Added X"},
		[]StopOp{{Kind: StopAdd, DayID: v1.Days[0].ID, Stop: TripStop{Name: "X"}}})
	require.NoError(t, err)
	v3 := fixSkip(t, svc, uid, v2, a)
	require.Equal(t, []uuid.UUID{a}, skippedOnSnapshot(t, v1.ID, v3.Version))

	got := restoreTo(t, h, uid, v1.ID, v1.Version, v3.Version)
	assert.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_SKIPPED, statusesOf(got)[a.String()])
	assert.Equal(t, map[uuid.UUID]int16{a: StopStatusSkipped}, storedMarks(t, v1.ID))
}

func TestRestoreResponseCarriesStoredStatuses(t *testing.T) {
	ctx := context.Background()
	svc, h, repo := editStopsService()
	uid := newTripUser(t, "fix-restorestatus-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	a := v1.Days[0].Stops[0].ID
	v2, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: "ai_edit", Summary: "Added X"},
		[]StopOp{{Kind: StopAdd, DayID: v1.Days[0].ID, Stop: TripStop{Name: "X"}}})
	require.NoError(t, err)
	markStop(t, v1.ID, a, StopStatusDone)

	var data []byte
	require.NoError(t, testTripDB.QueryRow(ctx,
		`SELECT data FROM trip_snapshots WHERE trip_id = $1 AND version = $2`, v1.ID, v1.Version).Scan(&data))
	var snap Trip
	require.NoError(t, json.Unmarshal(data, &snap))
	ss, _ := FindStop(&snap, a)
	require.NotNil(t, ss)
	require.True(t, ss.Open(), "the restored version's own JSON has A open")

	got := restoreTo(t, h, uid, v1.ID, v1.Version, v2.Version)
	assert.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_DONE, statusesOf(got)[a.String()])
	assert.Equal(t, map[uuid.UUID]int16{a: StopStatusDone}, storedMarks(t, v1.ID))
}
