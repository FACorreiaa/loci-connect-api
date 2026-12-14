package tripaction

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

// Owned lists the caller's own trips (trip.Repository).
type Owned interface {
	ListTripSummaries(ctx context.Context, userID uuid.UUID, limit int) ([]trip.TripSummary, error)
}

type RouteKind int

const (
	RouteSearch RouteKind = iota
	RouteEdit
	RoutePick
	// RouteFix is a "Fix my day" asked for in words (FixPhrase) on the
	// caller's own trip with a day today: chat answers it with FixTurn.
	RouteFix
)

type RouteInput struct {
	UserID, TripID, SessionID uuid.UUID
	Message                   string
	SessionFollowUps          bool
	// Timezone is the request's IANA zone, "" when none. A fix reads it
	// only for a city with no stored zone; it is never stored.
	Timezone string
}

type Route struct {
	Kind        RouteKind
	TripID      uuid.UUID          // RouteEdit, RouteFix
	Candidates  []trip.TripSummary // RoutePick, at most maxPickCandidates
	FromSession bool               // the target is the session's own trip
	Reason      trip.FixReason     // RouteFix
}

const (
	maxPickCandidates = 5
	// ownedScan bounds how many of a user's trips routing reads.
	ownedScan = 200
	// minNameRunes keeps a 1-2 letter title or city from matching a word.
	minNameRunes = 3
)

