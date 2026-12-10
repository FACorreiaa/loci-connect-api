package trip

import "github.com/google/uuid"

// FixStop is one stop of today as the "Fix my day" planner sees it: just
// what it reasons over, nothing it could write back by accident.
type FixStop struct {
	ID                    uuid.UUID
	POIID, Name, Category string
	// Start and Duration are minutes from local midnight and minutes long;
	// nil means the stop has none of its own.
	Start, Duration *int32
	// Status uses the trip_stop_marks values (see StopStatusDone).
	Status int16
	// Locked and Pinned stops are never touched by a fix.
	Locked, Pinned bool
	// Lat and Lon are used only for walking time and detours.
	Lat, Lon *float64
}

// Open reports whether the traveller has not marked the stop done or skipped,
// the same rule as TripStop.Open.
func (s FixStop) Open() bool { return s.Status == 0 || s.Status == 1 }
