package tripaction

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/ai"
)

type pickLLM struct {
	t        *testing.T
	reply    string
	err      error
	block    bool
	forbid   bool
	prompts  []string
	traceOff bool
}

func (g *pickLLM) GenerateText(ctx context.Context, prompt string) (string, error) {
	if g.forbid {
		g.t.Error("the model was called")
	}
	g.prompts = append(g.prompts, prompt)
	g.traceOff = ai.MessageTraceOff(ctx)
	if g.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return g.reply, g.err
}

func cand(name, category string, lat, lon float64) locitypes.POIDetailedInfo {
	return locitypes.POIDetailedInfo{ID: uuid.New(), Name: name, Category: category, Latitude: lat, Longitude: lon, DescriptionPOI: "About " + name}
}

func f64(v float64) *float64 { return &v }
func i32(v int32) *int32     { return &v }

type pickFx struct {
	svc    *Service
	finder *fakeFinder
	tr     *trip.Trip
	old    trip.FixStop
	llm    *pickLLM
}

func newPickFx(t *testing.T, found []locitypes.POIDetailedInfo, llmPick bool) *pickFx {
	t.Helper()
	llm := &pickLLM{t: t}
	finder := &fakeFinder{found: map[string][]locitypes.POIDetailedInfo{}}
	for _, q := range []string{"museum gallery indoor", "Museum"} {
		finder.found[q] = found
	}
	svc := NewService(Deps{LLM: llm, Finder: finder, Fix: FixConfig{LLMPick: llmPick}})
	oldID := uuid.New()
	tr := &trip.Trip{Days: []trip.TripDay{{Stops: []trip.TripStop{{ID: oldID, Name: "Old Museum", POIID: "old-poi"}}}}}
	old := trip.FixStop{ID: oldID, POIID: "old-poi", Name: "Old Museum", Category: "Museum", Start: i32(600), Duration: i32(90), Lat: f64(38.7139), Lon: f64(-9.1394)}
	return &pickFx{svc: svc, finder: finder, tr: tr, old: old, llm: llm}
}

func (f *pickFx) pick(need trip.ReplaceNeed, hours trip.HoursFunc) (*trip.TripStop, bool, bool) {
	need.StopID = f.old.ID
	return f.svc.pickReplacement(context.Background(), f.tr, "Lisbon", f.old, 0, need, hours)
}

var closedNeed = trip.ReplaceNeed{Category: "Museum"}

func TestPickerTakesTheNearestWhenTheModelStrays(t *testing.T) {
	for name, set := range map[string]func(*pickLLM){
		"unknown id": func(g *pickLLM) { g.reply = `{"id":"not-in-the-list"}` },
		"error":      func(g *pickLLM) { g.err = errors.New("boom") },
		"not json":   func(g *pickLLM) { g.reply = "not json" },
		"timeout":    func(g *pickLLM) { g.block = true },
	} {
		t.Run(name, func(t *testing.T) {
			old := pickTimeout
			pickTimeout = 20 * time.Millisecond
			t.Cleanup(func() { pickTimeout = old })
			far, near := cand("Far Museum", "Museum", 38.80, -9.20), cand("Near Museum", "Museum", 38.7140, -9.1395)
			f := newPickFx(t, []locitypes.POIDetailedInfo{far, near}, true)
			set(f.llm)
			stop, _, ok := f.pick(closedNeed, nil)
			if !ok || stop.Name != "Near Museum" {
				t.Fatalf("got %+v ok=%v, want Near Museum", stop, ok)
			}
			if len(f.llm.prompts) != 1 {
				t.Fatalf("model called %d times", len(f.llm.prompts))
			}
		})
	}
}

func TestPickerUsesTheModelsChoice(t *testing.T) {
	far, near := cand("Far Museum", "Museum", 38.80, -9.20), cand("Near Museum", "Museum", 38.7140, -9.1395)
	f := newPickFx(t, []locitypes.POIDetailedInfo{far, near}, true)
	f.llm.reply = "```json\n" + fmt.Sprintf(`{"id": %q}`, far.ID.String()) + "\n```"
	stop, _, ok := f.pick(closedNeed, nil)
	if !ok || stop.Name != "Far Museum" {
		t.Fatalf("got %+v ok=%v, want Far Museum", stop, ok)
	}
}

func TestPickerNeverCallsTheModelWithTheFlagOff(t *testing.T) {
	f := newPickFx(t, []locitypes.POIDetailedInfo{cand("A Museum", "Museum", 38.71, -9.13)}, false)
	f.llm.forbid = true
	if _, _, ok := f.pick(closedNeed, nil); !ok {
		t.Fatal("no pick")
	}
	// And with no model at all.
	f = newPickFx(t, []locitypes.POIDetailedInfo{cand("A Museum", "Museum", 38.71, -9.13)}, true)
	f.svc.d.LLM = nil
	if _, _, ok := f.pick(closedNeed, nil); !ok {
		t.Fatal("no pick without a model")
	}
}

