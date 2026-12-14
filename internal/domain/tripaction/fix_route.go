package tripaction

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

// fixPhrases is the phrase table a typed or dictated fix is matched on, in
// the order the reasons are tried. The message has its contractions spelt
// out first ("we're" is "we are", "it's" "it is", "I'm" "I am": see
// expandContractions), then each phrase and the message are folded with
// FoldName. "we're late" is "we are late", never "were late" ("sorry we
// were late"). "its pouring", "its closed", "its shut" and "im late" are
// the same words typed with no apostrophe, which nothing else folds to.
var fixPhrases = []struct {
	reason  trip.FixReason
	phrases []string
}{
	{trip.FixRunningLate, []string{"running late", "running behind", "behind schedule", "we are late", "i am late", "im late", "overslept"}},
	// A bare "pouring" is not rain ("pouring wine at the tasting").
	{trip.FixRaining, []string{"raining", "it is pouring", "its pouring", "pouring rain", "pouring down", "rain started", "rained out"}},
	{trip.FixClosed, []string{"is closed", "its closed", "are closed", "is shut", "its shut", "closed today"}},
	{trip.FixCutOne, []string{"cut one", "drop one", "skip one", "one less stop", "too much today", "too many stops"}},
}

// contractions are the raw contractions a fix phrase is matched without,
// with any apostrophe FoldName drops.
var contractions = regexp.MustCompile(`(?i)\b(we|it|i)['\x{2019}\x{02BC}](re|s|m)\b`)

// expandContractions spells out "we're", "it's" and "I'm" (any case, any
// apostrophe FoldName drops) so that their folded forms never meet a
// phrase ("we're" folds to "were"). Other contractions are left as typed.
func expandContractions(message string) string {
	return contractions.ReplaceAllStringFunc(message, func(m string) string {
		parts := contractions.FindStringSubmatch(m)
		subject, rest := parts[1], strings.ToLower(parts[2])
		switch strings.ToLower(subject) + "'" + rest {
		case "we're":
			return subject + " are"
		case "it's":
			return subject + " is"
		case "i'm":
			return subject + " am"
		}
		return m
	})
}

// notNowWords are the folded words that make a message about what is not,
// or no longer, or only maybe the case: a negation, the past, a hope or a
// condition ("it stopped raining", "sorry we were late", "glad it's not
// raining", "hope we don't end up running late", "if it's raining later
// let me know"). Negated contractions fold with no apostrophe ("isn't" is
// "isnt"). A bare "no" is an interjection ("oh no it's closed"), not one
// of them; "no longer" is (notNowPhrases).
var notNowWords = setOf("not", "never", "stopped", "isnt", "wasnt", "arent", "werent", "didnt",
	"dont", "doesnt", "wont", "was", "were", "glad", "if", "unless", "hope", "hopefully")

// notNowPhrases are notNowWords of two words.
var notNowPhrases = []string{"no longer", "fine now", "in case"}

// closedNext are the words that may follow a closed phrase in its clause;
// anything else ("closed to cars", "closed on the 24") is not a fix.
var closedNext = setOf("today", "now", "again", "ugh", "argh", "oh", "no", "damn")

// clauseBreak splits a raw message into clauses: any punctuation but an
// apostrophe ends one.
var clauseBreak = regexp.MustCompile(`[^\p{L}\p{N}\s'\x{2019}\x{02BC}]+`)

var (
	// otherDays are folded words that put a message on a day other than
	// today: named days, weeks and months ("may" only beside a number, and
	// "next" only before a time word: see namesOtherDay).
	otherDays = setOf("tomorrow", "yesterday", "weekend", "weekends", "week", "weeks",
		"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday",
		"mondays", "tuesdays", "wednesdays", "thursdays", "fridays", "saturdays", "sundays",
		"january", "february", "march", "april", "june", "july", "august", "september",
		"october", "november", "december",
		"jan", "feb", "mar", "apr", "jun", "jul", "aug", "sep", "sept", "oct", "nov", "dec")
	// numberWords may follow "day" in place of digits ("day three").
	numberWords = setOf("one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten")
	// dayBefore are words that, just before "day", make it another day ("the last day").
	dayBefore = setOf("last", "final", "first", "second", "third", "fourth", "fifth", "sixth",
		"seventh", "eighth", "ninth", "tenth", "next", "other", "another")
	// dayAfter are words that, just after "day", make it another day ("the day after").
	dayAfter = setOf("after", "before")
	// questionStarts are first words that make a dictated message a question
	// ("is it raining", said without a question mark).
	questionStarts = setOf("is", "will", "does", "are", "can", "could", "should", "do")
	// cutOnes are the cut-one phrases that may take an object, and cutOneEnds
	// the words that may follow them: anything else ("drop one of the
	// museums", "cut one hour from lunch") is an ordinary edit.
	cutOnes    = []string{"cut one", "drop one", "skip one"}
	cutOneEnds = setOf("today", "stop", "please", "thing")
	// ordinal is a numbered day of the month: "24th", "3rd", "1st", "2nd".
	ordinal = regexp.MustCompile(`^[0-9]+(st|nd|rd|th)$`)
)

