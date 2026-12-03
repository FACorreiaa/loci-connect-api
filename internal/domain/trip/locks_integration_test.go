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

	"github.com/FACorreiaa/loci-connect-api/internal/domain/social"
)

// lockedNames is the names of the trip's locked stops, in order.
func lockedNames(p *tripv1.TripDraft) []string {
	out := []string{}
	for _, d := range p.GetDays() {
		for _, s := range d.GetStops() {
			if s.GetLocked() {
				out = append(out, s.GetName())
			}
		}
	}
	return out
}

func lockStop(t *testing.T, h *Handler, uid uuid.UUID, p *tripv1.TripDraft, stopID string, locked bool) *tripv1.TripDraft {
	t.Helper()
	resp, err := h.SetStopLocked(as(uid), connect.NewRequest(&tripv1.SetStopLockedRequest{
		TripId: p.GetId(), BaseVersion: p.GetVersion(), StopId: stopID, Locked: locked,
	}))
	require.NoError(t, err)
	return resp.Msg
}

func getDraft(t *testing.T, h *Handler, uid uuid.UUID, id string) *tripv1.TripDraft {
	t.Helper()
	resp, err := h.GetTrip(as(uid), connect.NewRequest(&tripv1.GetTripRequest{TripId: id}))
	require.NoError(t, err)
	return resp.Msg
}

func TestSetStopLocked_OwnerVersionAndHistory(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "lock-set-"+uuid.NewString()+"@loci.test")
	other := newTripUser(t, "lock-other-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"Tile Museum", "Alfama"}, 0)
	id := tr.ID.String()
	museum := tr.Days[0].Stops[0].ID.String()
	v1 := getDraft(t, h, uid, id)
	require.Empty(t, lockedNames(v1), "a stop starts unlocked")

	v2 := lockStop(t, h, uid, v1, museum, true)
	assert.Equal(t, []string{"Tile Museum"}, lockedNames(v2))
	assert.Equal(t, v1.GetVersion()+1, v2.GetVersion())
	vs := versionsOf(t, h, uid, tr.ID)
	assert.Equal(t, "lock", vs[0].GetSource())
	assert.Equal(t, "Locked Tile Museum", vs[0].GetSummary())
	assert.Equal(t, []string{"Tile Museum"}, lockedNames(getDraft(t, h, uid, id)), "the lock was not stored")

	tests := []struct {
		name string
		ctx  context.Context
		req  *tripv1.SetStopLockedRequest
		want connect.Code
	}{
		{"signed out", context.Background(), &tripv1.SetStopLockedRequest{TripId: id, BaseVersion: v2.GetVersion(), StopId: museum}, connect.CodeUnauthenticated},
		{"someone else's trip", as(other), &tripv1.SetStopLockedRequest{TripId: id, BaseVersion: v2.GetVersion(), StopId: museum}, connect.CodeNotFound},
		{"stale base version", as(uid), &tripv1.SetStopLockedRequest{TripId: id, BaseVersion: v1.GetVersion(), StopId: museum}, connect.CodeFailedPrecondition},
		{"a stop the trip does not have", as(uid), &tripv1.SetStopLockedRequest{TripId: id, BaseVersion: v2.GetVersion(), StopId: uuid.NewString()}, connect.CodeInvalidArgument},
		{"a stop id that is not one", as(uid), &tripv1.SetStopLockedRequest{TripId: id, BaseVersion: v2.GetVersion(), StopId: "x"}, connect.CodeInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.SetStopLocked(tt.ctx, connect.NewRequest(tt.req))
			assert.Equal(t, tt.want, connect.CodeOf(err))
		})
	}
	assert.Equal(t, []string{"Tile Museum"}, lockedNames(getDraft(t, h, uid, id)), "a refused call changed the lock")

	v3 := lockStop(t, h, uid, v2, museum, false)
	assert.Empty(t, lockedNames(v3))
	vs = versionsOf(t, h, uid, tr.ID)
	assert.Equal(t, "Unlocked Tile Museum", vs[0].GetSummary())
	assert.Empty(t, lockedNames(getDraft(t, h, uid, id)))
}

