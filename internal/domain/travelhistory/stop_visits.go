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

// lockTraveller makes tx the only writer of the traveller's visits until it
// ends. RecordVisit, RecordStopVisit and DeleteStopVisit all decide what to
// write from what they have just read (the stop's mark, the visits already
// held, the city row), and two of them at once for one traveller would each
// act on a picture the other is changing.
//
// It is taken first, before any row is locked, and only by those three. So a
// transaction waiting for it holds nothing another needs, and the ones that
// never take it (the backfill, deleting a visit or a city, which are single
// statements or lock rows in their own order) cannot be made to wait on it:
// it adds no cycle. The key is namespaced, so it is not the lock runs take
// on the bare user id.
func lockTraveller(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('travelhistory:' || $1::text, 0))`, userID); err != nil {
		return fmt.Errorf("lock traveller: %w", err)
	}
	return nil
}

// stopIsDone reports whether the stop is marked done as things stand
// (trip_stop_marks, status 2).
func stopIsDone(ctx context.Context, tx pgx.Tx, stopID uuid.UUID) (bool, error) {
	var done bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM trip_stop_marks WHERE stop_id = $1 AND status = 2)`, stopID).Scan(&done); err != nil {
		return false, fmt.Errorf("read stop mark: %w", err)
	}
	return done, nil
}

// RecordStopVisit records the visit a checked-off stop stands for, once.
//
// The mark and the visit are written in two steps, so by the time this runs
// the stop may have been reopened. It reads the mark again under the
// traveller's lock and records nothing for a stop that is no longer done:
// whichever of an overlapping Done and Open finishes last, the visit matches
// the mark.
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

	if err := lockTraveller(ctx, tx, userID); err != nil {
		return StopVisitResult{}, err
	}
	done, err := stopIsDone(ctx, tx, v.StopID)
	if err != nil {
		return StopVisitResult{}, err
	}
	if !done {
		return StopVisitResult{}, nil
	}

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
		// Nothing to count, but the check-off may know which shared city
		// this is when the row the visit was counted on does not.
		if err := learnCityID(ctx, tx, userID, in); err != nil {
			return StopVisitResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return StopVisitResult{}, fmt.Errorf("commit record stop visit: %w", err)
		}
		return StopVisitResult{Held: true}, nil
	}

	city, was, err := countVisitedCity(ctx, tx, userID, in)
	if err != nil {
		return StopVisitResult{}, err
	}
	visitID, err := insertVisitedPOI(ctx, tx, userID, in, &stopLink{StopID: v.StopID, CityRow: city.ID, Was: was})
	if err != nil {
		return StopVisitResult{}, err
	}
	if visitID == nil {
		// It is there already (the same place at the same instant, logged
		// outside a trip). The visit is held, and rolling back leaves its
		// city counted once.
		return StopVisitResult{Held: true}, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return StopVisitResult{}, fmt.Errorf("commit record stop visit: %w", err)
	}
	return StopVisitResult{Held: true, VisitID: visitID}, nil
}

// learnCityID tells the traveller's row for in's city which shared city it
// is, when in knows and the row does not. Nothing is counted. The apps name
// a city by name only, so a row they made learns its id from the first
// check-off there, which is what the "new city" award is keyed by.
func learnCityID(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput) error {
	if in.CityID == nil {
		return nil
	}
	if in.Country == "" {
		country, err := countryFromCities(ctx, tx, in)
		if err != nil {
			return err
		}
		in.Country = country
	}
	id, _, err := findVisitedCity(ctx, tx, userID, in)
	if err != nil || id == nil {
		return err
	}
	// findVisitedCity prefers the row that already holds the id, so a row
	// without one is only returned when no row has it.
	if _, err := tx.Exec(ctx, `
		UPDATE user_visited_cities SET city_id = $3, updated_at = NOW()
		WHERE id = $1 AND user_id = $2 AND city_id IS NULL`, *id, userID, in.CityID); err != nil {
		return fmt.Errorf("learn city id: %w", err)
	}
	return nil
}

// heldStopVisit is what RecordVisit found a check-off had already recorded.
type heldStopVisit struct {
	// CityRow is the visited-city row the visit counted towards.
	CityRow *uuid.UUID
	// Adopted reports that the visit is now the app's own (see stopVisitHeld).
	Adopted bool
}

