package tripaction

import (
	"testing"
	"time"
)

func TestFixZoneOrder(t *testing.T) {
	for _, tc := range []struct {
		name, city, req, user, want string
	}{
		{"city beats request", "Asia/Tokyo", "Europe/Lisbon", "America/New_York", "Asia/Tokyo"},
		{"empty city uses request", "", "Europe/Lisbon", "America/New_York", "Europe/Lisbon"},
		{"invalid request uses user", "", "Mars/Base", "America/New_York", "America/New_York"},
		{"invalid city uses request", "Nope/Nowhere", "Europe/Lisbon", "", "Europe/Lisbon"},
		{"all empty is UTC", "", "", "", "UTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fixZone(tc.city, tc.req, tc.user).String(); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTodayInAcrossMidnight(t *testing.T) {
	at := time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC)
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	honolulu, _ := time.LoadLocation("Pacific/Honolulu")
	if got, want := todayIn(at, tokyo), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("tokyo: got %v, want %v", got, want)
	}
	if got, want := todayIn(at, honolulu), time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("honolulu: got %v, want %v", got, want)
	}
}

func TestValidZone(t *testing.T) {
	for _, z := range []string{"", "Local", "Mars/Base"} {
		if validZone(z) == nil {
			t.Errorf("%q should be rejected", z)
		}
	}
	if err := validZone("Europe/Lisbon"); err != nil {
		t.Errorf("Europe/Lisbon: %v", err)
	}
}
