// Package routeorder finds a shorter order for the stops of one day.
//
// It is pure: no I/O, no clock, no randomness. The same request always gets
// the same answer.
//
// The route is a path, not a loop: origin (when given), the stops in order,
// end (when given). Distances are straight lines over the globe (haversine),
// good for comparing two orders of the same stops and not for telling anyone
// how far they will walk.
//
// Some stops do not move. A fixed stop keeps its index, and so does a stop
// with no position; the others are shuffled among the indexes that are left.
// A stop with no position adds no distance: the path runs straight from the
// stop before it to the stop after it.
package routeorder

import (
	"errors"
	"fmt"
	"math"
)

// A suggestion has to be worth making. An order that saves less than both of
// these is not suggested, and the stops come back as they were sent: nobody
// wants their day rearranged to save a few steps, and straight-line distances
// are not precise enough to say that such a saving is real.
const (
	// MinGainMeters is the least a suggested order must save.
	MinGainMeters = 25.0
	// MinGainFraction is the least it must save as a share of the route sent.
	MinGainFraction = 0.01
)

// epsilon is how much shorter a route must be for a move to count as an
// improvement. Without it, rounding noise could make the search trade two
// equal routes back and forth for ever.
const epsilon = 1e-6

// maxPasses bounds the improvement loop. Every accepted move shortens the
// route by more than epsilon, so the loop ends on its own; this is a guard.
const maxPasses = 10000

const earthRadiusM = 6371000.0

// ErrDuplicateID is returned when two points share an id.
var ErrDuplicateID = errors.New("duplicate point id")

// ErrInvalidPosition is returned for a position that is not on the globe.
var ErrInvalidPosition = errors.New("invalid position")

// Position is a point on the map, in degrees.
type Position struct {
	Lat, Lon float64
}

// Point is one stop to put in order.
type Point struct {
	ID string
	// Position is nil when nothing says where the stop is.
	Position *Position
	// Fixed keeps the stop at its index.
	Fixed bool
}

// Result is a suggested order.
type Result struct {
	// Order is every id of the request, once each. It is the order sent when
	// nothing shorter enough was found.
	Order []string
	// BeforeMeters and AfterMeters are the route's length as sent and as
	// suggested. They are equal when Order is the order sent.
	BeforeMeters, AfterMeters float64
}

// Suggest orders points to shorten the path from origin through every point
// to end. origin and end are optional: without an origin the path starts at
// whichever point comes first, without an end it stops at the last one.
func Suggest(points []Point, origin, end *Position) (Result, error) {
	n := len(points)
	seen := make(map[string]bool, n)
	for _, p := range points {
		if seen[p.ID] {
			return Result{}, fmt.Errorf("%w: %q", ErrDuplicateID, p.ID)
		}
		seen[p.ID] = true
		if p.Position != nil && !valid(*p.Position) {
			return Result{}, fmt.Errorf("%w: point %q", ErrInvalidPosition, p.ID)
		}
	}
	if origin != nil && !valid(*origin) {
		return Result{}, fmt.Errorf("%w: origin", ErrInvalidPosition)
	}
	if end != nil && !valid(*end) {
		return Result{}, fmt.Errorf("%w: end", ErrInvalidPosition)
	}

	r := newRoute(points, origin, end)
	input := identity(n)
	before := r.length(input)
	out := Result{Order: r.ids(input), BeforeMeters: before, AfterMeters: before}
	if len(r.free) < 2 {
		return out, nil
	}

	// Two starting points for the search: the order sent, which guarantees
	// the answer is never longer than it, and a nearest-neighbour route,
	// which is usually a better place to start from.
	best := r.improve(input)
	bestLen := r.length(best)
	if nn := r.improve(r.nearestNeighbour()); r.length(nn) < bestLen-epsilon {
		best, bestLen = nn, r.length(nn)
	}

	if gain := before - bestLen; gain < MinGainMeters || gain < MinGainFraction*before {
		return out, nil
	}
	out.Order, out.AfterMeters = r.ids(best), bestLen
	return out, nil
}