// doneStopAtPlace is whether visit v's trip has a stop at v's place that is
// done as things stand: the check-off that relies on v, filed under it or not.
const doneStopAtPlace = `EXISTS (
	SELECT 1 FROM trip_stops s
	JOIN trip_days d ON d.id = s.day_id
	JOIN trip_stop_marks m ON m.stop_id = s.id
	WHERE d.trip_id = v.trip_id AND s.poi_id = v.poi_id AND m.status = 2)`

// stopVisitHeld looks for a visit that a stop's check-off already recorded
// for in: one filed under a stop, to the same place on the same trip, on the
// same day in the traveller's zone (LocalDay of the zone the points layer
// keeps for them). It is RecordStopVisit's rule seen from the other side, for
// the app that marks the stop first and records the visit second. It returns
// nil when there is none.
//
// When in says the traveller was on the spot, the visit becomes the app's
// own: it takes in's time and source and is no longer filed under the stop.
// That is what history holds when the two calls come the other way round
// (the app's visit, then a check-off that relies on it), so reopening the
// stop leaves the same thing behind in either order: the visit the app
// recorded stays, and only a visit the check-off alone put there is taken
// back. The city keeps its count, and its dates follow the visit's new time.
//
// It is left filed under the stop in the one case where it cannot move: the
// traveller already has a visit to the place at that very instant.
//
// A visit that is not filed under a stop (taken over by an earlier call, or
// there before the check-off) holds in too while a stop at the place is done:
// the traveller rates the stop, changes the rating, or the phone reports a
// second arrival, and it is still the one visit. That visit is left as it is,
// and CityRow is nil because there is nothing new to say about its city.
func stopVisitHeld(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput) (*heldStopVisit, error) {
	zone, err := userZone(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	start, end := LocalDay(in.VisitedAt, zone)

	var (
		id                uuid.UUID
		tickedAt          time.Time
		firstWas, lastWas *time.Time
		held              heldStopVisit
	)
	err = tx.QueryRow(ctx, `
		SELECT id, visited_at, visited_city_id, visited_city_first_was, visited_city_last_was
		FROM user_visited_pois
		WHERE user_id = $1 AND poi_id = $2 AND trip_id = $3 AND trip_stop_id IS NOT NULL
		  AND visited_at >= $4 AND visited_at < $5
		ORDER BY visited_at, id
		LIMIT 1`, userID, in.POIID, in.TripID, start, end).
		Scan(&id, &tickedAt, &held.CityRow, &firstWas, &lastWas)
	if errors.Is(err, pgx.ErrNoRows) {
		var repeat bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM user_visited_pois v
				WHERE v.user_id = $1 AND v.poi_id = $2 AND v.trip_id = $3
				  AND v.visited_at >= $4 AND v.visited_at < $5
				  AND `+doneStopAtPlace+`)`, userID, in.POIID, in.TripID, start, end).Scan(&repeat); err != nil {
			return nil, fmt.Errorf("check repeated visit: %w", err)
		}
		if repeat {
			return &heldStopVisit{}, nil
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check stop visit: %w", err)
	}
	if in.Source != SourceVisitEvent {
		return &held, nil
	}

	tag, err := tx.Exec(ctx, `
		UPDATE user_visited_pois v SET
			source = 'visit_event', visited_at = $2, trip_stop_id = NULL,
			visited_city_id = NULL, visited_city_first_was = NULL, visited_city_last_was = NULL
		WHERE v.id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM user_visited_pois o
			WHERE o.user_id = v.user_id AND o.poi_id = v.poi_id AND o.visited_at = $2 AND o.id <> v.id)`,
		id, in.VisitedAt)
	if err != nil {
		return nil, fmt.Errorf("adopt stop visit: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return &held, nil
	}
	held.Adopted = true
	if held.CityRow != nil {
		// The row counted a visit at the check-off's time, which is now one
		// at in's. Where the check-off's time was an end of the row's span,
		// that end goes back to what it was before, and then out to in's.
		if _, err := tx.Exec(ctx, `
			UPDATE user_visited_cities SET
				first_visit_at = LEAST(CASE WHEN first_visit_at = $3::timestamptz
					THEN COALESCE($5::timestamptz, $4::timestamptz) ELSE first_visit_at END, $4::timestamptz),
				last_visit_at  = GREATEST(CASE WHEN last_visit_at = $3::timestamptz
					THEN COALESCE($6::timestamptz, $4::timestamptz) ELSE last_visit_at END, $4::timestamptz),
				updated_at     = NOW()
			WHERE id = $1 AND user_id = $2`,
			*held.CityRow, userID, tickedAt, in.VisitedAt, firstWas, lastWas); err != nil {
			return nil, fmt.Errorf("move visited city dates: %w", err)
		}
	}
	return &held, nil
}

// markNewToTraveller sets city.NewToTraveller: whether the visits counted
// towards the row, leaving out the ones check-offs put there, number exactly
// own. own is 1 when the visit being recorded was just counted and 0 when it
// is one a check-off already holds.
func markNewToTraveller(ctx context.Context, tx pgx.Tx, userID uuid.UUID, city *VisitedCity, own int) error {
	var checkOffs int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM user_visited_pois WHERE user_id = $1 AND visited_city_id = $2`,
		userID, city.ID).Scan(&checkOffs); err != nil {
		return fmt.Errorf("count stop visits: %w", err)
	}
	city.NewToTraveller = int(city.VisitCount)-checkOffs == own
	return nil
}

