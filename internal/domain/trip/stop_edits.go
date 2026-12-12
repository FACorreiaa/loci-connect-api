package trip

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The stop edits, as plain functions on a loaded trip. The Connect handler's
// AddStop/RemoveStop/ReplaceStop/ReorderStops and Service's methods (which a
// confirmed proposal goes through) share them, so a co-planner's suggestion
// edits the trip exactly the way the owner's own tap does.

// ErrStopNotFound and ErrDayNotFound wrap ErrInvalidEdit: the edit names a
// stop or day the trip no longer has.
var (
	ErrStopNotFound = invalid("stop not found")
	ErrDayNotFound  = invalid("day not found in trip")
	// ErrStopNotOpen refuses a skip or a retime of a stop the traveller (or an
	// earlier op in the same batch) already marked done or skipped: a fix that
	// meets it plans again around the mark.
	ErrStopNotOpen = invalid("that stop is already done or skipped")
)

// FixSource is the change source of a "Fix my day" save, the only kind that
// may mark a stop SKIPPED.
const FixSource = "fix_day"

// Stop statuses as trip_stop_marks stores them. OPEN is 0 (no mark) or 1.
const StopStatusDone, StopStatusSkipped int16 = 2, 3

// Open reports whether the traveller has not marked the stop done or skipped.
func (s TripStop) Open() bool { return s.Status == 0 || s.Status == 1 }

func dayIndex(t *Trip, dayID uuid.UUID) int {
	for i := range t.Days {
		if t.Days[i].ID == dayID {
			return i
		}
	}
	return -1
}

func stopIndex(t *Trip, stopID uuid.UUID) (int, int) {
	for di := range t.Days {
		for si := range t.Days[di].Stops {
			if t.Days[di].Stops[si].ID == stopID {
				return di, si
			}
		}
	}
	return -1, -1
}

func renumber(stops []TripStop) {
	for i := range stops {
		stops[i].OrderIndex = int32(i)
	}
}

// FindStop is the trip's stop with stopID, and the day it is on.
func FindStop(t *Trip, stopID uuid.UUID) (*TripStop, *TripDay) {
	di, si := stopIndex(t, stopID)
	if di < 0 {
		return nil, nil
	}
	return &t.Days[di].Stops[si], &t.Days[di]
}

// FindDay is the trip's day with dayID.
func FindDay(t *Trip, dayID uuid.UUID) *TripDay {
	if i := dayIndex(t, dayID); i >= 0 {
		return &t.Days[i]
	}
	return nil
}

// addStop appends stop to the end of a day.
func addStop(t *Trip, dayID uuid.UUID, stop TripStop) error {
	di := dayIndex(t, dayID)
	if di < 0 {
		return ErrDayNotFound
	}
	stop.OrderIndex = int32(len(t.Days[di].Stops))
	t.Days[di].Stops = append(t.Days[di].Stops, stop)
	return nil
}

// addStopAfter puts stop directly after afterID, which must be on dayID. It
// is what "add this restaurant after the castle" means: a place found near a
// stop belongs next to it, not at the end of the day.
func addStopAfter(t *Trip, dayID, afterID uuid.UUID, stop TripStop) error {
	di := dayIndex(t, dayID)
	if di < 0 {
		return ErrDayNotFound
	}
	stops := t.Days[di].Stops
	at := -1
	for i := range stops {
		if stops[i].ID == afterID {
			at = i + 1
			break
		}
	}
	if at < 0 {
		return ErrStopNotFound
	}
	stops = append(stops[:at], append([]TripStop{stop}, stops[at:]...)...)
	renumber(stops)
	t.Days[di].Stops = stops
	return nil
}

// removeStop takes a stop off its day and returns it.
func removeStop(t *Trip, stopID uuid.UUID) (TripStop, error) {
	di, si := stopIndex(t, stopID)
	if di < 0 {
		return TripStop{}, ErrStopNotFound
	}
	removed := t.Days[di].Stops[si]
	t.Days[di].Stops = append(t.Days[di].Stops[:si], t.Days[di].Stops[si+1:]...)
	renumber(t.Days[di].Stops)
	return removed, nil
}

