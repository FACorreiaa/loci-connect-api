package tripaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
	"github.com/FACorreiaa/loci-connect-api/pkg/geocode"
)

const (
	// proposalTTL: after a day the trip has likely moved on, and a card from
	// yesterday's chat should not quietly rewrite today's plan.
	proposalTTL       = 24 * time.Hour
	hotelRadiusMeters = 5000
	maxHotelOptions   = 5
	sourceLabel       = "Trip planner"
	giveBackTimeout   = 5 * time.Second
	// spotTimeout bounds one place lookup; the search can fall back to a
	// model, and a turn has proposeTimeout in all.
	spotTimeout = 8 * time.Second
)

// Trips reads the trip a proposal is about (trip.Repository).
type Trips interface {
	GetTrip(ctx context.Context, id, userID uuid.UUID) (*trip.Trip, error)
}

// Plans is the write path a confirmed proposal goes through (*trip.Service).
type Plans interface {
	SetDates(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, start, end time.Time) (*trip.Trip, error)
	SetStay(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, stay trip.TripStay) (*trip.Trip, error)
	AddFlight(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, f trip.TripFlight) (*trip.Trip, error)
	ReplaceDays(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, days []trip.TripDay) (*trip.Trip, error)
	AddStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, dayID uuid.UUID, stop trip.TripStop) (*trip.Trip, error)
	RemoveStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, stopID uuid.UUID) (*trip.Trip, error)
	ReplaceStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, stopID uuid.UUID, replacement trip.TripStop) (*trip.Trip, error)
	MoveStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, stopID, toDayID uuid.UUID, toIndex int) (*trip.Trip, error)
	EditStops(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, meta trip.EditMeta, ops []trip.StopOp) (*trip.Trip, error)
	FlightLinks(q flights.Query) ([]flights.Link, error)
}

// Hotels is the nearby-hotel search (poi.Service).
type Hotels interface {
	GetNearbyHotels(ctx context.Context, userID uuid.UUID, lat, lon, distance float64, starRating, amenities string) ([]locitypes.POIDetailedInfo, error)
}

// Spots finds the place a chat message asks to add, in a city (poi.Service,
// the same search the trip page's place picker runs).
type Spots interface {
	SearchPOIsByQueryAndCity(ctx context.Context, query, cityName string) ([]locitypes.POIDetailedInfo, error)
}

// Regenerator plans n days for a city without saving a trip (the chat
// service). The generation's session hangs under parentSessionID, so a
// re-plan never shows up as a search of its own.
type Regenerator interface {
	GenerateDays(ctx context.Context, userID, parentSessionID uuid.UUID, cityName string, days int) ([]trip.TripDay, error)
}

// Sessions is the chat thread a confirmation is posted into.
type Sessions interface {
	GetSession(ctx context.Context, sessionID uuid.UUID) (*locitypes.ChatSession, error)
	AddMessageToSession(ctx context.Context, sessionID uuid.UUID, message locitypes.ConversationMessage) error
}

type Deps struct {
	LLM      Generator
	Store    Store
	Trips    Trips
	Plans    Plans
	Hotels   Hotels
	Places   geocode.Forward
	Spots    Spots
	Finder   Finder // stored places only, for edit mode; nil finds nothing
	Regen    Regenerator
	Sessions Sessions
	// Planning together; all optional. Without Members and Board a proposal
	// is only ever its proposer's, as before.
	Members   Members
	Board     Board
	Notify    TripNotifier
	Analytics Analytics
	// Checker keeps the stop checker's offers; optional. Without it (and
	// Board) OfferMoves does nothing.
	Checker CheckerStore
	// Meter counts the daily edit and re-plan caps. Nil fails closed with
	// ErrNoMeter; tests that do not care pass Unmetered.
	Meter Meter
	// Owned and SessionTrips feed Route. With either nil Route does no
	// lookup: a set trip id edits, anything else searches.
	Owned        Owned
	SessionTrips trip.SessionTrips
	// EditLog dedupes a re-sent edit turn by request_id. Nil never dedupes (tests).
	EditLog EditLog
	// Fix holds the "Fix my day" flags; the zero value is everything off.
	Fix FixConfig
	// The rest of "Fix my day"; each may be nil. FixStore nil: no city zone
	// or centre (the request's zone, else no fix: it says it cannot tell the
	// local time); Hourly nil: no weather and no zone from the forecast;
	// Hours nil: hours unknown; PlaceInfo nil: no category or position for
	// stops; DayFinisher nil: no points for a day a skip finishes.
	FixStore    FixStore
	Hourly      HourlyWeather
	Hours       HeldHours
	PlaceInfo   trip.PlaceLookup
	DayFinisher DayFinisher
	Logger      *slog.Logger
	Now         func() time.Time
}

