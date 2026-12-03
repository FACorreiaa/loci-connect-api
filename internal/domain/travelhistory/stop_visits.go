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
// inserted, so checking a stop off twice cannot inflate the city. The visit
// remembers the city row it counted towards, which is what DeleteStopVisit
// lowers again.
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

	city, err := upsertVisitedCity(ctx, tx, userID, in)
	if err != nil {
		return StopVisitResult{}, err
	}
	visitID, err := insertVisitedPOI(ctx, tx, userID, in, &v.StopID, &city.ID)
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
// same day in the traveller's zone (LocalDay of the zone the points layer
// keeps for them). It is RecordStopVisit's rule seen from the other side, for
// the app that marks the stop first and records the visit second.
//
// That app's mark carries no fix, so the check-off was filed as a plain trip
// visit. When in says the traveller was on the spot, the held visit is
// promoted to say so: the order of the two calls must not decide what
// history remembers.
func stopVisitHeld(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput) (bool, error) {
	var zone string
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE((SELECT timezone FROM user_progress WHERE user_id = $1), '')`, userID).Scan(&zone); err != nil {
		return false, fmt.Errorf("read timezone: %w", err)
	}
	start, end := LocalDay(in.VisitedAt, zone)

	const held = `
		FROM user_visited_pois
		WHERE user_id = $1 AND poi_id = $2 AND trip_id = $3 AND trip_stop_id IS NOT NULL
		  AND visited_at >= $4 AND visited_at < $5`
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 `+held+`)`,
		userID, in.POIID, in.TripID, start, end).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("check stop visit: %w", err)
	}
	if found && in.Source == SourceVisitEvent {
		if _, err := tx.Exec(ctx, `
			UPDATE user_visited_pois SET source = 'visit_event'
			WHERE source <> 'visit_event' AND id IN (SELECT id `+held+`)`,
			userID, in.POIID, in.TripID, start, end); err != nil {
			return false, fmt.Errorf("promote stop visit: %w", err)
		}
	}
	return found, nil
}

// LocalDay is the day at falls on in the IANA zone tz, from its first
// instant up to the next day's. An empty or unknown zone is read as UTC.
// Both sides of the one-visit-a-day rule use it: the check-off that looks for
// a visit already recorded, and RecordVisit that looks for the check-off.
func LocalDay(at time.Time, tz string) (start, end time.Time) {
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "" {
		loc = time.UTC
	}
	t := at.In(loc)
	start = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return start, start.AddDate(0, 0, 1)
}

// DeleteStopVisit removes the visit filed under a trip stop, if there is one,
// and puts the city roll-up back. A visit to the same place that was not
// filed under the stop is left alone.
//
// Reopening a stop is an undo, which deleting a visit from history
// (DeleteVisitedPOI) is not: the city row the check-off counted towards is
// lowered by the one it was raised, and removed when that leaves nothing, so
// a mis-tap leaves neither a visit nor a city that never happened. A city
// the traveller reached any other way has a count of its own and stays.
func (r *repository) DeleteStopVisit(ctx context.Context, userID, stopID uuid.UUID) (DeletedVisit, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return DeletedVisit{}, fmt.Errorf("begin delete stop visit: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		out       DeletedVisit
		cityRow   *uuid.UUID
		visitedAt time.Time
	)
	err = tx.QueryRow(ctx, `
		DELETE FROM user_visited_pois WHERE trip_stop_id = $1 AND user_id = $2
		RETURNING id, poi_id, visited_city_id, visited_at`, stopID, userID).
		Scan(&out.ID, &out.POIID, &cityRow, &visitedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeletedVisit{}, nil
	}
	if err != nil {
		return DeletedVisit{}, fmt.Errorf("delete stop visit: %w", err)
	}
	out.Deleted = true
	if err := tx.QueryRow(ctx, `
		SELECT NOT EXISTS (SELECT 1 FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2)`,
		userID, out.POIID).Scan(&out.LastOfPOI); err != nil {
		return DeletedVisit{}, fmt.Errorf("delete stop visit: %w", err)
	}
	if cityRow != nil {
		if err := lowerVisitedCity(ctx, tx, userID, *cityRow, visitedAt); err != nil {
			return DeletedVisit{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return DeletedVisit{}, fmt.Errorf("commit delete stop visit: %w", err)
	}
	return out, nil
}

// lowerVisitedCity takes back the one visit a check-off at visitedAt counted
// towards the city row, after that visit's own row is gone.
//
// The row keeps no list of its visits, so when the visit taken back was its
// first or its last, that end moves to the nearest place visit still recorded
// in the city, and failing that to the other end.
func lowerVisitedCity(ctx context.Context, tx pgx.Tx, userID, cityRow uuid.UUID, visitedAt time.Time) error {
	// A count of one is this check-off's own (the column cannot hold zero),
	// so the row goes; anything more is lowered below.
	tag, err := tx.Exec(ctx,
		`DELETE FROM user_visited_cities WHERE id = $1 AND user_id = $2 AND visit_count <= 1`, cityRow, userID)
	if err != nil {
		return fmt.Errorf("remove visited city: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE user_visited_cities c SET
			visit_count    = c.visit_count - 1,
			first_visit_at = CASE WHEN c.first_visit_at = $3
				THEN COALESCE(left_.first_at, c.last_visit_at) ELSE c.first_visit_at END,
			last_visit_at  = CASE WHEN c.last_visit_at = $3
				THEN COALESCE(left_.last_at, c.first_visit_at) ELSE c.last_visit_at END,
			updated_at     = NOW()
		FROM (
			SELECT MIN(v.visited_at) AS first_at, MAX(v.visited_at) AS last_at
			FROM user_visited_pois v, user_visited_cities c2
			WHERE c2.id = $1 AND v.user_id = $2
			  AND (v.visited_city_id = c2.id OR LOWER(BTRIM(v.city_name)) = LOWER(BTRIM(c2.city_name)))
		) left_
		WHERE c.id = $1 AND c.user_id = $2 AND c.visit_count > 1`, cityRow, userID, visitedAt); err != nil {
		return fmt.Errorf("lower visited city: %w", err)
	}
	return nil
}

// insertVisitedPOI inserts one place visit. A visit that came from checking a
// trip stop off is filed under stopID and remembers cityRow, the city row it
// counted towards; both are nil for any other visit. It returns nil when the visit is there
// already: the same place at the same instant, or a visit already filed under
// the stop.
func insertVisitedPOI(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput, stopID, cityRow *uuid.UUID) (*uuid.UUID, error) {
	// ON CONFLICT DO NOTHING: replaying the same event (same instant, same
	// POI) must not inflate the count. A genuine second visit has a different
	// timestamp. It names no constraint so that it also covers the one visit
	// a stop may have (uq_user_visited_pois_trip_stop).
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO user_visited_pois (
			user_id, poi_id, poi_name, city_name, latitude, longitude,
			trip_id, source, visited_at, trip_stop_id, visited_city_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT DO NOTHING
		RETURNING id`,
		userID, in.POIID, in.POIName, in.CityName,
		in.Latitude, in.Longitude, in.TripID, string(in.Source), in.VisitedAt, stopID, cityRow,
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
// taste signal and what it counted towards its city. It does nothing when the stop recorded none, which leaves a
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