// replaceStop puts replacement where stopID was, keeping its place in the day.
// The replacement is another place: it does not inherit the old stop's user
// note or its lock.
func replaceStop(t *Trip, stopID uuid.UUID, replacement TripStop) error {
	di, si := stopIndex(t, stopID)
	if di < 0 {
		return ErrStopNotFound
	}
	replacement.OrderIndex = t.Days[di].Stops[si].OrderIndex
	t.Days[di].Stops[si] = replacement
	return nil
}

// moveStop takes a stop to toDay at toIndex (past the end appends). The stop
// keeps its id, notes and times.
func moveStop(t *Trip, stopID, toDayID uuid.UUID, toIndex int) error {
	di, si := stopIndex(t, stopID)
	if di < 0 {
		return ErrStopNotFound
	}
	to := dayIndex(t, toDayID)
	if to < 0 {
		return ErrDayNotFound
	}
	stop := t.Days[di].Stops[si]
	t.Days[di].Stops = append(t.Days[di].Stops[:si], t.Days[di].Stops[si+1:]...)
	renumber(t.Days[di].Stops)
	stops := t.Days[to].Stops
	if toIndex < 0 {
		toIndex = 0
	}
	if toIndex > len(stops) {
		toIndex = len(stops)
	}
	stops = append(stops[:toIndex], append([]TripStop{stop}, stops[toIndex:]...)...)
	renumber(stops)
	t.Days[to].Stops = stops
	return nil
}

// retimeStop sets a stop's start minute and/or duration; a nil one keeps the
// current value. Nothing changes unless both are in range. A stop that is
// not open is refused (its mark wins, as for a skip), and so is a start for
// a stop that has none: an untimed stop never gets a time.
func retimeStop(t *Trip, stopID uuid.UUID, start, duration *int32) error {
	s, _ := FindStop(t, stopID)
	if s == nil {
		return ErrStopNotFound
	}
	if !s.Open() {
		return ErrStopNotOpen
	}
	if start != nil && s.StartMinute == nil {
		return invalid("an untimed stop is not given a time")
	}
	if start != nil && (*start < 0 || *start > 1439) {
		return invalid("a start must be a minute of the day (0-1439)")
	}
	if duration != nil && (*duration < 1 || *duration > 1440) {
		return invalid("a duration must be 1-1440 minutes")
	}
	if start != nil {
		v := *start
		s.StartMinute = &v
	}
	if duration != nil {
		v := *duration
		s.DurationMinutes = &v
	}
	return nil
}

// skipStop marks an open stop SKIPPED in memory and records it for writeTrip,
// which writes the mark in the save's transaction. The stop stays on its day.
// A stop the traveller already marked is refused: their mark wins.
func skipStop(t *Trip, stopID uuid.UUID) error {
	s, _ := FindStop(t, stopID)
	if s == nil {
		return ErrStopNotFound
	}
	if !s.Open() {
		return ErrStopNotOpen
	}
	s.Status = StopStatusSkipped
	t.skipIDs = append(t.skipIDs, stopID)
	return nil
}

// fixNeedsOpen refuses a fix's replace or move of a stop the traveller has
// marked since the fix planned: a DONE stop replaced would lose the visit,
// and their mark wins, as for a skip. Other sources may move or replace a
// marked stop as before.
func fixNeedsOpen(t *Trip, meta EditMeta, stopID uuid.UUID) error {
	if meta.Source != FixSource {
		return nil
	}
	if s, _ := FindStop(t, stopID); s != nil && !s.Open() {
		return ErrStopNotOpen
	}
	return nil
}

// editDays loads the owner's trip, refuses a stale base version, applies fn
// and saves the whole trip (days included; SavePlan writes only the plan).
func (s *Service) editDays(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, fn func(*Trip) error) (*Trip, error) {
	t, err := s.trips.GetTrip(ctx, tripID, userID)
	if err != nil {
		return nil, err
	}
	if t.Version != baseVersion {
		return nil, ErrVersionConflict
	}
	if err := fn(t); err != nil {
		return nil, err
	}
	return s.trips.SaveTrip(ctx, t, baseVersion)
}