// FixPhrase is the fix a message asks for, by a fixed phrase table. A
// question, a message about another day, one about what is not or no
// longer so, and a message that also asks for an ordinary edit never match
// (the guards below).
//
// Guards: no match when the raw message holds "?"; when the folded message
// names another day ("tomorrow", "yesterday", a weekday, or "day" followed
// by a number); when it holds a negation, past, hope or condition word
// (notNowWords, notNowPhrases); when, with every phrase of the matched
// reason taken out, what is left holds an edit verb; and, for closed, when
// closedGuard refuses. "too much today,
// drop one" is a fix; "the castle is closed, swap it for a museum" is an
// ordinary edit.
func FixPhrase(message string) (trip.FixReason, bool) {
	msg, ok := aboutToday(message)
	if !ok || cutOneHasObject(msg) {
		// A cut-one with an object is an ordinary edit, whatever else the
		// message says ("it's raining, skip one museum").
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
		if row.reason == trip.FixClosed && closedRefused(message) {
			return 0, false
		}
		return row.reason, true
	}
	return 0, false
}

// aboutToday is the folded message, its contractions spelt out first, and
// false when it is a question (a "?", or a dictated one that starts "is",
// "will", ...), about another day, or about what is not or no longer so:
// FixPhrase's first three guards.
func aboutToday(message string) (string, bool) {
	if strings.Contains(message, "?") {
		return "", false
	}
	msg := FoldName(expandContractions(message))
	if msg == "" || namesOtherDay(msg) || notNow(msg) {
		return "", false
	}
	if first, _, _ := strings.Cut(msg, " "); questionStarts[first] {
		return "", false
	}
	return msg, true
}

// notNow reports whether the folded message holds a negation or a past
// word (notNowWords, notNowPhrases) as a whole word.
func notNow(folded string) bool {
	for _, w := range strings.Fields(folded) {
		if notNowWords[w] {
			return true
		}
	}
	for _, p := range notNowPhrases {
		if holdsWords(folded, p) {
			return true
		}
	}
	return false
}

// closedRefused is the closed reason's own guard, on the raw message: it
// refuses a message that holds a digit (a date or a time: "closed on the
// 24", "closed 12/24"), and one where a closed phrase is followed, in its
// clause, by anything but closedNext ("closed to cars"). A clause ends at
// any punctuation but an apostrophe, so "it's closed, ugh" and "closed.
// damn" stand. false when the message holds no closed phrase.
func closedRefused(message string) bool {
	expanded := expandContractions(message)
	if !holdsClosed(FoldName(expanded)) {
		return false
	}
	if strings.ContainsFunc(expanded, unicode.IsDigit) {
		return true
	}
	for _, clause := range clauseBreak.Split(expanded, -1) {
		words := strings.Fields(FoldName(clause))
		for _, p := range closedPhrases() {
			pw := strings.Fields(FoldName(p))
			for i := 0; i+len(pw) <= len(words); i++ {
				if !slices.Equal(words[i:i+len(pw)], pw) {
					continue
				}
				if next := i + len(pw); next < len(words) && !closedNext[words[next]] {
					return true
				}
			}
		}
	}
	return false
}

// holdsClosed reports whether the folded message holds a closed phrase.
func holdsClosed(folded string) bool {
	for _, p := range closedPhrases() {
		if holdsWords(folded, FoldName(p)) {
			return true
		}
	}
	return false
}

// closedPhrases is the closed reason's row of fixPhrases.
func closedPhrases() []string {
	for _, row := range fixPhrases {
		if row.reason == trip.FixClosed {
			return row.phrases
		}
	}
	return nil
}

// cutOneHasObject reports whether a cut-one phrase in the folded message is
// followed by anything but the end, "today", "stop", "please" or "thing".
func cutOneHasObject(folded string) bool {
	words := strings.Fields(folded)
	for i := 0; i+1 < len(words); i++ {
		for _, p := range cutOnes {
			verb, _, _ := strings.Cut(p, " ")
			if words[i] == verb && words[i+1] == "one" && i+2 < len(words) && !cutOneEnds[words[i+2]] {
				return true
			}
		}
	}
	return false
}