// FixConfig is the "Fix my day" feature's switches.
type FixConfig struct {
	Enabled, LLMPick bool
	RainThreshold    int // percent; 60 when zero
}

// Service proposes, applies and dismisses the agent's trip actions.
type Service struct{ d Deps }

func NewService(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{d: d}
}

// Propose turns message into stored proposals for the caller's trip. No
// proposals and a nil error means the message asked for no change.
//
// Planning together, a co-planner's message makes suggestions: the same
// cards, waiting for the owner rather than for them, and the owner hears
// about them. A viewer's message proposes nothing.
func (s *Service) Propose(ctx context.Context, userID, tripID, sessionID uuid.UUID, message string) ([]Proposal, error) {
	t, owner, err := s.proposer(ctx, userID, tripID)
	if err != nil || t == nil {
		return nil, err
	}
	actions, err := Extract(ctx, s.d.LLM, message, snapshotOf(t, s.d.Now()))
	if err != nil || len(actions) == 0 {
		return nil, err
	}
	return s.storeActions(ctx, userID, t, owner, sessionID, actions)
}

// ProposeActions stores proposals for changes somebody has already decided on,
// without asking the model what the message meant. The actions are treated as
// untrusted: they pass the same vetting as extracted ones, and the same rules
// on who may propose what. An action that fails is dropped, not an error.
func (s *Service) ProposeActions(ctx context.Context, userID, tripID, sessionID uuid.UUID, actions []Action) ([]Proposal, error) {
	t, owner, err := s.proposer(ctx, userID, tripID)
	if err != nil || t == nil {
		return nil, err
	}
	vetted := vetActions(actions, snapshotOf(t, s.d.Now()))
	if len(vetted) == 0 {
		return nil, nil
	}
	return s.storeActions(ctx, userID, t, owner, sessionID, vetted)
}

