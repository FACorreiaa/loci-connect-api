//go:build integration

package trip

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	commonv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/common"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/social"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
)

var trackingPage = &commonv1.PaginationRequest{Page: 1, PageSize: 50}

func trackingHandler() (*Handler, TrackingRepository) {
	repo := keptRepo()
	return NewHandler(repo, "https://api.example", nil, nil).WithTracking(repo), repo
}

// saveTracked writes a kept trip with one stop per name on day 1, plus
// extraDays empty days.
func saveTracked(t *testing.T, repo Repository, uid uuid.UUID, names []string, extraDays int) *Trip {
	t.Helper()
	day := TripDay{DayNumber: 1}
	for _, n := range names {
		day.Stops = append(day.Stops, TripStop{Name: n})
	}
	days := []TripDay{day}
	for i := 0; i < extraDays; i++ {
		days = append(days, TripDay{DayNumber: int32(i + 2)})
	}
	saved, err := repo.SaveTrip(context.Background(), &Trip{
		UserID: uid, CityName: "Lisbon", Title: "Lisbon", ChangeSource: "editor", Days: days,
	}, 0)
	require.NoError(t, err)
	return saved
}

func versionsOf(t *testing.T, h *Handler, uid, id uuid.UUID) []*tripv1.TripVersion {
	t.Helper()
	resp, err := h.ListTripVersions(as(uid), connect.NewRequest(&tripv1.ListTripVersionsRequest{
		TripId: id.String(), Pagination: trackingPage,
	}))
	require.NoError(t, err)
	return resp.Msg.GetVersions()
}

func listIDs(t *testing.T, h *Handler, uid uuid.UUID, filter tripv1.TripListFilter, includeMember bool) []string {
	t.Helper()
	resp, err := h.ListTrips(as(uid), connect.NewRequest(&tripv1.ListTripsRequest{
		Pagination: trackingPage, Filter: filter, IncludeMember: includeMember,
	}))
	require.NoError(t, err)
	out := make([]string, 0, len(resp.Msg.GetTrips()))
	for _, p := range resp.Msg.GetTrips() {
		out = append(out, p.GetId())
	}
	return out
}

func stopNames(p *tripv1.TripDraft) []string {
	var out []string
	for _, d := range p.GetDays() {
		for _, s := range d.GetStops() {
			out = append(out, s.GetName())
		}
	}
	return out
}

func TestRenameTripBumpsVersion(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-rename-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"Tile Museum"}, 0)

	resp, err := h.RenameTrip(as(uid), connect.NewRequest(&tripv1.RenameTripRequest{
		TripId: tr.ID.String(), BaseVersion: tr.Version, Title: "  Lisbon weekend  ",
	}))
	require.NoError(t, err)
	assert.Equal(t, "Lisbon weekend", resp.Msg.GetTitle())
	assert.Equal(t, tr.Version+1, resp.Msg.GetVersion())

	vs := versionsOf(t, h, uid, tr.ID)
	require.NotEmpty(t, vs)
	assert.Equal(t, "rename", vs[0].GetSource())
	assert.Equal(t, `Renamed to "Lisbon weekend"`, vs[0].GetSummary())

	_, err = h.RenameTrip(as(uid), connect.NewRequest(&tripv1.RenameTripRequest{
		TripId: tr.ID.String(), BaseVersion: tr.Version, Title: "Stale",
	}))
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}

func TestRenameValidates(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-renameval-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"Tile Museum"}, 0)

	for name, title := range map[string]string{
		"empty":     "",
		"blank":     "   ",
		"121 chars": strings.Repeat("a", 121),
		"121 runes": strings.Repeat("é", 121),
	} {
		_, err := h.RenameTrip(as(uid), connect.NewRequest(&tripv1.RenameTripRequest{
			TripId: tr.ID.String(), BaseVersion: tr.Version, Title: title,
		}))
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), name)
	}

	// The contract rejects the same before the handler runs.
	for _, title := range []string{"", strings.Repeat("a", 121)} {
		err := protovalidate.Validate(&tripv1.RenameTripRequest{TripId: tr.ID.String(), Title: title})
		assert.Error(t, err, "buf validate accepted %q", title)
	}

	// The limit is in characters, not bytes: 120 two-byte runes fit.
	long := strings.Repeat("é", 120)
	resp, err := h.RenameTrip(as(uid), connect.NewRequest(&tripv1.RenameTripRequest{
		TripId: tr.ID.String(), BaseVersion: tr.Version, Title: long,
	}))
	require.NoError(t, err)
	assert.Equal(t, long, resp.Msg.GetTitle())
}

