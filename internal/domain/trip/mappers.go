package trip

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/FACorreiaa/go-utils/pkg/util"
	commonpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/common"
	recommendationv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/recommendation"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
)

func newShareCode() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)[:10]
}

func paginationMeta(page, pageSize, total int) *commonpb.PaginationMetadata {
	totalPages := 0
	if pageSize > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	return &commonpb.PaginationMetadata{
		TotalRecords: int32(total),
		Page:         int32(page),
		PageSize:     int32(pageSize),
		TotalPages:   int32(totalPages),
		HasMore:      page < totalPages,
	}
}

// ---- proto -> domain ----

func tripFromProto(p *tripv1.TripDraft, uid uuid.UUID) (*Trip, error) {
	if p == nil {
		return nil, fmt.Errorf("trip is required")
	}
	t := &Trip{
		UserID:      uid,
		CityName:    p.GetCityName(),
		Title:       p.GetTitle(),
		Constraints: constraintFromProto(p.GetConstraints()),
	}
	if p.GetId() != "" {
		id, err := uuid.Parse(p.GetId())
		if err != nil {
			return nil, fmt.Errorf("invalid trip id: %w", err)
		}
		t.ID = id
	}
	if p.CityId != nil && p.GetCityId() != "" {
		cid, err := uuid.Parse(p.GetCityId())
		if err != nil {
			return nil, fmt.Errorf("invalid city id: %w", err)
		}
		t.CityID = &cid
	}
	if p.SourceSessionId != nil && p.GetSourceSessionId() != "" {
		s := p.GetSourceSessionId()
		t.SourceSessionID = &s
	}
	for _, pd := range p.GetDays() {
		d := TripDay{
			DayNumber: pd.GetDayNumber(),
			CityName:  pd.GetCityName(),
			TravelDay: pd.GetTravelDay(),
		}
		// The id the client was given comes back so SaveTrip can keep it (a
		// malformed one reads as none and the day gets a fresh id).
		if pd.GetId() != "" {
			d.ID, _ = uuid.Parse(pd.GetId())
		}
		if pd.Date != nil {
			dt := pd.GetDate().AsTime()
			d.Date = &dt
		}
		// A malformed city id is not worth failing the whole save over — the day
		// keeps its name and loses only the link.
		if pd.CityId != nil && pd.GetCityId() != "" {
			if cid, err := uuid.Parse(pd.GetCityId()); err == nil {
				d.CityID = &cid
			}
		}
		if pd.CityLat != nil {
			lat := pd.GetCityLat()
			d.CityLat = &lat
		}
		if pd.CityLon != nil {
			lon := pd.GetCityLon()
			d.CityLon = &lon
		}
		for _, ps := range pd.GetStops() {
			d.Stops = append(d.Stops, stopFromProto(ps))
		}
		t.Days = append(t.Days, d)
	}
	for _, pl := range p.GetLegs() {
		t.Legs = append(t.Legs, legFromProto(pl))
	}
	for _, pc := range p.GetCities() {
		c := TripCity{CityName: pc.GetCityName(), Nights: pc.GetNights(), OrderIndex: pc.GetOrderIndex()}
		if id, err := uuid.Parse(pc.GetCityId()); err == nil {
			c.CityID = &id
		}
		if id, err := uuid.Parse(pc.GetSessionId()); err == nil {
			c.SessionID = &id
		}
		t.Cities = append(t.Cities, c)
	}
	return t, nil
}

// constraintFromProto deliberately drops TripConstraint.accessibility.
//
// Those are health needs (GDPR Art. 9), and a trip is shared: co-planners and
// friends read it, and sharing copies its constraints into their copies. Until
// the per-trip override has an owner-only design, storing it here would hand
// one traveller's needs to everyone the trip is shared with. Profile needs
// cover the planning case. TestConstraintFromProtoDropsAccessibility guards
// this.
func constraintFromProto(p *tripv1.TripConstraint) TripConstraint {
	if p == nil {
		return TripConstraint{}
	}
	c := TripConstraint{
		Pace:      int32(p.GetPace()),
		Mobility:  p.GetMobility(),
		Interests: p.GetInterests(),
	}
	if p.BudgetLevel != nil {
		v := p.GetBudgetLevel()
		c.BudgetLevel = &v
	}
	if p.DayStartMinute != nil {
		v := p.GetDayStartMinute()
		c.DayStartMinute = &v
	}
	if p.DayEndMinute != nil {
		v := p.GetDayEndMinute()
		c.DayEndMinute = &v
	}
	return c
}

