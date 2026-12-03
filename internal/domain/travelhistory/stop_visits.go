package travelhistory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
)

// StopVisit is the visit that checking a trip stop off records.
type StopVisit struct {
	// StopID is the trip stop that was checked off. The visit is filed under
	// it, so that reopening the stop removes this visit and no other.
	StopID uuid.UUID
	// Visit is the visit itself. It needs a place (POIID), a trip (TripID)
	// and a time (VisitedAt).
	Visit VisitInput
	// DayStart and DayEnd bound the traveller's local day around the visit,
	// start included and end excluded. A visit they already have to the same
	// place on the same trip within it is the same visit.
	DayStart, DayEnd time.Time
}

// StopVisitResult is what recording a stop's visit did.
type StopVisitResult struct {
	// Held reports whether history holds the visit, whether this call wrote
	// it or it was there already.
	Held bool
	// VisitID is set only when this call inserted the visit.
	VisitID *uuid.UUID
}

func (v StopVisit) validate() error {
	if v.StopID == uuid.Nil || v.Visit.POIID == "" || v.Visit.TripID == nil {
		return ErrInvalidInput
	}
	if v.DayStart.IsZero() || !v.DayEnd.After(v.DayStart) {
		return ErrInvalidInput
	}
	return v.Visit.Validate()
}

// RecordStopVisit records the visit a checked-off stop stands for, once.
//
// It writes nothing when history already holds it: a visit filed under this
// stop (the stop was checked off before), or a visit to the same place on the
// same trip on the same local day (an app that predates this, which sends
// RecordVisit itself). Either way Held is true.
//
// The city roll-up follows RecordVisit: a visit that is inserted counts once
// towards its city. Unlike RecordVisit, nothing is counted when no visit is
// inserted, so checking a stop off twice cannot inflate the city.
func (r *repository) RecordStopVisit(ctx context.Context, userID uuid.UUID, v StopVisit) (StopVisitResult, error) {
	v.Visit.Normalise(r.now())
	if err := v.validate(); err != nil {
		return StopVisitResult{}, err
	}
	in := v.Visit

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return StopVisitResult{}, fmt.Errorf("begin record stop visit: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var held bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM user_visited_pois
			WHERE user_id = $1
			  AND (trip_stop_id = $2
			    OR (poi_id = $3 AND trip_id = $4 AND visited_at >= $5 AND visited_at < $6)))`,
		userID, v.StopID, in.POIID, in.TripID, v.DayStart, v.DayEnd).Scan(&held); err != nil {
		return StopVisitResult{}, fmt.Errorf("check stop visit: %w", err)
	}
	if held {
		return StopVisitResult{Held: true}, nil
	}

	if _, err := upsertVisitedCity(ctx, tx, userID, in); err != nil {
		return StopVisitResult{}, err
	}
	visitID, err := insertVisitedPOI(ctx, tx, userID, in, &v.StopID)
	if err != nil {
		return StopVisitResult{}, err
	}
	if visitID == nil {
		// Another call recorded it between the check and the insert. The
		// visit is held, and rolling back leaves its city counted once.
		return StopVisitResult{Held: true}, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return StopVisitResult{}, fmt.Errorf("commit record stop visit: %w", err)
	}
	return StopVisitResult{Held: true, VisitID: visitID}, nil
}

// stopVisitHeld reports whether a stop's check-off already recorded the visit
// in: a visit filed under a stop, to the same place on the same trip, on the
// same day in the traveller's zone (the one the points layer keeps, UTC when
// it is unset or unknown). It is RecordStopVisit's rule seen from the other
// side, for the app that marks the stop first and records the visit second.
//
// That app's mark carries no fix, so the check-off was filed as a plain trip
// visit. When in says the traveller was on the spot, the held visit is
// promoted to say so: the order of the two calls must not decide what
// history remembers.
func stopVisitHeld(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput) (bool, error) {
	const held = `
		FROM user_visited_pois v
		LEFT JOIN user_progress up ON up.user_id = v.user_id
		LEFT JOIN pg_timezone_names tz ON tz.name = up.timezone
		WHERE v.user_id = $1 AND v.poi_id = $2 AND v.trip_id = $3 AND v.trip_stop_id IS NOT NULL
		  AND (v.visited_at AT TIME ZONE COALESCE(tz.name, 'UTC'))::date
		    = ($4::timestamptz AT TIME ZONE COALESCE(tz.name, 'UTC'))::date`
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 `+held+`)`,
		userID, in.POIID, in.TripID, in.VisitedAt).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("check stop visit: %w", err)
	}
	if found && in.Source == SourceVisitEvent {
		if _, err := tx.Exec(ctx, `
			UPDATE user_visited_pois SET source = 'visit_event'
			WHERE source <> 'visit_event' AND id IN (SELECT v.id `+held+`)`,
			userID, in.POIID, in.TripID, in.VisitedAt); err != nil {
			return false, fmt.Errorf("promote stop visit: %w", err)
		}
	}
	return found, nil
}