func TestDeleteTripThenRestore(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-delete-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"Tile Museum"}, 0)
	id := tr.ID.String()

	_, err := h.DeleteTrip(as(uid), connect.NewRequest(&tripv1.DeleteTripRequest{TripId: id}))
	require.NoError(t, err)
	assert.Contains(t, listIDs(t, h, uid, tripv1.TripListFilter_TRIP_LIST_FILTER_DELETED, false), id)
	assert.NotContains(t, listIDs(t, h, uid, tripv1.TripListFilter_TRIP_LIST_FILTER_UNSPECIFIED, false), id)

	// Twice is not found: there is nothing left to delete.
	_, err = h.DeleteTrip(as(uid), connect.NewRequest(&tripv1.DeleteTripRequest{TripId: id}))
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))

	got, err := h.RestoreDeletedTrip(as(uid), connect.NewRequest(&tripv1.RestoreDeletedTripRequest{TripId: id}))
	require.NoError(t, err)
	assert.Equal(t, id, got.Msg.GetId())
	assert.Equal(t, tr.Version, got.Msg.GetVersion(), "delete and restore are not edits")
	assert.Contains(t, listIDs(t, h, uid, tripv1.TripListFilter_TRIP_LIST_FILTER_UNSPECIFIED, false), id)
	assert.NotContains(t, listIDs(t, h, uid, tripv1.TripListFilter_TRIP_LIST_FILTER_DELETED, false), id)

	// Only the owner deletes.
	other := newTripUser(t, "ht-delete2-"+uuid.NewString()+"@loci.test")
	_, err = h.DeleteTrip(as(other), connect.NewRequest(&tripv1.DeleteTripRequest{TripId: id}))
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}

func TestRestoreVersionRestoresStops(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-restore-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	v1Stops := []uuid.UUID{v1.Days[0].Stops[0].ID, v1.Days[0].Stops[1].ID}

	v2, err := h.AddStop(as(uid), connect.NewRequest(&tripv1.AddStopRequest{
		TripId: v1.ID.String(), BaseVersion: v1.Version, DayId: v1.Days[0].ID.String(),
		Stop: &tripv1.TripStop{Name: "C"},
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"A", "B", "C"}, stopNames(v2.Msg))

	v3, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: v1.ID.String(), Version: v1.Version, BaseVersion: v2.Msg.GetVersion(),
	}))
	require.NoError(t, err)
	assert.Equal(t, v2.Msg.GetVersion()+1, v3.Msg.GetVersion())
	assert.Equal(t, []string{"A", "B"}, stopNames(v3.Msg))
	stops := v3.Msg.GetDays()[0].GetStops()
	require.Len(t, stops, 2)
	assert.Equal(t, v1Stops[0].String(), stops[0].GetId())
	assert.Equal(t, v1Stops[1].String(), stops[1].GetId())
	assert.Equal(t, v1.Days[0].ID.String(), v3.Msg.GetDays()[0].GetId(), "the day kept its id")

	vs := versionsOf(t, h, uid, v1.ID)
	require.NotEmpty(t, vs)
	assert.Equal(t, "restore", vs[0].GetSource())
	assert.Equal(t, "Restored version 1", vs[0].GetSummary())

	_, err = h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: v1.ID.String(), Version: 99, BaseVersion: v3.Msg.GetVersion(),
	}))
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err), "a version that does not exist")
}