// storeActions turns vetted actions into stored proposals on t and tells the
// owner about a co-planner's.
func (s *Service) storeActions(ctx context.Context, userID uuid.UUID, t *trip.Trip, owner bool, sessionID uuid.UUID, actions []Action) ([]Proposal, error) {
	out := s.resolveActions(ctx, userID, t, owner, sessionID, actions)
	for i := range out {
		if err := s.d.Store.Create(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	s.proposed(ctx, userID, t, owner, out)
	return out, nil
}

// resolveActions does every lookup and check for vetted actions and returns
// the proposals they become, unsaved. An action that cannot be offered is
// left out.
func (s *Service) resolveActions(ctx context.Context, userID uuid.UUID, t *trip.Trip, owner bool, sessionID uuid.UUID, actions []Action) []Proposal {
	now := s.d.Now()
	sessionID = s.ownedSession(ctx, userID, sessionID)

	ttl := cardTTL(owner)
	out := make([]Proposal, 0, len(actions))
	for _, a := range actions {
		// A multi-city trip cannot be re-planned from chat yet; a card that
		// could only be refused is not offered.
		if a.Kind == KindRegenerateDays && len(t.Cities) > 1 {
			continue
		}
		// A hotel card is a pick, made in the chat it was offered in; the
		// owner cannot pick in a co-planner's thread.
		if a.Kind == KindSearchHotels && !owner {
			continue
		}
		p := Proposal{UserID: userID, TripID: t.ID, SessionID: sessionID, Action: a, ExpiresAt: now.Add(ttl), Source: SourceChat}
		if a.Kind.IsStopEdit() {
			// A stop or place that can't be found is no card: the turn is
			// answered as usual instead.
			if !s.resolveStopEdit(ctx, t, &p) {
				continue
			}
		} else {
			s.resolve(ctx, userID, &p)
		}
		out = append(out, p)
	}
	return out
}

// cardTTL is how long a card stays open: a co-planner's suggestion waits
// for the owner longer.
func cardTTL(owner bool) time.Duration {
	if owner {
		return proposalTTL
	}
	return memberProposalTTL
}

// proposer is the trip a chat message may propose changes to, and whether
// the caller owns it. A nil trip and nil error means they may not (a viewer).
// Without planning together only the owner's own trips load.
func (s *Service) proposer(ctx context.Context, userID, tripID uuid.UUID) (*trip.Trip, bool, error) {
	if !s.together() {
		t, err := s.d.Trips.GetTrip(ctx, tripID, userID)
		return t, true, err
	}
	t, role, err := s.d.Members.Resolve(ctx, userID, tripID)
	if err != nil {
		return nil, false, err
	}
	if !trip.CanEdit(userID, t.UserID, role, false) {
		return nil, false, nil
	}
	return t, role == trip.RoleOwner, nil
}

func snapshotOf(t *trip.Trip, now time.Time) Snapshot {
	snap := Snapshot{Days: len(t.Days), Today: now, Itinerary: itinerary(t), Cities: tripCities(t)}
	if t.StartDate != nil && t.EndDate != nil {
		snap.StartDate, snap.EndDate = t.StartDate.Format(time.DateOnly), t.EndDate.Format(time.DateOnly)
	}
	return snap
}

// tripCities are the trip's cities in trip order; a one-city trip without
// city rows is its own city.
func tripCities(t *trip.Trip) []string {
	var cities []string
	for _, c := range t.Cities {
		cities = append(cities, c.CityName)
	}
	if len(cities) == 0 && t.CityName != "" {
		cities = []string{t.CityName}
	}
	return cities
}

// itinerary lists the trip's stops by day for the extractor.
func itinerary(t *trip.Trip) string {
	var b strings.Builder
	listed := 0
	for _, d := range t.Days {
		if listed >= maxItineraryStops {
			break
		}
		names := make([]string, 0, len(d.Stops))
		for _, st := range d.Stops {
			if listed >= maxItineraryStops {
				break
			}
			names = append(names, st.Name)
			listed++
		}
		fmt.Fprintf(&b, "Day %d: %s\n", d.DayNumber, strings.Join(names, "; "))
	}
	return strings.TrimSpace(b.String())
}

// ownedSession keeps sessionID only if it is the caller's thread.
func (s *Service) ownedSession(ctx context.Context, userID, sessionID uuid.UUID) uuid.UUID {
	if sessionID == uuid.Nil || s.d.Sessions == nil {
		return uuid.Nil
	}
	sess, err := s.d.Sessions.GetSession(ctx, sessionID)
	if err != nil || sess == nil || sess.UserID != userID {
		return uuid.Nil
	}
	return sessionID
}

// resolve writes the card's summary and, for pick-one actions, its options.
// A lookup that fails leaves a card that says so rather than failing the turn.
func (s *Service) resolve(ctx context.Context, userID uuid.UUID, p *Proposal) {
	a := p.Action
	switch a.Kind {
	case KindSetDates:
		p.Summary = "Set the trip's dates to " + dayRange(a.StartDate, a.EndDate) + "."
	case KindRegenerateDays:
		p.Summary = fmt.Sprintf("Re-plan the itinerary as %d days.", a.Days)
	case KindSearchHotels:
		opts, err := s.hotelOptions(ctx, userID, a)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "trip action: hotel search failed", slog.Any("error", err))
		}
		p.Options = opts
		if len(opts) == 0 {
			p.Summary = fmt.Sprintf("No %s hotels found near %s.", starsLabel(a), a.City)
			return
		}
		p.Summary = fmt.Sprintf("%s hotels in %s: pick one to stay at.", starsLabel(a), a.City)
	case KindSearchFlights:
		f, err := s.flightOption(a)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "trip action: flight links failed", slog.Any("error", err))
			p.Summary = fmt.Sprintf("Couldn't build a flight search for %s → %s.", a.Origin.Name, a.Destination.Name)
			return
		}
		p.Options = []Option{f}
		p.Summary = fmt.Sprintf("Flights %s → %s, %s, %d traveller(s): save this search to the trip.",
			a.Origin.Name, a.Destination.Name, flightDates(a), a.Passengers)
	}
}

func starsLabel(a Action) string {
	switch {
	case a.MinStars == 0 && a.MaxStars == 5:
		return "any-star"
	case a.MinStars == a.MaxStars:
		return fmt.Sprintf("%d★", a.MinStars)
	default:
		return fmt.Sprintf("%d–%d★", a.MinStars, a.MaxStars)
	}
}