var (
	editVerbs = []string{"add", "remove", "drop", "swap", "replace", "move", "put", "include"}

	refDeterminers = setOf("my", "the", "our", "this")
	refNouns       = setOf("itinerary", "trip", "plan")
	destPreps      = setOf("to", "in", "for")
	// gapStops end a reference's gap: a word that starts another phrase.
	gapStops = setOf("to", "in", "from", "for", "of", "on", "at", "by", "with", "near", "and",
		"my", "the", "our", "a", "an", "this", "that")
	// gapFillers may sit between the determiner and the noun without naming a trip.
	gapFillers = setOf("current", "upcoming", "next", "new", "this", "whole", "saved", "day", "days",
		"first", "second", "third", "fourth", "fifth", "last", "final")
	// notDestinations follow to|in|for without naming a place.
	notDestinations = setOf("day", "days", "today", "tonight", "tomorrow", "morning", "afternoon",
		"evening", "night", "lunch", "dinner", "breakfast", "weekend",
		"the", "a", "an", "my", "our", "this", "that", "next",
		"first", "second", "third", "fourth", "fifth",
		"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday",
		"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "couple", "few")
	// tailStops end a destination's words, besides gapStops.
	tailStops = setOf("after", "before", "during", "then", "until", "so", "but", "that", "where", "which")
	// notNames are folded words a title or city never matches on: the
	// reference nouns, and what a default title like "One-day Sintra" starts with.
	notNames = setOf("trip", "itinerary", "plan", "my", "the", "a",
		"day", "days", "one", "new", "next", "this")
)

func setOf(ws ...string) map[string]bool {
	m := make(map[string]bool, len(ws))
	for _, w := range ws {
		m[w] = true
	}
	return m
}

func numberish(w string) bool { return w != "" && w[0] >= '0' && w[0] <= '9' }

// tripRef is a reference to a trip found in a folded message: "my Lisbon
// trip", "the trip to Rome", "my latest saved itinerary".
type tripRef struct {
	latest bool
	// nameText is where an owned trip's name counts: the gap's own words and
	// what follows a destination preposition.
	nameText string
	// otherGap: the gap holds a word that is not a filler, so it names something.
	otherGap bool
	// dest: a destination follows the noun ("trip to Rome").
	dest bool
}

// findTripRef is the first "my|the|our|this [gap] itinerary|trip|plan" in
// the message, with a gap of at most 3 words that holds no preposition or
// determiner.
func findTripRef(msg string) (tripRef, bool) {
	words := strings.Fields(msg)
	for i, w := range words {
		if !refDeterminers[w] {
			continue
		}
		for j := i + 1; j < len(words) && j <= i+4; j++ {
			if refNouns[words[j]] {
				return buildRef(words[i+1:j], words[j+1:]), true
			}
			if gapStops[words[j]] {
				break
			}
		}
	}
	return tripRef{}, false
}

func buildRef(gap, after []string) tripRef {
	var r tripRef
	if len(gap) >= 2 && (gap[0] == "latest" || gap[0] == "last") && gap[1] == "saved" {
		r.latest = true
		gap = gap[2:]
	}
	var names []string
	for _, w := range gap {
		if !gapFillers[w] && !numberish(w) {
			r.otherGap = true
			names = append(names, w)
		}
	}
	if len(after) >= 2 && destPreps[after[0]] && !notDestinations[after[1]] && !numberish(after[1]) {
		r.dest = true
		for _, w := range after[1:] {
			if gapStops[w] || tailStops[w] {
				break
			}
			names = append(names, w)
		}
	}
	r.nameText = strings.Join(names, " ")
	return r
}

// Route decides, without a model, whether a chat message edits one of the
// user's trips, needs the user to say which, or is a search.
//
// With "Fix my day" on, a fix phrase (FixPhrase) is matched first, before
// the edit verbs ("drop one" is a fix) and before a bound turn's shortcut:
// see routeFix. With it off the phrase table is never consulted.
func (s *Service) Route(ctx context.Context, in RouteInput) (Route, error) {
	if r, ok := s.routeFix(ctx, in); ok {
		return r, nil
	}
	if in.TripID != uuid.Nil {
		return Route{Kind: RouteEdit, TripID: in.TripID}, nil
	}
	if s.d.Owned == nil || s.d.SessionTrips == nil {
		return Route{Kind: RouteSearch}, nil
	}
	msg := FoldName(in.Message)
	var owned []trip.TripSummary
	if hasEditVerb(msg) {
		r, ok, err := s.routeOwned(ctx, in, msg, &owned)
		if err != nil {
			return Route{}, err
		}
		if ok {
			return s.noConflict(ctx, in, msg, owned, r)
		}
	}
	if in.SessionFollowUps {
		t, err := s.sessionTrip(ctx, in)
		if err != nil {
			return Route{}, err
		}
		if t != nil {
			return s.noConflict(ctx, in, msg, owned, Route{Kind: RouteEdit, TripID: t.ID, FromSession: true})
		}
	}
	return Route{Kind: RouteSearch}, nil
}

// noConflict is the one rule behind every target: a conflict is a pick,
// never a silent edit. When the message names an owned trip other than the
// resolved target (whole words, drafts included), the user is asked which.
// owned is nil when no edit verb was seen; the list is never read for this.
func (s *Service) noConflict(ctx context.Context, in RouteInput, msg string, owned []trip.TripSummary, r Route) (Route, error) {
	if r.Kind != RouteEdit || len(owned) == 0 {
		return r, nil
	}
	var others []trip.TripSummary
	for _, t := range owned {
		if t.ID != r.TripID && namesTrip(msg, t) {
			others = append(others, t)
		}
	}
	if len(others) == 0 {
		return r, nil
	}
	var target *trip.TripSummary
	for i := range owned {
		if owned[i].ID == r.TripID {
			target = &owned[i]
		}
	}
	if target == nil {
		// The session's own trip, when the list did not hold it.
		t, err := s.sessionTrip(ctx, in)
		if err != nil {
			return Route{}, err
		}
		if t == nil || t.ID != r.TripID {
			return r, nil
		}
		target = &trip.TripSummary{ID: t.ID, Title: t.Title, CityName: t.CityName, Days: len(t.Days), SavedAt: t.SavedAt, UpdatedAt: t.UpdatedAt}
	}
	all := append([]trip.TripSummary{*target}, others...)
	sortNewest(all)
	return pickRoute(all), nil
}

// sessionTrip is the caller's own trip of the session, or nil.
func (s *Service) sessionTrip(ctx context.Context, in RouteInput) (*trip.Trip, error) {
	if in.SessionID == uuid.Nil {
		return nil, nil
	}
	t, err := s.d.SessionTrips.LatestForSession(ctx, in.UserID, in.SessionID)
	switch {
	case err == nil && t != nil && t.UserID == in.UserID:
		return t, nil
	case err != nil && !errors.Is(err, trip.ErrNotFound):
		return nil, fmt.Errorf("session trip: %w", err)
	}
	return nil, nil
}

func hasEditVerb(folded string) bool {
	for _, v := range editVerbs {
		if holdsWords(folded, v) {
			return true
		}
	}
	return false
}

// routeOwned is decision step 2; ok is false when routing should go on to
// the session trip.
func (s *Service) routeOwned(ctx context.Context, in RouteInput, msg string, ownedOut *[]trip.TripSummary) (Route, bool, error) {
	owned, err := s.d.Owned.ListTripSummaries(ctx, in.UserID, ownedScan)
	*ownedOut = owned
	if err != nil {
		return Route{}, false, fmt.Errorf("list trips: %w", err)
	}
	if len(owned) == 0 {
		return Route{}, false, nil
	}
	sortNewest(owned)
	keptTrips := keptOf(owned)

	ref, hasRef := findTripRef(msg)
	if !hasRef {
		// No reference noun: a trip's name counts only against kept trips.
		named := keptOf(matching(owned, msg))
		switch {
		case len(named) == 1:
			return Route{Kind: RouteEdit, TripID: named[0].ID}, true, nil
		case len(named) > 1:
			return pickRoute(named), true, nil
		}
		return Route{}, false, nil
	}

	named := matching(owned, ref.nameText)
	if ref.latest {
		switch {
		case len(named) == 0 && ref.otherGap:
			return Route{Kind: RouteSearch}, true, nil
		case len(named) > 0 && len(keptOf(named)) > 0:
			return Route{Kind: RouteEdit, TripID: keptOf(named)[0].ID}, true, nil
		case len(named) > 0:
			return pickRoute(named), true, nil
		case len(keptTrips) > 0:
			return Route{Kind: RouteEdit, TripID: keptTrips[0].ID}, true, nil
		}
		return pickRoute(owned), true, nil
	}
	switch {
	case len(named) == 1:
		return Route{Kind: RouteEdit, TripID: named[0].ID}, true, nil
	case len(named) > 1:
		return pickRoute(named), true, nil
	case ref.otherGap || ref.dest:
		// They named a trip or place they do not have; a search is the safe answer.
		return Route{Kind: RouteSearch}, true, nil
	}
	// A bare reference. Someone mid-session who says "the trip" means this session's.
	t, err := s.sessionTrip(ctx, in)
	if err != nil {
		return Route{}, false, err
	}
	if t != nil {
		return Route{Kind: RouteEdit, TripID: t.ID}, true, nil
	}
	switch len(keptTrips) {
	case 0:
		return pickRoute(owned), true, nil
	case 1:
		return Route{Kind: RouteEdit, TripID: keptTrips[0].ID}, true, nil
	}
	return pickRoute(keptTrips), true, nil
}

// matching is the trips (in order) whose name text holds.
func matching(ts []trip.TripSummary, text string) []trip.TripSummary {
	var out []trip.TripSummary
	if text == "" {
		return nil
	}
	for _, t := range ts {
		if namesTrip(text, t) {
			out = append(out, t)
		}
	}
	return out
}

// namesTrip reports whether the folded message holds the trip's title or
// city as whole words. A "Lisbon · 3 days" title (what chatTripTitle emits)
// matches "my Lisbon trip" through its first segment. Words that name no
// place (notNames) and fragments under minNameRunes never match.
func namesTrip(msg string, t trip.TripSummary) bool {
	seg, _, _ := strings.Cut(t.Title, " · ")
	for _, name := range []string{t.CityName, t.Title, seg} {
		f := FoldName(name)
		if utf8.RuneCountInString(f) >= minNameRunes && !notNames[f] && holdsWords(msg, f) {
			return true
		}
	}
	return false
}

func keptOf(ts []trip.TripSummary) []trip.TripSummary {
	var out []trip.TripSummary
	for _, t := range ts {
		if t.SavedAt != nil {
			out = append(out, t)
		}
	}
	return out
}

func sortNewest(ts []trip.TripSummary) {
	sort.SliceStable(ts, func(i, j int) bool { return recency(ts[i]).After(recency(ts[j])) })
}

func recency(t trip.TripSummary) time.Time {
	if t.SavedAt != nil {
		return *t.SavedAt
	}
	return t.UpdatedAt
}

func pickRoute(ts []trip.TripSummary) Route {
	if len(ts) > maxPickCandidates {
		ts = ts[:maxPickCandidates]
	}
	return Route{Kind: RoutePick, Candidates: append([]trip.TripSummary(nil), ts...)}
}