func TestRestoreVersionStaleBase(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-stale-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A"}, 0)
	_, err := h.RenameTrip(as(uid), connect.NewRequest(&tripv1.RenameTripRequest{
		TripId: v1.ID.String(), BaseVersion: v1.Version, Title: "Renamed",
	}))
	require.NoError(t, err)

	_, err = h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: v1.ID.String(), Version: 1, BaseVersion: v1.Version,
	}))
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

	cur, err := repo.GetTrip(context.Background(), v1.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, v1.Version+1, cur.Version, "a refused restore wrote nothing")
}

// A restore does not move the trip's dates: a dated trip that grew a day and
// is restored to its two-day version ends where its two days do.
func TestRestoreKeepsEndDateInStep(t *testing.T) {
	ctx := context.Background()
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-enddate-"+uuid.NewString()+"@loci.test")
	d1 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	d2 := d1.AddDate(0, 0, 1)
	v1, err := repo.SaveTrip(ctx, &Trip{
		UserID: uid, CityName: "Lisbon", Title: "Lisbon",
		Days: []TripDay{{DayNumber: 1, Date: &d1}, {DayNumber: 2, Date: &d2}},
	}, 0)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `UPDATE trips SET start_date = $1, end_date = $2 WHERE id = $3`, d1, d2, v1.ID)
	require.NoError(t, err)

	v2, err := h.AddDay(as(uid), connect.NewRequest(&tripv1.AddDayRequest{TripId: v1.ID.String(), BaseVersion: v1.Version}))
	require.NoError(t, err)
	require.Len(t, v2.Msg.GetDays(), 3)
	require.Equal(t, "2026-06-03", v2.Msg.GetEndDate())
	vs := versionsOf(t, h, uid, v1.ID)
	assert.Equal(t, "editor", vs[0].GetSource())
	assert.Equal(t, "Added day 3", vs[0].GetSummary())

	v3, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: v1.ID.String(), Version: v1.Version, BaseVersion: v2.Msg.GetVersion(),
	}))
	require.NoError(t, err)
	require.Len(t, v3.Msg.GetDays(), 2)
	assert.Equal(t, "2026-06-01", v3.Msg.GetStartDate())
	assert.Equal(t, "2026-06-02", v3.Msg.GetEndDate())

	fresh, err := repo.GetTrip(ctx, v1.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, "2026-06-02", fresh.EndDate.Format(time.DateOnly))
}

// Restoring a version from before the trip had dates keeps the dates it has
// now, and dates the restored days from them.
func TestRestoreKeepsStartDate(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, repo := trackingHandler()
	h = h.WithPlan(NewService(repo, NewPlanRepository(testTripDB, log), flights.DeepLinks{}))
	uid := newTripUser(t, "ht-startdate-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A"}, 1)
	require.Nil(t, v1.StartDate)

	v2, err := h.SetTripDates(as(uid), connect.NewRequest(&tripv1.SetTripDatesRequest{
		TripId: v1.ID.String(), BaseVersion: v1.Version, StartDate: "2026-06-01", EndDate: "2026-06-02",
	}))
	require.NoError(t, err)

	v3, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: v1.ID.String(), Version: v1.Version, BaseVersion: v2.Msg.GetVersion(),
	}))
	require.NoError(t, err)
	assert.Equal(t, "2026-06-01", v3.Msg.GetStartDate())
	assert.Equal(t, "2026-06-02", v3.Msg.GetEndDate())
	days := v3.Msg.GetDays()
	require.Len(t, days, 2)
	require.NotNil(t, days[0].GetDate())
	require.NotNil(t, days[1].GetDate())
	assert.Equal(t, "2026-06-01", days[0].GetDate().AsTime().UTC().Format(time.DateOnly))
	assert.Equal(t, "2026-06-02", days[1].GetDate().AsTime().UTC().Format(time.DateOnly))
}

// proposalFixer writes a checker proposal whenever it is told about a trip,
// as the production fixer may.
type proposalFixer struct {
	t    *testing.T
	once sync.Once
	done chan struct{}
}

