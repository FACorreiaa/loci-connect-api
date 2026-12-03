package tripaction

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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
)

type RouteInput struct {
	UserID, TripID, SessionID uuid.UUID
	Message                   string
	SessionFollowUps          bool
}

type Route struct {
	Kind        RouteKind
	TripID      uuid.UUID          // RouteEdit
	Candidates  []trip.TripSummary // RoutePick, at most maxPickCandidates
	FromSession bool               // the target is the session's own trip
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
	// FoldName has dropped apostrophes and punctuation. A bare reference has
	// nothing between my|the and the noun but a filler.
	bareTripRef = regexp.MustCompile(`\b(?:my|the)(?: (?:current|upcoming|next|new|this|whole|saved))* (?:itinerary|trip|plan)\b`)
	// A reference that says something more: "my Rome trip".
	gapTripRef = regexp.MustCompile(`\b(?:my|the)(?: [a-z0-9]+){1,3} (?:itinerary|trip|plan)\b`)
	// A noun followed by "to|in|for ..." names a destination: "the trip to Rome".
	destTripRef = regexp.MustCompile(`\b(?:itinerary|trip|plan) (?:to|in|for) [a-z0-9]`)
	// "latest saved" counts only as a name for a trip.
	latestSavedRef = regexp.MustCompile(`\b(?:latest|last) saved(?: [a-z0-9]+){0,3} (?:itinerary|trip|plan)\b`)

	refWords = []string{"trip", "itinerary", "plan"}
	// notNames are folded words a title or city never matches on: the
	// reference nouns, and what a default title like "One-day Sintra" starts with.
	notNames = map[string]bool{
		"trip": true, "itinerary": true, "plan": true, "my": true, "the": true, "a": true,
		"day": true, "days": true, "one": true, "new": true, "next": true, "this": true,
	}
)

// Route decides, without a model, whether a chat message edits one of the
// user's trips, needs the user to say which, or is a search.
func (s *Service) Route(ctx context.Context, in RouteInput) (Route, error) {
	if in.TripID != uuid.Nil {
		return Route{Kind: RouteEdit, TripID: in.TripID}, nil
	}
	if s.d.Owned == nil || s.d.SessionTrips == nil {
		return Route{Kind: RouteSearch}, nil
	}
	msg := FoldName(in.Message)
	if hasEditVerb(msg) {
		if r, ok, err := s.routeOwned(ctx, in, msg); err != nil || ok {
			return r, err
		}
	}
	if in.SessionFollowUps {
		t, err := s.sessionTrip(ctx, in)
		if err != nil {
			return Route{}, err
		}
		if t != nil {
			return Route{Kind: RouteEdit, TripID: t.ID, FromSession: true}, nil
		}
	}
	return Route{Kind: RouteSearch}, nil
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
func (s *Service) routeOwned(ctx context.Context, in RouteInput, msg string) (Route, bool, error) {
	owned, err := s.d.Owned.ListTripSummaries(ctx, in.UserID, ownedScan)
	if err != nil {
		return Route{}, false, fmt.Errorf("list trips: %w", err)
	}
	if len(owned) == 0 {
		return Route{}, false, nil
	}
	sortNewest(owned)
	keptTrips := keptOf(owned)

	// A name with no reference word ("add a nice rooftop bar") only counts
	// against kept trips, never drafts.
	hasRef := false
	for _, w := range refWords {
		hasRef = hasRef || holdsWords(msg, w)
	}
	var named []trip.TripSummary
	for _, t := range owned {
		if (hasRef || t.SavedAt != nil) && namesTrip(msg, t) {
			named = append(named, t)
		}
	}

	if latestSavedRef.MatchString(msg) {
		switch {
		case len(named) > 0 && len(keptOf(named)) > 0:
			return Route{Kind: RouteEdit, TripID: keptOf(named)[0].ID}, true, nil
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
	}
	if destTripRef.MatchString(msg) {
		// A destination no owned trip is named for: a search.
		return Route{Kind: RouteSearch}, true, nil
	}
	if bareTripRef.MatchString(msg) {
		// Someone mid-session who says "the trip" means this session's.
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
	if gapTripRef.MatchString(msg) {
		// They named a trip they do not have; a search is the safe answer.
		return Route{Kind: RouteSearch}, true, nil
	}
	return Route{}, false, nil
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
