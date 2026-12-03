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
	// "my/the [words] itinerary|trip|plan"; FoldName has dropped apostrophes and punctuation.
	bareTripRef  = regexp.MustCompile(`\b(?:my|the)(?: [a-z0-9]+){0,3} (?:itinerary|trip|plan)\b`)
	latestSavedR = regexp.MustCompile(`\b(?:latest|last) saved\b`)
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
		if r, ok, err := s.routeOwned(ctx, in.UserID, msg); err != nil || ok {
			return r, err
		}
	}
	if in.SessionFollowUps && in.SessionID != uuid.Nil {
		t, err := s.d.SessionTrips.LatestForSession(ctx, in.UserID, in.SessionID)
		switch {
		case err == nil && t != nil && t.UserID == in.UserID:
			return Route{Kind: RouteEdit, TripID: t.ID, FromSession: true}, nil
		case err != nil && !errors.Is(err, trip.ErrNotFound):
			return Route{}, fmt.Errorf("session trip: %w", err)
		}
	}
	return Route{Kind: RouteSearch}, nil
}

func hasEditVerb(folded string) bool {
	for _, v := range editVerbs {
		if holdsWords(folded, v) {
			return true
		}
	}
	return false
}

// routeOwned is decision step 2; ok is false when the message names no trip
// (or the caller owns none) and routing should go on.
func (s *Service) routeOwned(ctx context.Context, userID uuid.UUID, msg string) (Route, bool, error) {
	latest := latestSavedR.MatchString(msg)
	bare := bareTripRef.MatchString(msg)
	owned, err := s.d.Owned.ListTripSummaries(ctx, userID, ownedScan)
	if err != nil {
		return Route{}, false, fmt.Errorf("list trips: %w", err)
	}
	if len(owned) == 0 {
		return Route{}, false, nil
	}
	sortNewest(owned)
	keptTrips := keptOf(owned)

	if latest {
		if len(keptTrips) == 0 {
			return pickRoute(owned), true, nil
		}
		return Route{Kind: RouteEdit, TripID: keptTrips[0].ID}, true, nil
	}
	var named []trip.TripSummary
	for _, t := range owned {
		if namesTrip(msg, t) {
			named = append(named, t)
		}
	}
	switch {
	case len(named) == 1:
		return Route{Kind: RouteEdit, TripID: named[0].ID}, true, nil
	case len(named) > 1:
		return pickRoute(named), true, nil
	}
	if !bare {
		return Route{}, false, nil
	}
	switch len(keptTrips) {
	case 0:
		return pickRoute(owned), true, nil
	case 1:
		return Route{Kind: RouteEdit, TripID: keptTrips[0].ID}, true, nil
	}
	return pickRoute(keptTrips), true, nil
}

// namesTrip reports whether the folded message holds the trip's title or
// city as whole words. A "Lisbon · 3 days" title matches "my Lisbon trip"
// through the title's city part: the title is matched as a whole and, split
// at its separator, by its first segment.
func namesTrip(msg string, t trip.TripSummary) bool {
	for _, name := range []string{t.CityName, t.Title, firstSegment(t.Title)} {
		f := FoldName(name)
		if utf8.RuneCountInString(f) >= minNameRunes && holdsWords(msg, f) {
			return true
		}
	}
	return false
}

func firstSegment(title string) string {
	if i := strings.IndexAny(title, "·|•–—-:,"); i > 0 {
		return title[:i]
	}
	return title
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