func (f *proposalFixer) OfferMoves(ctx context.Context, tr *Trip, _ []StopMove) {
	_, err := testTripDB.Exec(ctx, `
		INSERT INTO trip_action_proposals (user_id, trip_id, action, summary, expires_at, source)
		VALUES ($1, $2, '{}', 'move it', NOW() + interval '1 day', 'checker')`, tr.UserID, tr.ID)
	assert.NoError(f.t, err)
	f.once.Do(func() { close(f.done) })
}

// Reading an old version, or the deleted list, is not a read of the live
// trip: nothing is checked against the map and nothing is offered.
func TestGetTripVersionNoCheckerOffers(t *testing.T) {
	ctx := context.Background()
	checker := &fakeStopChecker{}
	fixer := &proposalFixer{t: t, done: make(chan struct{})}
	h, repo := trackingHandler()
	h = h.WithStopChecks(checker).WithStopFixes(fixer)
	uid := newTripUser(t, "ht-nochecks-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"Tile Museum"}, 0)
	offers := func() int {
		var n int
		require.NoError(t, testTripDB.QueryRow(ctx,
			`SELECT count(*) FROM trip_action_proposals WHERE source='checker' AND trip_id=$1`, tr.ID).Scan(&n))
		return n
	}

	got, err := h.GetTripVersion(as(uid), connect.NewRequest(&tripv1.GetTripVersionRequest{
		TripId: tr.ID.String(), Version: tr.Version,
	}))
	require.NoError(t, err)
	assert.Equal(t, []string{"Tile Museum"}, stopNames(got.Msg))
	assert.Equal(t, tr.Version, got.Msg.GetVersion())
	assert.Nil(t, checker.got, "an old version was checked against the map")

	_, err = h.DeleteTrip(as(uid), connect.NewRequest(&tripv1.DeleteTripRequest{TripId: tr.ID.String()}))
	require.NoError(t, err)
	assert.Contains(t, listIDs(t, h, uid, tripv1.TripListFilter_TRIP_LIST_FILTER_DELETED, false), tr.ID.String())
	assert.Nil(t, checker.got, "a deleted trip was checked against the map")
	assert.Zero(t, offers())

	// The fixture can offer: a read of the live trip does.
	_, err = h.RestoreDeletedTrip(as(uid), connect.NewRequest(&tripv1.RestoreDeletedTripRequest{TripId: tr.ID.String()}))
	require.NoError(t, err)
	_, err = h.GetTrip(as(uid), connect.NewRequest(&tripv1.GetTripRequest{TripId: tr.ID.String()}))
	require.NoError(t, err)
	select {
	case <-fixer.done:
	case <-time.After(5 * time.Second):
		t.Fatal("GetTrip never offered fixes")
	}
	assert.Equal(t, 1, offers())
}

func TestSetStopNoteNotShared(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, repo := trackingHandler()
	h = h.WithSharing(NewSharingRepository(testTripDB, log), social.NewService(social.NewRepository(testTripDB), nil, log))
	uid := newTripUser(t, "ht-note-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"Tile Museum"}, 0)
	stopID := tr.Days[0].Stops[0].ID.String()

	resp, err := h.SetStopNote(as(uid), connect.NewRequest(&tripv1.SetStopNoteRequest{
		TripId: tr.ID.String(), BaseVersion: tr.Version, StopId: stopID, Note: "  buy the combined ticket  ",
	}))
	require.NoError(t, err)
	assert.Equal(t, "buy the combined ticket", resp.Msg.GetDays()[0].GetStops()[0].GetUserNote())
	assert.Equal(t, tr.Version+1, resp.Msg.GetVersion())
	vs := versionsOf(t, h, uid, tr.ID)
	assert.Equal(t, "note", vs[0].GetSource())
	assert.Equal(t, "Note on Tile Museum", vs[0].GetSummary())

	own, err := h.GetTrip(as(uid), connect.NewRequest(&tripv1.GetTripRequest{TripId: tr.ID.String()}))
	require.NoError(t, err)
	assert.Equal(t, "buy the combined ticket", own.Msg.GetDays()[0].GetStops()[0].GetUserNote())

	shared := func(details bool) *tripv1.TripDraft {
		set, err := h.SetTripVisibility(as(uid), connect.NewRequest(&tripv1.SetTripVisibilityRequest{
			TripId: tr.ID.String(), Visibility: tripv1.TripVisibility_TRIP_VISIBILITY_LINK, ShareDetails: details,
		}))
		require.NoError(t, err)
		got, err := h.GetSharedTrip(context.Background(), connect.NewRequest(&tripv1.GetSharedTripRequest{
			ShareCode: set.Msg.GetShareCode(),
		}))
		require.NoError(t, err)
		return got.Msg
	}
	assert.Empty(t, shared(false).GetDays()[0].GetStops()[0].GetUserNote(), "a user note leaked to a share link")
	assert.Equal(t, "buy the combined ticket", shared(true).GetDays()[0].GetStops()[0].GetUserNote(),
		"details shared on purpose include the user note, as they include notes")

	_, err = h.SetStopNote(as(uid), connect.NewRequest(&tripv1.SetStopNoteRequest{
		TripId: tr.ID.String(), BaseVersion: resp.Msg.GetVersion(), StopId: uuid.NewString(), Note: "x",
	}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "a stop the trip does not have")
}

func TestSavedAtInDraft(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-savedat-"+uuid.NewString()+"@loci.test")
	draft := newDraft(t, repo, uid)
	get := func() *tripv1.TripDraft {
		resp, err := h.GetTrip(as(uid), connect.NewRequest(&tripv1.GetTripRequest{TripId: draft.ID.String()}))
		require.NoError(t, err)
		return resp.Msg
	}
	assert.Nil(t, get().SavedAt, "a draft has no saved_at")

	kept, err := h.SetTripKept(as(uid), connect.NewRequest(&tripv1.SetTripKeptRequest{TripId: draft.ID.String(), Kept: true}))
	require.NoError(t, err)
	assert.NotNil(t, kept.Msg.SavedAt)
	assert.Equal(t, draft.Version, kept.Msg.GetVersion(), "keeping is not an edit")
	assert.NotNil(t, get().SavedAt, "a kept trip has saved_at")
	assert.Contains(t, listIDs(t, h, uid, tripv1.TripListFilter_TRIP_LIST_FILTER_KEPT, false), draft.ID.String())

	unkept, err := h.SetTripKept(as(uid), connect.NewRequest(&tripv1.SetTripKeptRequest{TripId: draft.ID.String(), Kept: false}))
	require.NoError(t, err)
	assert.Nil(t, unkept.Msg.SavedAt)
	assert.Contains(t, listIDs(t, h, uid, tripv1.TripListFilter_TRIP_LIST_FILTER_DRAFTS, false), draft.ID.String())
}

func TestAddAndRemoveDay(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-days-"+uuid.NewString()+"@loci.test")
	tr := saveTracked(t, repo, uid, []string{"A"}, 1)
	first := tr.Days[0].ID.String()

	added, err := h.AddDay(as(uid), connect.NewRequest(&tripv1.AddDayRequest{
		TripId: tr.ID.String(), BaseVersion: tr.Version, AfterDayId: &first,
	}))
	require.NoError(t, err)
	days := added.Msg.GetDays()
	require.Len(t, days, 3)
	assert.Empty(t, days[1].GetStops(), "the new day is empty")
	assert.Equal(t, "Added day 2", versionsOf(t, h, uid, tr.ID)[0].GetSummary())

	removed, err := h.RemoveDay(as(uid), connect.NewRequest(&tripv1.RemoveDayRequest{
		TripId: tr.ID.String(), BaseVersion: added.Msg.GetVersion(), DayId: days[0].GetId(),
	}))
	require.NoError(t, err)
	require.Len(t, removed.Msg.GetDays(), 2)
	assert.Empty(t, stopNames(removed.Msg), "day 1 went with its stop")
	vs := versionsOf(t, h, uid, tr.ID)
	assert.Equal(t, "editor", vs[0].GetSource())
	assert.Equal(t, "Removed day 1", vs[0].GetSummary())

	_, err = h.RemoveDay(as(uid), connect.NewRequest(&tripv1.RemoveDayRequest{
		TripId: tr.ID.String(), BaseVersion: removed.Msg.GetVersion(), DayId: uuid.NewString(),
	}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}

// The kept and draft filters apply to member trips too; the deleted list is
// the caller's own whatever include_member says.
func TestListTripsMemberFilters(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	socialSvc := social.NewService(social.NewRepository(testTripDB), nil, log)
	h, repo := trackingHandler()
	h = h.WithSharing(NewSharingRepository(testTripDB, log), socialSvc).WithMembers(NewMembersRepository(testTripDB, log), socialSvc)
	ana := newTripUser(t, "ht-mem-ana-"+uuid.NewString()+"@loci.test")
	rui := newTripUser(t, "ht-mem-rui-"+uuid.NewString()+"@loci.test")

	anaKept := saveTracked(t, repo, ana, []string{"A"}, 0)
	anaDraft := newDraft(t, repo, ana)
	ruiKept := saveTracked(t, repo, rui, []string{"R"}, 0)
	ruiDraft := newDraft(t, repo, rui)
	for _, id := range []uuid.UUID{anaKept.ID, anaDraft.ID} {
		_, err := testTripDB.Exec(ctx, `INSERT INTO trip_members (trip_id, user_id, role) VALUES ($1, $2, 'co_planner')`, id, rui)
		require.NoError(t, err)
	}

	kept := listIDs(t, h, rui, tripv1.TripListFilter_TRIP_LIST_FILTER_KEPT, true)
	assert.ElementsMatch(t, []string{anaKept.ID.String(), ruiKept.ID.String()}, kept)
	drafts := listIDs(t, h, rui, tripv1.TripListFilter_TRIP_LIST_FILTER_DRAFTS, true)
	assert.ElementsMatch(t, []string{anaDraft.ID.String(), ruiDraft.ID.String()}, drafts)

	require.NoError(t, repo.SoftDelete(ctx, anaKept.ID, ana))
	require.NoError(t, repo.SoftDelete(ctx, ruiDraft.ID, rui))
	assert.Equal(t, []string{ruiDraft.ID.String()}, listIDs(t, h, rui, tripv1.TripListFilter_TRIP_LIST_FILTER_DELETED, true),
		"a member saw the owner's deleted trip")
	assert.Equal(t, []string{anaKept.ID.String()}, listIDs(t, h, ana, tripv1.TripListFilter_TRIP_LIST_FILTER_DELETED, true))
}

// A handler built without WithTracking answers Unimplemented for every
// tracking RPC and for a filtered list, and lists as before otherwise.
func TestTrackingRPCsNeedTracking(t *testing.T) {
	repo := keptRepo()
	h := NewHandler(repo, "https://api.example", nil, nil)
	uid := newTripUser(t, "ht-off-"+uuid.NewString()+"@loci.test")
	ctx := as(uid)
	id := uuid.NewString()
	calls := map[string]func() error{
		"SetTripKept": func() error {
			_, err := h.SetTripKept(ctx, connect.NewRequest(&tripv1.SetTripKeptRequest{TripId: id}))
			return err
		},
		"RenameTrip": func() error {
			_, err := h.RenameTrip(ctx, connect.NewRequest(&tripv1.RenameTripRequest{TripId: id, Title: "x"}))
			return err
		},
		"DeleteTrip": func() error {
			_, err := h.DeleteTrip(ctx, connect.NewRequest(&tripv1.DeleteTripRequest{TripId: id}))
			return err
		},
		"RestoreDeletedTrip": func() error {
			_, err := h.RestoreDeletedTrip(ctx, connect.NewRequest(&tripv1.RestoreDeletedTripRequest{TripId: id}))
			return err
		},
		"AddDay": func() error {
			_, err := h.AddDay(ctx, connect.NewRequest(&tripv1.AddDayRequest{TripId: id}))
			return err
		},
		"RemoveDay": func() error {
			_, err := h.RemoveDay(ctx, connect.NewRequest(&tripv1.RemoveDayRequest{TripId: id, DayId: id}))
			return err
		},
		"SetStopNote": func() error {
			_, err := h.SetStopNote(ctx, connect.NewRequest(&tripv1.SetStopNoteRequest{TripId: id, StopId: id}))
			return err
		},
		"SetStopLocked": func() error {
			_, err := h.SetStopLocked(ctx, connect.NewRequest(&tripv1.SetStopLockedRequest{TripId: id, StopId: id}))
			return err
		},
		"ListTripVersions": func() error {
			_, err := h.ListTripVersions(ctx, connect.NewRequest(&tripv1.ListTripVersionsRequest{TripId: id, Pagination: trackingPage}))
			return err
		},
		"GetTripVersion": func() error {
			_, err := h.GetTripVersion(ctx, connect.NewRequest(&tripv1.GetTripVersionRequest{TripId: id, Version: 1}))
			return err
		},
		"RestoreTripVersion": func() error {
			_, err := h.RestoreTripVersion(ctx, connect.NewRequest(&tripv1.RestoreTripVersionRequest{TripId: id, Version: 1}))
			return err
		},
		"ListTrips(KEPT)": func() error {
			_, err := h.ListTrips(ctx, connect.NewRequest(&tripv1.ListTripsRequest{
				Pagination: trackingPage, Filter: tripv1.TripListFilter_TRIP_LIST_FILTER_KEPT,
			}))
			return err
		},
	}
	for name, call := range calls {
		assert.Equal(t, connect.CodeUnimplemented, connect.CodeOf(call()), name)
	}
	_, err := h.ListTrips(ctx, connect.NewRequest(&tripv1.ListTripsRequest{Pagination: trackingPage}))
	assert.NoError(t, err)
	// SuggestStopOrder reads no trip: it answers without tracking, and an
	// empty request is how a client finds that out.
	_, err = h.SuggestStopOrder(ctx, connect.NewRequest(&tripv1.SuggestStopOrderRequest{}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}

// saved_at and user_note are the server's: a whole-trip save never sets them.
func TestTripFromProtoIgnoresServerOwnedFields(t *testing.T) {
	p := &tripv1.TripDraft{
		Title: "x", CityName: "Lisbon", SavedAt: timestamppb.Now(),
		Days: []*tripv1.TripDay{{DayNumber: 1, Stops: []*tripv1.TripStop{{Name: "A", UserNote: "mine"}}}},
	}
	tr, err := tripFromProto(p, uuid.New())
	require.NoError(t, err)
	assert.Nil(t, tr.SavedAt)
	assert.Empty(t, tr.Days[0].Stops[0].UserNote)
	p.Days[0].Stops[0].Locked = true
	tr, err = tripFromProto(p, uuid.New())
	require.NoError(t, err)
	assert.False(t, tr.Days[0].Stops[0].Locked, "a client locked a stop through a whole-trip save")
	locked := tripToProto(&Trip{Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "A", Locked: true}}}}})
	assert.True(t, locked.GetDays()[0].GetStops()[0].GetLocked())

	now := time.Now()
	out := tripToProto(&Trip{SavedAt: &now, Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "A", UserNote: "mine"}}}}})
	require.NotNil(t, out.SavedAt)
	assert.Equal(t, "mine", out.GetDays()[0].GetStops()[0].GetUserNote())
	assert.Nil(t, tripToProto(&Trip{}).SavedAt)
}

