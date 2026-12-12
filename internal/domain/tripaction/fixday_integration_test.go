//go:build integration

package tripaction

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

// tickingPlans is the real write path with a traveller's tick on the first
// stop a fix skips, landed once, just before the write: the window between
// the fix's load and its save.
type tickingPlans struct {
	*trip.Service
	tripID uuid.UUID
	once   sync.Once
	ticked uuid.UUID
	calls  int
	first  error // what the first write answered
}

func (p *tickingPlans) EditStops(ctx context.Context, userID, tripID uuid.UUID, base int64, meta trip.EditMeta, ops []trip.StopOp) (*trip.Trip, error) {
	p.once.Do(func() {
		for _, op := range ops {
			if op.Kind != trip.StopSkip {
				continue
			}
			p.ticked = op.StopID
			// As gamification's MarkStop does: a mark, no version bump.
			if _, err := testDB.Exec(ctx, `INSERT INTO trip_stop_marks (stop_id, trip_id, status) VALUES ($1, $2, 2)`,
				op.StopID, p.tripID); err != nil {
				panic(err)
			}
			return
		}
	})
	p.calls++
	saved, err := p.Service.EditStops(ctx, userID, tripID, base, meta, ops)
	if p.calls == 1 {
		p.first = err
	}
	return saved, err
}

// fixRig is a fix on the real schema: a saved trip with three stops today
// and an empty day tomorrow, the real meter, edit log and fix store.
type fixRig struct {
	svc   *Service
	repo  trip.TrackingRepository
	h     *trip.Handler
	plans *trip.Service
	uid   uuid.UUID
	trip  *trip.Trip
}

func newFixRig(t *testing.T) *fixRig {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := trip.NewRepository(testDB, log)
	plans := trip.NewService(repo, trip.NewPlanRepository(testDB, log), flights.DeepLinks{})
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	tomorrow := today.AddDate(0, 0, 1)
	uid := newTestUser(t)
	saved, err := repo.SaveTrip(ctx, &trip.Trip{
		UserID: uid, CityName: "Lisbon", Title: "Lisbon", ChangeSource: "editor",
		Days: []trip.TripDay{
			{DayNumber: 1, Date: &today, Stops: []trip.TripStop{{Name: "Alfama"}, {Name: "Sé de Lisboa"}, {Name: "LX Factory"}}},
			{DayNumber: 2, Date: &tomorrow},
		},
	}, 0)
	require.NoError(t, err)
	svc := NewService(Deps{
		Trips: repo, Plans: plans,
		Meter:   NewMeter(testDB, planStub{plan: "free"}, MeterLimits{EditFree: 10}, log),
		EditLog: NewEditLog(testDB), FixStore: NewFixStore(testDB),
		Fix: FixConfig{Enabled: true}, Logger: log, Now: func() time.Time { return now },
	})
	return &fixRig{
		svc: svc, repo: repo, plans: plans, uid: uid, trip: saved,
		h: trip.NewHandler(repo, "https://api.example", nil, nil).WithTracking(repo),
	}
}

func (r *fixRig) reload(t *testing.T) *trip.Trip {
	t.Helper()
	got, err := r.repo.GetTrip(context.Background(), r.trip.ID, r.uid)
	require.NoError(t, err)
	return got
}

// undo is the client's Undo: restore the version before the fix.
func (r *fixRig) undo(t *testing.T, prior, applied int64) *tripv1.TripDraft {
	t.Helper()
	ctx := context.WithValue(context.Background(), interceptors.UserIDKey, r.uid.String())
	resp, err := r.h.RestoreTripVersion(ctx, connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: r.trip.ID.String(), Version: prior, BaseVersion: applied,
	}))
	require.NoError(t, err)
	return resp.Msg
}

func (r *fixRig) snapshots(t *testing.T) map[int64]string {
	t.Helper()
	rows, err := testDB.Query(context.Background(), `SELECT version, source FROM trip_snapshots WHERE trip_id = $1`, r.trip.ID)
	require.NoError(t, err)
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var (
			v      int64
			source *string
		)
		require.NoError(t, rows.Scan(&v, &source))
		out[v] = ""
		if source != nil {
			out[v] = *source
		}
	}
	require.NoError(t, rows.Err())
	return out
}

