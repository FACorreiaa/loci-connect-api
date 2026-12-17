package tripaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/localcontext"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
	"github.com/FACorreiaa/loci-connect-api/pkg/transit"
)

// HourlyWeather is the hourly rain chance for a place (localcontext.OpenMeteoAdapter).
type HourlyWeather interface {
	Hourly(ctx context.Context, lat, lon float64) (localcontext.HourlyForecast, error)
}

// HeldHours answers stops' opening hours from stored verifications only
// (placecheck.Planner).
type HeldHours interface {
	Held(ctx context.Context, days []placecheck.Day) func(day int, s placecheck.Stop) placecheck.Check
}

// DayFinisher pays for a day a fix's skip finished (gamification, through an adapter).
type DayFinisher interface {
	FinishDayIfDone(ctx context.Context, userID, tripID, dayID uuid.UUID) (trip.DayFinish, error)
}

const (
	// fixWeatherTimeout bounds the one forecast a fix asks for; past it the
	// fix goes on with the weather unknown.
	fixWeatherTimeout = 2 * time.Second
	// defaultRainThreshold is the chance of rain, in percent, from which an
	// hour is wet when FixConfig.RainThreshold is unset.
	defaultRainThreshold = 60
	// closedNearMeters is how close the traveller is to the stop a typed
	// "closed" means, when the message names none.
	closedNearMeters = 150.0
	// maxFixLookups bounds the place lookups one fix makes (as the trip
	// responses' hydration does).
	maxFixLookups = 60
	// dryFrom and dryUntil are the hours a later day must be known dry in.
	dryFrom, dryUntil = 9, 20

	noDayTodayNote = "This trip has no day today."
	// sentToOwnerNote answers a co-planner's fix: a card went to the owner.
	sentToOwnerNote = "Sent to the trip's planner."
	// whichStopNote and travelDayNote are trip's own answers to a "closed"
	// that names no stop of today's and to a fix of a travel day, repeated
	// here as they are unexported there.
	whichStopNote = "Which stop is closed?"
	travelDayNote = "Today is a travel day. Nothing to fix."
	// nothingNowNote answers a fix whose every change the save undid (a tick
	// beat its only skip) when the plan has no sentence of its own.
	nothingNowNote = "Nothing to change now."
	// notTodayNote answers a fix_day card confirmed where its day is no
	// longer today (ruling R2a): the line web and iOS show for the FixDay
	// RPC's "fixes are for today only".
	notTodayNote = "Fix my day only works on today's plan."
	// fixInFlightMessage is chat's inFlightMessage: a re-send whose first
	// attempt is still running. chat/service imports this package, so the
	// sentence is repeated here rather than shared.
	fixInFlightMessage = "Still working on your last message. Try again in a moment."
	// zoneUnknownNote and zoneUnknownThereNote answer a fix whose day's
	// city has no zone, stored or from the forecast, when the request
	// brings none either: the fix does not guess the local time (R-F2).
	zoneUnknownNote      = "I can't tell the local time in %s yet."
	zoneUnknownThereNote = "I can't tell the local time there yet."
)

// zoneUnknownError is fixRun.today's answer when a day it must judge has no
// zone: neither its city's (stored, or from the forecast) nor the
// request's. It is never returned to a caller of the service: each caller
// of today turns it into a free nothing-to-do with its sentence.
type zoneUnknownError struct{ city string }

func (e *zoneUnknownError) Error() string { return e.note() }

// note is the sentence the traveller is told.
func (e *zoneUnknownError) note() string {
	if e.city == "" {
		return zoneUnknownThereNote
	}
	return fmt.Sprintf(zoneUnknownNote, e.city)
}

// zoneNote is err's sentence when err is a zoneUnknownError.
func zoneNote(err error) (string, bool) {
	var zu *zoneUnknownError
	if errors.As(err, &zu) {
		return zu.note(), true
	}
	return "", false
}

var errNotToday = fmt.Errorf("%w: fixes are for today only", trip.ErrInvalidEdit)

// FixDay fixes the owner's day. Owner only. It is the request-id claim
// around runFix, which is steps 2 to 11 below on an already loaded trip.
//
// A re-send of a finished fix replays its versions, ids and summary, not
// its changes; one still running is Aborted. A fix that writes nothing
// (nothing to do, or an error) releases its claim.
//
// No log line, span attribute or stored wording (the summary and each
// change's Why) is built from the request's position: it is used only for
// walking time, detours and the stop a "closed" means, and the running-late
// lines name no minutes when a walk is in them.
func (s *Service) FixDay(ctx context.Context, req trip.DayFixRequest) (*trip.DayFixResult, error) {
	if !s.d.Fix.Enabled {
		return nil, trip.ErrFixOff
	}
	ctx, span := otel.Tracer("tripaction").Start(ctx, "tripaction.FixDay")
	defer span.End()
	span.SetAttributes(attribute.Int("fix.reason", int(req.Reason)))

	res, err := s.fixDay(ctx, req)
	if err != nil {
		// Not today is an answer, not a failure: the RPC's InvalidArgument,
		// and a card's confirm closes with notTodayNote (applyFix).
		if !errors.Is(err, errNotToday) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "fix failed")
		}
		return nil, err
	}
	span.SetAttributes(
		attribute.Bool("fix.nothing_to_do", res.NothingToDo), attribute.Bool("fix.replayed", res.Replayed),
		attribute.Int("fix.changes", len(res.Changes)),
	)
	s.d.Logger.InfoContext(ctx, "fix day",
		slog.String("trip_id", req.TripID.String()), slog.Int("reason", int(req.Reason)),
		slog.Bool("nothing_to_do", res.NothingToDo), slog.Bool("replayed", res.Replayed),
		slog.Int("changes", len(res.Changes)), slog.Int64("applied_version", res.AppliedVersion))
	return res, nil
}