// A restore keeps the notes the stops have now: a stop still on the trip
// keeps its note, and one the old version brings back comes back with the
// note it had in that version, under its old id.
func TestRestoreKeepsCurrentUserNotes(t *testing.T) {
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-restorenote-"+uuid.NewString()+"@loci.test")
	v1 := saveTracked(t, repo, uid, []string{"A", "B"}, 0)
	id := v1.ID.String()
	stopA := v1.Days[0].Stops[0].ID.String()

	v2, err := h.SetStopNote(as(uid), connect.NewRequest(&tripv1.SetStopNoteRequest{
		TripId: id, BaseVersion: v1.Version, StopId: stopA, Note: "book ahead",
	}))
	require.NoError(t, err)

	v3, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: id, Version: v1.Version, BaseVersion: v2.Msg.GetVersion(),
	}))
	require.NoError(t, err)
	assert.Equal(t, "book ahead", v3.Msg.GetDays()[0].GetStops()[0].GetUserNote(), "a restore erased a note")

	v4, err := h.RemoveStop(as(uid), connect.NewRequest(&tripv1.RemoveStopRequest{
		TripId: id, BaseVersion: v3.Msg.GetVersion(), StopId: stopA,
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"B"}, stopNames(v4.Msg))

	v5, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: id, Version: v2.Msg.GetVersion(), BaseVersion: v4.Msg.GetVersion(),
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"A", "B"}, stopNames(v5.Msg))
	assert.Equal(t, stopA, v5.Msg.GetDays()[0].GetStops()[0].GetId(), "a removed stop came back under a new id")
	assert.Equal(t, "book ahead", v5.Msg.GetDays()[0].GetStops()[0].GetUserNote(), "a removed stop came back without its note")
}

