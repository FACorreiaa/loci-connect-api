package gamification

import (
	"context"
	"time"

	achievementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/achievement"
	"github.com/google/uuid"
)

// SeenStop is an open or skipped stop whose place the traveller already
// visited outside its trip.
type SeenStop struct {
	StopID    uuid.UUID
	VisitedAt time.Time // the latest visit to the stop's place outside the trip
}

// TripProgress is what the owner of a trip sees about it beyond its marks.
type TripProgress struct {
	SeenBefore []SeenStop
	Earned     []*achievementv1.AchievementSummary
}

// SeenResult is what marking stops seen did.
type SeenResult struct {
	Marked []uuid.UUID
	// DaysFinished is how many days this call stamped finished.
	DaysFinished int
	// TripFinished reports that this call stamped the trip finished.
	TripFinished bool
	// EveryStop reports that this call made every stop of the finished trip
	// done.
	EveryStop bool
}

// TripProgress is the caller's own trip as its progress shows it: the stops
// whose place they visited before, elsewhere, and what the trip has earned
// them. Anyone else's trip, or a deleted one, is ErrNotFound.
func (s *Service) TripProgress(ctx context.Context, userID uuid.UUID, tripID string) (*TripProgress, error) {
	tid, err := uuid.Parse(tripID)
	if err != nil {
		return nil, ErrNotFound
	}
	if _, err := s.repo.Trip(ctx, userID, tid); err != nil {
		return nil, err
	}
	seen, err := s.repo.SeenBefore(ctx, userID, tid)
	if err != nil {
		return nil, err
	}
	out := &TripProgress{SeenBefore: seen}
	if s.achiever != nil {
		if out.Earned, err = s.achiever.EarnedOnTrip(ctx, userID, tid); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// MarkSeenStops marks done, from the caller's visit history, those of stopIDs
// whose place they visited outside this trip (SeenBefore); any other id is
// ignored. A day or trip this finishes is stamped like any other, but what is
// ticked from history pays nothing and records no visit: no stop award, no
// new city or neighborhood, and a day or trip finished only from history is
// not paid (payFinished). Walking such a stop later pays what was withheld.
func (s *Service) MarkSeenStops(ctx context.Context, userID uuid.UUID, tripID string, stopIDs []string, tz string) (SeenResult, error) {
	tid, err := uuid.Parse(tripID)
	if err != nil {
		return SeenResult{}, ErrNotFound
	}
	ctx = WithTrip(ctx, tid)
	if ValidTimezone(tz) {
		if err := s.repo.SetTimezone(ctx, userID, tz); err != nil {
			return SeenResult{}, err
		}
	}
	trip, err := s.repo.Trip(ctx, userID, tid)
	if err != nil {
		return SeenResult{}, err
	}
	every := trip.EveryStop()

	seen, err := s.repo.SeenBefore(ctx, userID, tid)
	if err != nil {
		return SeenResult{}, err
	}
	asked := make(map[uuid.UUID]bool, len(stopIDs))
	for _, id := range stopIDs {
		if u, err := uuid.Parse(id); err == nil {
			asked[u] = true
		}
	}
	// In trip order, each once: the statement cannot touch a row twice.
	var keep []uuid.UUID
	for _, st := range seen {
		if asked[st.StopID] {
			keep = append(keep, st.StopID)
		}
	}
	if len(keep) == 0 {
		return SeenResult{}, nil
	}

	marked, err := s.repo.MarkSeen(ctx, tid, keep)
	if err != nil {
		return SeenResult{}, err
	}
	did := make(map[uuid.UUID]bool, len(marked))
	for _, id := range marked {
		did[id] = true
	}
	var out SeenResult
	for _, id := range keep {
		if did[id] {
			out.Marked = append(out.Marked, id)
		}
	}
	for d := range trip.Days {
		for i := range trip.Days[d].Stops {
			if st := &trip.Days[d].Stops[i]; did[st.ID] {
				st.Status, st.Via = StopDone, ViaHistory
			}
		}
	}

	days, tripNow, err := s.stampFinished(ctx, trip, -1)
	if err != nil {
		return SeenResult{}, err
	}
	out.DaysFinished = len(days)
	out.TripFinished = tripNow
	out.EveryStop = !every && trip.EveryStop()
	var paid int
	if s.enabled {
		res, err := s.payFinished(ctx, userID, trip, days)
		if err != nil {
			return SeenResult{}, err
		}
		paid = res.Points
	}
	// An award that paid has judged achievements already; a tick that paid
	// nothing may still change what they count.
	if len(out.Marked) > 0 && paid == 0 {
		s.evaluate(ctx, userID)
	}
	return out, nil
}