func TestPickerPromptHoldsNoCoordinates(t *testing.T) {
	long := cand("Museu Dois", "Gallery Museum", 38.7200, -9.1500)
	long.DescriptionPOI = strings.Repeat("é", 130)
	f := newPickFx(t, []locitypes.POIDetailedInfo{
		cand("Museu Um", "Museum", 38.7139, -9.1394),
		long,
	}, true)
	f.llm.reply = `{"id":"x"}`
	f.pick(trip.ReplaceNeed{Indoor: true, Category: "Park"}, nil)
	if len(f.llm.prompts) != 1 {
		t.Fatal("model not called")
	}
	p := f.llm.prompts[0]
	if regexp.MustCompile(`-?\d{1,3}\.\d{3,}`).MatchString(p) || strings.Contains(p, "km") || strings.Contains(p, " m ") {
		t.Fatalf("prompt holds a position or distance:\n%s", p)
	}
	if !strings.Contains(p, "It is going to rain") || !strings.Contains(p, `{"id"`) {
		t.Fatalf("prompt lacks the reason or the ask:\n%s", p)
	}
	if !strings.Contains(p, strings.Repeat("é", 120)) || strings.Contains(p, strings.Repeat("é", 121)) {
		t.Fatalf("description not cut at 120 runes:\n%s", p)
	}
	if !strings.Contains(p, "Museu Um") {
		t.Fatalf("prompt lacks the candidates:\n%s", p)
	}
}

func TestPickerSwitchesTracingOff(t *testing.T) {
	f := newPickFx(t, []locitypes.POIDetailedInfo{cand("A Museum", "Museum", 38.71, -9.13), cand("B Museum", "Museum", 38.75, -9.15)}, true)
	f.llm.reply = "{}"
	f.pick(closedNeed, nil)
	if !f.llm.traceOff {
		t.Fatal("the model's context still traces messages")
	}
}

func TestPickerFilters(t *testing.T) {
	onTrip := cand("On Trip", "Museum", 38.71, -9.13)
	shut := cand("Shut Museum", "Museum", 38.71, -9.13)
	hours := func(_ int, s placecheck.Stop) placecheck.Check {
		if s.Name == "Shut Museum" {
			if s.StartMinute == nil || *s.StartMinute != 600 || s.DurationMinutes == nil || *s.DurationMinutes != 90 {
				t.Errorf("hours asked for the wrong slot: %v %v", s.StartMinute, s.DurationMinutes)
			}
			return placecheck.Check{Status: placecheck.StatusChecked, Hours: placecheck.HoursShutThatDay}
		}
		return placecheck.Check{}
	}

	tests := []struct {
		name  string
		need  trip.ReplaceNeed
		found []locitypes.POIDetailedInfo
		want  []string
		shown int
	}{
		{
			"on the trip by id, by name, at 0,0 and shut", closedNeed,
			[]locitypes.POIDetailedInfo{onTrip, cand("Folded Name", "Museum", 38.71, -9.13), cand("Nowhere", "Museum", 0, 0), shut, cand("Good Museum", "Museum", 38.72, -9.14), cand("Other Museum", "Museum", 38.80, -9.20)},
			[]string{"Good Museum"},
			2,
		},
		{
			"rain drops a park and keeps a museum",
			trip.ReplaceNeed{Indoor: true, Category: "Park"},
			[]locitypes.POIDetailedInfo{cand("Green Park", "Park", 38.71, -9.13), cand("Rain Museum", "Museum", 38.72, -9.14), cand("Rain Gallery", "Gallery", 38.80, -9.20)},
			[]string{"Rain Museum"},
			2,
		},
		{
			"closed never swaps a cafe for a museum", closedNeed,
			[]locitypes.POIDetailedInfo{cand("Nice Cafe", "Cafe", 38.71, -9.13), cand("Real Museum", "Art Museum", 38.72, -9.14), cand("Second Museum", "Museum", 38.80, -9.20)},
			[]string{"Real Museum"},
			2,
		},
		{"only a cafe", closedNeed, []locitypes.POIDetailedInfo{cand("Nice Cafe", "Cafe", 38.71, -9.13)}, nil, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newPickFx(t, tc.found, true)
			f.tr.Days[0].Stops = []trip.TripStop{{ID: f.old.ID, Name: "Old Museum", POIID: "old-poi"}, {Name: "the Folded  Name", POIID: onTrip.ID.String()}}
			f.llm.reply = `{}`
			stop, _, ok := f.pick(tc.need, hours)
			if len(tc.want) == 0 {
				if ok {
					t.Fatalf("picked %+v, want nothing", stop)
				}
				if len(f.llm.prompts) != 0 {
					t.Fatal("model called with no candidate")
				}
				return
			}
			if !ok || stop.Name != tc.want[0] {
				t.Fatalf("got %+v ok=%v, want %v", stop, ok, tc.want)
			}
			if n := shownIn(f.llm.prompts[0]); n != tc.shown {
				t.Fatalf("model shown %d candidates, want %d:\n%s", n, tc.shown, f.llm.prompts[0])
			}
		})
	}

	t.Run("12 valid candidates show the nearest 8", func(t *testing.T) {
		var found []locitypes.POIDetailedInfo
		for i := 0; i < 12; i++ {
			found = append(found, cand(fmt.Sprintf("Museum %02d", i), "Museum", 38.7139+float64(11-i)*0.01, -9.1394))
		}
		f := newPickFx(t, found, true)
		f.llm.reply = `{}`
		stop, _, ok := f.pick(closedNeed, nil)
		if !ok || stop.Name != "Museum 11" {
			t.Fatalf("got %+v, want the nearest, Museum 11", stop)
		}
		if n := shownIn(f.llm.prompts[0]); n != 8 {
			t.Fatalf("model shown %d, want 8", n)
		}
		if strings.Contains(f.llm.prompts[0], "Museum 00") {
			t.Fatal("the farthest was shown")
		}
	})
}