// ---- domain -> proto ----

func tripToProto(t *Trip) *tripv1.TripDraft {
	p := &tripv1.TripDraft{
		Id:          t.ID.String(),
		UserId:      t.UserID.String(),
		CityName:    t.CityName,
		Title:       t.Title,
		Constraints: constraintToProto(t.Constraints),
		Version:     t.Version,
		CreatedAt:   timestamppb.New(t.CreatedAt),
		UpdatedAt:   timestamppb.New(t.UpdatedAt),
	}
	if t.CityID != nil {
		s := t.CityID.String()
		p.CityId = &s
	}
	if t.SourceSessionID != nil {
		p.SourceSessionId = t.SourceSessionID
	}
	p.Visibility = tripv1.TripVisibility(t.Visibility)
	if t.ShareCode != nil && t.Visibility != VisibilityPrivate {
		p.ShareCode = *t.ShareCode
	}
	if t.CopiedFromTripID != nil {
		s := t.CopiedFromTripID.String()
		p.CopiedFromTripId = &s
	}
	for _, d := range t.Days {
		pd := &tripv1.TripDay{
			Id:        d.ID.String(),
			DayNumber: d.DayNumber,
			CityName:  d.CityName,
			TravelDay: d.TravelDay,
			CityLat:   d.CityLat,
			CityLon:   d.CityLon,
		}
		if d.CityID != nil {
			cid := d.CityID.String()
			pd.CityId = &cid
		}
		if d.Date != nil {
			pd.Date = timestamppb.New(*d.Date)
		}
		if d.CompletedAt != nil {
			pd.CompletedAt = timestamppb.New(*d.CompletedAt)
		}
		for _, s := range d.Stops {
			pd.Stops = append(pd.Stops, StopToProto(s))
		}
		p.Days = append(p.Days, pd)
	}
	for _, l := range t.Legs {
		p.Legs = append(p.Legs, legToProto(l))
	}
	for _, c := range t.Cities {
		pc := &tripv1.TripCity{CityName: c.CityName, Nights: c.Nights, OrderIndex: c.OrderIndex}
		if c.CityID != nil {
			pc.CityId = c.CityID.String()
		}
		if c.SessionID != nil {
			pc.SessionId = c.SessionID.String()
		}
		p.Cities = append(p.Cities, pc)
	}
	p.StartDate = formatOptionalDate(t.StartDate)
	p.EndDate = formatOptionalDate(t.EndDate)
	if t.SavedAt != nil {
		p.SavedAt = timestamppb.New(*t.SavedAt)
	}
	if t.FinishedAt != nil {
		p.FinishedAt = timestamppb.New(*t.FinishedAt)
	}
	p.WalkVisits = t.WalkVisits
	for _, s := range t.Stays {
		p.Stays = append(p.Stays, stayToProto(s))
	}
	for _, f := range t.Flights {
		p.Flights = append(p.Flights, flightToProto(f))
	}
	return p
}

func parseDate(s string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %q is not a YYYY-MM-DD date", ErrInvalidEdit, s)
	}
	return d, nil
}

