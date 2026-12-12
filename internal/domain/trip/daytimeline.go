package trip

import "github.com/google/uuid"

// Trip Kit's schedule constants, as the iOS DayTimeline uses them.
const (
	defaultDayStartMinute = 9 * 60
	defaultStopMinutes    = 90
	minStopMinutes        = 30
	maxStopMinutes        = 240
	stopBufferMinutes     = 15
)

// Slot is when one OPEN stop is estimated to happen.
type Slot struct {
	StopID     uuid.UUID
	Start, End int  // minutes from local midnight
	Timed      bool // the stop has its own start_minute
}

// DaySlots estimates when each OPEN stop happens. For reasoning only:
// nothing it returns is ever written to a stop.
//
// It ports the iOS DayTimeline.slots with two changes: stops that are done or
// skipped take no slot and no time, and the cursor for untimed stops
// never falls before nowMinute (not at the start, and not after a past timed
// stop either), so an untimed stop is never placed in the past. Timed stops
// keep their own start.
func DaySlots(stops []FixStop, dayStartMinute *int32, nowMinute int) []Slot {
	cursor := defaultDayStartMinute
	if dayStartMinute != nil {
		cursor = int(*dayStartMinute)
	}
	cursor = max(cursor, nowMinute)

	slots := make([]Slot, 0, len(stops))
	for _, s := range stops {
		if !s.Open() {
			continue
		}
		start, timed := cursor, false
		if s.Start != nil {
			start, timed = int(*s.Start), true
		}
		dur := defaultStopMinutes
		if s.Duration != nil {
			dur = int(*s.Duration)
		}
		dur = min(max(dur, minStopMinutes), maxStopMinutes)
		end := start + dur
		slots = append(slots, Slot{StopID: s.ID, Start: start, End: end, Timed: timed})
		cursor = max(end+stopBufferMinutes, nowMinute)
	}
	return slots
}