func TestPickerCopiesTheSlot(t *testing.T) {
	c := cand("New Museum", "Museum", 38.72, -9.14)
	f := newPickFx(t, []locitypes.POIDetailedInfo{c}, false)
	stop, _, ok := f.pick(closedNeed, nil)
	if !ok {
		t.Fatal("no pick")
	}
	if stop.StartMinute == nil || *stop.StartMinute != 600 || stop.DurationMinutes == nil || *stop.DurationMinutes != 90 {
		t.Fatalf("slot not copied: %v %v", stop.StartMinute, stop.DurationMinutes)
	}
	if stop.Name != "New Museum" || stop.POIID != c.ID.String() {
		t.Fatalf("got %q %q", stop.Name, stop.POIID)
	}
	// An untimed stop stays untimed.
	f.old.Start, f.old.Duration = nil, nil
	stop, _, _ = f.pick(closedNeed, nil)
	if stop.StartMinute != nil || stop.DurationMinutes != nil {
		t.Fatal("an untimed slot got a time")
	}
}

func TestPickerLabelsUnknownHours(t *testing.T) {
	f := newPickFx(t, []locitypes.POIDetailedInfo{cand("New Museum", "Museum", 38.72, -9.14)}, false)
	if _, unverified, ok := f.pick(closedNeed, nil); !ok || !unverified {
		t.Fatalf("nil hours: ok=%v unverified=%v", ok, unverified)
	}
	open := func(int, placecheck.Stop) placecheck.Check {
		return placecheck.Check{Status: placecheck.StatusChecked, Hours: placecheck.HoursOpen}
	}
	if _, unverified, ok := f.pick(closedNeed, open); !ok || unverified {
		t.Fatalf("open: ok=%v unverified=%v", ok, unverified)
	}
}

func TestPickerWithoutACategoryFindsNothing(t *testing.T) {
	f := newPickFx(t, []locitypes.POIDetailedInfo{cand("A Museum", "Museum", 38.72, -9.14)}, true)
	f.old.Category = ""
	if _, _, ok := f.pick(trip.ReplaceNeed{Indoor: false, Category: ""}, nil); ok {
		t.Fatal("picked with no category")
	}
	if len(f.finder.asked) != 0 {
		t.Fatalf("finder called: %v", f.finder.asked)
	}
}

// shownIn counts the candidate lines (<id> | <name> | ...) of a prompt.
func shownIn(prompt string) int {
	n := 0
	for _, l := range strings.Split(prompt, "\n") {
		if strings.Count(l, " | ") == 3 {
			n++
		}
	}
	return n
}

func TestPickerSkipsTheModelForASingleCandidate(t *testing.T) {
	f := newPickFx(t, []locitypes.POIDetailedInfo{cand("Only Museum", "Museum", 38.72, -9.14)}, true)
	f.llm.forbid = true
	stop, _, ok := f.pick(closedNeed, nil)
	if !ok || stop.Name != "Only Museum" {
		t.Fatalf("got %+v ok=%v", stop, ok)
	}
}
