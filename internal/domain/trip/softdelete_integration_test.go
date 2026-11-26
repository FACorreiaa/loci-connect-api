//go:build integration

package trip

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/social"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripbrief"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/userdata"
)

// A soft-deleted trip must vanish from every reader at once, however it was
// shared: by link, to a friend's feed, to a co-planner, as a travel brief and
// in the owner's data export. One trip, shared every way, then deleted.
func TestSoftDeletedTripIsHiddenEverywhere(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := NewRepository(testTripDB, log)
	socialSvc := social.NewService(social.NewRepository(testTripDB), nil, log)
	members := NewMembersRepository(testTripDB, log)
	h := NewHandler(repo, "https://api.example", nil, nil).
		WithSharing(NewSharingRepository(testTripDB, log), socialSvc).
		WithMembers(members, socialSvc)

	ana := newTripUser(t, "sd-ana-"+uuid.NewString()+"@loci.test")
	rui := newTripUser(t, "sd-rui-"+uuid.NewString()+"@loci.test")
	fan := newTripUser(t, "sd-fan-"+uuid.NewString()+"@loci.test")

	trip, err := repo.SaveTrip(ctx, &Trip{
		UserID: ana, CityName: "Lisbon", Title: "Lisbon soft delete",
		Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Miradouro"}}}},
	}, 0)
	require.NoError(t, err)

	// Shared by link.
	set, err := h.SetTripVisibility(as(ana), connect.NewRequest(&tripv1.SetTripVisibilityRequest{
		TripId: trip.ID.String(), Visibility: tripv1.TripVisibility_TRIP_VISIBILITY_LINK,
	}))
	require.NoError(t, err)
	code := set.Msg.GetShareCode()
	require.NotEmpty(t, code)
	sharedOpens := func() error {
		_, err := h.GetSharedTrip(context.Background(), connect.NewRequest(&tripv1.GetSharedTripRequest{ShareCode: code}))
		return err
	}
	require.NoError(t, sharedOpens())

	// A co-planner.
	_, err = testTripDB.Exec(ctx, `INSERT INTO trip_members (trip_id, user_id, role) VALUES ($1, $2, 'co_planner')`, trip.ID, rui)
	require.NoError(t, err)
	memberList := func() []*Trip {
		got, _, _, err := members.ListWithMember(ctx, rui, ListAll, 50, 0)
		require.NoError(t, err)
		return got
	}
	require.Contains(t, ids(memberList()), trip.ID)

	// A follower's feed, with the trip public and an event on it.
	_, err = testTripDB.Exec(ctx, `UPDATE trips SET visibility = 4 WHERE id = $1`, trip.ID)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `INSERT INTO follows (follower_id, followee_id) VALUES ($1, $2)`, fan, ana)
	require.NoError(t, err)
	feedRepo := social.NewFeedRepository(testTripDB)
	require.NoError(t, feedRepo.Post(ctx, social.FeedEvent{
		Actor: ana, Kind: 3, RefKey: "trip:" + trip.ID.String(), TripID: &trip.ID, Payload: map[string]any{},
	}))
	feedHas := func() bool {
		rows, err := feedRepo.Feed(ctx, fan, nil, 50)
		require.NoError(t, err)
		for _, r := range rows {
			if r.TripID != nil && *r.TripID == trip.ID {
				return true
			}
		}
		return false
	}
	require.True(t, feedHas())

	// Today's trip brief for the owner.
	_, err = testTripDB.Exec(ctx, `INSERT INTO notification_settings (user_id, trip_reminders) VALUES ($1, true)`, ana)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `INSERT INTO push_devices (user_id, platform, endpoint) VALUES ($1, 'apns', $2)`, ana, "apns-"+ana.String())
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `UPDATE trips SET start_date = CURRENT_DATE - 1, end_date = CURRENT_DATE + 1 WHERE id = $1`, trip.ID)
	require.NoError(t, err)
	briefRepo := tripbrief.NewRepository(testTripDB)
	briefHas := func() bool {
		all, err := briefRepo.Due(ctx, time.Now().UTC(), tripbrief.KindMorning, 0, 24, 10000)
		require.NoError(t, err)
		for _, c := range all {
			if c.TripID == trip.ID {
				return true
			}
		}
		return false
	}
	require.True(t, briefHas())

	// The owner's data export.
	exporter := userdata.NewExporter(testTripDB, log)
	exportHas := func() bool {
		b, err := exporter.Build(ctx, ana, nil)
		require.NoError(t, err)
		raw, err := b.JSON()
		require.NoError(t, err)
		return strings.Contains(string(raw), "Lisbon soft delete")
	}
	require.True(t, exportHas())

	// Delete it.
	require.NoError(t, repo.SoftDelete(ctx, trip.ID, ana))

	err = sharedOpens()
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err), "share link opened a deleted trip")
	assert.False(t, feedHas(), "friend feed shows a deleted trip")
	assert.NotContains(t, ids(memberList()), trip.ID, "member list shows a deleted trip")
	assert.False(t, briefHas(), "trip brief covers a deleted trip")
	assert.False(t, exportHas(), "data export includes a deleted trip")

	// The sharing reads agree.
	sharing := NewSharingRepository(testTripDB, log)
	_, err = sharing.TripByID(ctx, trip.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = sharing.TripByShareCode(ctx, code)
	assert.ErrorIs(t, err, ErrNotFound)
	visible, total, err := sharing.ListVisibleTrips(ctx, []uuid.UUID{ana}, []Visibility{VisibilityPublic}, 50, 0)
	require.NoError(t, err)
	assert.Empty(t, visible)
	assert.Zero(t, total)
	followed, _, err := sharing.ListFollowedTrips(ctx, []uuid.UUID{ana}, nil, 50, 0)
	require.NoError(t, err)
	assert.Empty(t, followed)
	_, err = members.CoPlannersMayApply(ctx, trip.ID)
	assert.ErrorIs(t, err, ErrNotFound)

	// The owner still finds it in the deleted list, via the member list too.
	gone, _, _, err := members.ListWithMember(ctx, ana, ListDeleted, 50, 0)
	require.NoError(t, err)
	assert.Contains(t, ids(gone), trip.ID)
}