// DeleteStopVisit removes the visit filed under a trip stop, if there is one.
// Like DeleteVisitedPOI it never touches the city row. A visit to the same
// place that was not filed under the stop is left alone.
func (r *repository) DeleteStopVisit(ctx context.Context, userID, stopID uuid.UUID) (DeletedVisit, error) {
	return r.deleteVisitedPOI(ctx, "trip_stop_id", userID, stopID)
}

// insertVisitedPOI inserts one place visit, filed under stopID when the visit
// came from checking a trip stop off. It returns nil when the visit is there
// already: the same place at the same instant, or a visit already filed under
// the stop.
func insertVisitedPOI(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput, stopID *uuid.UUID) (*uuid.UUID, error) {
	// ON CONFLICT DO NOTHING: replaying the same event (same instant, same
	// POI) must not inflate the count. A genuine second visit has a different
	// timestamp. It names no constraint so that it also covers the one visit
	// a stop may have (uq_user_visited_pois_trip_stop).
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO user_visited_pois (
			user_id, poi_id, poi_name, city_name, latitude, longitude,
			trip_id, source, visited_at, trip_stop_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT DO NOTHING
		RETURNING id`,
		userID, in.POIID, in.POIName, in.CityName,
		in.Latitude, in.Longitude, in.TripID, string(in.Source), in.VisitedAt, stopID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("record visited poi: %w", err)
	}
	return &id, nil
}

// visitKey is the preference_feedback metadata key a visit's signal is filed under.
const visitKey = "visit_id"

// learnFromVisit records a newly inserted place visit as a taste signal. The
// visit id rides in the metadata so deleting the visit can remove the signal.
func learnFromVisit(ctx context.Context, taste preference.Recorder, kicker preference.Kicker, uid uuid.UUID, in VisitInput, visitID *uuid.UUID) {
	if taste == nil || visitID == nil || in.POIID == "" {
		return
	}
	taste.Record(ctx, uid, preference.EventVisited, preference.RecordOpts{
		POIID:  in.POIID,
		TripID: in.TripID,
		Weight: 1,
		Metadata: map[string]any{
			visitKey: visitID.String(),
			"source": string(in.Source),
		},
	})
	if kicker != nil {
		kicker.Kick(uid)
	}
}

// forgetVisit removes the taste signal a deleted visit left.
func forgetVisit(ctx context.Context, taste preference.Recorder, kicker preference.Kicker, uid, visitID uuid.UUID) {
	if taste == nil {
		return
	}
	taste.Forget(ctx, uid, visitKey, visitID.String())
	if kicker != nil {
		kicker.Kick(uid)
	}
}

// StopVisits keeps travel history in step with the stops a traveller checks
// off: a stop marked done is a visit to its place, and a stop reopened takes
// that visit back. It is what the points layer calls from MarkStop, so it
// awards nothing itself: the stop's own award is the only payment.
type StopVisits struct {
	repo   Repository
	log    *slog.Logger
	taste  preference.Recorder
	kicker preference.Kicker
	// timeout bounds each write, which runs detached from the caller's
	// cancellation: the visit is a side effect of marking the stop, and it
	// should neither hold the mark up nor be lost if the client goes away.
	timeout time.Duration
}

// NewStopVisits builds StopVisits on repo.
func NewStopVisits(repo Repository, log *slog.Logger) *StopVisits {
	if log == nil {
		log = slog.Default()
	}
	return &StopVisits{
		repo:    repo,
		log:     log.With(slog.String("component", "travelhistory-stop-visits")),
		timeout: 3 * time.Second,
	}
}

// WithTaste feeds visits to the taste profile, as the handler's RecordVisit
// and DeleteVisitedPOI do.
func (s *StopVisits) WithTaste(r preference.Recorder, k preference.Kicker) *StopVisits {
	s.taste = r
	s.kicker = k
	return s
}

// Record records the visit for a stop marked done and reports whether
// history holds it. A visit that was inserted is a taste signal, as one from
// RecordVisit is.
func (s *StopVisits) Record(ctx context.Context, userID uuid.UUID, v StopVisit) (bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
	defer cancel()
	res, err := s.repo.RecordStopVisit(ctx, userID, v)
	if err != nil {
		return false, err
	}
	learnFromVisit(ctx, s.taste, s.kicker, userID, v.Visit, res.VisitID)
	return res.Held, nil
}

// Remove takes back the visit that marking the stop done recorded, with its
// taste signal. It does nothing when the stop recorded none, which leaves a
// visit the traveller logged another way where it is.
//
// The traveller's ranking of the place stays, even when this was their only
// visit to it: reopening a stop is a correction to the day, not a statement
// that they have no opinion of the place. (DeleteVisitedPOI, where the
// traveller removes a visit from their history on purpose, does drop it.)
func (s *StopVisits) Remove(ctx context.Context, userID, stopID uuid.UUID) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
	defer cancel()
	gone, err := s.repo.DeleteStopVisit(ctx, userID, stopID)
	if err != nil {
		return err
	}
	if gone.Deleted {
		forgetVisit(ctx, s.taste, s.kicker, userID, gone.ID)
	}
	return nil
}
