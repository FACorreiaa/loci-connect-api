package tripaction

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

// fixPhrases is the phrase table a typed or dictated fix is matched on, in
// the order the reasons are tried. Each phrase is folded with FoldName
// before it is matched, so "we're late" is "were late".
var fixPhrases = []struct {
	reason  trip.FixReason
	phrases []string
}{
	{trip.FixRunningLate, []string{"running late", "running behind", "behind schedule", "we are late", "we're late", "i am late", "i'm late", "overslept"}},
	{trip.FixRaining, []string{"raining", "pouring", "rain started", "rained out"}},
	{trip.FixClosed, []string{"is closed", "it's closed", "was closed", "are closed", "is shut", "it's shut", "closed today"}},
	{trip.FixCutOne, []string{"cut one", "drop one", "skip one", "one less stop", "too much today", "too many stops"}},
}

var (
	// otherDays are folded words that put a message on a day other than today.
	otherDays = setOf("tomorrow", "yesterday",
		"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday",
		"mondays", "tuesdays", "wednesdays", "thursdays", "fridays", "saturdays", "sundays")
	// numberWords may follow "day" in place of digits ("day three").
	numberWords = setOf("one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten")
)

// FixPhrase is the fix a message asks for, by a fixed phrase table. A
// question, a message about another day and a message that also asks for
// an ordinary edit never match (the guards below).
//
// Guards: no match when the raw message holds "?"; when the folded message
// names another day ("tomorrow", "yesterday", a weekday, or "day" followed
// by a number); or when, with every phrase of the matched reason taken out,
// what is left holds an edit verb. "too much today, drop one" is a fix;
// "the castle is closed, swap it for a museum" is an ordinary edit.
func FixPhrase(message string) (trip.FixReason, bool) {
	msg, ok := aboutToday(message)
	if !ok {
		return 0, false
	}
	for _, row := range fixPhrases {
		rest, hit := msg, false
		for _, p := range row.phrases {
			f := FoldName(p)
			if holdsWords(rest, f) {
				hit = true
				rest = dropWords(rest, f)
			}
		}
		if !hit {
			continue
		}
		if hasEditVerb(rest) {
			return 0, false
		}
		return row.reason, true
	}
	return 0, false
}

// aboutToday is the folded message, and false when it is a question or
// about another day: FixPhrase's first two guards.
func aboutToday(message string) (string, bool) {
	if strings.Contains(message, "?") {
		return "", false
	}
	msg := FoldName(message)
	if msg == "" || namesOtherDay(msg) {
		return "", false
	}
	return msg, true
}

// mayFix reports whether a bound edit-mode turn may be offered the
// extractor's fix_day kind: FixPhrase's guards, applied to any wording. Not
// a question, not about another day, and no edit verb left once every fix
// phrase is taken out ("too much today, drop one" may fix; "swap the castle
// for a museum" may not, so its swap is never lost to a fix).
func mayFix(message string) bool {
	msg, ok := aboutToday(message)
	if !ok {
		return false
	}
	for _, row := range fixPhrases {
		for _, p := range row.phrases {
			msg = dropWords(msg, FoldName(p))
		}
	}
	return !hasEditVerb(msg)
}

// namesOtherDay reports whether the folded message is about a day other
// than today.
func namesOtherDay(folded string) bool {
	words := strings.Fields(folded)
	for i, w := range words {
		if otherDays[w] {
			return true
		}
		if w == "day" && i+1 < len(words) && (numberish(words[i+1]) || numberWords[words[i+1]]) {
			return true
		}
	}
	return false
}

// dropWords is folded with every whole-word occurrence of phrase taken out.
func dropWords(folded, phrase string) string {
	s := " " + folded + " "
	for {
		next := strings.ReplaceAll(s, " "+phrase+" ", " ")
		if next == s {
			return strings.Join(strings.Fields(s), " ")
		}
		s = next
	}
}

// fixReasons are the extractor's fix_day reasons.
var fixReasons = map[string]trip.FixReason{
	"running_late": trip.FixRunningLate,
	"raining":      trip.FixRaining,
	"closed":       trip.FixClosed,
	"cut_one":      trip.FixCutOne,
}

// routeFix is Route's first step, with the flag on: a fix phrase on the
// caller's own trip with a day today in its city. ok is false when routing
// should go on as if no phrase had matched.
func (s *Service) routeFix(ctx context.Context, in RouteInput) (Route, bool) {
	if !s.d.Fix.Enabled || s.d.FixStore == nil {
		return Route{}, false
	}
	reason, ok := FixPhrase(in.Message)
	if !ok {
		return Route{}, false
	}
	trips, err := s.tripsToday(ctx, in.UserID)
	if err != nil {
		// Never a silent change on a guess: route as if no phrase matched.
		s.d.Logger.WarnContext(ctx, "fix routing: days today unknown; routing as usual", slog.Any("error", err))
		return Route{}, false
	}
	if in.TripID != uuid.Nil {
		for _, t := range trips {
			if t.ID == in.TripID {
				return Route{Kind: RouteFix, TripID: t.ID, Reason: reason}, true
			}
		}
		// Not one of the caller's trips with a day today (or a co-planner's):
		// an ordinary edit, whose extractor still offers fix_day.
		return Route{Kind: RouteEdit, TripID: in.TripID}, true
	}
	switch len(trips) {
	case 0:
		return Route{}, false
	case 1:
		return Route{Kind: RouteFix, TripID: trips[0].ID, Reason: reason}, true
	}
	sortNewest(trips)
	// The re-send with the chosen trip_id is the fix.
	return pickRoute(trips), true
}

// tripsToday is the caller's own trips with a day dated today in that
// day's city (else in the caller's zone, else UTC), once each.
func (s *Service) tripsToday(ctx context.Context, userID uuid.UUID) ([]trip.TripSummary, error) {
	now := s.d.Now()
	utc := todayIn(now, time.UTC)
	days, err := s.d.FixStore.DaysBetween(ctx, userID, utc.AddDate(0, 0, -1), utc.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	if len(days) == 0 {
		return nil, nil
	}
	user, err := s.d.FixStore.UserZone(ctx, userID)
	if err != nil {
		return nil, err
	}
	seen := map[uuid.UUID]bool{}
	var out []trip.TripSummary
	for _, d := range days {
		if seen[d.Trip.ID] {
			continue
		}
		if d.Date.Equal(todayIn(now, fixZone(d.CityZone, "", user))) {
			seen[d.Trip.ID] = true
			out = append(out, d.Trip)
		}
	}
	return out, nil
}
