package gamification

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/travelhistory"
)

// StopVisits keeps the traveller's history in step with the stops they check
// off (travelhistory.StopVisits). Record files the visit for a stop marked
// done and reports whether history holds it; Remove takes back the visit that
// marking the stop recorded, and no other.
type StopVisits interface {
	Record(ctx context.Context, userID uuid.UUID, v travelhistory.StopVisit) (bool, error)
	Remove(ctx context.Context, userID, stopID uuid.UUID) error
}

// WithStopVisits makes a stop marked done a visit to its place. Without it
// MarkStop marks and scores as before and reports no visit.
func (s *Service) WithStopVisits(v StopVisits) *Service {
	s.visits = v
	return s
}

// MaxLateTick is how far back a fix's own time is believed as the time of a
// visit, for a stop ticked after the traveller was there.
const MaxLateTick = 7 * 24 * time.Hour

// logVisit records the visit behind a stop marked done, or takes it back when
// the stop is reopened or skipped, and reports whether the traveller's
// history holds the visit.
//
// It pays nothing: the stop's own award is the only payment for walking it,
// and a visit recorded here must never be scored as one made on the spot as
// well. It also never fails the mark. A stop with no place behind it, or with
// nowhere to put it on the map, records nothing.
func (s *Service) logVisit(ctx context.Context, userID uuid.UUID, trip *TripState, day *DayState, stop *StopState, status StopStatus, place Place, fix *Fix, at time.Time) bool {
	if s.visits == nil {
		return false
	}
	if status != StopDone {
		if err := s.visits.Remove(ctx, userID, stop.ID); err != nil {
			s.log.WarnContext(ctx, "remove stop visit failed",
				slog.String("stop_id", stop.ID.String()), slog.Any("error", err))
		}
		return false
	}
	if stop.POIID == "" {
		return false
	}
	lat, lon, ok := stop.position(place)
	if !ok {
		return false
	}
	cityID, cityName := visitCity(trip, day, place)
	name := stop.Name
	if name == "" {
		name = place.Name
	}
	now := s.now()
	start, end := travelhistory.LocalDay(at, s.timezone(ctx, userID))
	tripID := trip.ID
	held, err := s.visits.Record(ctx, userID, travelhistory.StopVisit{
		StopID: stop.ID,
		Visit: travelhistory.VisitInput{
			CityID:    cityID,
			CityName:  cityName,
			Latitude:  lat,
			Longitude: lon,
			Source:    visitSource(fix, now, lat, lon),
			TripID:    &tripID,
			VisitedAt: at,
			POIID:     stop.POIID,
			POIName:   name,
		},
		DayStart: start,
		DayEnd:   end,
	})
	if err != nil {
		level := slog.LevelWarn
		if errors.Is(err, travelhistory.ErrInvalidInput) {
			// Nothing broke: the visit cannot be placed (no city to file it
			// under, say), so there is nothing to record.
			level = slog.LevelDebug
		}
		s.log.Log(ctx, level, "record stop visit failed",
			slog.String("stop_id", stop.ID.String()), slog.Any("error", err))
		return false
	}
	return held
}

// position is where the stop is: its own pin when it has one, else its
// place's location, the order in which a trip is read.
func (st StopState) position(place Place) (lat, lon float64, ok bool) {
	if st.Lat != nil && st.Lon != nil {
		return *st.Lat, *st.Lon, true
	}
	if place.HasLocation {
		return place.Lat, place.Lon, true
	}
	return 0, 0, false
}

// visitCity is the city a stop's visit is filed under: the trip day's, else
// the trip's, else the place's own.
//
// The name is the one the trip stores, not the city row's, when the trip
// stores one. It is the name an app sends with RecordVisit, and the name the
// recaps read from the trip's days and marks: a visit filed under another
// spelling would show there as a second city.
func visitCity(trip *TripState, day *DayState, place Place) (*uuid.UUID, string) {
	switch {
	case day.TypedCity != "":
		return day.CityID, day.TypedCity
	case day.CityName != "":
		return day.CityID, day.CityName
	case trip.TypedCity != "":
		return trip.CityID, trip.TypedCity
	case trip.CityName != "":
		return trip.CityID, trip.CityName
	}
	return place.CityID, place.CityName
}

// visitTime is when the traveller was at a stop they are marking done: the
// time of the fix the device sent, when that fix places them at the stop and
// is not in the future nor more than MaxLateTick old; else now. A stop is
// often ticked after the fact, at dinner or the next morning, and the phone's
// last fix there says when.
//
// "At the stop" is the test visitSource uses, less the freshness: precise to
// MaxVisitAccuracyM and within MaxVisitDistanceM of lat, lon. A cached
// position from somewhere else says nothing of when they were here.
//
// A fix with no time arrives dated 1970 (an absent timestamp reads as the
// Unix epoch), which the age limit turns away like any other old fix.
func visitTime(fix *Fix, now time.Time, lat, lon float64) time.Time {
	if t, ok := fixTime(fix, now, lat, lon); ok {
		return t
	}
	return now
}

// fixTime is the time of fix when it places the traveller at lat, lon (see
// visitTime), and false when it does not.
func fixTime(fix *Fix, now time.Time, lat, lon float64) (time.Time, bool) {
	if fix == nil || fix.ObservedAt.IsZero() || fix.ObservedAt.After(now) || now.Sub(fix.ObservedAt) > MaxLateTick {
		return time.Time{}, false
	}
	if fix.AccuracyM > MaxVisitAccuracyM || DistanceM(fix.Latitude, fix.Longitude, lat, lon) > MaxVisitDistanceM {
		return time.Time{}, false
	}
	return fix.ObservedAt, true
}

// walkTime is when the traveller walked a stop they are marking done: the
// time of a fix that places them there (fixTime); else the time the device
// says the stop was marked, when that is in the past and no more than
// MaxLateTick old; else now.
func walkTime(fix *Fix, markedAt *time.Time, now time.Time, lat, lon float64, located bool) time.Time {
	at := now
	if markedAt != nil && !markedAt.IsZero() && !markedAt.After(now) && now.Sub(*markedAt) <= MaxLateTick {
		at = *markedAt
	}
	if located {
		if t, ok := fixTime(fix, now, lat, lon); ok {
			at = t
		}
	}
	return at
}

// visitSource is how a stop's visit is known: made on the spot when the
// device said so, by the same test ScoreVisit uses (a fresh, precise fix
// within MaxVisitDistanceM of the place); otherwise taken from the trip.
func visitSource(fix *Fix, now time.Time, lat, lon float64) travelhistory.Source {
	if fix != nil && fix.Fresh(now) && DistanceM(fix.Latitude, fix.Longitude, lat, lon) <= MaxVisitDistanceM {
		return travelhistory.SourceVisitEvent
	}
	return travelhistory.SourceTrip
}