func (s *Service) hotelOptions(ctx context.Context, userID uuid.UUID, a Action) ([]Option, error) {
	places, err := s.d.Places.Search(ctx, a.City, 1)
	if err != nil || len(places) == 0 {
		return nil, err
	}
	// Stars are filtered here, not by the search: its own filter compares the
	// stored text for equality, so "4" never matches "4 stars" or "4.5".
	found, err := s.d.Hotels.GetNearbyHotels(ctx, userID, places[0].Lat, places[0].Lon, hotelRadiusMeters, "", "")
	if err != nil {
		return nil, err
	}
	var keep []locitypes.POIDetailedInfo
	for _, h := range found {
		if starsWithin(h.StarRating, a.MinStars, a.MaxStars) {
			keep = append(keep, h)
		}
	}
	sort.SliceStable(keep, func(i, j int) bool { return keep[i].Rating > keep[j].Rating })
	if len(keep) > maxHotelOptions {
		keep = keep[:maxHotelOptions]
	}
	opts := make([]Option, 0, len(keep))
	for _, h := range keep {
		stars := ""
		if v, ok := starsOf(h.StarRating); ok {
			stars = strconv.FormatFloat(v, 'f', -1, 64)
		}
		stay := &trip.TripStay{CityName: a.City, Name: h.Name, StarRating: stars, Address: clipRunes(h.Address, 300)}
		// With a position the trip can say what is near the hotel.
		if lat, lon := h.Latitude, h.Longitude; (lat != 0 || lon != 0) && lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 {
			stay.Lat, stay.Lon = &lat, &lon
		}
		if h.ID != uuid.Nil {
			stay.POIID = h.ID.String()
		}
		// Only an https site becomes the booking link friends can tap.
		if strings.HasPrefix(h.Website, "https://") {
			site := h.Website
			stay.BookingURL = &site
		}
		label := h.Name
		if stars != "" {
			label += " · " + stars + "★"
		}
		opts = append(opts, Option{Label: label, Detail: h.Address, Stay: stay})
	}
	return opts, nil
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// maxStayChoices is how many hotels one comparison offers.
const maxStayChoices = 3

// ProposeStayChoice stores a card offering the hotels a comparison report
// looked at, for the caller to pick one as the stay in city. The stays come
// from the report, which the server wrote from its own hotel and map data;
// nothing a model said reaches the trip through here.
//
// It answers nil, with no error, when there is nothing to offer: the caller
// is not the trip's owner (a stay is the owner's pick, like a hotel card),
// the city is not on the trip, or no stay is fit to save.
func (s *Service) ProposeStayChoice(ctx context.Context, userID, tripID, sessionID uuid.UUID, city, reportID string, stays []trip.TripStay) (*Proposal, error) {
	t, owner, err := s.proposer(ctx, userID, tripID)
	if err != nil || t == nil || !owner {
		return nil, err
	}
	onTrip, ok := pickCity(city, snapshotOf(t, s.d.Now()).Cities)
	if !ok {
		return nil, nil
	}
	p := Proposal{
		UserID: userID, TripID: t.ID, SessionID: s.ownedSession(ctx, userID, sessionID),
		Action:    Action{Kind: KindChooseStay, City: onTrip, ReportID: reportID},
		ExpiresAt: s.d.Now().Add(proposalTTL), Source: SourceChat,
	}
	for _, st := range stays {
		st.Name = strings.TrimSpace(st.Name)
		if st.Name == "" || len(p.Options) == maxStayChoices {
			continue
		}
		st.ID, st.CityName = uuid.Nil, onTrip
		label := st.Name
		if st.StarRating != "" {
			label += " · " + st.StarRating + "★"
		}
		detail := st.Address
		if st.PriceNote != nil {
			detail = strings.TrimSpace(strings.TrimSuffix(*st.PriceNote+" · "+detail, " · "))
		}
		p.Options = append(p.Options, Option{Label: label, Detail: detail, Stay: &st})
	}
	if len(p.Options) == 0 {
		return nil, nil
	}
	p.Summary = fmt.Sprintf("Pick the one to stay at in %s.", onTrip)
	if err := s.d.Store.Create(ctx, &p); err != nil {
		return nil, err
	}
	s.proposed(ctx, userID, t, owner, []Proposal{p})
	return &p, nil
}

// ProposePlanReplace offers "Replace your plan with this" for days the chat
// already generated. The days are stored on the card and stay on the server;
// confirming applies them as they are and costs nothing, because generating
// them was the search the turn paid for. Any pending replace_plan on the trip
// is dismissed first, so one stands at a time.
//
// It answers nil, with no error, when there is nothing to offer: the caller
// is not the trip's owner, or there are no days.
func (s *Service) ProposePlanReplace(ctx context.Context, userID, tripID, sessionID uuid.UUID, days []trip.TripDay) (*Proposal, error) {
	t, owner, err := s.proposer(ctx, userID, tripID)
	if err != nil || t == nil || !owner || len(days) == 0 {
		return nil, err
	}
	stops := 0
	for _, d := range days {
		stops += len(d.Stops)
	}
	p := Proposal{
		UserID: userID, TripID: t.ID, SessionID: s.ownedSession(ctx, userID, sessionID),
		Action:    Action{Kind: KindReplacePlan, PlanDays: days},
		Summary:   fmt.Sprintf("Replace your plan with this: %d days, %d stops.", len(days), stops),
		ExpiresAt: s.d.Now().Add(proposalTTL), Source: SourceChat,
	}
	if err := s.d.Store.DismissPending(ctx, t.ID, KindReplacePlan); err != nil {
		return nil, err
	}
	if err := s.d.Store.Create(ctx, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Service) flightOption(a Action) (Option, error) {
	depart, err := time.Parse(time.DateOnly, a.Depart)
	if err != nil {
		return Option{}, err
	}
	var ret *time.Time
	if a.Return != "" {
		r, err := time.Parse(time.DateOnly, a.Return)
		if err != nil {
			return Option{}, err
		}
		ret = &r
	}
	q := flights.Query{
		Origin:      flights.Place{Name: a.Origin.Name, IATA: a.Origin.IATA},
		Destination: flights.Place{Name: a.Destination.Name, IATA: a.Destination.IATA},
		Depart:      depart, Return: ret, Passengers: a.Passengers, Cabin: cabins[a.Cabin],
	}
	links, err := s.d.Plans.FlightLinks(q)
	if err != nil {
		return Option{}, err
	}
	return Option{
		Label:  "Save this flight search",
		Detail: fmt.Sprintf("%s → %s", a.Origin.Name, a.Destination.Name),
		Flight: &trip.TripFlight{
			Origin: q.Origin, Destination: q.Destination, DepartDate: depart, ReturnDate: ret,
			Passengers: int32(a.Passengers), Cabin: q.Cabin, Links: links,
		},
	}, nil
}

// Apply makes the change p proposes. The proposal is claimed before the
// change and given back if the change fails, so a double tap applies once
// and a failure can be retried. It reads no request zone: see ApplyInZone.
func (s *Service) Apply(ctx context.Context, userID, proposalID uuid.UUID, option *int, baseVersion int64) (*trip.Trip, *locitypes.ConversationMessage, error) {
	return s.ApplyInZone(ctx, userID, proposalID, option, baseVersion, "")
}

// ApplyInZone is Apply with the request's IANA zone ("" when none). Only a
// fix_day card reads it, to judge its day when the city has no stored
// zone; it is never stored.
func (s *Service) ApplyInZone(ctx context.Context, userID, proposalID uuid.UUID, option *int, baseVersion int64, zone string) (*trip.Trip, *locitypes.ConversationMessage, error) {
	p, err := s.applicable(ctx, userID, proposalID)
	if err != nil {
		return nil, nil, err
	}
	if p.Status != StatusPending {
		return nil, nil, ErrNotPending
	}
	if !s.d.Now().Before(p.ExpiresAt) {
		return nil, nil, ErrExpired
	}
	opt, err := pick(p, option)
	if err != nil {
		return nil, nil, err
	}
	// Only a re-plan costs anything to confirm. The unit is taken after the
	// checks above and before the claim, so a refusal leaves the card pending,
	// and it goes back on every failure below: only a re-plan that landed keeps it.
	spent := false
	if p.Action.Kind == KindRegenerateDays {
		if s.d.Meter == nil {
			return nil, nil, ErrNoMeter
		}
		if err := s.d.Meter.Spend(ctx, userID, UnitReplan); err != nil {
			return nil, nil, err
		}
		spent = true
	}
	refund := func() {
		if spent {
			// The request's own context may be the reason for the failure.
			s.d.Meter.Refund(context.WithoutCancel(ctx), userID, UnitReplan)
		}
	}
	if err := s.d.Store.Transition(ctx, p.ID, StatusPending, StatusApplied); err != nil {
		refund()
		return nil, nil, err
	}
	t, said, err := s.apply(ctx, userID, p, opt, baseVersion, zone)
	if err != nil {
		refund()
		// The likeliest failure is the context itself (the client left, or
		// the RPC deadline hit mid re-plan), so giving the proposal back
		// cannot share it: a proposal stuck as applied could never be retried.
		backCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), giveBackTimeout)
		defer cancel()
		if rerr := s.d.Store.Transition(backCtx, p.ID, StatusApplied, StatusPending); rerr != nil {
			s.d.Logger.WarnContext(ctx, "trip action: could not give a failed proposal back", slog.Any("error", rerr))
		}
		return nil, nil, err
	}
	msg := s.confirm(ctx, p, opt, said)
	s.applied(ctx, userID, p, t, msg.Content)
	return t, msg, nil
}

