package travelhistory

import (
	"testing"
	"time"
)

func TestLocalDay(t *testing.T) {
	// 11:30 UTC on 1 October is half past midnight on the 2nd in Auckland.
	at := time.Date(2026, 10, 1, 11, 30, 0, 0, time.UTC)
	tests := []struct {
		name, tz   string
		start, end time.Time
	}{
		{"UTC", "UTC", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)},
		{"east of UTC", "Pacific/Auckland", time.Date(2026, 10, 1, 11, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 11, 0, 0, 0, time.UTC)},
		{"west of UTC", "America/Los_Angeles", time.Date(2026, 10, 1, 7, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 7, 0, 0, 0, time.UTC)},
		{"unknown zone reads as UTC", "Mars/Olympus", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)},
		{"no zone reads as UTC", "", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end := LocalDay(at, tt.tz)
			if !start.Equal(tt.start) || !end.Equal(tt.end) {
				t.Fatalf("day = %v to %v, want %v to %v", start.UTC(), end.UTC(), tt.start, tt.end)
			}
		})
	}
}