// userZone is the IANA zone the points layer keeps for the traveller, "" when
// it keeps none. It is read as text and resolved here (LocalDay): asking the
// database to resolve it means reading its whole timezone directory.
func userZone(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (string, error) {
	var zone string
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE((SELECT timezone FROM user_progress WHERE user_id = $1), '')`, userID).Scan(&zone); err != nil {
		return "", fmt.Errorf("read timezone: %w", err)
	}
	return zone, nil
}

// checkOffHolds reports whether history holds a visit to the place on the day
// at falls on in zone, on any trip, that a stop's check-off recorded or
// relies on.
func checkOffHolds(ctx context.Context, tx pgx.Tx, userID uuid.UUID, poiID string, at time.Time, zone string) (bool, error) {
	start, end := LocalDay(at, zone)
	var held bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM user_visited_pois v
			WHERE v.user_id = $1 AND v.poi_id = $2
			  AND v.visited_at >= $3 AND v.visited_at < $4
			  AND (v.trip_stop_id IS NOT NULL OR `+doneStopAtPlace+`))`, userID, poiID, start, end).Scan(&held); err != nil {
		return false, fmt.Errorf("check stop visit: %w", err)
	}
	return held, nil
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
//
// Two things keep the visit. The stop is done again as things stand (an Open
// overtaken by a Done: see RecordStopVisit). Or another stop of the trip at
// the same place is done and has been relying on this visit, in which case
// the visit is filed under that stop instead (refileStopVisit).
func (r *repository) DeleteStopVisit(ctx context.Context, userID, stopID uuid.UUID) (DeletedVisit, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return DeletedVisit{}, fmt.Errorf("begin delete stop visit: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockTraveller(ctx, tx, userID); err != nil {
		return DeletedVisit{}, err
	}
	done, err := stopIsDone(ctx, tx, stopID)
	if err != nil {
		return DeletedVisit{}, err
	}
	if done {
		return DeletedVisit{}, nil
	}

	var (
		out       DeletedVisit
		tripID    *uuid.UUID
		cityRow   *uuid.UUID
		visitedAt time.Time
		firstWas  *time.Time
		lastWas   *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT id, poi_id, trip_id, visited_city_id, visited_at, visited_city_first_was, visited_city_last_was
		FROM user_visited_pois WHERE trip_stop_id = $1 AND user_id = $2`, stopID, userID).
		Scan(&out.ID, &out.POIID, &tripID, &cityRow, &visitedAt, &firstWas, &lastWas)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeletedVisit{}, nil
	}
	if err != nil {
		return DeletedVisit{}, fmt.Errorf("read stop visit: %w", err)
	}

	if tripID != nil {
		refiled, err := refileStopVisit(ctx, tx, userID, out.ID, *tripID, stopID, out.POIID, visitedAt)
		if err != nil {
			return DeletedVisit{}, err
		}
		if refiled {
			if err := tx.Commit(ctx); err != nil {
				return DeletedVisit{}, fmt.Errorf("commit refile stop visit: %w", err)
			}
			return DeletedVisit{}, nil
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM user_visited_pois WHERE id = $1 AND user_id = $2`, out.ID, userID); err != nil {
		return DeletedVisit{}, fmt.Errorf("delete stop visit: %w", err)
	}
	out.Deleted = true
	if err := tx.QueryRow(ctx, `
		SELECT NOT EXISTS (SELECT 1 FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2)`,
		userID, out.POIID).Scan(&out.LastOfPOI); err != nil {
		return DeletedVisit{}, fmt.Errorf("delete stop visit: %w", err)
	}
	if cityRow != nil {
		if err := lowerVisitedCity(ctx, tx, userID, *cityRow, visitedAt, firstWas, lastWas); err != nil {
			return DeletedVisit{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return DeletedVisit{}, fmt.Errorf("commit delete stop visit: %w", err)
	}
	return out, nil
}

// refileStopVisit files a visit under another stop that has been relying on
// it, and reports whether it did.
//
// A trip can hold the same place twice. The second check-off finds the first
// one's visit and records none of its own, so reopening the first must not
// take the visit away while the second is still done. The stop that relied
// on it is one of the same trip, at the same place, marked done, with no
// visit of its own, whose mark is not older than the visit's day: a stop
// ticked before that day (or before check-offs recorded visits at all) never
// leant on this visit.
//
// Nor did it lean on this visit if the traveller has another to the place,
// on this trip, on the day that stop was marked: then that is the visit its
// check-off found (the app's own record of the arrival, say), and this one
// is free to go.
func refileStopVisit(ctx context.Context, tx pgx.Tx, userID, visitID, tripID, stopID uuid.UUID, poiID string, visitedAt time.Time) (bool, error) {
	zone, err := userZone(ctx, tx, userID)
	if err != nil {
		return false, err
	}
	dayStart, _ := LocalDay(visitedAt, zone)
	rows, err := tx.Query(ctx, `
		SELECT s.id, m.marked_at
		FROM trip_stops s
		JOIN trip_days d ON d.id = s.day_id
		JOIN trip_stop_marks m ON m.stop_id = s.id
		WHERE d.trip_id = $2 AND s.poi_id = $3 AND s.id <> $4
		  AND m.status = 2 AND m.marked_at >= $5
		  AND NOT EXISTS (
		    SELECT 1 FROM user_visited_pois o WHERE o.user_id = $1 AND o.trip_stop_id = s.id)
		ORDER BY m.marked_at, s.id`, userID, tripID, poiID, stopID, dayStart)
	if err != nil {
		return false, fmt.Errorf("find stop to refile under: %w", err)
	}
	type candidate struct {
		stop     uuid.UUID
		markedAt time.Time
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.stop, &c.markedAt)
		return c, err
	})
	if err != nil {
		return false, fmt.Errorf("find stop to refile under: %w", err)
	}
	for _, c := range candidates {
		start, end := LocalDay(c.markedAt, zone)
		var other bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM user_visited_pois
				WHERE user_id = $1 AND poi_id = $2 AND trip_id = $3 AND id <> $4
				  AND visited_at >= $5 AND visited_at < $6)`,
			userID, poiID, tripID, visitID, start, end).Scan(&other); err != nil {
			return false, fmt.Errorf("check stop's own visit: %w", err)
		}
		if other {
			continue
		}
		if _, err := tx.Exec(ctx,
			`UPDATE user_visited_pois SET trip_stop_id = $3 WHERE id = $1 AND user_id = $2`, visitID, userID, c.stop); err != nil {
			return false, fmt.Errorf("refile stop visit: %w", err)
		}
		return true, nil
	}
	return false, nil
}

// lowerVisitedCity takes back the one visit a check-off at visitedAt counted
// towards the city row, after that visit's own row is gone. firstWas and
// lastWas are the row's dates before the check-off, nil when it made the row.
//
// The dates move only when the visit taken back was the row's first or last,
// and then to what the row can still justify: the date it had before the
// check-off, or a place visit recorded in the city since, whichever is nearer
// the end that moved. They never leave the span the row had, and never cross
// (chk_user_visited_cities_order), so a reopen cannot fail on them.
func lowerVisitedCity(ctx context.Context, tx pgx.Tx, userID, cityRow uuid.UUID, visitedAt time.Time, firstWas, lastWas *time.Time) error {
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

	var (
		first, last      time.Time
		earliest, latest *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT c.first_visit_at, c.last_visit_at, v.earliest, v.latest
		FROM user_visited_cities c
		LEFT JOIN LATERAL (
			SELECT MIN(p.visited_at) AS earliest, MAX(p.visited_at) AS latest
			FROM user_visited_pois p
			WHERE p.user_id = c.user_id
			  AND (p.visited_city_id = c.id OR LOWER(BTRIM(p.city_name)) = LOWER(BTRIM(c.city_name)))
			  AND p.visited_at BETWEEN c.first_visit_at AND c.last_visit_at
		) v ON TRUE
		WHERE c.id = $1 AND c.user_id = $2
		FOR UPDATE OF c`, cityRow, userID).Scan(&first, &last, &earliest, &latest)
	if errors.Is(err, pgx.ErrNoRows) {
		// The traveller removed the city since; there is nothing to lower.
		return nil
	}
	if err != nil {
		return fmt.Errorf("read visited city: %w", err)
	}
	newFirst, newLast := datesWithout(first, last, visitedAt, cityDatesSeen{
		FirstWas: firstWas, LastWas: lastWas, Earliest: earliest, Latest: latest,
	})
	if _, err := tx.Exec(ctx, `
		UPDATE user_visited_cities
		SET visit_count = visit_count - 1, first_visit_at = $3, last_visit_at = $4, updated_at = NOW()
		WHERE id = $1 AND user_id = $2`, cityRow, userID, newFirst, newLast); err != nil {
		return fmt.Errorf("lower visited city: %w", err)
	}
	return nil
}