func (s *Service) fixDay(ctx context.Context, req trip.DayFixRequest) (*trip.DayFixResult, error) {
	t, err := s.d.Trips.GetTrip(ctx, req.TripID, req.UserID)
	if err != nil {
		return nil, err
	}
	// The release and the record must survive a cancelled request.
	bg := context.WithoutCancel(ctx)
	claimed := false
	if req.RequestID != "" && s.d.EditLog != nil {
		prior, ok, err := s.d.EditLog.Claim(ctx, req.UserID, req.RequestID, t.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return fixReplay(prior, t)
		}
		claimed = true
	}
	res, err := s.runFix(ctx, req, t)
	if err != nil || res.NothingToDo {
		if claimed {
			s.d.EditLog.Release(bg, req.UserID, req.RequestID)
		}
		return res, err
	}
	if claimed {
		rec := EditRecord{
			TripID: t.ID, PriorVersion: res.PriorVersion, AppliedVersion: res.AppliedVersion, Summary: res.Summary,
			AddedStopIDs: res.AddedStopIDs, ChangedStopIDs: res.ChangedStopIDs, Finished: true,
		}
		if err := s.d.EditLog.Finish(bg, req.UserID, req.RequestID, rec); err != nil {
			s.d.Logger.WarnContext(ctx, "fix day: could not record the finished fix", slog.Any("error", err))
		}
	}
	return res, nil
}

