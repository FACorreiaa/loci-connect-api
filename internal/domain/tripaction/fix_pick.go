package tripaction

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/ai"
	"github.com/FACorreiaa/loci-connect-api/pkg/placematch"
)

const (
	// rainQuery is what a rain swap looks for; the semantic lane returns its
	// nearest places whatever they are, so the indoor filter does the work.
	rainQuery = "museum gallery indoor"
	// pickShown is how many candidates the model is shown.
	pickShown = 8
	// pickDescRunes bounds a candidate's description line in the prompt.
	pickDescRunes = 120
)

// pickTimeout bounds the model's choice; past it the nearest candidate
// stands. A var so a test can shorten it.
var pickTimeout = 4 * time.Second

// pickReplacement finds a stored place to stand in for old on its day.
// ok is false when there is none. unverified: the place's hours for the
// slot are not known to be open.
//
// It looks only among stored places, so a fix costs no generation, and it
// reads positions only to order candidates: no coordinate or distance reaches
// the model, a log or a span.
func (s *Service) pickReplacement(ctx context.Context, t *trip.Trip, city string, old trip.FixStop, day int, need trip.ReplaceNeed, hours trip.HoursFunc) (stop *trip.TripStop, unverified, ok bool) {
	if s.d.Finder == nil || t == nil {
		return nil, false, false
	}
	query := need.Category
	if need.Indoor {
		query = rainQuery
	}
	if strings.TrimSpace(query) == "" {
		return nil, false, false
	}
	found, err := s.d.Finder.FindPOIsInCity(ctx, query, city)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "fix day: replacement search failed", slog.Any("error", err))
		return nil, false, false
	}
	cands := s.pickCandidates(t, old, day, need, hours, found)
	if len(cands) == 0 {
		return nil, false, false
	}
	chosen := cands[0] // nearest, the answer whenever the model has none
	if s.d.Fix.LLMPick && s.d.LLM != nil && len(cands) > 1 {
		if c, picked := s.askPick(ctx, cands, need); picked {
			chosen = c
		}
	}

	stop = placeStop(chosen)
	// replaceStop keeps only the order index, so the slot is copied here:
	// an untimed stop stays untimed.
	stop.StartMinute, stop.DurationMinutes = copyInt32(old.Start), copyInt32(old.Duration)
	var c placecheck.Check // nothing known: unverified
	if hours != nil {
		c = hours(day, placecheck.Stop{
			POIID: stop.POIID, Name: stop.Name, Category: chosen.Category,
			StartMinute: old.Start, DurationMinutes: old.Duration,
		})
	}
	return stop, !placecheck.KnownOpen(c, old.Start != nil), true
}

// pickCandidates filters found down to what may stand in for old and keeps
// the nearest pickShown.
func (s *Service) pickCandidates(t *trip.Trip, old trip.FixStop, day int, need trip.ReplaceNeed, hours trip.HoursFunc, found []locitypes.POIDetailedInfo) []locitypes.POIDetailedInfo {
	onTrip, names := map[string]bool{}, map[string]bool{}
	for _, d := range t.Days {
		for _, st := range d.Stops {
			if st.POIID != "" {
				onTrip[st.POIID] = true
			}
			if n := FoldName(st.Name); n != "" {
				names[n] = true
			}
		}
	}
	want := placematch.Tokens(need.Category)

	var keep []locitypes.POIDetailedInfo
	for _, f := range found {
		if f.Latitude == 0 && f.Longitude == 0 {
			continue
		}
		if f.ID != uuid.Nil && onTrip[f.ID.String()] {
			continue
		}
		if names[FoldName(f.Name)] {
			continue
		}
		if need.Indoor {
			if !trip.IsIndoor(f.Category) {
				continue
			}
		} else if !sharesToken(want, f.Category) {
			continue
		}
		if hours != nil {
			c := hours(day, placecheck.Stop{
				POIID: poiIDOf(f), Name: f.Name, Category: f.Category,
				StartMinute: old.Start, DurationMinutes: old.Duration,
			})
			if placecheck.KnownShut(c) {
				continue
			}
		}
		keep = append(keep, f)
	}
	if old.Lat != nil && old.Lon != nil {
		from := routeorder.Position{Lat: *old.Lat, Lon: *old.Lon}
		dist := func(f locitypes.POIDetailedInfo) float64 {
			return routeorder.HaversineM(from, routeorder.Position{Lat: f.Latitude, Lon: f.Longitude})
		}
		sort.SliceStable(keep, func(i, j int) bool { return dist(keep[i]) < dist(keep[j]) })
	}
	if len(keep) > pickShown {
		keep = keep[:pickShown]
	}
	return keep
}

func sharesToken(want map[string]bool, category string) bool {
	for w := range placematch.Tokens(category) {
		if want[w] {
			return true
		}
	}
	return false
}

// askPick lets the model choose among cands by id. picked is false for any
// answer that is not one of them.
func (s *Service) askPick(ctx context.Context, cands []locitypes.POIDetailedInfo, need trip.ReplaceNeed) (locitypes.POIDetailedInfo, bool) {
	ids := make([]string, len(cands))
	var b strings.Builder
	reason := "A stop on today's plan is shut, so a place of the same kind has to stand in for it."
	if need.Indoor {
		reason = "It is going to rain, so an outdoor stop on today's plan has to be swapped for an indoor place."
	}
	b.WriteString(reason)
	b.WriteString(" Choose the one place below that suits a traveller best.\n\n")
	for i, c := range cands {
		ids[i] = pickID(c, i)
		fmt.Fprintf(&b, "%s | %s | %s | %s\n", ids[i], oneLine(c.Name), oneLine(c.Category), truncateRunes(oneLine(firstNonEmpty(c.DescriptionPOI, c.Description)), pickDescRunes))
	}
	b.WriteString("\nAnswer with JSON only, {\"id\": \"<one of the ids above>\"}.")

	// The prompt holds place names, not the traveller's trip; keep it and the
	// reply out of the trace anyway.
	cctx, cancel := context.WithTimeout(ai.WithoutMessageTrace(ctx), pickTimeout)
	defer cancel()
	text, err := s.d.LLM.GenerateText(cctx, b.String())
	if err != nil {
		return locitypes.POIDetailedInfo{}, false
	}
	var out struct {
		ID string `json:"id"`
	}
	if i, j := strings.Index(text, "{"), strings.LastIndex(text, "}"); i >= 0 && j > i {
		text = text[i : j+1]
	}
	if json.Unmarshal([]byte(text), &out) != nil {
		return locitypes.POIDetailedInfo{}, false
	}
	for i, id := range ids {
		if id == strings.TrimSpace(out.ID) {
			return cands[i], true
		}
	}
	return locitypes.POIDetailedInfo{}, false
}

// pickID is the id the model answers with: the place's id, or its position
// in the list for a place without one.
func pickID(c locitypes.POIDetailedInfo, i int) string {
	if c.ID != uuid.Nil {
		return c.ID.String()
	}
	return fmt.Sprintf("n%d", i+1)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "|", "/")), " ")
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func copyInt32(p *int32) *int32 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// poiIDOf is the POIID placeStop gives the place: empty for a nil id.
func poiIDOf(f locitypes.POIDetailedInfo) string {
	if f.ID == uuid.Nil {
		return ""
	}
	return f.ID.String()
}