func draftStatuses(p *tripv1.TripDraft) map[string]tripv1.TripStopStatus {
	out := map[string]tripv1.TripStopStatus{}
	for _, d := range p.GetDays() {
		for _, s := range d.GetStops() {
			out[s.GetId()] = s.GetStatus()
		}
	}
	return out
}

func TestFixDaySkipThenUndo(t *testing.T) {
	r := newFixRig(t)
	ctx := context.Background()
	day := r.trip.Days[0]
	ids := []uuid.UUID{day.Stops[0].ID, day.Stops[1].ID, day.Stops[2].ID}
	before := r.snapshots(t)

	res, err := r.svc.FixDay(ctx, trip.DayFixRequest{UserID: r.uid, TripID: r.trip.ID, Reason: trip.FixCutOne, Timezone: "UTC", RequestID: "fix-" + uuid.NewString()})
	require.NoError(t, err)

	require.Equal(t, r.trip.Version, res.PriorVersion)
	require.Equal(t, r.trip.Version+1, res.AppliedVersion)
	after := r.snapshots(t)
	require.Len(t, after, len(before)+1, "one new snapshot")
	require.Equal(t, trip.FixSource, after[res.AppliedVersion])
	edits, _, _ := usage(t, r.uid)
	require.Equal(t, 1, edits)
	require.Equal(t, []trip.FixChangeKind{trip.FixSkipped}, kinds(res.Changes))
	require.Equal(t, ids[2], res.Changes[0].StopID)

	got := r.reload(t)
	require.Len(t, got.Days[0].Stops, 3, "the skipped stop stays on its day")
	s, d := trip.FindStop(got, ids[2])
	require.NotNil(t, s)
	require.Equal(t, day.ID, d.ID)
	require.Equal(t, trip.StopStatusSkipped, s.Status)

	undone := r.undo(t, res.PriorVersion, res.AppliedVersion)
	open := tripv1.TripStopStatus_TRIP_STOP_STATUS_OPEN
	require.Equal(t, map[string]tripv1.TripStopStatus{ids[0].String(): open, ids[1].String(): open, ids[2].String(): open},
		draftStatuses(undone), "open again, same ids")
	for _, id := range ids {
		s, _ := trip.FindStop(r.reload(t), id)
		require.NotNil(t, s)
		require.True(t, s.Open())
	}
}

// Review Focus 2: a tick between the fix's load and its write wins.
func TestFixDaySkipBeatenByATick(t *testing.T) {
	r := newFixRig(t)
	ctx := context.Background()
	ticking := &tickingPlans{Service: r.plans, tripID: r.trip.ID}
	r.svc.d.Plans = ticking

	res, err := r.svc.FixDay(ctx, trip.DayFixRequest{UserID: r.uid, TripID: r.trip.ID, Reason: trip.FixCutOne, Timezone: "UTC", RequestID: "fix-" + uuid.NewString()})
	require.NoError(t, err)

	last, other := r.trip.Days[0].Stops[2].ID, r.trip.Days[0].Stops[1].ID
	require.Equal(t, last, ticking.ticked, "the first plan skipped the last stop")
	require.Equal(t, 2, ticking.calls)
	require.ErrorIs(t, ticking.first, trip.ErrStopNotOpen, "the first write met the tick")
	require.Equal(t, []trip.FixChangeKind{trip.FixSkipped}, kinds(res.Changes))
	require.Equal(t, other, res.Changes[0].StopID, "planned again around the tick")
	for _, c := range res.Changes {
		require.NotEqual(t, last, c.StopID, "no change names the ticked stop")
	}
	require.NotContains(t, res.ChangedStopIDs, last)
	ts, _ := trip.FindStop(res.Trip, last)
	require.Equal(t, trip.StopStatusDone, ts.Status, "DONE in the response")
	os, _ := trip.FindStop(res.Trip, other)
	require.Equal(t, trip.StopStatusSkipped, os.Status)
	edits, _, _ := usage(t, r.uid)
	require.Equal(t, 1, edits)
	require.Equal(t, r.trip.Version+1, res.AppliedVersion, "one version")

	undone := r.undo(t, res.PriorVersion, res.AppliedVersion)
	st := draftStatuses(undone)
	require.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_DONE, st[last.String()], "undo leaves the tick")
	require.Equal(t, tripv1.TripStopStatus_TRIP_STOP_STATUS_OPEN, st[other.String()])
}
