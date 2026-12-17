package trip

import (
	"strings"
	"testing"
	"time"

	"github.com/FACorreiaa/go-utils/pkg/util"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestBuildICS(t *testing.T) {
	date := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	trip := &Trip{
		Title: "Lisbon Weekend",
		Days: []TripDay{{
			ID:        uuid.New(),
			DayNumber: 1,
			Date:      &date,
			Stops: []TripStop{
				{ID: uuid.New(), Name: "Jerónimos Monastery", StartMinute: util.Ptr[int32](600), DurationMinutes: util.Ptr[int32](90), Notes: "Book ahead; skip line"},
				{ID: uuid.New(), Name: "No time stop"}, // skipped (no start_minute)
			},
		}},
	}

	ics := buildICS(trip)

	for _, want := range []string{
		"BEGIN:VCALENDAR", "END:VCALENDAR",
		"BEGIN:VEVENT", "END:VEVENT",
		"DTSTART:20260801T100000Z", // 600 min = 10:00
		"DTEND:20260801T113000Z",   // +90 min
		"SUMMARY:Jerónimos Monastery",
		"DESCRIPTION:Book ahead\\; skip line", // ';' escaped
	} {
		if !strings.Contains(ics, want) {
			t.Errorf("ICS missing %q\n---\n%s", want, ics)
		}
	}
	if strings.Contains(ics, "No time stop") {
		t.Error("stop without start_minute should be skipped")
	}
	if n := strings.Count(ics, "BEGIN:VEVENT"); n != 1 {
		t.Errorf("expected 1 VEVENT, got %d", n)
	}
}

func TestBuildTripMarkdown(t *testing.T) {
	start := int32(12 * 60)
	dur := int32(90)
	trip := &Trip{
		Title:    "Weekend in Lisbon",
		CityName: "Lisbon",
		Constraints: TripConstraint{
			Pace:      paceModerate,
			Mobility:  "walking",
			Interests: []string{"food"},
		},
		Days: []TripDay{{
			DayNumber: 1,
			Stops: []TripStop{
				{Name: "Time Out Market", StartMinute: &start, DurationMinutes: &dur, Notes: "Highly rated market."},
			},
		}},
	}
	md := buildTripMarkdown(trip)
	for _, want := range []string{
		"# Weekend in Lisbon",
		"Lisbon",
		"## Day 1",
		"Time Out Market",
		"Why this:",
		"Highly rated market.",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q\n%s", want, md)
		}
	}
}

func TestTripProtoRoundTrip(t *testing.T) {
	uid := uuid.New()
	now := time.Now().UTC().Truncate(time.Second)
	src := &tripv1.TripDraft{
		Id:          uuid.New().String(),
		CityName:    "Porto",
		Title:       "Food Tour",
		Constraints: &tripv1.TripConstraint{BudgetLevel: util.Ptr[int32](3), Pace: tripv1.TripPace_TRIP_PACE_PACKED, Mobility: util.Ptr("walking"), Interests: []string{"food", "wine"}},
		Days: []*tripv1.TripDay{{
			Id:        uuid.New().String(),
			DayNumber: 1,
			Date:      timestamppb.New(now),
			Stops: []*tripv1.TripStop{{
				Id: uuid.New().String(), PoiId: "poi-1", OrderIndex: 0, Name: "Cafe",
				StartMinute: util.Ptr[int32](540), DurationMinutes: util.Ptr[int32](60), Notes: "coffee", BookingUrl: util.Ptr("https://example.com/book"),
			}},
		}},
	}

	dom, err := tripFromProto(src, uid)
	if err != nil {
		t.Fatalf("tripFromProto: %v", err)
	}
	if dom.UserID != uid || dom.Title != "Food Tour" || dom.CityName != "Porto" {
		t.Fatalf("core fields lost: %+v", dom)
	}
	if dom.Constraints.BudgetLevel == nil || *dom.Constraints.BudgetLevel != 3 ||
		dom.Constraints.Pace != int32(tripv1.TripPace_TRIP_PACE_PACKED) ||
		dom.Constraints.Mobility != "walking" || len(dom.Constraints.Interests) != 2 {
		t.Fatalf("constraints lost: %+v", dom.Constraints)
	}
	if len(dom.Days) != 1 || len(dom.Days[0].Stops) != 1 {
		t.Fatalf("days/stops lost: %+v", dom.Days)
	}
	st := dom.Days[0].Stops[0]
	if st.POIID != "poi-1" || st.Name != "Cafe" || st.StartMinute == nil || *st.StartMinute != 540 ||
		st.BookingURL == nil || *st.BookingURL != "https://example.com/book" {
		t.Fatalf("stop fields lost: %+v", st)
	}

	// domain -> proto keeps the same shape.
	back := tripToProto(dom)
	if back.GetTitle() != "Food Tour" || back.GetConstraints().GetBudgetLevel() != 3 ||
		len(back.GetDays()) != 1 || back.GetDays()[0].GetStops()[0].GetName() != "Cafe" {
		t.Fatalf("round-trip mismatch: %+v", back)
	}
}

