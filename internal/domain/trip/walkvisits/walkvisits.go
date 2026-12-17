// Package walkvisits counts how many separate visits a set of walking days
// makes, so trip progress can tell one outing from a return trip.
package walkvisits

import (
	"sort"
	"time"
)

// VisitGapDays is how many days must pass between two walking days before
// the second starts a new visit. Shorter gaps chain into one visit.
const VisitGapDays = 5

// Count is how many separate visits days make. days are civil dates at UTC
// midnight, in any order, repeats allowed. The input is not modified.
func Count(days []time.Time) int {
	if len(days) == 0 {
		return 0
	}
	sorted := append([]time.Time(nil), days...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	visits := 1
	for i := 1; i < len(sorted); i++ {
		// Compare with the previous outing, not the visit's first day, so a
		// chain of short gaps stays one visit however long it runs.
		gap := int(sorted[i].Sub(sorted[i-1]).Hours() / 24)
		if gap >= VisitGapDays {
			visits++
		}
	}
	return visits
}