// ApplyCurrent applies a proposal against the trip as it is now. It is for
// surfaces whose button cannot carry the version it was shown with: a
// Telegram callback holds 64 bytes. The proposal still applies once and still
// expires; a change made in between is simply built on. It reads no
// request zone (Telegram has none): see ApplyCurrentInZone.
func (s *Service) ApplyCurrent(ctx context.Context, userID, proposalID uuid.UUID, option *int) (*trip.Trip, *locitypes.ConversationMessage, error) {
	return s.ApplyCurrentInZone(ctx, userID, proposalID, option, "")
}

// ApplyCurrentInZone is ApplyCurrent with the request's IANA zone ("" when
// none), as ApplyInZone reads it.
func (s *Service) ApplyCurrentInZone(ctx context.Context, userID, proposalID uuid.UUID, option *int, zone string) (*trip.Trip, *locitypes.ConversationMessage, error) {
	p, err := s.applicable(ctx, userID, proposalID)
	if err != nil {
		return nil, nil, err
	}
	version, err := s.currentVersion(ctx, userID, p.TripID)
	if err != nil {
		return nil, nil, err
	}
	return s.ApplyInZone(ctx, userID, proposalID, option, version, zone)
}

// currentVersion reads the trip as whoever is applying can see it: planning
// together that may be a co-planner the owner lets apply, whom GetTrip, scoped
// to the owner, reads as not found.
func (s *Service) currentVersion(ctx context.Context, userID, tripID uuid.UUID) (int64, error) {
	if s.together() {
		t, _, err := s.d.Members.Resolve(ctx, userID, tripID)
		if err != nil {
			return 0, err
		}
		return t.Version, nil
	}
	t, err := s.d.Trips.GetTrip(ctx, tripID, userID)
	if err != nil {
		return 0, err
	}
	return t.Version, nil
}

