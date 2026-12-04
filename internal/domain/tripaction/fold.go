package tripaction

import (
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// FoldName is the one way two place names are compared: lower-cased,
// accents and apostrophes removed, other punctuation turned to spaces, a
// leading "the " dropped, inner spaces collapsed. "The Belém Tower" and
// "belem  tower" fold alike; "Belém" and "Belém Tower" do not.
func FoldName(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	folded, _, err := transform.String(t, s)
	if err != nil {
		// Only malformed input fails; the unfolded name is a stricter key.
		folded = s
	}
	// An apostrophe is dropped ("Hell's" is "Hells"), so it never leaves a
	// stray word behind ("Joe" is not in "Joe's Bar"). Other punctuation and
	// symbols separate words: "Time Out Market, Lisboa" holds "time out market".
	folded = strings.Map(func(r rune) rune {
		switch {
		case r == '\'' || r == '\u2019' || r == '\u02bc':
			return -1
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
			return ' '
		}
		return r
	}, folded)
	words := strings.Fields(strings.ToLower(folded))
	if len(words) > 1 && words[0] == "the" {
		words = words[1:]
	}
	return strings.Join(words, " ")
}

// pickNamed is pickSpot for a named place: exact, then contains, never
// "first". A wrong place written silently is worse than none, so a result
// only counts when its folded name is the query's, or holds the query as
// whole words ("Time Out Market" in "Time Out Market Lisboa", never "Belem"
// in "Belemville"). -1 when no result is the place.
func pickNamed(query string, names []string) int {
	want := FoldName(query)
	if want == "" || want == "the" {
		return -1
	}
	contains := -1
	for i, name := range names {
		got := FoldName(name)
		if got == want {
			return i
		}
		if contains < 0 && holdsWords(got, want) {
			contains = i
		}
	}
	return contains
}

// pickExact is pickNamed without the contains arm: only a result whose
// folded name is the query's counts. -1 when none is.
func pickExact(query string, names []string) int {
	want := FoldName(query)
	if want == "" || want == "the" {
		return -1
	}
	for i, name := range names {
		if FoldName(name) == want {
			return i
		}
	}
	return -1
}

// holdsWords reports whether the folded name got holds the folded name want
// as whole words.
func holdsWords(got, want string) bool {
	return want != "" && strings.Contains(" "+got+" ", " "+want+" ")
}

// holdsEveryWord reports whether the folded name got holds each word of the
// folded ask want as a whole word, articles aside: "a rooftop bar" is in
// "park rooftop bar", "colosseum" is not in "museu nacional do azulejo". An
// ask of articles only holds nothing.
func holdsEveryWord(got, want string) bool {
	n := 0
	for _, w := range strings.Fields(want) {
		if articles[w] {
			continue
		}
		if !holdsWords(got, w) {
			return false
		}
		n++
	}
	return n > 0
}

// articles are the words holdsEveryWord does not ask a name to hold.
var articles = map[string]bool{"a": true, "an": true, "the": true}