// cityDatesSeen is what is known of a city row's visits besides the one
// being taken back.
type cityDatesSeen struct {
	// FirstWas and LastWas are the row's dates before the check-off.
	FirstWas, LastWas *time.Time
	// Earliest and Latest are the place visits still recorded in the city,
	// within the row's span.
	Earliest, Latest *time.Time
}

// datesWithout is a city row's first and last visit once the visit at gone
// is taken back. An end moves only when gone was that end. The result is
// always in order and inside the span first to last.
func datesWithout(first, last, gone time.Time, seen cityDatesSeen) (newFirst, newLast time.Time) {
	within := func(t *time.Time) bool { return t != nil && !t.Before(first) && !t.After(last) }
	newFirst, newLast = first, last
	if last.Equal(gone) {
		// The latest thing known to have happened here before gone.
		newLast = first
		for _, t := range []*time.Time{seen.LastWas, seen.Latest} {
			if within(t) && t.After(newLast) {
				newLast = *t
			}
		}
	}
	if first.Equal(gone) {
		// The earliest thing known to have happened here after gone.
		newFirst = newLast
		for _, t := range []*time.Time{seen.FirstWas, seen.Earliest} {
			if within(t) && t.Before(newFirst) {
				newFirst = *t
			}
		}
	}
	if newLast.Before(newFirst) {
		newLast = newFirst
	}
	return newFirst, newLast
}