// Applicable is a proposal the caller may apply, in whatever state it is in. It
// tells a second confirm whether the first went through.
func (s *Service) Applicable(ctx context.Context, userID, proposalID uuid.UUID) (*Proposal, error) {
	return s.applicable(ctx, userID, proposalID)
}

// pick is the option a pick-one action is applied with. Flights have one,
// taken by default; hotels need the traveller's choice.
func pick(p *Proposal, option *int) (*Option, error) {
	switch p.Action.Kind {
	case KindSearchHotels, KindChooseStay:
		if option == nil || *option < 0 || *option >= len(p.Options) {
			return nil, ErrNoOption
		}
		return &p.Options[*option], nil
	case KindSearchFlights:
		i := 0
		if option != nil {
			i = *option
		}
		if i < 0 || i >= len(p.Options) {
			return nil, ErrNoOption
		}
		return &p.Options[i], nil
	default:
		return nil, nil
	}
}

// apply makes p's change at base. said is what the change itself reported,
// for the confirmation: set only for a fix, whose summary is known only once
// it has run. zone is the request's, read only by a fix.
func (s *Service) apply(ctx context.Context, userID uuid.UUID, p *Proposal, opt *Option, base int64, zone string) (t *trip.Trip, said string, err error) {
	if p.Action.Kind == KindFixDay {
		return s.applyFix(ctx, userID, p, base, zone)
	}
	t, err = s.applyChange(ctx, userID, p, opt, base)
	return t, "", err
}

