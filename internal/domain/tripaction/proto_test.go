package tripaction

import (
	"fmt"
	"testing"
	"time"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

func TestToProto(t *testing.T) {
	p := &Proposal{
		ID: uuid.New(), TripID: uuid.New(), Summary: "4★ hotels in Lisbon",
		Action:    Action{Kind: KindSearchHotels, City: "Lisbon", MinStars: 4, MaxStars: 4},
		Options:   []Option{{Label: "Hotel Avenida · 4★", Stay: &trip.TripStay{CityName: "Lisbon", Name: "Hotel Avenida"}}},
		ExpiresAt: time.Now(),
	}
	got := ToProto(p)
	require.Equal(t, p.ID.String(), got.GetId())
	require.EqualValues(t, 4, got.GetAction().GetSearchHotels().GetMinStars())
	require.Equal(t, "Hotel Avenida", got.GetOptions()[0].GetStay().GetName())

	f := ToProto(&Proposal{Action: Action{Kind: KindSearchFlights, Origin: Place{Name: "NYC"}, Destination: Place{Name: "Lisbon", IATA: "LIS"}, Depart: "2026-11-12", Passengers: 2, Cabin: "business"}})
	sf := f.GetAction().GetSearchFlights()
	require.Nil(t, sf.GetOrigin().Iata)
	require.Equal(t, "LIS", sf.GetDestination().GetIata())
	require.Nil(t, sf.ReturnDate)
	require.Equal(t, tripv1.FlightCabin_FLIGHT_CABIN_BUSINESS, sf.GetCabin())
}

func TestStopEditsRoundTrip(t *testing.T) {
	day, stop := uuid.NewString(), uuid.NewString()
	for _, a := range []Action{
		{Kind: KindAddStop, DayID: day, Stop: &trip.TripStop{Name: "Pastéis de Belém"}},
		{Kind: KindRemoveStop, StopID: stop},
		{Kind: KindReplaceStop, StopID: stop, Stop: &trip.TripStop{Name: "LX Factory"}},
		{Kind: KindMoveStop, StopID: stop, ToDayID: day, ToIndex: 2},
	} {
		pa := actionToProto(a)
		got, err := ActionFromProto(pa)
		require.NoError(t, err, a.Kind)
		require.Equal(t, a.Kind, got.Kind)
		require.Equal(t, a.DayID, got.DayID)
		require.Equal(t, a.StopID, got.StopID)
		require.Equal(t, a.ToDayID, got.ToDayID)
		require.Equal(t, a.ToIndex, got.ToIndex)
		if a.Stop != nil {
			require.Equal(t, a.Stop.Name, got.Stop.Name)
			require.Empty(t, pa.GetAddStop().GetStop().GetId()+pa.GetReplaceStop().GetReplacement().GetId(), "a new stop has no id yet")
		}
	}
	_, err := ActionFromProto(actionToProto(Action{Kind: KindSetDates, StartDate: "2026-11-01", EndDate: "2026-11-02"}))
	require.ErrorIs(t, err, ErrInvalid)
}

func TestViewToProto(t *testing.T) {
	v := &View{
		Proposal: Proposal{ID: uuid.New(), TripID: uuid.New(), Status: StatusApplied, Source: SourceEditor, BaseVersion: 7, CreatedAt: time.Now()},
		Tally:    Tally{Up: 2, Down: 1, Mine: -1},
	}
	got := ViewToProto(v)
	require.Equal(t, chatv1.ProposalStatus_PROPOSAL_STATUS_APPLIED, got.GetStatus())
	require.Equal(t, chatv1.ProposalSource_PROPOSAL_SOURCE_EDITOR, got.GetSource())
	require.Equal(t, int64(7), got.GetBaseVersion())
	require.Equal(t, []int32{2, 1, -1}, []int32{got.GetUpVotes(), got.GetDownVotes(), got.GetMyReaction()})
	require.NotNil(t, got.GetCreatedAt())
}

func TestEditToProto(t *testing.T) {
	owner, other := uuid.New(), uuid.New()
	a, b := uuid.New(), uuid.New()
	r := &EditResult{
		TripID: uuid.New(), Trip: &trip.Trip{ID: uuid.New(), UserID: owner, Title: "Lisbon", Version: 4},
		PriorVersion: 3, AppliedVersion: 4,
		AddedStopIDs: []uuid.UUID{a}, ChangedStopIDs: []uuid.UUID{b},
		Summary:     "Added Time Out Market",
		Unresolved:  []Unresolved{{Query: "the blue place", City: "Lisbon", Day: 2}, {Query: "x"}},
		AwaitsOwner: true,
	}
	got := EditToProto(r, owner)
	require.Equal(t, r.TripID.String(), got.GetTripId())
	require.Equal(t, int64(3), got.GetPriorVersion())
	require.Equal(t, int64(4), got.GetAppliedVersion())
	require.Equal(t, []string{a.String()}, got.GetAddedStopIds())
	require.Equal(t, []string{b.String()}, got.GetChangedStopIds())
	require.Equal(t, "Added Time Out Market", got.GetSummary())
	require.True(t, got.GetAwaitsOwner())
	require.Len(t, got.GetUnresolved(), 2)
	require.Equal(t, "the blue place", got.GetUnresolved()[0].GetQuery())
	require.Equal(t, "Lisbon", got.GetUnresolved()[0].GetCityName())
	require.Equal(t, int32(2), got.GetUnresolved()[0].GetDayNumber())
	require.Equal(t, int32(0), got.GetUnresolved()[1].GetDayNumber())
	require.Equal(t, "Lisbon", got.GetTrip().GetTitle())

	require.Nil(t, EditToProto(r, other).GetTrip(), "a viewer who does not own the trip gets no draft")
	require.Equal(t, r.TripID.String(), EditToProto(r, other).GetTripId())

	none := EditToProto(&EditResult{TripID: r.TripID}, owner)
	require.Nil(t, none.GetTrip())
	require.Equal(t, r.TripID.String(), none.GetTripId())
}

func TestPicksToProto(t *testing.T) {
	saved := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var in []trip.TripSummary
	for i := 0; i < 7; i++ {
		s := trip.TripSummary{
			ID: uuid.New(), Title: fmt.Sprintf("t%d", i), CityName: "Porto", Days: i + 1,
			UpdatedAt: saved.Add(time.Duration(i) * time.Hour),
		}
		if i == 0 {
			s.SavedAt = &saved
		}
		in = append(in, s)
	}
	got := PicksToProto(in).GetCandidates()
	require.Len(t, got, 5)
	for i, c := range got {
		require.Equal(t, in[i].ID.String(), c.GetTripId())
		require.Equal(t, in[i].Title, c.GetTitle())
		require.Equal(t, "Porto", c.GetCityName())
		require.Equal(t, int32(i+1), c.GetDayCount())
		require.True(t, in[i].UpdatedAt.Equal(c.GetUpdatedAt().AsTime()))
	}
	require.True(t, saved.Equal(got[0].GetSavedAt().AsTime()))
	require.Nil(t, got[1].GetSavedAt(), "a draft has no saved_at")
}

func TestEditToProtoCarriesChangesAndFinish(t *testing.T) {
	owner := uuid.New()
	stop, newStop, day := uuid.New(), uuid.New(), uuid.New()
	from, to := int32(600), int32(630)
	r := &EditResult{
		TripID: uuid.New(), PriorVersion: 3, AppliedVersion: 4, Fix: true, Summary: "Shifted A.",
		ChangedStopIDs: []uuid.UUID{stop}, AddedStopIDs: []uuid.UUID{newStop},
		Changes: []trip.FixChange{
			{Kind: trip.FixRetimed, StopID: stop, StopName: "A", FromStart: &from, ToStart: &to, Why: "late"},
			{Kind: trip.FixReplaced, StopID: uuid.New(), StopName: "B", NewStopID: newStop, NewStopName: "C", ToDayID: day, ToDayNumber: 2, HoursUnverified: true},
		},
		Finish: &trip.DayFinish{PointsAwarded: 30, DayFinished: true},
	}
	got := EditToProto(r, owner)
	require.Len(t, got.GetChanges(), 2)
	require.Equal(t, trip.FixChangesToProto(r.Changes), got.GetChanges())
	require.Equal(t, int32(600), got.GetChanges()[0].GetFromStartMinute())
	require.Equal(t, newStop.String(), got.GetChanges()[1].GetNewStopId())
	require.NotNil(t, got.GetFinish())
	require.Equal(t, int32(30), got.GetFinish().GetPointsAwarded())
	require.True(t, got.GetFinish().GetDayFinished())
	require.Equal(t, []string{stop.String()}, got.GetChangedStopIds(), "the result's ids: fields 1-9 alone highlight")
	require.Equal(t, []string{newStop.String()}, got.GetAddedStopIds())

	plain := EditToProto(&EditResult{TripID: r.TripID}, owner)
	require.Empty(t, plain.GetChanges())
	require.Nil(t, plain.Changes, "no fix: field 10 unset")
	require.Nil(t, plain.Finish, "no fix: field 11 unset")
}

func TestFixDayActionProtoRoundTrip(t *testing.T) {
	day, stop := uuid.NewString(), uuid.NewString()
	for reason, want := range map[string]tripv1.FixReason{
		"running_late": tripv1.FixReason_FIX_REASON_RUNNING_LATE,
		"raining":      tripv1.FixReason_FIX_REASON_RAINING,
		"closed":       tripv1.FixReason_FIX_REASON_CLOSED,
		"cut_one":      tripv1.FixReason_FIX_REASON_CUT_ONE,
	} {
		a := Action{Kind: KindFixDay, Reason: reason, DayID: day}
		if reason == "closed" {
			a.StopID = stop
		}
		pa := actionToProto(a)
		require.Equal(t, want, pa.GetFixDay().GetReason(), reason)
		require.Equal(t, day, pa.GetFixDay().GetDayId())
		require.Equal(t, a.StopID, pa.GetFixDay().GetStopId())
		got, err := ActionFromProto(pa)
		require.NoError(t, err, reason)
		require.Equal(t, a, got)
	}
	_, err := ActionFromProto(&chatv1.TripAction{Kind: &chatv1.TripAction_FixDay{FixDay: &chatv1.FixDayAction{DayId: day}}})
	require.ErrorIs(t, err, ErrInvalid, "an unspecified reason")
	_, err = ActionFromProto(&chatv1.TripAction{Kind: &chatv1.TripAction_FixDay{FixDay: &chatv1.FixDayAction{Reason: 99, DayId: day}}})
	require.ErrorIs(t, err, ErrInvalid, "an unknown reason")
}