// A whole-trip save neither clears a lock nor sets one, whatever the client
// sends: one that predates the field sends false for every stop, and nothing
// stops a newer one sending true.
func TestSaveTripNeverChangesLocks(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "lock-save-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"A", "B", "C"}, 0)
	id := tr.ID.String()
	stopA := tr.Days[0].Stops[0].ID.String()
	cur := lockStop(t, h, uid, getDraft(t, h, uid, id), stopA, true)
	require.Equal(t, []string{"A"}, lockedNames(cur))

	tests := []struct {
		name string
		edit func(p *tripv1.TripDraft)
		want []string
	}{
		{
			name: "an old client sends the trip back with no locks",
			edit: func(p *tripv1.TripDraft) {
				for _, s := range p.GetDays()[0].GetStops() {
					s.Locked = false
				}
				p.Title = "Lisbon, again"
			},
			want: []string{"A"},
		},
		{
			name: "a client cannot lock a stop by saving the trip",
			edit: func(p *tripv1.TripDraft) { p.GetDays()[0].GetStops()[1].Locked = true },
			want: []string{"A"},
		},
		{
			name: "a stop added by the save starts unlocked",
			edit: func(p *tripv1.TripDraft) {
				d := p.GetDays()[0]
				d.Stops = append(d.Stops, &tripv1.TripStop{Name: "D", OrderIndex: 3, Locked: true})
			},
			want: []string{"A"},
		},
		{
			name: "the locked stop moves within the save and stays locked",
			edit: func(p *tripv1.TripDraft) {
				stops := p.GetDays()[0].GetStops()
				stops[0], stops[2] = stops[2], stops[0]
				for i, s := range stops {
					s.OrderIndex = int32(i)
				}
			},
			want: []string{"A"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := getDraft(t, h, uid, id)
			tt.edit(p)
			saved, err := h.SaveTrip(as(uid), connect.NewRequest(&tripv1.SaveTripRequest{Trip: p, BaseVersion: p.GetVersion()}))
			require.NoError(t, err)
			assert.Equal(t, tt.want, lockedNames(saved.Msg), "in the save's answer")
			assert.Equal(t, tt.want, lockedNames(getDraft(t, h, uid, id)), "as stored")
		})
	}

	// A repository save with no change source (chat, the assistant, a
	// co-planner's apply) is held to the same rule.
	stored, err := repo.GetTrip(context.Background(), tr.ID, uid)
	require.NoError(t, err)
	for i := range stored.Days[0].Stops {
		stored.Days[0].Stops[i].Locked = !stored.Days[0].Stops[i].Locked
	}
	stored.ChangeSource = "editor"
	_, err = repo.SaveTrip(context.Background(), stored, stored.Version)
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, lockedNames(getDraft(t, h, uid, id)))
}

// Setting a note is a save of its own kind: it must not disturb a lock, and
// setting a lock must not disturb a note.
func TestLocksAndNotesDoNotDisturbEachOther(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "lock-note-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	id := tr.ID.String()
	stopA, stopB := tr.Days[0].Stops[0].ID.String(), tr.Days[0].Stops[1].ID.String()

	cur := lockStop(t, h, uid, getDraft(t, h, uid, id), stopA, true)
	noted, err := h.SetStopNote(as(uid), connect.NewRequest(&tripv1.SetStopNoteRequest{
		TripId: id, BaseVersion: cur.GetVersion(), StopId: stopB, Note: "book ahead",
	}))
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, lockedNames(noted.Msg), "a note cleared a lock")

	cur = lockStop(t, h, uid, noted.Msg, stopB, true)
	assert.Equal(t, []string{"A", "B"}, lockedNames(cur))
	assert.Equal(t, "book ahead", cur.GetDays()[0].GetStops()[1].GetUserNote(), "a lock erased a note")
}