// HaversineM is the great-circle distance between two positions, in metres.
func HaversineM(a, b Position) float64 {
	const toRad = math.Pi / 180
	dLat := (b.Lat - a.Lat) * toRad
	dLon := (b.Lon - a.Lon) * toRad
	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(a.Lat*toRad)*math.Cos(b.Lat*toRad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadiusM * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
}

func valid(p Position) bool {
	return !math.IsNaN(p.Lat) && !math.IsNaN(p.Lon) &&
		p.Lat >= -90 && p.Lat <= 90 && p.Lon >= -180 && p.Lon <= 180
}

// route is one request, with every distance worked out once. An order is a
// slice of point indexes: order[slot] is the point that stands at slot.
type route struct {
	points []Point
	// placed[i] reports whether point i has a position.
	placed []bool
	// free is the slots whose points may move, ascending.
	free []int
	// dist is indexed by node: a point's index, then origin, then end.
	dist              [][]float64
	origin, end       int
	hasOrigin, hasEnd bool
}

func newRoute(points []Point, origin, end *Position) *route {
	n := len(points)
	r := &route{
		points: points,
		placed: make([]bool, n),
		origin: n, end: n + 1,
		hasOrigin: origin != nil, hasEnd: end != nil,
	}
	pos := make([]*Position, n+2)
	for i, p := range points {
		pos[i] = p.Position
		r.placed[i] = p.Position != nil
		if r.placed[i] && !p.Fixed {
			r.free = append(r.free, i)
		}
	}
	pos[r.origin], pos[r.end] = origin, end
	r.dist = make([][]float64, n+2)
	for i := range r.dist {
		r.dist[i] = make([]float64, n+2)
	}
	for i := range pos {
		for j := i + 1; j < len(pos); j++ {
			if pos[i] == nil || pos[j] == nil {
				continue
			}
			d := HaversineM(*pos[i], *pos[j])
			r.dist[i][j], r.dist[j][i] = d, d
		}
	}
	return r
}

func identity(n int) []int {
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	return order
}

func (r *route) ids(order []int) []string {
	out := make([]string, len(order))
	for slot, p := range order {
		out[slot] = r.points[p].ID
	}
	return out
}

// length is the path's length: origin, each placed point in order, end. A
// point with no position is stepped over.
func (r *route) length(order []int) float64 {
	total := 0.0
	prev := -1
	if r.hasOrigin {
		prev = r.origin
	}
	for _, p := range order {
		if !r.placed[p] {
			continue
		}
		if prev >= 0 {
			total += r.dist[prev][p]
		}
		prev = p
	}
	if r.hasEnd && prev >= 0 {
		total += r.dist[prev][r.end]
	}
	return total
}

// nearestNeighbour walks the slots from the origin and puts in each free
// slot the nearest point not yet used. With nowhere to measure the first
// free slot from (no origin, and no placed point before it), every movable
// point is tried there and the shortest route kept.
func (r *route) nearestNeighbour() []int {
	if r.anchored() {
		return r.walk(-1)
	}
	var best []int
	bestLen := math.Inf(1)
	for _, first := range r.free {
		order := r.walk(first)
		if l := r.length(order); l < bestLen-epsilon {
			best, bestLen = order, l
		}
	}
	return best
}

// anchored reports whether the first free slot has a placed point, or the
// origin, somewhere before it.
func (r *route) anchored() bool {
	if r.hasOrigin {
		return true
	}
	for slot := 0; slot < r.free[0]; slot++ {
		if r.placed[slot] {
			return true
		}
	}
	return false
}

// walk builds a nearest-neighbour order. first, when not negative, is the
// point to put in the first free slot. Ties go to the point sent earlier.
func (r *route) walk(first int) []int {
	order := identity(len(r.points))
	used := make([]bool, len(r.points))
	isFree := make([]bool, len(r.points))
	for _, slot := range r.free {
		isFree[slot] = true
	}
	cur := -1
	if r.hasOrigin {
		cur = r.origin
	}
	for slot := range order {
		if !isFree[slot] {
			if r.placed[slot] {
				cur = slot
			}
			continue
		}
		pick := -1
		if cur < 0 {
			pick = first
		} else {
			for _, p := range r.free {
				if used[p] {
					continue
				}
				if pick < 0 || r.dist[cur][p] < r.dist[cur][pick]-epsilon {
					pick = p
				}
			}
		}
		if pick < 0 {
			// No anchor and no first point named: keep the one already here.
			pick = slot
		}
		used[pick] = true
		order[slot] = pick
		cur = pick
	}
	return order
}

// improve shortens an order by local search over the free slots until no
// move helps. For every pair of free slots it tries swapping the two points
// (which is also how a point changes places across a fixed one), reversing
// the run between them (2-opt), and taking the point at either end of the
// run to the other end (relocate). Each candidate is measured over the whole
// path, so fixed points, the origin and the end all count. The first move
// that shortens the path is taken, in a fixed scan order.
func (r *route) improve(start []int) []int {
	order := append([]int(nil), start...)
	k := len(r.free)
	seq := make([]int, k)   // the points in the free slots, in slot order
	trial := make([]int, k) // a candidate rearrangement of seq
	cand := make([]int, len(order))
	copy(cand, order)
	for i, slot := range r.free {
		seq[i] = order[slot]
	}
	cur := r.length(order)

	try := func() bool {
		for i, slot := range r.free {
			cand[slot] = trial[i]
		}
		l := r.length(cand)
		if l < cur-epsilon {
			cur = l
			copy(seq, trial)
			return true
		}
		return false
	}

	for pass := 0; pass < maxPasses; pass++ {
		improved := false
	scan:
		for a := 0; a < k-1; a++ {
			for b := a + 1; b < k; b++ {
				// Swap.
				copy(trial, seq)
				trial[a], trial[b] = trial[b], trial[a]
				if try() {
					improved = true
					break scan
				}
				if b-a < 2 {
					// A run of two: reversing or relocating is the swap again.
					continue
				}
				// Reverse a..b.
				copy(trial, seq)
				for i, j := a, b; i < j; i, j = i+1, j-1 {
					trial[i], trial[j] = trial[j], trial[i]
				}
				if try() {
					improved = true
					break scan
				}
				// Take the point at a to b.
				copy(trial, seq)
				copy(trial[a:b], seq[a+1:b+1])
				trial[b] = seq[a]
				if try() {
					improved = true
					break scan
				}
				// Take the point at b to a.
				copy(trial, seq)
				copy(trial[a+1:b+1], seq[a:b])
				trial[a] = seq[b]
				if try() {
					improved = true
					break scan
				}
			}
		}
		if !improved {
			break
		}
	}
	for i, slot := range r.free {
		order[slot] = seq[i]
	}
	return order
}