func TestPurge(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := NewRepository(testTripDB, log)
	h := NewHandler(repo, "https://api.example", nil, nil).
		WithSharing(NewSharingRepository(testTripDB, log), social.NewService(social.NewRepository(testTripDB), nil, log))

	ana := newTripUser(t, "purge-ana-"+uuid.NewString()+"@loci.test")
	rui := newTripUser(t, "purge-rui-"+uuid.NewString()+"@loci.test")
	eve := newTripUser(t, "purge-eve-"+uuid.NewString()+"@loci.test")

	old := newDraft(t, repo, ana)
	recent := newDraft(t, repo, ana)

	// A copy by link, a member, a pending proposal and a journal entry.
	set, err := h.SetTripVisibility(as(ana), connect.NewRequest(&tripv1.SetTripVisibilityRequest{
		TripId: old.ID.String(), Visibility: tripv1.TripVisibility_TRIP_VISIBILITY_LINK,
	}))
	require.NoError(t, err)
	cp, err := h.CopyTrip(as(eve), connect.NewRequest(&tripv1.CopyTripRequest{
		Source: &tripv1.CopyTripRequest_ShareCode{ShareCode: set.Msg.GetShareCode()},
	}))
	require.NoError(t, err)
	copyID := uuid.MustParse(cp.Msg.GetTripId())
	_, err = testTripDB.Exec(ctx, `INSERT INTO trip_members (trip_id, user_id, role) VALUES ($1, $2, 'viewer')`, old.ID, rui)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `
		INSERT INTO trip_action_proposals (user_id, trip_id, action, summary, expires_at)
		VALUES ($1, $2, '{}', 'move it', NOW() + interval '1 day')`, ana, old.ID)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `INSERT INTO trip_day_diaries (day_id, trip_id, body) VALUES ($1, $2, 'lovely')`, uuid.New(), old.ID)
	require.NoError(t, err)

	_, err = testTripDB.Exec(ctx, `UPDATE trips SET deleted_at = NOW() - interval '31 days' WHERE id = $1`, old.ID)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `UPDATE trips SET deleted_at = NOW() - interval '29 days' WHERE id = $1`, recent.ID)
	require.NoError(t, err)

	var before int
	require.NoError(t, testTripDB.QueryRow(ctx, `SELECT COUNT(*) FROM trips WHERE deleted_at < NOW() - interval '30 days'`).Scan(&before))
	// Other tests may leave their own expired rows behind; count only ours.
	p := NewPurger(testTripDB, nil, log)
	n, err := p.Purge(ctx, time.Now())
	require.NoError(t, err)
	assert.EqualValues(t, before, n)
	assert.GreaterOrEqual(t, n, int64(1))

	exists := func(id uuid.UUID) bool {
		var c int
		require.NoError(t, testTripDB.QueryRow(ctx, `SELECT COUNT(*) FROM trips WHERE id = $1`, id).Scan(&c))
		return c == 1
	}
	assert.False(t, exists(old.ID), "the trip deleted 31 days ago is purged")
	assert.True(t, exists(recent.ID), "the trip deleted 29 days ago stays")
	assert.True(t, exists(copyID), "the copy survives its source")

	var from *uuid.UUID
	require.NoError(t, testTripDB.QueryRow(ctx, `SELECT copied_from_trip_id FROM trips WHERE id = $1`, copyID).Scan(&from))
	assert.Nil(t, from, "the copy's link to the purged source is cleared")

	for _, table := range []string{"trip_members", "trip_action_proposals", "trip_day_diaries", "trip_days"} {
		var c int
		require.NoError(t, testTripDB.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE trip_id = $1`, old.ID).Scan(&c))
		assert.Zero(t, c, table+" rows go with the trip")
	}

	// Run again: nothing left to purge but the same recent trip stays.
	n, err = p.Purge(ctx, time.Now())
	require.NoError(t, err)
	assert.Zero(t, n)
}