func TestSortStopsByOrder(t *testing.T) {
	stops := []TripStop{
		{Name: "c", OrderIndex: 2},
		{Name: "a", OrderIndex: 0},
		{Name: "b", OrderIndex: 1},
	}
	sortStopsByOrder(stops)
	got := stops[0].Name + stops[1].Name + stops[2].Name
	if got != "abc" {
		t.Fatalf("expected abc, got %s", got)
	}
}

func TestTripCitiesRoundTripThroughProto(t *testing.T) {
	sid := uuid.New()
	in := &Trip{
		ID: uuid.New(), UserID: uuid.New(), CityName: "Lisbon", Title: "Lisbon + Porto",
		Cities: []TripCity{{CityName: "Lisbon", SessionID: &sid, Nights: 3, OrderIndex: 0}, {CityName: "Porto", Nights: 2, OrderIndex: 1}},
	}
	p := tripToProto(in)
	if len(p.GetCities()) != 2 || p.GetCities()[0].GetSessionId() != sid.String() || p.GetCities()[1].GetNights() != 2 {
		t.Fatalf("proto cities = %+v", p.GetCities())
	}
	back, err := tripFromProto(p, in.UserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Cities) != 2 || back.Cities[0].SessionID == nil || *back.Cities[0].SessionID != sid || back.Cities[1].SessionID != nil {
		t.Fatalf("round trip lost cities: %+v", back.Cities)
	}
}

// A client that edits a trip sends the day ids it was given back; SaveTrip
// keeps them (see dayids_integration_test.go), which only works if the mapper
// carries them in. It used to drop them, so every save renumbered every day
// and AddToTrip's "which day" answer pointed at a row that no longer existed.
func TestTripFromProtoKeepsDayIDs(t *testing.T) {
	dayID := uuid.New()
	p := &tripv1.TripDraft{
		Title: "Lisbon",
		Days: []*tripv1.TripDay{
			{Id: dayID.String(), DayNumber: 1},
			{Id: "not-a-uuid", DayNumber: 2},
			{DayNumber: 3},
		},
	}
	got, err := tripFromProto(p, uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if got.Days[0].ID != dayID {
		t.Fatalf("day 1 id dropped: %s", got.Days[0].ID)
	}
	if got.Days[1].ID != uuid.Nil || got.Days[2].ID != uuid.Nil {
		t.Fatalf("a malformed or missing id must read as none: %v %v", got.Days[1].ID, got.Days[2].ID)
	}
}

func TestTripToProtoCarriesProgress(t *testing.T) {
	fin := time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)
	tr := &Trip{
		ID: uuid.New(), FinishedAt: &fin, WalkVisits: 2,
		Days: []TripDay{{ID: uuid.New(), DayNumber: 1, Stops: []TripStop{{ID: uuid.New(), Name: "A", FromHistory: true}, {ID: uuid.New(), Name: "B"}}}},
	}
	p := tripToProto(tr)
	if !p.GetFinishedAt().AsTime().Equal(fin) {
		t.Errorf("finished_at = %v, want %v", p.GetFinishedAt().AsTime(), fin)
	}
	if p.GetWalkVisits() != 2 {
		t.Errorf("walk_visits = %d, want 2", p.GetWalkVisits())
	}
	stops := p.GetDays()[0].GetStops()
	if !stops[0].GetFromHistory() || stops[1].GetFromHistory() {
		t.Error("from_history must be true on the history stop only")
	}
	tr.FinishedAt = nil
	if tripToProto(tr).FinishedAt != nil {
		t.Error("an unfinished trip must carry no finished_at")
	}
}

func TestTripFromProtoIgnoresProgress(t *testing.T) {
	p := &tripv1.TripDraft{
		Title: "X", CityName: "Porto",
		FinishedAt: timestamppb.New(time.Now()), WalkVisits: 9,
		Days: []*tripv1.TripDay{{DayNumber: 1, Stops: []*tripv1.TripStop{{Name: "A", FromHistory: true}}}},
	}
	got, err := tripFromProto(p, uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if got.FinishedAt != nil || got.WalkVisits != 0 || got.Days[0].Stops[0].FromHistory {
		t.Errorf("the client's progress leaked into the trip: %+v", got)
	}
}