func parseOptionalDate(s *string) (*time.Time, error) {
	if s == nil {
		return nil, nil
	}
	d, err := parseDate(*s)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func formatOptionalDate(d *time.Time) *string {
	if d == nil {
		return nil
	}
	s := d.Format(time.DateOnly)
	return &s
}

func stayToProto(s TripStay) *tripv1.TripStay {
	return &tripv1.TripStay{
		CityName: s.CityName, PoiId: s.POIID, Name: s.Name, StarRating: s.StarRating,
		CheckIn: formatOptionalDate(s.CheckIn), CheckOut: formatOptionalDate(s.CheckOut),
		BookingUrl: s.BookingURL,
		Latitude:   s.Lat, Longitude: s.Lon, Address: s.Address, PriceNote: s.PriceNote,
	}
}

func stayFromProto(p *tripv1.TripStay) (TripStay, error) {
	in, err := parseOptionalDate(p.CheckIn)
	if err != nil {
		return TripStay{}, err
	}
	out, err := parseOptionalDate(p.CheckOut)
	if err != nil {
		return TripStay{}, err
	}
	return TripStay{
		CityName: p.GetCityName(), POIID: p.GetPoiId(), Name: p.GetName(), StarRating: p.GetStarRating(),
		CheckIn: in, CheckOut: out, BookingURL: p.BookingUrl,
		Lat: p.Latitude, Lon: p.Longitude, Address: p.GetAddress(), PriceNote: p.PriceNote,
	}, nil
}

func placeFromProto(p *tripv1.FlightPlace) flights.Place {
	return flights.Place{Name: p.GetName(), IATA: p.GetIata()}
}

func placeToProto(p flights.Place) *tripv1.FlightPlace {
	return &tripv1.FlightPlace{Name: p.Name, Iata: util.StrZeroPtr(p.IATA)}
}

// flightFromProto reads what a client may set. id and links are ignored:
// the server assigns one and builds the other.
func flightFromProto(p *tripv1.TripFlight) (TripFlight, error) {
	depart, err := parseDate(p.GetDepartDate())
	if err != nil {
		return TripFlight{}, err
	}
	ret, err := parseOptionalDate(p.ReturnDate)
	if err != nil {
		return TripFlight{}, err
	}
	return TripFlight{
		Origin: placeFromProto(p.GetOrigin()), Destination: placeFromProto(p.GetDestination()),
		DepartDate: depart, ReturnDate: ret,
		Passengers: p.GetPassengers(), Cabin: flights.Cabin(p.GetCabin()),
		Carrier: p.Carrier, FlightNo: p.FlightNo, PriceText: p.PriceText, Notes: p.Notes,
	}, nil
}

func flightToProto(f TripFlight) *tripv1.TripFlight {
	p := &tripv1.TripFlight{
		Id:     f.ID.String(),
		Origin: placeToProto(f.Origin), Destination: placeToProto(f.Destination),
		DepartDate: f.DepartDate.Format(time.DateOnly), ReturnDate: formatOptionalDate(f.ReturnDate),
		Passengers: f.Passengers, Cabin: tripv1.FlightCabin(f.Cabin),
		Carrier: f.Carrier, FlightNo: f.FlightNo, PriceText: f.PriceText, Notes: f.Notes,
	}
	for _, l := range f.Links {
		p.Links = append(p.Links, flightLinkToProto(l))
	}
	return p
}

// legFromProto / legToProto convert travel between cities. The proto id is
// carried in so SaveTrip can keep it (it is honoured only when the trip owned
// it); an id that does not parse is treated as absent.
func legFromProto(pl *tripv1.TripLeg) TripLeg {
	id, _ := uuid.Parse(pl.GetId())
	l := TripLeg{
		ID:           id,
		AfterDay:     pl.GetAfterDay(),
		FromName:     pl.GetFromName(),
		ToName:       pl.GetToName(),
		DistanceKm:   pl.GetDistanceKm(),
		DurationMins: pl.GetDurationMins(),
		Mode:         pl.GetMode(),
		BookingURL:   pl.BookingUrl,
	}
	if l.Mode == "" {
		l.Mode = "drive"
	}
	// Coordinates are plain doubles on the wire; zero means "not supplied", and
	// 0,0 is in the Atlantic, so treating it as absent is safe.
	if lat := pl.GetFromLat(); lat != 0 {
		l.FromLat = &lat
	}
	if lon := pl.GetFromLon(); lon != 0 {
		l.FromLon = &lon
	}
	if lat := pl.GetToLat(); lat != 0 {
		l.ToLat = &lat
	}
	if lon := pl.GetToLon(); lon != 0 {
		l.ToLon = &lon
	}
	return l
}

func legToProto(l TripLeg) *tripv1.TripLeg {
	pl := &tripv1.TripLeg{
		Id:           l.ID.String(),
		AfterDay:     l.AfterDay,
		FromName:     l.FromName,
		ToName:       l.ToName,
		DistanceKm:   l.DistanceKm,
		DurationMins: l.DurationMins,
		Mode:         l.Mode,
		BookingUrl:   l.BookingURL,
	}
	if l.FromLat != nil {
		pl.FromLat = *l.FromLat
	}
	if l.FromLon != nil {
		pl.FromLon = *l.FromLon
	}
	if l.ToLat != nil {
		pl.ToLat = *l.ToLat
	}
	if l.ToLon != nil {
		pl.ToLon = *l.ToLon
	}
	return pl
}

// stopFromProto does not read user_note or locked: the server owns them, and
// only SetStopNote and SetStopLocked change them (see carryUserNotes and
// carryStopLocks).
func stopFromProto(ps *tripv1.TripStop) TripStop {
	s := TripStop{
		POIID:               ps.GetPoiId(),
		OrderIndex:          ps.GetOrderIndex(),
		Name:                ps.GetName(),
		Notes:               ps.GetNotes(),
		RecommendationTrace: traceFromProto(ps.GetRecommendationTrace()),
	}
	if ps.GetId() != "" {
		s.ID, _ = uuid.Parse(ps.GetId())
	}
	if ps.StartMinute != nil {
		v := ps.GetStartMinute()
		s.StartMinute = &v
	}
	if ps.DurationMinutes != nil {
		v := ps.GetDurationMinutes()
		s.DurationMinutes = &v
	}
	if ps.BookingUrl != nil && ps.GetBookingUrl() != "" {
		b := ps.GetBookingUrl()
		s.BookingURL = &b
	}
	// A pin is a pair. Half of one is not a position, so it is dropped rather
	// than stored as a point on the equator or the prime meridian.
	if ps.Latitude != nil && ps.Longitude != nil {
		lat, lon := ps.GetLatitude(), ps.GetLongitude()
		s.Lat, s.Lon = &lat, &lon
	}
	if a := strings.TrimSpace(ps.GetAddress()); a != "" {
		s.Address = &a
	}
	return s
}

func traceFromProto(trace *recommendationv1.RecommendationTrace) *RecommendationTrace {
	if trace == nil {
		return nil
	}
	return &RecommendationTrace{
		RunID: trace.GetRunId(), ItemID: trace.GetItemId(), Rank: trace.GetRank(),
		AlgorithmVersion: trace.GetAlgorithmVersion(), ExperimentVariant: trace.GetExperimentVariant(),
		Surface: int32(trace.GetSurface()), Channel: int32(trace.GetChannel()),
	}
}

func traceToProto(trace *RecommendationTrace) *recommendationv1.RecommendationTrace {
	if trace == nil {
		return nil
	}
	return &recommendationv1.RecommendationTrace{
		RunId: trace.RunID, ItemId: trace.ItemID, Rank: trace.Rank,
		AlgorithmVersion: trace.AlgorithmVersion, ExperimentVariant: trace.ExperimentVariant,
		Surface: recommendationv1.RecommendationSurface(trace.Surface),
		Channel: recommendationv1.RecommendationChannel(trace.Channel),
	}
}

func constraintToProto(c TripConstraint) *tripv1.TripConstraint {
	return &tripv1.TripConstraint{
		BudgetLevel:    c.BudgetLevel,
		Pace:           tripv1.TripPace(c.Pace),
		Mobility:       util.StrZeroPtr(c.Mobility),
		Interests:      c.Interests,
		DayStartMinute: c.DayStartMinute,
		DayEndMinute:   c.DayEndMinute,
	}
}

// buildICS renders a trip as a minimal but valid iCalendar. Stops with a day
// date and a start_minute become timed VEVENTs; others are skipped (an .ics with
// no usable times still opens cleanly, just empty).
// BuildICS is the iCalendar body for one trip. Calendar subscribe feeds call
// this; ExportTrip uses it too.
func BuildICS(t *Trip) string { return buildICS(t) }

func buildICS(t *Trip) string {
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\n")
	b.WriteString("VERSION:2.0\r\n")
	b.WriteString("PRODID:-//Lugarly//Trip//EN\r\n")
	b.WriteString("CALSCALE:GREGORIAN\r\n")

	for _, d := range t.Days {
		if d.Date == nil {
			continue
		}
		for _, s := range d.Stops {
			if s.StartMinute == nil {
				continue
			}
			start := dayAt(*d.Date, int(*s.StartMinute))
			dur := 60
			if s.DurationMinutes != nil && *s.DurationMinutes > 0 {
				dur = int(*s.DurationMinutes)
			}
			end := start.Add(time.Duration(dur) * time.Minute)
			b.WriteString("BEGIN:VEVENT\r\n")
			fmt.Fprintf(&b, "UID:%s@loci\r\n", s.ID.String())
			fmt.Fprintf(&b, "DTSTART:%s\r\n", start.UTC().Format("20060102T150405Z"))
			fmt.Fprintf(&b, "DTEND:%s\r\n", end.UTC().Format("20060102T150405Z"))
			fmt.Fprintf(&b, "SUMMARY:%s\r\n", icsEscape(s.Name))
			if s.Notes != "" {
				fmt.Fprintf(&b, "DESCRIPTION:%s\r\n", icsEscape(s.Notes))
			}
			b.WriteString("END:VEVENT\r\n")
		}
	}
	b.WriteString("END:VCALENDAR\r\n")
	return b.String()
}

func dayAt(date time.Time, minutes int) time.Time {
	y, m, d := date.Date()
	return time.Date(y, m, d, minutes/60, minutes%60, 0, 0, date.Location())
}

func icsEscape(s string) string {
	r := strings.NewReplacer("\\", "\\\\", ";", "\\;", ",", "\\,", "\n", "\\n")
	return r.Replace(s)
}

// ToProto, StayToProto and FlightToProto are the wire forms other domains
// (the chat agent's proposals) return; the trip handler keeps using its own.
func ToProto(t *Trip) *tripv1.TripDraft { return tripToProto(t) }

func StayToProto(s TripStay) *tripv1.TripStay { return stayToProto(s) }

// StopToProto is a stop as clients see it.
func StopToProto(s TripStop) *tripv1.TripStop {
	ps := &tripv1.TripStop{
		Id:              s.ID.String(),
		PoiId:           s.POIID,
		OrderIndex:      s.OrderIndex,
		Name:            s.Name,
		Notes:           s.Notes,
		UserNote:        s.UserNote,
		Locked:          s.Locked,
		FromHistory:     s.FromHistory,
		StartMinute:     s.StartMinute,
		DurationMinutes: s.DurationMinutes,
		BookingUrl:      s.BookingURL,
		Address:         s.Address,
	}
	if s.Lat != nil && s.Lon != nil {
		ps.Latitude, ps.Longitude = s.Lat, s.Lon
	}
	ps.RecommendationTrace = traceToProto(s.RecommendationTrace)
	ps.Status = tripv1.TripStopStatus_TRIP_STOP_STATUS_OPEN
	if s.Status != 0 {
		ps.Status = tripv1.TripStopStatus(s.Status)
	}
	if s.StatusAt != nil {
		ps.StatusAt = timestamppb.New(*s.StatusAt)
	}
	return ps
}

// StopFromProto is a client's stop as the trip stores it.
func StopFromProto(ps *tripv1.TripStop) TripStop { return stopFromProto(ps) }

func FlightToProto(f TripFlight) *tripv1.TripFlight { return flightToProto(f) }

func flightLinkToProto(l flights.Link) *tripv1.FlightLink {
	return &tripv1.FlightLink{Provider: l.Provider, Label: l.Label, Url: l.URL, Sponsored: l.Sponsored}
}

func placeOptionToProto(o flights.PlaceOption) *tripv1.FlightPlaceOption {
	kind := tripv1.FlightPlaceKind_FLIGHT_PLACE_KIND_AIRPORT
	if o.Kind == flights.KindMetro {
		kind = tripv1.FlightPlaceKind_FLIGHT_PLACE_KIND_METRO
	}
	return &tripv1.FlightPlaceOption{Iata: o.IATA, Name: o.Name, City: o.City, CountryCode: o.CountryCode, Kind: kind}
}

func fixReasonFromProto(r tripv1.FixReason) FixReason { return FixReason(r) }

// FixChangesToProto maps a fix's changes. The enum values are the proto's.
// Only from_start_minute is optional on the wire; the other minutes are plain
// numbers, so an unset one is 0. to_start_minute is meaningful only when
// from_start_minute is set: an untimed REORDERED swap sends from unset and to 0.
func FixChangesToProto(cs []FixChange) []*tripv1.FixChange {
	out := make([]*tripv1.FixChange, len(cs))
	for i, c := range cs {
		out[i] = &tripv1.FixChange{
			Kind:                tripv1.FixChangeKind(c.Kind),
			StopId:              uuidOrEmpty(c.StopID),
			StopName:            c.StopName,
			FromStartMinute:     c.FromStart,
			ToStartMinute:       derefInt32(c.ToStart),
			FromDurationMinutes: derefInt32(c.FromDuration),
			ToDurationMinutes:   derefInt32(c.ToDuration),
			ToDayId:             uuidOrEmpty(c.ToDayID),
			ToDayNumber:         c.ToDayNumber,
			NewStopId:           uuidOrEmpty(c.NewStopID),
			NewStopName:         c.NewStopName,
			HoursUnverified:     c.HoursUnverified,
			Why:                 c.Why,
		}
	}
	return out
}

// DayFinishToProto maps what finishing the day paid; nil in, nil out.
func DayFinishToProto(f *DayFinish) *tripv1.DayFinish {
	if f == nil {
		return nil
	}
	return &tripv1.DayFinish{
		PointsAwarded: int32(f.PointsAwarded), //nolint:gosec // points are small
		DayFinished:   f.DayFinished,
		TripFinished:  f.TripFinished,
		Unlocked:      f.Unlocked,
	}
}

func uuidOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func derefInt32(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}
