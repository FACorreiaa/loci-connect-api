package tripaction

import (
	"testing"
	"time"
)

func TestFixZoneOrder(t *testing.T) {
	for _, tc := range []struct {
		name, city, req, want string
	}{
		{"city beats request", "Asia/Tokyo", "Europe/Lisbon", "Asia/Tokyo"},
		{"empty city uses request", "", "Europe/Lisbon", "Europe/Lisbon"},
		{"invalid city uses request", "Nope/Nowhere", "Europe/Lisbon", "Europe/Lisbon"},
		// R-F2: no home zone, no UTC. Neither known is no zone at all.
		{"invalid request is unknown", "", "Mars/Base", ""},
		{"all empty is unknown", "", "", ""},
		{"Local is not a zone", "Local", "Local", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc, ok := fixZone(tc.city, tc.req)
			if tc.want == "" {
				if ok || loc != nil {
					t.Errorf("got %v, want no zone", loc)
				}
				return
			}
			if !ok || loc.String() != tc.want {
				t.Errorf("got %v, want %q", loc, tc.want)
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