// mayFix reports whether a bound edit-mode turn may be offered the
// extractor's fix_day kind: FixPhrase's guards, applied to any wording. Not
// a question, not about another day, and no edit verb left once every fix
// phrase is taken out ("too much today, drop one" may fix; "swap the castle
// for a museum" may not, so its swap is never lost to a fix).
func mayFix(message string) bool {
	msg, ok := aboutToday(message)
	if !ok || cutOneHasObject(msg) || closedRefused(message) {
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
	beside := func(i int) bool {
		return (i > 0 && numberish(words[i-1])) || (i+1 < len(words) && numberish(words[i+1]))
	}
	for i, w := range words {
		switch {
		case otherDays[w], ordinal.MatchString(w):
			return true
		case w == "may" && beside(i):
			return true
		case w == "next" && i+1 < len(words) && timeWord(words[i+1]):
			// "next week", "next monday"; not "the next stop".
			return true
		case w != "day":
			continue
		}
		if i > 0 && dayBefore[words[i-1]] {
			return true
		}
		if i+1 < len(words) && (numberish(words[i+1]) || numberWords[words[i+1]] || dayAfter[words[i+1]]) {
			return true
		}
	}
	return false
}

// timeWord reports whether a folded word names a time "next" can put on
// another day: a week, a weekday, a day, a month or a date.
func timeWord(w string) bool {
	return otherDays[w] || w == "day" || w == "days" || w == "may" || numberish(w) || ordinal.MatchString(w)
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

// fixReasonName is r's word in fixReasons; empty for none.
func fixReasonName(r trip.FixReason) string {
	for name, v := range fixReasons {
		if v == r {
			return name
		}
	}
	return ""
}

// routeFix is Route's first step, with the flag on: a fix phrase on the
// caller's own trip with a day today in its city's stored zone, else in
// the request's zone (in.Timezone). ok is false when routing should go on
// as if no phrase had matched.
func (s *Service) routeFix(ctx context.Context, in RouteInput) (Route, bool) {
	if !s.d.Fix.Enabled || s.d.FixStore == nil {
		return Route{}, false
	}
	reason, ok := FixPhrase(in.Message)
	if !ok {
		return Route{}, false
	}
	trips, err := s.tripsToday(ctx, in.UserID, in.Timezone)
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
	if len(trips) == 0 {
		return Route{}, false
	}
	if other, err := s.namesAnotherTrip(ctx, in, trips); err != nil || other {
		if err != nil {
			s.d.Logger.WarnContext(ctx, "fix routing: trips unknown; routing as usual", slog.Any("error", err))
		}
		// "drop one from my Rome trip" is never a fix of Lisbon's today.
		return Route{}, false
	}
	switch len(trips) {
	case 1:
		return Route{Kind: RouteFix, TripID: trips[0].ID, Reason: reason}, true
	}
	sortNewest(trips)
	// The re-send with the chosen trip_id is the fix.
	return pickRoute(trips), true
}

// namesAnotherTrip reports whether the message names (title or city, as
// namesTrip) one of the caller's trips that has no day today. Without the
// trip list it cannot tell, so it answers true: no fix on a guess.
func (s *Service) namesAnotherTrip(ctx context.Context, in RouteInput, today []trip.TripSummary) (bool, error) {
	if s.d.Owned == nil {
		return true, nil
	}
	owned, err := s.d.Owned.ListTripSummaries(ctx, in.UserID, ownedScan)
	if err != nil {
		return false, err
	}
	isToday := map[uuid.UUID]bool{}
	for _, t := range today {
		isToday[t.ID] = true
	}
	msg := FoldName(in.Message)
	for _, t := range owned {
		if !isToday[t.ID] && namesTrip(msg, t) {
			return true, nil
		}
	}
	return false, nil
}

// tripsToday is the caller's own trips with a day dated today, once each.
// A day is judged in its city's stored zone, else in zone, the request's
// (fixZone). With neither it is never today here (R-F2): the router does
// not ask for a forecast, and it does not guess from the home zone or UTC,
// so such a message is not routed as a fix. zone is never stored.
func (s *Service) tripsToday(ctx context.Context, userID uuid.UUID, zone string) ([]trip.TripSummary, error) {
	now := s.d.Now()
	utc := todayIn(now, time.UTC)
	days, err := s.d.FixStore.DaysBetween(ctx, userID, utc.AddDate(0, 0, -1), utc.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	seen := map[uuid.UUID]bool{}
	var out []trip.TripSummary
	for _, d := range days {
		if seen[d.Trip.ID] {
			continue
		}
		if loc, ok := fixZone(d.CityZone, zone); ok && d.Date.Equal(todayIn(now, loc)) {
			seen[d.Trip.ID] = true
			out = append(out, d.Trip)
		}
	}
	return out, nil
}
