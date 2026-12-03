package travelhistory

import (
	"testing"
	"time"
)

func TestDatesWithout(t *testing.T) {
	d := func(day int) time.Time { return time.Date(2026, 10, day, 12, 0, 0, 0, time.UTC) }
	p := func(day int) *time.Time { v := d(day); return &v }
	tests := []struct {
		name                string
		first, last, gone   time.Time
		seen                cityDatesSeen
		wantFirst, wantLast time.Time
	}{
		{name: "a visit in the middle moves nothing", first: d(1), last: d(9), gone: d(5), wantFirst: d(1), wantLast: d(9)},
		{
			name: "the last goes back to what it was", first: d(1), last: d(9), gone: d(9),
			seen: cityDatesSeen{FirstWas: p(1), LastWas: p(3)}, wantFirst: d(1), wantLast: d(3),
		},
		{
			name: "or to a place visit recorded since, when that is later", first: d(1), last: d(9), gone: d(9),
			seen: cityDatesSeen{LastWas: p(3), Latest: p(6)}, wantFirst: d(1), wantLast: d(6),
		},
		{name: "with nothing else known, the last falls back to the first", first: d(1), last: d(9), gone: d(9), wantFirst: d(1), wantLast: d(1)},
		{
			name: "a place visit before the row began does not count", first: d(5), last: d(9), gone: d(9),
			seen: cityDatesSeen{Latest: p(2)}, wantFirst: d(5), wantLast: d(5),
		},
		{
			name: "the first goes forward to what it was", first: d(1), last: d(9), gone: d(1),
			seen: cityDatesSeen{FirstWas: p(4), LastWas: p(9)}, wantFirst: d(4), wantLast: d(9),
		},
		{
			name: "or to an earlier place visit recorded since", first: d(1), last: d(9), gone: d(1),
			seen: cityDatesSeen{FirstWas: p(4), Earliest: p(2)}, wantFirst: d(2), wantLast: d(9),
		},
		{name: "with nothing else known, the first falls forward to the last", first: d(1), last: d(9), gone: d(1), wantFirst: d(9), wantLast: d(9)},
		{name: "both ends at once stay put", first: d(5), last: d(5), gone: d(5), wantFirst: d(5), wantLast: d(5)},
		{
			name: "what it was is ignored outside the span", first: d(3), last: d(9), gone: d(9),
			seen: cityDatesSeen{LastWas: p(20)}, wantFirst: d(3), wantLast: d(3),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, last := datesWithout(tt.first, tt.last, tt.gone, tt.seen)
			if !first.Equal(tt.wantFirst) || !last.Equal(tt.wantLast) {
				t.Fatalf("dates = %v to %v, want %v to %v", first, last, tt.wantFirst, tt.wantLast)
			}
			if last.Before(first) {
				t.Fatal("the dates are out of order")
			}
		})
	}
}