// Restore undoes a removal: a stop removed after v1 comes back from v1 with
// its v1 id and its v1 note, and so does a removed day with its stops.
func TestRestoreBringsRemovedStopsBackUnderTheirIDs(t *testing.T) {
	ctx := context.Background()
	h, repo := trackingHandler()
	uid := newTripUser(t, "ht-restoreids-"+uuid.NewString()+"@loci.test")

	v1, err := repo.SaveTrip(ctx, &Trip{
		UserID: uid, CityName: "Lisbon", Title: "Lisbon", ChangeSource: "note",
		Days: []TripDay{
			{DayNumber: 1, Stops: []TripStop{{Name: "A", UserNote: "note A"}, {Name: "B", OrderIndex: 1, UserNote: "note B"}}},
			{DayNumber: 2, Stops: []TripStop{{Name: "C", UserNote: "note C"}}},
		},
	}, 0)
	require.NoError(t, err)
	id := v1.ID.String()
	stopA, stopB, stopC := v1.Days[0].Stops[0].ID, v1.Days[0].Stops[1].ID, v1.Days[1].Stops[0].ID
	day2 := v1.Days[1].ID

	// v2: B is removed. v3: day 2 (with C) is removed.
	v2, err := h.RemoveStop(as(uid), connect.NewRequest(&tripv1.RemoveStopRequest{
		TripId: id, BaseVersion: v1.Version, StopId: stopB.String(),
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"A", "C"}, stopNames(v2.Msg))
	cur, err := repo.GetTrip(ctx, v1.ID, uid)
	require.NoError(t, err)
	cur.Days = cur.Days[:1]
	cur.ChangeSource = "editor"
	v3, err := repo.SaveTrip(ctx, cur, cur.Version)
	require.NoError(t, err)
	require.Len(t, v3.Days, 1)

	v4, err := h.RestoreTripVersion(as(uid), connect.NewRequest(&tripv1.RestoreTripVersionRequest{
		TripId: id, Version: v1.Version, BaseVersion: v3.Version,
	}))
	require.NoError(t, err)
	days := v4.Msg.GetDays()
	require.Len(t, days, 2)
	require.Len(t, days[0].GetStops(), 2)
	require.Len(t, days[1].GetStops(), 1)
	assert.Equal(t, stopA.String(), days[0].GetStops()[0].GetId())
	assert.Equal(t, "note A", days[0].GetStops()[0].GetUserNote())
	assert.Equal(t, stopB.String(), days[0].GetStops()[1].GetId(), "the removed stop came back under a new id")
	assert.Equal(t, "note B", days[0].GetStops()[1].GetUserNote(), "the removed stop came back without its v1 note")
	assert.Equal(t, day2.String(), days[1].GetId(), "the removed day came back under a new id")
	assert.Equal(t, stopC.String(), days[1].GetStops()[0].GetId())
	assert.Equal(t, "note C", days[1].GetStops()[0].GetUserNote())

	// What was read back is what is stored.
	got, err := repo.GetTrip(ctx, v1.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, stopB, got.Days[0].Stops[1].ID)
	assert.Equal(t, "note B", got.Days[0].Stops[1].UserNote)
}
