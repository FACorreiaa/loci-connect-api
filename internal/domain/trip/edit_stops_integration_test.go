//go:build integration

package trip

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
)

func editStopsService() (*Service, *Handler, TrackingRepository) {
	repo := keptRepo()
	return NewService(repo, NewPlanRepository(testTripDB, slog.New(slog.NewTextHandler(io.Discard, nil))), flights.DeepLinks{}), NewHandler(repo, "https://api.example", nil, nil).WithTracking(repo), repo
}

func snapshotCount(t *testing.T, id uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, testTripDB.QueryRow(context.Background(),
		`SELECT count(*) FROM trip_snapshots WHERE trip_id=$1`, id).Scan(&n))
	return n
}

func TestEditStopsOneVersionOneSnapshot(t *testing.T) {
	ctx := context.Background()
	svc, _, repo := editStopsService()
	uid := newTripUser(t, "es-one-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A"}, 0)
	before := snapshotCount(t, v1.ID)
	day := v1.Days[0].ID

	got, err := svc.EditStops(ctx, uid, v1.ID, v1.Version,
		EditMeta{Source: "ai_edit", Summary: "Added X, Y, Z", ActorID: uid},
		[]StopOp{
			{Kind: StopAdd, DayID: day, Stop: TripStop{Name: "X"}},
			{Kind: StopAdd, DayID: day, Stop: TripStop{Name: "Y"}},
			{Kind: StopAdd, DayID: day, Stop: TripStop{Name: "Z"}},
		})
	require.NoError(t, err)
	assert.Equal(t, v1.Version+1, got.Version)
	assert.Equal(t, before+1, snapshotCount(t, v1.ID))

	var src, sum string
	var act *uuid.UUID
	require.NoError(t, testTripDB.QueryRow(ctx,
		`SELECT source, summary, actor_id FROM trip_snapshots WHERE trip_id=$1 ORDER BY version DESC LIMIT 1`, v1.ID).Scan(&src, &sum, &act))
	assert.Equal(t, "ai_edit", src)
	assert.Equal(t, "Added X, Y, Z", sum)
	require.NotNil(t, act)
	assert.Equal(t, uid, *act)

	_, err = svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: "ai_edit"},
		[]StopOp{{Kind: StopAdd, DayID: day, Stop: TripStop{Name: "W"}}})
	require.ErrorIs(t, err, ErrVersionConflict)
	assert.Equal(t, before+1, snapshotCount(t, v1.ID), "a stale base writes nothing")
}

func TestUndoRestoresThePriorStops(t *testing.T) {
	ctx := context.Background()
	svc, h, repo := editStopsService()
	uid := newTripUser(t, "es-undo-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B", "C"}, 1)
	ids := []uuid.UUID{v1.Days[0].Stops[0].ID, v1.Days[0].Stops[1].ID, v1.Days[0].Stops[2].ID}
	day2 := v1.Days[1].ID

	v2, err := svc.EditStops(ctx, uid, v1.ID, v1.Version, EditMeta{Source: "ai_edit", Summary: "Edited", ActorID: uid},
		[]StopOp{
			{Kind: StopRemove, StopID: ids[1]},
			{Kind: StopMoveOp, StopID: ids[0], ToDayID: day2, ToIndex: 0},
			{Kind: StopAdd, DayID: day2, Stop: TripStop{Name: "X"}},
		})
	require.NoError(t, err)
	require.Equal(t, int64(2), v2.Version)

	// A second edit in between makes the undo stale.
	v3, err := svc.EditStops(ctx, uid, v1.ID, v2.Version, EditMeta{Source: "editor"},
		[]StopOp{{Kind: StopAdd, DayID: day2, Stop: TripStop{Name: "Y"}}})
	require.NoError(t, err)
	_, err = h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: v1.ID.String(), Version: 1, BaseVersion: v2.Version,
	}))
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

	got, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: v1.ID.String(), Version: 1, BaseVersion: v3.Version,
	}))
	require.NoError(t, err)
	assert.Equal(t, v3.Version+1, got.Msg.GetVersion())
	assert.Equal(t, []string{"A", "B", "C"}, stopNames(got.Msg))
	for i, s := range got.Msg.GetDays()[0].GetStops() {
		assert.Equal(t, ids[i].String(), s.GetId())
	}
	assert.Empty(t, got.Msg.GetDays()[1].GetStops())
}

func TestAIEditKeepsADraft(t *testing.T) {
	ctx := context.Background()
	svc, _, repo := editStopsService()
	uid := newTripUser(t, "es-keep-"+uuid.NewString()+"@loci.test")
	draft := newDraft(t, repo, uid)

	got, err := svc.EditStops(ctx, uid, draft.ID, draft.Version, EditMeta{Source: "ai_edit", ActorID: uid},
		[]StopOp{{Kind: StopAdd, DayID: draft.Days[0].ID, Stop: TripStop{Name: "X"}}})
	require.NoError(t, err)
	assert.NotNil(t, got.SavedAt)
}