func (s *Service) AddStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, dayID uuid.UUID, stop TripStop) (*Trip, error) {
	return s.editDays(ctx, userID, tripID, baseVersion, func(t *Trip) error { return addStop(t, dayID, stop) })
}

func (s *Service) RemoveStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, stopID uuid.UUID) (*Trip, error) {
	return s.editDays(ctx, userID, tripID, baseVersion, func(t *Trip) error {
		_, err := removeStop(t, stopID)
		return err
	})
}

func (s *Service) ReplaceStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, stopID uuid.UUID, replacement TripStop) (*Trip, error) {
	return s.editDays(ctx, userID, tripID, baseVersion, func(t *Trip) error { return replaceStop(t, stopID, replacement) })
}

func (s *Service) MoveStop(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, stopID, toDayID uuid.UUID, toIndex int) (*Trip, error) {
	return s.editDays(ctx, userID, tripID, baseVersion, func(t *Trip) error { return moveStop(t, stopID, toDayID, toIndex) })
}

// StopOpKind names one stop edit in an EditStops batch.
type StopOpKind int

const (
	StopAdd StopOpKind = iota + 1
	StopRemove
	StopReplace
	StopMoveOp
	StopRetime
	StopSkip
)

// StopOp is one edit in a batch. Which fields apply depends on Kind.
type StopOp struct {
	Kind    StopOpKind
	DayID   uuid.UUID // StopAdd
	StopID  uuid.UUID // all but StopAdd
	Stop    TripStop  // StopAdd, StopReplace
	ToDayID uuid.UUID // StopMoveOp
	ToIndex int
	// StopRetime: the new start minute and duration; nil keeps the current one.
	Start, Duration *int32
}

// EditMeta is how a save is recorded: the version's source, summary and actor.
type EditMeta struct {
	Source, Summary string
	ActorID         uuid.UUID
}

// EditStops applies ops in order as one version and one snapshot, or none of
// them. A later op sees what the earlier ones did.
//
// The id a caller puts on an added stop is not kept: the repository picks new
// ids for new stops when it saves; read new ids off the returned trip. A later
// op can aim at a stop the batch adds through that id: a remove, replace, move
// or retime of it is saved with the stop, but a skip of it is not, since a
// SKIPPED mark is written only for a stop the save keeps under an id it
// already had (the added stop comes back open). The same holds for a skip of
// a stop the batch then removes or replaces: no mark is written. A stop the
// batch skipped is no longer open, so a later retime of it is refused; in a
// fix, so is a replace or move of a stop that is not open. Every
// op but an add must name its stop, so a nil StopID (which would hit an added
// stop left without an id) is refused.
func (s *Service) EditStops(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, meta EditMeta, ops []StopOp) (*Trip, error) {
	if len(ops) == 0 {
		return nil, invalid("no stop edits")
	}
	for _, op := range ops {
		if op.Kind != StopAdd && op.StopID == uuid.Nil {
			return nil, invalid("a stop edit needs the stop's id")
		}
	}
	return s.editDays(ctx, userID, tripID, baseVersion, func(t *Trip) error {
		for _, op := range ops {
			var err error
			switch op.Kind {
			case StopAdd:
				err = addStop(t, op.DayID, op.Stop)
			case StopRemove:
				_, err = removeStop(t, op.StopID)
			case StopReplace:
				if err = fixNeedsOpen(t, meta, op.StopID); err == nil {
					err = replaceStop(t, op.StopID, op.Stop)
				}
			case StopMoveOp:
				if err = fixNeedsOpen(t, meta, op.StopID); err == nil {
					err = moveStop(t, op.StopID, op.ToDayID, op.ToIndex)
				}
			case StopRetime:
				err = retimeStop(t, op.StopID, op.Start, op.Duration)
			case StopSkip:
				if meta.Source != FixSource {
					err = invalid("only a fix of the day skips a stop")
				} else {
					err = skipStop(t, op.StopID)
				}
			default:
				err = invalid("unknown stop edit")
			}
			if err != nil {
				return err
			}
		}
		t.ChangeSource, t.ChangeSummary = meta.Source, meta.Summary
		if meta.ActorID != uuid.Nil {
			actor := meta.ActorID
			t.ActorID = &actor
		}
		return nil
	})
}