// applyFix runs a fix_day card as the owner's fix (Apply has checked the
// owner), planned at that moment against the day as it is: the card's
// reason, day and stop, BaseVersion base, the request's zone (judged as a
// fix judges it: the city's, else zone, else none, R-F2), no position and no
// request id.
// FixDay spends the owner's one edit unit and refunds it when the fix writes
// nothing or fails. Nothing to do is not a failure: it returns the unchanged
// trip, and the card closes as applied. Nor is a day that is no longer today
// in the zone it is judged in (ruling R2a): a still-valid card confirmed
// where its day is over closes the same way, free, with notTodayNote, so it
// is not left pending to fail again on every retry.
func (s *Service) applyFix(ctx context.Context, userID uuid.UUID, p *Proposal, base int64, zone string) (*trip.Trip, string, error) {
	a := p.Action
	reason, ok := fixReasons[a.Reason]
	if !ok {
		return nil, "", fmt.Errorf("%w: fix reason %q", trip.ErrInvalidEdit, a.Reason)
	}
	dayID, err := uuid.Parse(a.DayID)
	if err != nil {
		return nil, "", fmt.Errorf("%w: day id %q", trip.ErrInvalidEdit, a.DayID)
	}
	req := trip.DayFixRequest{UserID: userID, TripID: p.TripID, DayID: dayID, Reason: reason, BaseVersion: base}
	req.Timezone = zone
	if a.StopID != "" {
		if req.StopID, err = uuid.Parse(a.StopID); err != nil {
			return nil, "", fmt.Errorf("%w: stop id %q", trip.ErrInvalidEdit, a.StopID)
		}
	}
	res, err := s.FixDay(ctx, req)
	if errors.Is(err, errNotToday) {
		// FixDay refunded anything it spent; the trip is unchanged.
		t, err := s.d.Trips.GetTrip(ctx, p.TripID, userID)
		if err != nil {
			return nil, "", err
		}
		return t, notTodayNote, nil
	}
	if err != nil {
		return nil, "", err
	}
	return res.Trip, res.Summary, nil
}

// applyChange makes any change but a fix.
func (s *Service) applyChange(ctx context.Context, userID uuid.UUID, p *Proposal, opt *Option, base int64) (*trip.Trip, error) {
	a := p.Action
	switch a.Kind {
	case KindSetDates:
		start, err := time.Parse(time.DateOnly, a.StartDate)
		if err != nil {
			return nil, fmt.Errorf("%w: start date %q", trip.ErrInvalidEdit, a.StartDate)
		}
		end, err := time.Parse(time.DateOnly, a.EndDate)
		if err != nil {
			return nil, fmt.Errorf("%w: end date %q", trip.ErrInvalidEdit, a.EndDate)
		}
		return s.d.Plans.SetDates(ctx, userID, p.TripID, base, start, end)
	case KindSearchHotels, KindChooseStay:
		return s.d.Plans.SetStay(ctx, userID, p.TripID, base, *opt.Stay)
	case KindSearchFlights:
		return s.d.Plans.AddFlight(ctx, userID, p.TripID, base, *opt.Flight)
	case KindReplacePlan:
		// The days were generated, and paid for, when the card was offered.
		if len(a.PlanDays) == 0 {
			return nil, fmt.Errorf("%w: the card has no plan", trip.ErrInvalidEdit)
		}
		return s.d.Plans.ReplaceDays(ctx, userID, p.TripID, base, a.PlanDays)
	case KindRegenerateDays:
		// Check before generating: a re-plan takes a minute of model time,
		// and a stale or multi-city trip would only be refused at the end.
		t, err := s.d.Trips.GetTrip(ctx, p.TripID, userID)
		if err != nil {
			return nil, err
		}
		if t.Version != base {
			return nil, trip.ErrVersionConflict
		}
		if len(t.Cities) > 1 {
			return nil, fmt.Errorf("%w: re-planning a multi-city trip from chat is not supported yet", trip.ErrInvalidEdit)
		}
		days, err := s.d.Regen.GenerateDays(ctx, userID, parentSession(t, p), t.CityName, a.Days)
		if err != nil {
			return nil, fmt.Errorf("re-plan %s: %w", t.CityName, err)
		}
		return s.d.Plans.ReplaceDays(ctx, userID, p.TripID, base, days)
	case KindAddStop, KindRemoveStop, KindReplaceStop, KindMoveStop:
		return s.applyStopEdit(ctx, userID, p, base)
	}
	return nil, fmt.Errorf("%w: unknown action %q", trip.ErrInvalidEdit, a.Kind)
}