// FixTurn answers a typed or dictated fix: FixDay for the owner, a fix_day
// card for a co-planner (decision 4), as an EditResult with Fix set.
func (s *Service) FixTurn(ctx context.Context, req trip.DayFixRequest) (*EditResult, error) {
	// A co-planner's FixTurn makes no request-id claim (FixDay's owner-
	// scoped load fails first). Chat never sends one here (routeFix gives a
	// co-planner's trip to RouteEdit, whose claim dedupes), but Ask Loci
	// does, with no request id: proposeFixIn reuses the proposer's pending
	// card for the same day, reason and stop, so a repeated ask stores no
	// second card and pushes no second time.
	res, err := s.FixDay(ctx, req)
	if errors.Is(err, trip.ErrNotFound) && s.together() {
		// FixDay's load is owner-scoped: someone else on the trip suggests.
		return s.fixTurnSuggest(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	return FixEdit(res, req.TripID), nil
}

// fixTurnSuggest is FixTurn for a caller who is on the trip and may edit it
// but does not own it: a fix_day card for the owner on the request's day
// (else the trip's day today). A viewer, or anyone not on the trip, gets
// trip.ErrNotFound. The request's position is not read.
func (s *Service) fixTurnSuggest(ctx context.Context, req trip.DayFixRequest) (*EditResult, error) {
	t, owner, err := s.proposer(ctx, req.UserID, req.TripID)
	if err != nil {
		return nil, err
	}
	if t == nil || owner {
		return nil, trip.ErrNotFound
	}
	// The day is judged as the owner's fix judges it: in the city's zone,
	// filled from the forecast when it is not stored. No position is given.
	r := s.newFixRun(trip.DayFixRequest{UserID: req.UserID, TripID: t.ID, DayID: req.DayID, Timezone: req.Timezone})
	today, _, _, err := r.today(ctx, t)
	if note, ok := zoneNote(err); ok {
		return fixNothing(t, note), nil
	}
	if err != nil {
		return nil, err
	}
	stop := uuid.Nil
	if req.Reason == trip.FixClosed && today >= 0 {
		day := &t.Days[today]
		switch {
		case req.StopID != uuid.Nil:
			if dayHolds(day, req.StopID) {
				stop = req.StopID
			}
		default:
			stop = namedToday(day, req.Message)
		}
	}
	return s.suggestFix(ctx, r, t, req.Reason, today, stop)
}

// suggestFix is r's caller's fix on t as a co-planner: a fix_day card for
// the owner on t.Days[today] (proposeFix, SourceChat), never a change,
// nothing spent. No day today (-1) and a travel day answer as the owner's
// fix would, and a closed with no stop surely on today asks which; none of
// them makes a card or tells the owner.
func (s *Service) suggestFix(ctx context.Context, r *fixRun, t *trip.Trip, reason trip.FixReason, today int, stop uuid.UUID) (*EditResult, error) {
	switch {
	case today < 0:
		return fixNothing(t, noDayTodayNote), nil
	case t.Days[today].TravelDay:
		return fixNothing(t, travelDayNote), nil
	case reason == trip.FixClosed && stop == uuid.Nil:
		return fixNothing(t, whichStopNote), nil
	}
	res := &EditResult{TripID: t.ID, PriorVersion: t.Version, AppliedVersion: t.Version, Fix: true}
	a := Action{Kind: KindFixDay, Reason: fixReasonName(reason), DayID: t.Days[today].ID.String()}
	if reason == trip.FixClosed {
		a.StopID = stop.String()
	}
	p, err := s.proposeFixIn(ctx, r, t, a, SourceChat, t.Version)
	if err != nil {
		return nil, err
	}
	res.AwaitsOwner, res.Summary, res.Proposals = true, sentToOwnerNote, []Proposal{*p}
	return res, nil
}

// fixNothing is a fix turn on t that changes nothing and makes no card,
// answered with summary.
func fixNothing(t *trip.Trip, summary string) *EditResult {
	return &EditResult{TripID: t.ID, PriorVersion: t.Version, AppliedVersion: t.Version, Fix: true, NothingToDo: true, Summary: summary}
}

// namedToday is the one stop of d the message names (closedStop's first
// rule); Nil for none or several.
func namedToday(d *trip.TripDay, message string) uuid.UUID {
	msg := FoldName(message)
	if msg == "" {
		return uuid.Nil
	}
	found, n := uuid.Nil, 0
	for _, st := range d.Stops {
		if name := FoldName(st.Name); name != "" && holdsWords(msg, name) {
			found, n = st.ID, n+1
		}
	}
	if n != 1 {
		return uuid.Nil
	}
	return found
}

// editFix is Edit's hand-off of an extracted fix_day on t, under Edit's own
// request-id claim (runFix makes none). runFix spends the turn's one unit,
// and refunds it itself when it writes nothing or fails. today is the
// index of t's day dated today, -1 when none was found: a stop the
// extractor named counts only when it is surely one of that day's.
//
// A co-planner's fix is the fix_day card FixTurn makes (suggestFix): it
// spends nothing, and Edit's claim records the card so a re-send replays it.
// Its day is judged again as a fix judges it (dayToday asks for no
// forecast), so the card is for the city's today: in its zone, else in the
// request's (req.Timezone), else none (R-F2). Both runs carry the request's
// zone; neither stores it.
func (s *Service) editFix(ctx context.Context, req EditRequest, t *trip.Trip, owner bool, a Action, today int) (*EditResult, error) {
	if !owner {
		r := s.newFixRun(trip.DayFixRequest{UserID: req.UserID, TripID: t.ID, Timezone: req.Timezone})
		today, _, _, err := r.today(ctx, t)
		if note, ok := zoneNote(err); ok {
			return fixNothing(t, note), nil
		}
		if err != nil {
			return nil, err
		}
		stop := uuid.Nil
		if fixReasons[a.Reason] == trip.FixClosed && today >= 0 {
			day := &t.Days[today]
			if a.StopName == "" {
				stop = namedToday(day, req.Message)
			} else if st, unsure := editStop(t, day, a.StopName); st != nil && !unsure && dayHolds(day, st.ID) {
				stop = st.ID
			}
		}
		return s.suggestFix(ctx, r, t, fixReasons[a.Reason], today, stop)
	}
	fr := trip.DayFixRequest{
		UserID: req.UserID, TripID: t.ID, Reason: fixReasons[a.Reason], Message: req.Message, Timezone: req.Timezone,
	}
	if fr.Reason == trip.FixClosed && a.StopName != "" {
		if today >= 0 {
			day := &t.Days[today]
			if st, unsure := editStop(t, day, a.StopName); st != nil && !unsure && dayHolds(day, st.ID) {
				fr.StopID = st.ID
			}
		}
		if fr.StopID == uuid.Nil {
			// The traveller named a stop that is not surely one of today's:
			// it is part of what they said, so closedStop never falls back
			// to the stop nearby or the one known shut, and the fix asks.
			fr.Message = strings.TrimSpace(req.Message + " " + a.StopName)
		}
	}
	res, err := s.runFix(ctx, fr, t)
	if err != nil {
		return nil, err
	}
	return FixEdit(res, t.ID), nil
}

// dayHolds reports whether the stop is one of d's.
func dayHolds(d *trip.TripDay, stopID uuid.UUID) bool {
	for _, st := range d.Stops {
		if st.ID == stopID {
			return true
		}
	}
	return false
}

// dayToday is the index of t's day dated today in its city's stored zone,
// else in zone, the request's (fixZone); -1 when there is none. Unlike a
// fix, it never asks for a forecast to fill a city's, and a day with
// neither zone is never today here (R-F2: no guess from the home zone or
// UTC), so the extractor is not offered fix_day for it. zone is never
// stored. The fix itself decides again (fixRun.today).
func (s *Service) dayToday(ctx context.Context, t *trip.Trip, zone string) int {
	if s.d.FixStore == nil {
		return -1
	}
	now := s.d.Now()
	utc := todayIn(now, time.UTC)
	// A city whose zone could not be read is absent here (unread), so the
	// request's zone never stands in for one that may be stored.
	type cityZone struct {
		name   string
		unread bool
	}
	zones := map[uuid.UUID]cityZone{}
	for i, d := range t.Days {
		if d.Date == nil {
			continue
		}
		date := dateOf(d.Date.UTC())
		if diff := date.Sub(utc); diff < -24*time.Hour || diff > 24*time.Hour {
			continue
		}
		id := d.CityID
		if id == nil {
			id = t.CityID
		}
		if id == nil {
			continue
		}
		z, ok := zones[*id]
		if !ok {
			name, _, _, err := s.d.FixStore.CityZone(ctx, *id)
			if err != nil {
				s.d.Logger.WarnContext(ctx, "trip edit: city zone unknown", slog.Any("error", err))
			}
			z = cityZone{name: name, unread: err != nil}
			zones[*id] = z
		}
		if z.unread {
			continue
		}
		if loc, ok := fixZone(z.name, zone); ok && date.Equal(todayIn(now, loc)) {
			return i
		}
	}
	return -1
}

// fixReplay answers a re-sent fix from its record: the versions, ids and
// summary, with the trip as it is now and no changes. A record for another
// trip replays as nothing done.
func fixReplay(prior *EditRecord, t *trip.Trip) (*trip.DayFixResult, error) {
	res := &trip.DayFixResult{Trip: t, Replayed: true, PriorVersion: t.Version, AppliedVersion: t.Version, NothingToDo: true}
	if prior == nil || prior.TripID != t.ID {
		return res, nil
	}
	if !prior.Finished {
		return nil, connect.NewError(connect.CodeAborted, fmt.Errorf("%s", fixInFlightMessage))
	}
	res.PriorVersion, res.AppliedVersion, res.Summary = prior.PriorVersion, prior.AppliedVersion, prior.Summary
	res.AddedStopIDs, res.ChangedStopIDs = prior.AddedStopIDs, prior.ChangedStopIDs
	res.NothingToDo = prior.AppliedVersion == prior.PriorVersion
	return res, nil
}

// runFix plans the fix on t, charges one edit unit and writes it as one
// version. A plan with no step is answered as nothing to do and costs
// nothing. A write that meets another edit (a version conflict) or a tick on
// a stop the plan skips (trip.ErrStopNotOpen) is planned again once on the
// reloaded trip, without charging again; any failure after the charge
// refunds it.
func (s *Service) runFix(ctx context.Context, req trip.DayFixRequest, t *trip.Trip) (*trip.DayFixResult, error) {
	r := s.newFixRun(req)
	p, err := r.plan(ctx, t, true)
	if err != nil {
		return nil, err
	}
	if p.empty() {
		return p.nothing(t), nil
	}
	if s.d.Meter == nil {
		return nil, ErrNoMeter
	}
	if err := s.d.Meter.Spend(ctx, req.UserID, UnitEdit); err != nil {
		return nil, err
	}
	refund := func() { s.d.Meter.Refund(context.WithoutCancel(ctx), req.UserID, UnitEdit) }

	saved, err := r.write(ctx, t, p)
	if errors.Is(err, trip.ErrVersionConflict) || errors.Is(err, trip.ErrStopNotOpen) {
		if t, err = s.d.Trips.GetTrip(ctx, req.TripID, req.UserID); err == nil {
			if p, err = r.plan(ctx, t, false); err == nil {
				if p.empty() {
					refund()
					return p.nothing(t), nil
				}
				saved, err = r.write(ctx, t, p)
			}
		}
	}
	if err != nil {
		refund()
		return nil, err
	}
	res := r.result(ctx, t, saved, p)
	if res.NothingToDo {
		// The save kept none of the fix (R12c): it costs nothing.
		refund()
	}
	return res, nil
}

// newFixRun is a fix's lookups for req, empty. A fix_day card uses one too,
// with no position, to judge its day exactly as the fix will.
func (s *Service) newFixRun(req trip.DayFixRequest) *fixRun {
	return &fixRun{s: s, req: req, now: s.d.Now(), cities: map[uuid.UUID]*fixCity{}, places: map[string]fixPlace{}}
}

// fixRun is one fix: what it looked up, kept across the replan.
type fixRun struct {
	s      *Service
	req    trip.DayFixRequest
	now    time.Time
	cities map[uuid.UUID]*fixCity // by city id; uuid.Nil for a trip without one
	places map[string]fixPlace    // by POI id
}

// fixCity is what a fix knows of one city: its zone, its centre and the
// forecast there.
type fixCity struct {
	id       *uuid.UUID
	zone     string
	lat, lon *float64
	forecast *localcontext.HourlyForecast // nil: not asked, or unknown
	asked    bool
	// unread: reading the city's stored zone failed. Its zone is unknown,
	// not empty, so the request's zone never stands in for it.
	unread bool
}

// fixPlace is what a stop's stored place adds: its category and position.
type fixPlace struct {
	category string
	lat, lon *float64
}

// fixPlanned is a planned fix on one loaded trip.
type fixPlanned struct {
	day     int // the fixed day, an index into the trip's days
	plan    trip.FixPlan
	steps   []trip.FixStep // the plan's, replacements resolved
	summary string
}

func (p *fixPlanned) empty() bool { return len(p.steps) == 0 }

// nothing is the answer for a plan with no step: the loaded trip, unchanged.
func (p *fixPlanned) nothing(t *trip.Trip) *trip.DayFixResult {
	return &trip.DayFixResult{Trip: t, Summary: p.summary, PriorVersion: t.Version, AppliedVersion: t.Version, NothingToDo: true}
}

// plan is steps 2 to 7 on t: the day, the stale-version check (first
// pass only: a replan is on a trip this fix reloaded), the input, the
// closed stop, the plan and its replacements.
func (r *fixRun) plan(ctx context.Context, t *trip.Trip, first bool) (*fixPlanned, error) {
	di, loc, city, err := r.today(ctx, t)
	if note, ok := zoneNote(err); ok {
		return &fixPlanned{day: -1, summary: note}, nil
	}
	if err != nil {
		return nil, err
	}
	if di < 0 {
		return &fixPlanned{day: -1, summary: noDayTodayNote}, nil
	}
	if first && r.req.BaseVersion != 0 && r.req.BaseVersion != t.Version {
		return nil, trip.ErrVersionConflict
	}
	in := r.input(ctx, t, di, loc, city)
	if in.Reason == trip.FixClosed && in.StopID == uuid.Nil {
		in.StopID = closedStop(in, r.req.Message)
	}
	plan := trip.PlanDayFix(in)
	steps := r.replacements(ctx, t, in, &plan)
	return &fixPlanned{day: di, plan: plan, steps: steps, summary: trip.FixSummary(plan, steps)}, nil
}

// today is the day to fix and the zone it is today in: the request's day,
// or with none the trip's day dated today. A named day that is not today
// in its city is errNotToday; with no day named and none today, di is -1.
// A day that may be today (it is within a day of today in UTC) but has no
// zone (dayZone) is a *zoneUnknownError, unless another day is surely
// today: the fix does not guess.
func (r *fixRun) today(ctx context.Context, t *trip.Trip) (di int, loc *time.Location, city *fixCity, err error) {
	near := func(d trip.TripDay) bool { return mayBeToday(r.now, d) }
	var cands []int
	if r.req.DayID != uuid.Nil {
		i := dayIndexOf(t, r.req.DayID)
		if i < 0 {
			return -1, nil, nil, trip.ErrDayNotFound
		}
		if !near(t.Days[i]) {
			// Not today anywhere: no zone is needed to say so.
			return -1, nil, nil, errNotToday
		}
		cands = []int{i}
	} else {
		for i, d := range t.Days {
			if near(d) {
				cands = append(cands, i)
			}
		}
	}
	var unknown *zoneUnknownError
	for _, i := range cands {
		d := t.Days[i]
		zone, c, ok := r.dayZone(ctx, t, d)
		if !ok {
			if unknown == nil {
				unknown = &zoneUnknownError{city: cityNameOf(t, d)}
			}
			continue
		}
		if dateOf(d.Date.UTC()).Equal(todayIn(r.now, zone)) {
			return i, zone, c, nil
		}
	}
	switch {
	case unknown != nil:
		return -1, nil, nil, unknown
	case r.req.DayID != uuid.Nil:
		return -1, nil, nil, errNotToday
	}
	return -1, nil, nil, nil
}

// mayBeToday reports whether d is dated within a day of now's date in UTC:
// today somewhere on Earth. A day that is not is today nowhere, whatever
// its zone.
func mayBeToday(now time.Time, d trip.TripDay) bool {
	if d.Date == nil {
		return false
	}
	diff := dateOf(d.Date.UTC()).Sub(todayIn(now, time.UTC))
	return diff >= -24*time.Hour && diff <= 24*time.Hour
}

// cityNameOf is the name of the city d is spent in: its own, else the trip's.
func cityNameOf(t *trip.Trip, d trip.TripDay) string {
	if d.CityName != "" {
		return d.CityName
	}
	return t.CityName
}

// dayZone is the zone d is judged in and its city: the city's zone (filled
// from the forecast when not stored, see city), else the request's. ok is
// false when neither is known: never the user's home zone, never UTC
// (R-F2). A city whose zone could not be read has no zone at all: the
// request's does not stand in for one that may be stored. A fix and a
// fix_day card both judge "today" here.
func (r *fixRun) dayZone(ctx context.Context, t *trip.Trip, d trip.TripDay) (loc *time.Location, c *fixCity, ok bool) {
	c = r.city(ctx, t, d)
	if c.unread {
		return nil, c, false
	}
	loc, ok = fixZone(c.zone, r.req.Timezone)
	return loc, c, ok
}

// city is what the fix knows of the city d is spent in
// (COALESCE(day.city_id, trip.city_id)). A city whose zone is not filled
// yet has it filled from the forecast, whatever the reason: the forecast's
// zone is the city's.
func (r *fixRun) city(ctx context.Context, t *trip.Trip, d trip.TripDay) *fixCity {
	id := d.CityID
	if id == nil {
		id = t.CityID
	}
	key := uuid.Nil
	if id != nil {
		key = *id
	}
	if c, ok := r.cities[key]; ok {
		return c
	}
	c := &fixCity{id: id}
	r.cities[key] = c
	store := r.s.d.FixStore
	if id == nil || store == nil {
		return c
	}
	zone, lat, lon, err := store.CityZone(ctx, *id)
	if err != nil {
		r.s.d.Logger.WarnContext(ctx, "fix day: city zone unknown", slog.Any("error", err))
		c.unread = true
		return c
	}
	c.zone, c.lat, c.lon = zone, lat, lon
	if c.zone != "" {
		return c
	}
	if r.forecast(ctx, c, d) != nil {
		zone := c.forecast.Timezone
		if err := store.SetCityZone(ctx, *id, zone); err != nil {
			r.s.d.Logger.WarnContext(ctx, "fix day: city zone not stored", slog.Any("error", err))
		}
		c.zone = zone
	}
	return c
}

type hourlyAnswer struct {
	fc  localcontext.HourlyForecast
	err error
}

// forecast asks once, for the centre of the city d is spent in, under
// fixWeatherTimeout; nil when there is no centre or no answer in time.
func (r *fixRun) forecast(ctx context.Context, c *fixCity, d trip.TripDay) *localcontext.HourlyForecast {
	if c.asked || r.s.d.Hourly == nil {
		return c.forecast
	}
	lat, lon, ok := centreOf(d, c)
	if !ok {
		return nil
	}
	c.asked = true
	wctx, cancel := context.WithTimeout(ctx, fixWeatherTimeout)
	defer cancel()
	// A dependency that ignores its context still cannot hold the fix.
	answer := make(chan hourlyAnswer, 1)
	go func() {
		fc, err := r.s.d.Hourly.Hourly(wctx, lat, lon)
		answer <- hourlyAnswer{fc, err}
	}()
	var a hourlyAnswer
	select {
	case a = <-answer:
	case <-wctx.Done():
		a.err = wctx.Err()
	}
	if a.err != nil {
		// The error is not logged: its text is the dependency's.
		r.s.d.Logger.WarnContext(ctx, "fix day: no forecast; the weather is unknown",
			slog.Bool("timeout", errors.Is(a.err, context.DeadlineExceeded)))
		return nil
	}
	c.forecast = &a.fc
	return c.forecast
}

// centreOf is where the weather is asked for: the day's city, else the
// trip's city's centre. Never the traveller's position.
func centreOf(d trip.TripDay, c *fixCity) (lat, lon float64, ok bool) {
	if d.CityLat != nil && d.CityLon != nil && (*d.CityLat != 0 || *d.CityLon != 0) {
		return *d.CityLat, *d.CityLon, true
	}
	if c != nil && c.lat != nil && c.lon != nil && (*c.lat != 0 || *c.lon != 0) {
		return *c.lat, *c.lon, true
	}
	return 0, 0, false
}

// input is the planner's view of t with days[di] as today in loc: every
// day's full stop list in trip order (DONE and SKIPPED stops included, so
// move indexes are the trip's), today's stops with their places' category
// and position, the held hours, the weather on Raining and the position.
func (r *fixRun) input(ctx context.Context, t *trip.Trip, di int, loc *time.Location, city *fixCity) trip.FixInput {
	now := r.now.In(loc)
	in := trip.FixInput{
		Reason: r.req.Reason, Today: di, StopID: r.req.StopID,
		NowMinute: now.Hour()*60 + now.Minute(), TodayDate: todayIn(r.now, loc),
		DayStartMinute: t.Constraints.DayStartMinute,
		Days:           make([]trip.FixDayInfo, len(t.Days)),
	}
	held := make([]placecheck.Day, len(t.Days))
	places := r.lookUp(ctx, t.Days[di])
	for i, d := range t.Days {
		name := dayCity(d)
		info := trip.FixDayInfo{
			ID: d.ID, Number: d.DayNumber, Date: d.Date, City: name,
			Travel: d.TravelDay, Completed: d.CompletedAt != nil,
			Stops: make([]trip.FixStop, len(d.Stops)),
		}
		hd := placecheck.Day{Date: d.Date, City: name, Fixed: info.Travel || info.Completed, Stops: make([]placecheck.Stop, len(d.Stops))}
		if lat, lon, ok := centreOf(d, r.sameCity(t, d, city)); ok {
			hd.Centre, hd.HasCentre = transit.LatLon{Lat: lat, Lon: lon}, true
		}
		for k, st := range d.Stops {
			fs := trip.FixStop{
				ID: st.ID, POIID: st.POIID, Name: st.Name,
				Start: copyInt32(st.StartMinute), Duration: copyInt32(st.DurationMinutes),
				Status: st.Status, Locked: st.Locked, Pinned: st.BookingURL != nil && *st.BookingURL != "",
			}
			if i == di {
				if p, ok := places[st.POIID]; ok && st.POIID != "" {
					fs.Category, fs.Lat, fs.Lon = p.category, p.lat, p.lon
				}
				// The stop's own pin wins over its place's.
				if st.Lat != nil && st.Lon != nil {
					fs.Lat, fs.Lon = copyFloat(st.Lat), copyFloat(st.Lon)
				}
			}
			info.Stops[k] = fs
			hd.Stops[k] = placecheck.Stop{
				POIID: st.POIID, Name: st.Name, Category: fs.Category,
				StartMinute: st.StartMinute, DurationMinutes: st.DurationMinutes,
			}
		}
		in.Days[i], held[i] = info, hd
	}
	if r.s.d.Hours != nil {
		in.Hours = r.s.d.Hours.Held(ctx, held)
	}
	if r.req.Lat != nil && r.req.Lon != nil {
		in.Position = &routeorder.Position{Lat: *r.req.Lat, Lon: *r.req.Lon}
	}
	if r.req.Reason == trip.FixRaining {
		in.WetHours, in.DryDays = rainFlags(r.forecast(ctx, city, t.Days[di]), loc, in.TodayDate, t.Days, r.threshold())
	}
	return in
}

// sameCity is city when d is spent in it, else nil.
func (r *fixRun) sameCity(t *trip.Trip, d trip.TripDay, city *fixCity) *fixCity {
	id := d.CityID
	if id == nil {
		id = t.CityID
	}
	if city == nil || (id == nil) != (city.id == nil) || (id != nil && *id != *city.id) {
		return nil
	}
	return city
}

// dayCity names the city a day is spent in for comparing days, as the stop
// checks do: its own city, else the trip's (every such day compares equal).
func dayCity(d trip.TripDay) string {
	if d.CityID != nil {
		return d.CityID.String()
	}
	return d.CityName
}

func (r *fixRun) threshold() int {
	if r.s.d.Fix.RainThreshold > 0 {
		return r.s.d.Fix.RainThreshold
	}
	return defaultRainThreshold
}

// lookUp reads the stored place behind each of d's stops, at most
// maxFixLookups in all; a place already read is not read again.
func (r *fixRun) lookUp(ctx context.Context, d trip.TripDay) map[string]fixPlace {
	if r.s.d.PlaceInfo == nil {
		return r.places
	}
	for _, st := range d.Stops {
		if st.POIID == "" {
			continue
		}
		if _, ok := r.places[st.POIID]; ok {
			continue
		}
		if len(r.places) >= maxFixLookups {
			break
		}
		id, err := uuid.Parse(st.POIID)
		if err != nil {
			r.places[st.POIID] = fixPlace{}
			continue
		}
		p, err := r.s.d.PlaceInfo.GetPOIByID(ctx, id)
		if err != nil || p == nil {
			r.s.d.Logger.DebugContext(ctx, "fix day: stop's place not read", slog.Any("error", err))
			r.places[st.POIID] = fixPlace{}
			continue
		}
		fp := fixPlace{category: p.Category}
		if p.Latitude != 0 || p.Longitude != 0 {
			fp.lat, fp.lon = copyFloat(&p.Latitude), copyFloat(&p.Longitude)
		}
		r.places[st.POIID] = fp
	}
	return r.places
}

// rainFlags reads a forecast for the fix: today's 24 wet flags (an hour
// the forecast lacks is not wet) and the later days known dry, by day
// index (every hour from dryFrom to dryUntil present and under threshold).
// An unknown forecast, or one with no hours, is nil and nil.
func rainFlags(fc *localcontext.HourlyForecast, loc *time.Location, today time.Time, days []trip.TripDay, threshold int) ([]bool, map[int]bool) {
	if fc == nil || len(fc.Hours) == 0 {
		return nil, nil
	}
	type hours struct{ seen, wet [24]bool }
	byDate := map[time.Time]*hours{}
	for _, h := range fc.Hours {
		at := h.At.In(loc)
		date := dateOf(at)
		hs := byDate[date]
		if hs == nil {
			hs = &hours{}
			byDate[date] = hs
		}
		hs.seen[at.Hour()] = true
		hs.wet[at.Hour()] = hs.wet[at.Hour()] || h.ProbPct >= threshold
	}
	wet := make([]bool, 24)
	if hs := byDate[today]; hs != nil {
		copy(wet, hs.wet[:])
	}
	dry := map[int]bool{}
	for i, d := range days {
		if d.Date == nil || !dateOf(d.Date.UTC()).After(today) {
			continue
		}
		hs := byDate[dateOf(d.Date.UTC())]
		if hs == nil {
			continue
		}
		known := true
		for h := dryFrom; h <= dryUntil; h++ {
			known = known && hs.seen[h] && !hs.wet[h]
		}
		if known {
			dry[i] = true
		}
	}
	return wet, dry
}

// closedStop is the stop a typed "closed" means when it names no id: the one
// stop of today the message names, else the one OPEN stop within
// closedNearMeters of the traveller, else the one OPEN stop known shut.
// Nil when none of these picks exactly one stop; the planner then asks.
//
// The two fallbacks stand only for a message that names nothing ("it's
// closed", "this place is shut", or none, as from the chip): one that names
// something not on today ("the Louvre is closed") is never pinned on the
// stop nearby or the one known shut.
func closedStop(in trip.FixInput, message string) uuid.UUID {
	stops := in.Days[in.Today].Stops
	msg := FoldName(message)
	if msg != "" {
		if id, ok := onlyOne(stops, func(s trip.FixStop) bool {
			name := FoldName(s.Name)
			return name != "" && holdsWords(msg, name)
		}); ok {
			return id
		}
	}
	if !namesNothing(msg) {
		return uuid.Nil
	}
	if pos := in.UsablePosition(); pos != nil {
		if id, ok := onlyOne(stops, func(s trip.FixStop) bool {
			return s.Open() && s.Lat != nil && s.Lon != nil &&
				routeorder.HaversineM(*pos, routeorder.Position{Lat: *s.Lat, Lon: *s.Lon}) <= closedNearMeters
		}); ok {
			return id
		}
	}
	if in.Hours != nil {
		if id, ok := onlyOne(stops, func(s trip.FixStop) bool {
			return s.Open() && placecheck.KnownShut(in.Hours(in.Today, placecheck.Stop{
				POIID: s.POIID, Name: s.Name, Category: s.Category, StartMinute: s.Start, DurationMinutes: s.Duration,
			}))
		}); ok {
			return id
		}
	}
	return uuid.Nil
}

// closedFillers are the words a "closed" message may hold and still name
// nothing: pronouns, articles, filler and interjections ("ugh, it's closed").
var closedFillers = setOf("it", "its", "this", "that", "the", "here", "now", "today", "place", "one",
	"ugh", "argh", "oh", "no", "damn", "so", "well", "just")

// namesNothing reports whether the folded message, with its closed phrase
// (and a bare "closed" or "shut") taken out, holds only closedFillers.
func namesNothing(folded string) bool {
	rest := folded
	for _, row := range fixPhrases {
		if row.reason != trip.FixClosed {
			continue
		}
		for _, p := range row.phrases {
			rest = dropWords(rest, FoldName(p))
		}
	}
	for _, w := range strings.Fields(rest) {
		if w != "closed" && w != "shut" && !closedFillers[w] {
			return false
		}
	}
	return true
}

// onlyOne is the id of the one stop match holds for; false for none or several.
func onlyOne(stops []trip.FixStop, match func(trip.FixStop) bool) (uuid.UUID, bool) {
	found, n := uuid.Nil, 0
	for _, s := range stops {
		if match(s) {
			found, n = s.ID, n+1
		}
	}
	return found, n == 1
}

// replacements resolves each step that asks for a place: a place found
// fills it; else its else step stands; else the stop is kept and named in
// the plan's Kept. A place one step takes is not offered to the next.
func (r *fixRun) replacements(ctx context.Context, t *trip.Trip, in trip.FixInput, plan *trip.FixPlan) []trip.FixStep {
	day := t.Days[in.Today]
	cityName := day.CityName
	if cityName == "" {
		cityName = t.CityName
	}
	work := t
	out := make([]trip.FixStep, 0, len(plan.Steps))
	for _, st := range plan.Steps {
		if st.Replace == nil {
			out = append(out, st)
			continue
		}
		old, ok := todayStop(in, st.Replace.StopID)
		if !ok {
			continue
		}
		if stop, unverified, found := r.s.pickReplacement(ctx, work, cityName, old, in.Today, *st.Replace, in.Hours); found {
			st.FillReplace(trip.StopOp{Kind: trip.StopReplace, StopID: old.ID, Stop: *stop}, stop.Name, unverified)
			out = append(out, st)
			work = withStop(work, in.Today, *stop)
			continue
		}
		if st.Else != nil {
			out = append(out, *st.Else)
			continue
		}
		plan.Kept = append(plan.Kept, old.Name)
	}
	return out
}

func todayStop(in trip.FixInput, id uuid.UUID) (trip.FixStop, bool) {
	for _, s := range in.Days[in.Today].Stops {
		if s.ID == id {
			return s, true
		}
	}
	return trip.FixStop{}, false
}

// withStop is a copy of t with stop added to days[di], so the picker sees
// a place already taken. t is not changed.
func withStop(t *trip.Trip, di int, stop trip.TripStop) *trip.Trip {
	cp := *t
	cp.Days = append([]trip.TripDay(nil), t.Days...)
	cp.Days[di].Stops = append(append([]trip.TripStop(nil), t.Days[di].Stops...), stop)
	return &cp
}

// write is step 8's write: every step's ops as one version.
func (r *fixRun) write(ctx context.Context, t *trip.Trip, p *fixPlanned) (*trip.Trip, error) {
	var ops []trip.StopOp
	for _, st := range p.steps {
		ops = append(ops, st.Ops...)
	}
	meta := trip.EditMeta{Source: trip.FixSource, Summary: p.summary, ActorID: r.req.UserID}
	return r.s.d.Plans.EditStops(ctx, r.req.UserID, t.ID, t.Version, meta, ops)
}

// result is steps 10 and 11: the new stops' ids read off the saved trip,
// a skip a tick beat taken out, the summary rebuilt, the ids the client
// highlights, and the day-finished check after a skip.
func (r *fixRun) result(ctx context.Context, t, saved *trip.Trip, p *fixPlanned) *trip.DayFixResult {
	dayID := t.Days[p.day].ID
	before := stopIDsOf(t)
	taken := map[uuid.UUID]bool{}
	var applied []trip.FixStep
	for _, st := range p.steps {
		var kept []trip.FixChange
		for _, c := range st.Changes {
			switch c.Kind {
			case trip.FixReplaced:
				c.NewStopID = newStopID(saved, dayID, before, taken, replaceOp(st.Ops, c.StopID))
			case trip.FixSkipped:
				// The save keeps a mark it finds: a tick that beat the skip.
				if s, _ := trip.FindStop(saved, c.StopID); s == nil || s.Status != trip.StopStatusSkipped {
					continue
				}
			}
			kept = append(kept, c)
		}
		if len(kept) == 0 {
			continue
		}
		st.Changes = kept
		applied = append(applied, st)
	}

	res := &trip.DayFixResult{
		Trip: saved, Summary: trip.FixSummary(p.plan, applied),
		PriorVersion: t.Version, AppliedVersion: saved.Version,
	}
	if len(applied) == 0 {
		// Every change was undone by a tick in the save's own window. The
		// version stands (the client refetches it), but nothing was fixed.
		res.NothingToDo = true
		if res.Summary == "" {
			res.Summary = nothingNowNote
		}
		return res
	}
	onTrip := stopIDsOf(saved)
	seen := map[uuid.UUID]bool{}
	skipped := false
	for _, st := range applied {
		for _, c := range st.Changes {
			res.Changes = append(res.Changes, c)
			if onTrip[c.StopID] && !seen[c.StopID] {
				seen[c.StopID] = true
				res.ChangedStopIDs = append(res.ChangedStopIDs, c.StopID)
			}
			if c.NewStopID != uuid.Nil {
				res.AddedStopIDs = append(res.AddedStopIDs, c.NewStopID)
			}
			skipped = skipped || c.Kind == trip.FixSkipped
		}
	}
	if skipped && r.s.d.DayFinisher != nil {
		f, err := r.s.d.DayFinisher.FinishDayIfDone(ctx, r.req.UserID, t.ID, dayID)
		switch {
		case err != nil:
			r.s.d.Logger.WarnContext(ctx, "fix day: day-finished check failed", slog.Any("error", err))
		case f.DayFinished || f.TripFinished || f.PointsAwarded > 0:
			res.Finish = &f
		}
	}
	return res
}

// replaceOp is the op that swaps stopID out, if any.
func replaceOp(ops []trip.StopOp, stopID uuid.UUID) *trip.StopOp {
	for i := range ops {
		if ops[i].Kind == trip.StopReplace && ops[i].StopID == stopID {
			return &ops[i]
		}
	}
	return nil
}

// newStopID is the id the save gave op's place: a stop on the fixed day
// that was not on the trip before, with the place's id and name, not
// already claimed by another replacement. Read by identity, not by index:
// a move off the day in the same fix shifts the indexes.
func newStopID(saved *trip.Trip, dayID uuid.UUID, before, taken map[uuid.UUID]bool, op *trip.StopOp) uuid.UUID {
	if op == nil {
		return uuid.Nil
	}
	d := trip.FindDay(saved, dayID)
	if d == nil {
		return uuid.Nil
	}
	for _, s := range d.Stops {
		if before[s.ID] || taken[s.ID] || s.POIID != op.Stop.POIID || s.Name != op.Stop.Name {
			continue
		}
		taken[s.ID] = true
		return s.ID
	}
	return uuid.Nil
}

func dayIndexOf(t *trip.Trip, id uuid.UUID) int {
	for i := range t.Days {
		if t.Days[i].ID == id {
			return i
		}
	}
	return -1
}

// dateOf is t's calendar date as stored (trip_days.date is a UTC date), at
// UTC midnight.
func dateOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func copyFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