// stopLink ties a place visit to the trip stop whose check-off recorded it.
type stopLink struct {
	StopID uuid.UUID
	// CityRow is the visited-city row the visit counted towards, and Was that
	// row's dates before it did (nil when the visit made the row).
	CityRow uuid.UUID
	Was     *cityDates
}

// insertVisitedPOI inserts one place visit. A visit that came from checking a
// trip stop off carries its link; link is nil for any other visit. It returns
// nil when the visit is there already: the same place at the same instant, or
// a visit already filed under the stop.
func insertVisitedPOI(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in VisitInput, link *stopLink) (*uuid.UUID, error) {
	var (
		stopID, cityRow   *uuid.UUID
		firstWas, lastWas *time.Time
	)
	if link != nil {
		stopID, cityRow = &link.StopID, &link.CityRow
		if link.Was != nil {
			firstWas, lastWas = &link.Was.First, &link.Was.Last
		}
	}
	// ON CONFLICT DO NOTHING: replaying the same event (same instant, same
	// POI) must not inflate the count. A genuine second visit has a different
	// timestamp. It names no constraint so that it also covers the one visit
	// a stop may have (uq_user_visited_pois_trip_stop).
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO user_visited_pois (
			user_id, poi_id, poi_name, city_name, latitude, longitude,
			trip_id, source, visited_at, trip_stop_id, visited_city_id,
			visited_city_first_was, visited_city_last_was
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT DO NOTHING
		RETURNING id`,
		userID, in.POIID, in.POIName, in.CityName,
		in.Latitude, in.Longitude, in.TripID, string(in.Source), in.VisitedAt, stopID, cityRow,
		firstWas, lastWas,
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