// applyStopEdit makes a stop edit on the trip as it is at base. The stop or
// day it names may have gone since it was proposed; the edit then fails
// with trip.ErrInvalidEdit and the proposal stays open to dismiss.
func (s *Service) applyStopEdit(ctx context.Context, userID uuid.UUID, p *Proposal, base int64) (*trip.Trip, error) {
	a := p.Action
	id := func(raw, what string) (uuid.UUID, error) {
		v, err := uuid.Parse(raw)
		if err != nil {
			return uuid.Nil, fmt.Errorf("%w: %s id %q", trip.ErrInvalidEdit, what, raw)
		}
		return v, nil
	}
	if (a.Kind == KindAddStop || a.Kind == KindReplaceStop) && a.Stop == nil {
		return nil, fmt.Errorf("%w: the suggestion has no stop", trip.ErrInvalidEdit)
	}
	if a.Kind == KindAddStop {
		dayID, err := id(a.DayID, "day")
		if err != nil {
			return nil, err
		}
		return s.d.Plans.AddStop(ctx, userID, p.TripID, base, dayID, *a.Stop)
	}
	stopID, err := id(a.StopID, "stop")
	if err != nil {
		return nil, err
	}
	switch a.Kind {
	case KindRemoveStop:
		return s.d.Plans.RemoveStop(ctx, userID, p.TripID, base, stopID)
	case KindReplaceStop:
		return s.d.Plans.ReplaceStop(ctx, userID, p.TripID, base, stopID, *a.Stop)
	default:
		toDay, err := id(a.ToDayID, "day")
		if err != nil {
			return nil, err
		}
		return s.d.Plans.MoveStop(ctx, userID, p.TripID, base, stopID, toDay, a.ToIndex)
	}
}

// parentSession is the thread a re-plan's generation hangs under: the one
// the trip was generated in, else the one the proposal came from.
func parentSession(t *trip.Trip, p *Proposal) uuid.UUID {
	if t.SourceSessionID != nil {
		if id, err := uuid.Parse(*t.SourceSessionID); err == nil {
			return id
		}
	}
	return p.SessionID
}

// confirm builds the thread message for an applied proposal and posts it
// when the proposal came from a thread. said is what the change reported
// (apply). Posting is best effort: the trip has already changed.
func (s *Service) confirm(ctx context.Context, p *Proposal, opt *Option, said string) *locitypes.ConversationMessage {
	var text string
	switch p.Action.Kind {
	case KindSetDates:
		text = "Dates set: " + dayRange(p.Action.StartDate, p.Action.EndDate) + "."
	case KindSearchHotels, KindChooseStay:
		text = fmt.Sprintf("Staying at %s in %s.", opt.Stay.Name, opt.Stay.CityName)
	case KindSearchFlights:
		text = fmt.Sprintf("Flight search saved: %s → %s, %s.", p.Action.Origin.Name, p.Action.Destination.Name, flightDates(p.Action))
	case KindReplacePlan:
		text = "Plan replaced."
	case KindRegenerateDays:
		text = fmt.Sprintf("Itinerary re-planned as %d days.", p.Action.Days)
	case KindAddStop, KindRemoveStop, KindReplaceStop, KindMoveStop:
		text = p.Summary
	case KindFixDay:
		// The fix's own summary ("Skipped B.", or why there was nothing to
		// do), not the card's line: the plan was made at confirm.
		text = said
	}
	msg := locitypes.ConversationMessage{
		ID: uuid.New(), Role: locitypes.RoleAssistant, Content: text, MessageType: locitypes.TypeResponse,
		Timestamp: s.d.Now(), Origin: locitypes.OriginProactive, SourceLabel: sourceLabel,
	}
	if p.SessionID != uuid.Nil && s.d.Sessions != nil {
		if err := s.d.Sessions.AddMessageToSession(ctx, p.SessionID, msg); err != nil {
			s.d.Logger.WarnContext(ctx, "trip action applied but confirmation not posted", slog.Any("error", err))
		}
	}
	return &msg
}

// Dismiss drops a proposal: the caller's own, or, planning together, any on
// a trip they own.
func (s *Service) Dismiss(ctx context.Context, userID, proposalID uuid.UUID) error {
	p, err := s.dismissable(ctx, userID, proposalID)
	if err != nil {
		return err
	}
	return s.d.Store.Transition(ctx, p.ID, StatusPending, StatusDismissed)
}

func dayRange(start, end string) string {
	s, err1 := time.Parse(time.DateOnly, start)
	e, err2 := time.Parse(time.DateOnly, end)
	if err1 != nil || err2 != nil {
		return start + " – " + end
	}
	return s.Format("2 Jan") + " – " + e.Format("2 Jan 2006")
}

func flightDates(a Action) string {
	if a.Return == "" {
		if d, err := time.Parse(time.DateOnly, a.Depart); err == nil {
			return d.Format("2 Jan 2006") + " (one way)"
		}
		return a.Depart + " (one way)"
	}
	return dayRange(a.Depart, a.Return)
}