func TestReorderAndMoveKeepLocks(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "lock-reorder-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"A", "B", "C"}, 1)
	id := tr.ID.String()
	day1, day2 := tr.Days[0].ID.String(), tr.Days[1].ID.String()
	a, b, c := tr.Days[0].Stops[0].ID.String(), tr.Days[0].Stops[1].ID.String(), tr.Days[0].Stops[2].ID.String()
	cur := lockStop(t, h, uid, getDraft(t, h, uid, id), b, true)

	// The suggestion keeps the locked stop's index; the traveller is free to
	// accept it or to move the locked stop themselves.
	reordered, err := h.ReorderStops(as(uid), connect.NewRequest(&tripv1.ReorderStopsRequest{
		TripId: id, DayId: day1, OrderedStopIds: []string{c, b, a}, BaseVersion: cur.GetVersion(),
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"C", "B", "A"}, stopNames(reordered.Msg))
	assert.Equal(t, []string{"B"}, lockedNames(reordered.Msg), "a reorder cleared the lock")

	reordered, err = h.ReorderStops(as(uid), connect.NewRequest(&tripv1.ReorderStopsRequest{
		TripId: id, DayId: day1, OrderedStopIds: []string{b, c, a}, BaseVersion: reordered.Msg.GetVersion(),
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"B", "C", "A"}, stopNames(reordered.Msg), "a lock stopped the traveller moving the stop")
	assert.Equal(t, []string{"B"}, lockedNames(reordered.Msg))

	moved, err := h.MoveStop(as(uid), connect.NewRequest(&tripv1.MoveStopRequest{
		TripId: id, BaseVersion: reordered.Msg.GetVersion(), StopId: b, ToDayId: day2,
	}))
	require.NoError(t, err)
	require.Len(t, moved.Msg.GetDays()[1].GetStops(), 1)
	assert.Equal(t, []string{"B"}, lockedNames(moved.Msg), "moving the stop to another day cleared the lock")
	assert.Equal(t, []string{"B"}, lockedNames(getDraft(t, h, uid, id)))
}

// A restore keeps the locks the stops have now, as it keeps their notes: a
// stop still on the trip keeps its lock (or its lack of one), and a stop the
// old version brings back comes back as it was in that version.
func TestRestoreKeepsCurrentLocks(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "lock-restore-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	id := tr.ID.String()
	stopA, stopB := tr.Days[0].Stops[0].ID.String(), tr.Days[0].Stops[1].ID.String()
	v1 := getDraft(t, h, uid, id)

	// v2: A locked. Restoring v1, where nothing was locked, keeps the lock.
	v2 := lockStop(t, h, uid, v1, stopA, true)
	v3, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: id, Version: v1.GetVersion(), BaseVersion: v2.GetVersion(),
	}))
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, lockedNames(v3.Msg), "a restore cleared a lock")

	// v4: A unlocked. Restoring v2, where A was locked, does not lock it again.
	v4 := lockStop(t, h, uid, v3.Msg, stopA, false)
	v5, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: id, Version: v2.GetVersion(), BaseVersion: v4.GetVersion(),
	}))
	require.NoError(t, err)
	assert.Empty(t, lockedNames(v5.Msg), "a restore locked a stop the traveller had unlocked")

	// v6: B locked. v7: B removed. Restoring v6 brings B back locked, under its id.
	v6 := lockStop(t, h, uid, v5.Msg, stopB, true)
	v7, err := h.RemoveStop(as(uid), connect.NewRequest(&tripv1.RemoveStopRequest{
		TripId: id, BaseVersion: v6.GetVersion(), StopId: stopB,
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"A"}, stopNames(v7.Msg))
	v8, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: id, Version: v6.GetVersion(), BaseVersion: v7.Msg.GetVersion(),
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"A", "B"}, stopNames(v8.Msg))
	assert.Equal(t, stopB, v8.Msg.GetDays()[0].GetStops()[1].GetId())
	assert.Equal(t, []string{"B"}, lockedNames(v8.Msg), "a removed stop came back without its lock")
	assert.Equal(t, []string{"B"}, lockedNames(getDraft(t, h, uid, id)), "as stored")

	// An old version shows the locks it had.
	old, err := h.GetTripVersion(as(uid), connect.NewRequest(&tripv1.GetTripVersionRequest{TripId: id, Version: v2.GetVersion()}))
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, lockedNames(old.Msg))
}

// A lock is the owner's arrangement of their own day: a viewer is never shown
// it, and someone else's copy starts without it.
func TestLocksAreNotSharedOrCopiedToOthers(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, repo := trackingHandler()
	h = h.WithSharing(NewSharingRepository(testTripDB, log), social.NewService(social.NewRepository(testTripDB), nil, log))
	owner := newTripUser(t, "lock-share-o-"+uuid.NewString()+"@loci.test")
	viewer := newTripUser(t, "lock-share-v-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, owner, []string{"Ribeira", "Bolhão"}, 0)
	id := tr.ID.String()
	lockStop(t, h, owner, getDraft(t, h, owner, id), tr.Days[0].Stops[0].ID.String(), true)

	for _, details := range []bool{false, true} {
		set, err := h.SetTripVisibility(as(owner), connect.NewRequest(&tripv1.SetTripVisibilityRequest{
			TripId: id, Visibility: tripv1.TripVisibility_TRIP_VISIBILITY_LINK, ShareDetails: details,
		}))
		require.NoError(t, err)
		assert.Equal(t, []string{"Ribeira"}, lockedNames(getDraft(t, h, owner, id)), "the owner still sees the lock")
		got, err := h.GetSharedTrip(ctx, connect.NewRequest(&tripv1.GetSharedTripRequest{ShareCode: set.Msg.GetShareCode()}))
		require.NoError(t, err)
		assert.Empty(t, lockedNames(got.Msg), "a lock leaked to a share link (details shared: %v)", details)
	}

	src, err := repo.GetTrip(ctx, tr.ID, owner)
	require.NoError(t, err)
	require.True(t, src.Days[0].Stops[0].Locked)

	theirs, err := repo.SaveTrip(ctx, copyOf(src, viewer), 0)
	require.NoError(t, err)
	got, err := repo.GetTrip(ctx, theirs.ID, viewer)
	require.NoError(t, err)
	assert.False(t, got.Days[0].Stops[0].Locked, "someone else's copy kept the owner's lock")

	mine, err := repo.SaveTrip(ctx, copyOf(src, owner), 0)
	require.NoError(t, err)
	got, err = repo.GetTrip(ctx, mine.ID, owner)
	require.NoError(t, err)
	assert.True(t, got.Days[0].Stops[0].Locked, "the owner's own duplicate lost the lock")
	assert.False(t, got.Days[0].Stops[1].Locked)
}