const maxStopNoteRunes = 2000

func shiftDates(days []TripDay, by int) {
	for i := range days {
		if days[i].Date != nil {
			d := days[i].Date.AddDate(0, 0, by)
			days[i].Date = &d
		}
	}
}

// addDay inserts an empty day after afterDayID, or appends one. The new day
// copies its city fields from the day before it and is dated the day after
// it; every later dated day moves one date later. It has no ID: writeTrip
// assigns one.
func addDay(t *Trip, afterDayID *uuid.UUID) (*TripDay, error) {
	if len(t.Cities) > 1 {
		return nil, invalid("days of a multi-city trip cannot be added")
	}
	at := len(t.Days)
	if afterDayID != nil {
		i := dayIndex(t, *afterDayID)
		if i < 0 {
			return nil, ErrDayNotFound
		}
		at = i + 1
	}
	var nd TripDay
	if at > 0 {
		prev := t.Days[at-1]
		nd.CityID, nd.CityName, nd.CityLat, nd.CityLon = prev.CityID, prev.CityName, prev.CityLat, prev.CityLon
		if prev.Date != nil {
			d := prev.Date.AddDate(0, 0, 1)
			nd.Date = &d
		}
	}
	shiftDates(t.Days[at:], 1)
	t.Days = append(t.Days[:at], append([]TripDay{nd}, t.Days[at:]...)...)
	for i := range t.Days {
		t.Days[i].DayNumber = int32(i + 1)
	}
	t.dayDelta++
	return &t.Days[at], nil
}

// removeDay drops a day and its stops. Later dated days move one date earlier.
func removeDay(t *Trip, dayID uuid.UUID) error {
	if len(t.Cities) > 1 {
		return invalid("days of a multi-city trip cannot be removed")
	}
	i := dayIndex(t, dayID)
	if i < 0 {
		return ErrDayNotFound
	}
	if len(t.Days) <= 1 {
		return invalid("a trip keeps at least one day")
	}
	t.Days = append(t.Days[:i], t.Days[i+1:]...)
	shiftDates(t.Days[i:], -1)
	for j := range t.Days {
		t.Days[j].DayNumber = int32(j + 1)
	}
	t.dayDelta--
	return nil
}

// setStopNote sets the traveller's own note on a stop. It marks the save as a
// note change, the only kind that may write a stored user note.
func setStopNote(t *Trip, stopID uuid.UUID, note string) error {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxStopNoteRunes {
		return invalid("note is longer than %d characters", maxStopNoteRunes)
	}
	s, _ := FindStop(t, stopID)
	if s == nil {
		return ErrStopNotFound
	}
	s.UserNote = note
	t.ChangeSource = "note"
	return nil
}

// setStopLocked sets whether a stop keeps its place when an order is
// suggested. It marks the save as a lock change, the only kind that may write
// a stored lock.
func setStopLocked(t *Trip, stopID uuid.UUID, locked bool) error {
	s, _ := FindStop(t, stopID)
	if s == nil {
		return ErrStopNotFound
	}
	s.Locked = locked
	t.ChangeSource = "lock"
	return nil
}

// followDayCount moves the plan's end date by the edit's change in day count,
// never before the start date. It shifts rather than recomputes: the date span
// is not tied to the day count (see applyDates), so a trip may have more dated
// days than planned ones.
func followDayCount(ctx context.Context, tx pgx.Tx, t *Trip) error {
	if t.StartDate == nil || t.EndDate == nil || t.dayDelta == 0 {
		return nil
	}
	start := dateOnly(*t.StartDate)
	end := dateOnly(*t.EndDate).AddDate(0, 0, t.dayDelta)
	if end.Before(start) {
		end = start
	}
	if _, err := tx.Exec(ctx, `UPDATE trips SET end_date = $1 WHERE id = $2`, end, t.ID); err != nil {
		return fmt.Errorf("move end date: %w", err)
	}
	t.EndDate = &end
	return nil
}
