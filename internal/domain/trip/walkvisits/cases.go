package walkvisits

import "time"

// Case is one row of the visits rule: a set of days and the visit count they
// make. Cases is exported so an integration test in another package can run
// the same rows against the SQL form of the rule.
type Case struct {
	Name string
	Days []time.Time
	Want int
}

func oct(d int) time.Time { return time.Date(2026, time.October, d, 0, 0, 0, 0, time.UTC) }

// Cases is the shared table for the visits rule.
var Cases = []Case{
	{Name: "none", Days: nil, Want: 0},
	{Name: "one day", Days: []time.Time{oct(1)}, Want: 1},
	{Name: "consecutive days", Days: []time.Time{oct(1), oct(2), oct(3)}, Want: 1},
	{Name: "gap of eight days", Days: []time.Time{oct(1), oct(9)}, Want: 2},
	{Name: "gap of four days", Days: []time.Time{oct(1), oct(5)}, Want: 1},
	{Name: "gap of five days", Days: []time.Time{oct(1), oct(6)}, Want: 2},
	{Name: "chain of short gaps is one visit", Days: []time.Time{oct(1), oct(4), oct(8)}, Want: 1},
	{Name: "unordered and repeated", Days: []time.Time{oct(3), oct(1), oct(1), oct(2)}, Want: 1},
	{Name: "three separate visits", Days: []time.Time{oct(1), oct(6), oct(11)}, Want: 3},
	{Name: "gap of five across a month", Days: []time.Time{time.Date(2027, time.February, 28, 0, 0, 0, 0, time.UTC), time.Date(2027, time.March, 5, 0, 0, 0, 0, time.UTC)}, Want: 2},
}
