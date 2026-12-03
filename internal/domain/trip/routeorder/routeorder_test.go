package routeorder

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"sort"
	"testing"
	"time"
)

var (
	sagrada   = Position{41.4036, 2.1744}
	casaMila  = Position{41.3953, 2.1619}
	boqueria  = Position{41.3817, 2.1716}
	parkGuell = Position{41.4145, 2.1527}
)

func at(id string, p Position) Point { return Point{ID: id, Position: &p} }

func fixed(id string, p Position) Point { return Point{ID: id, Position: &p, Fixed: true} }

func unplaced(id string) Point { return Point{ID: id} }

func barcelona() []Point {
	return []Point{at("sagrada", sagrada), at("mila", casaMila), at("boqueria", boqueria), at("guell", parkGuell)}
}

// pathLength measures an order of ids independently of the package's own
// distance table.
func pathLength(points []Point, order []string, origin, end *Position) float64 {
	byID := map[string]Point{}
	for _, p := range points {
		byID[p.ID] = p
	}
	total := 0.0
	prev := origin
	for _, id := range order {
		p := byID[id].Position
		if p == nil {
			continue
		}
		if prev != nil {
			total += HaversineM(*prev, *p)
		}
		prev = p
	}
	if end != nil && prev != nil {
		total += HaversineM(*prev, *end)
	}
	return total
}

// shortest is the best length over every order that leaves fixed and
// unplaced points where they are. Only for a handful of points.
func shortest(points []Point, origin, end *Position) float64 {
	var free []int
	for i, p := range points {
		if p.Position != nil && !p.Fixed {
			free = append(free, i)
		}
	}
	best := math.Inf(1)
	order := make([]string, len(points))
	for i, p := range points {
		order[i] = p.ID
	}
	var permute func(k int, left []int)
	permute = func(k int, left []int) {
		if k == len(free) {
			if l := pathLength(points, order, origin, end); l < best {
				best = l
			}
			return
		}
		for i, p := range left {
			order[free[k]] = points[p].ID
			rest := append(append([]int(nil), left[:i]...), left[i+1:]...)
			permute(k+1, rest)
		}
	}
	permute(0, free)
	return best
}

func ids(points []Point) []string {
	out := make([]string, len(points))
	for i, p := range points {
		out[i] = p.ID
	}
	return out
}

func randomPoints(rng *rand.Rand, n int) []Point {
	points := make([]Point, n)
	for i := range points {
		// A city-sized box around Barcelona.
		p := Position{41.35 + rng.Float64()*0.1, 2.10 + rng.Float64()*0.12}
		points[i] = Point{ID: fmt.Sprintf("p%02d", i), Position: &p}
		switch rng.Intn(6) {
		case 0:
			points[i].Fixed = true
		case 1:
			points[i].Position = nil
		}
	}
	return points
}

func TestHaversineM(t *testing.T) {
	tests := []struct {
		name string
		a, b Position
		want float64
		tol  float64
	}{
		{"same point", sagrada, sagrada, 0, 0.001},
		{"one degree of latitude", Position{0, 0}, Position{1, 0}, 111195, 5},
		{"Sagrada Família to Casa Milà", sagrada, casaMila, 1390, 30},
		{"symmetric", casaMila, sagrada, HaversineM(sagrada, casaMila), 0.001},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HaversineM(tt.a, tt.b); math.Abs(got-tt.want) > tt.tol {
				t.Fatalf("got %.1f m, want %.1f ± %.1f", got, tt.want, tt.tol)
			}
		})
	}
}

func TestSuggestBarcelona(t *testing.T) {
	catalunya := Position{41.3870, 2.1700}
	tests := []struct {
		name        string
		points      []Point
		origin, end *Position
		want        []string
	}{
		{
			// Sent zig-zagging; the walk up the hill from the market is shorter.
			name:   "no origin",
			points: barcelona(),
			want:   []string{"boqueria", "mila", "sagrada", "guell"},
		},
		{
			name:   "from Plaça de Catalunya",
			points: barcelona(),
			origin: &catalunya,
			want:   []string{"boqueria", "mila", "sagrada", "guell"},
		},
		{
			name:   "ending back at Plaça de Catalunya",
			points: barcelona(),
			origin: &catalunya,
			end:    &catalunya,
			want:   []string{"mila", "guell", "sagrada", "boqueria"},
		},
		{
			name:   "starting on the hill",
			points: barcelona(),
			origin: &parkGuell,
			want:   []string{"guell", "sagrada", "mila", "boqueria"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Suggest(tt.points, tt.origin, tt.end)
			if err != nil {
				t.Fatal(err)
			}
			best := shortest(tt.points, tt.origin, tt.end)
			if math.Abs(got.AfterMeters-best) > 0.01 {
				t.Fatalf("after = %.1f m, the shortest order is %.1f m (%v)", got.AfterMeters, best, got.Order)
			}
			if !reflect.DeepEqual(got.Order, tt.want) {
				// Another order of the same length would be as good; this
				// pins which one, so a change of answer is noticed.
				t.Errorf("order = %v, want %v", got.Order, tt.want)
			}
			if got.AfterMeters >= got.BeforeMeters {
				t.Errorf("after %.1f m is not shorter than before %.1f m", got.AfterMeters, got.BeforeMeters)
			}
			if want := pathLength(tt.points, ids(tt.points), tt.origin, tt.end); math.Abs(got.BeforeMeters-want) > 0.01 {
				t.Errorf("before = %.1f m, want %.1f m", got.BeforeMeters, want)
			}
			if want := pathLength(tt.points, got.Order, tt.origin, tt.end); math.Abs(got.AfterMeters-want) > 0.01 {
				t.Errorf("after = %.1f m, but the order returned measures %.1f m", got.AfterMeters, want)
			}
		})
	}
}

func TestSuggestKeepsFixedAndUnplacedPoints(t *testing.T) {
	tests := []struct {
		name   string
		points []Point
		origin *Position
		want   []string
	}{
		{
			name:   "a fixed stop keeps its index and the rest go round it",
			points: []Point{at("sagrada", sagrada), at("mila", casaMila), fixed("boqueria", boqueria), at("guell", parkGuell)},
			want:   []string{"guell", "sagrada", "boqueria", "mila"},
		},
		{
			name:   "a stop with no position keeps its index",
			points: []Point{at("sagrada", sagrada), unplaced("lunch"), at("mila", casaMila), at("boqueria", boqueria), at("guell", parkGuell)},
			want:   []string{"boqueria", "lunch", "mila", "sagrada", "guell"},
		},
		{
			name:   "everything fixed",
			points: []Point{fixed("sagrada", sagrada), fixed("mila", casaMila), fixed("boqueria", boqueria), fixed("guell", parkGuell)},
			want:   []string{"sagrada", "mila", "boqueria", "guell"},
		},
		{
			name:   "one movable stop has nowhere to go",
			points: []Point{fixed("sagrada", sagrada), at("mila", casaMila), fixed("boqueria", boqueria), unplaced("guell")},
			want:   []string{"sagrada", "mila", "boqueria", "guell"},
		},
		{
			name:   "nothing placed",
			points: []Point{unplaced("a"), unplaced("b"), unplaced("c")},
			origin: &sagrada,
			want:   []string{"a", "b", "c"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Suggest(tt.points, tt.origin, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Order, tt.want) {
				t.Fatalf("order = %v, want %v", got.Order, tt.want)
			}
			if best := shortest(tt.points, tt.origin, nil); got.AfterMeters > best+0.01 && got.BeforeMeters-best >= MinGainMeters {
				t.Errorf("after = %.1f m, the shortest order is %.1f m", got.AfterMeters, best)
			}
		})
	}
}

func TestUnplacedPointAddsNoDistance(t *testing.T) {
	with := []Point{at("sagrada", sagrada), unplaced("lunch"), at("mila", casaMila), unplaced("coffee"), at("boqueria", boqueria)}
	without := []Point{at("sagrada", sagrada), at("mila", casaMila), at("boqueria", boqueria)}
	a, err := Suggest(with, &parkGuell, &parkGuell)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Suggest(without, &parkGuell, &parkGuell)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(a.BeforeMeters-b.BeforeMeters) > 0.001 || math.Abs(a.AfterMeters-b.AfterMeters) > 0.001 {
		t.Fatalf("with unplaced points %.1f → %.1f m, without %.1f → %.1f m",
			a.BeforeMeters, a.AfterMeters, b.BeforeMeters, b.AfterMeters)
	}
	// A leading or trailing unplaced point does not break the path either.
	edge := []Point{unplaced("breakfast"), at("sagrada", sagrada), at("mila", casaMila), unplaced("dinner")}
	got, err := Suggest(edge, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := HaversineM(sagrada, casaMila); math.Abs(got.BeforeMeters-want) > 0.001 {
		t.Fatalf("before = %.1f m, want %.1f m", got.BeforeMeters, want)
	}
}

func TestSuggestReturnsInputWhenGainIsNegligible(t *testing.T) {
	// Three points in a row, a few metres off the best order: 0.0001° of
	// latitude is about 11 m.
	near := func(dLat float64) Position { return Position{41.4000 + dLat, 2.1700} }
	tests := []struct {
		name   string
		points []Point
	}{
		{"already the shortest", []Point{at("boqueria", boqueria), at("mila", casaMila), at("sagrada", sagrada), at("guell", parkGuell)}},
		{"saves under 25 m", []Point{at("a", near(0)), at("c", near(0.0002)), at("b", near(0.0001)), at("d", near(0.0100))}},
		{"saves under 1%", []Point{at("a", near(0)), at("c", near(0.0006)), at("b", near(0.0003)), at("d", near(0.1000))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Suggest(tt.points, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Order, ids(tt.points)) {
				t.Fatalf("order = %v, want the order sent", got.Order)
			}
			if got.AfterMeters != got.BeforeMeters {
				t.Fatalf("after = %v, want before (%v) when the order is unchanged", got.AfterMeters, got.BeforeMeters)
			}
		})
	}
}

func TestSuggestOriginAndEndChangeTheAnswer(t *testing.T) {
	points := barcelona()
	none, _ := Suggest(points, nil, nil)
	fromHill, _ := Suggest(points, &parkGuell, nil)
	toHill, _ := Suggest(points, nil, &parkGuell)
	if reflect.DeepEqual(none.Order, fromHill.Order) {
		t.Errorf("an origin on the hill left the order at %v", none.Order)
	}
	if fromHill.Order[0] != "guell" {
		t.Errorf("starting on the hill, first stop = %q, want guell", fromHill.Order[0])
	}
	if toHill.Order[len(toHill.Order)-1] != "guell" {
		t.Errorf("ending on the hill, last stop = %q, want guell", toHill.Order[len(toHill.Order)-1])
	}
	// The origin's leg is counted.
	if want := pathLength(points, ids(points), &parkGuell, nil); math.Abs(fromHill.BeforeMeters-want) > 0.01 {
		t.Errorf("before = %.1f m, want %.1f m with the origin's leg", fromHill.BeforeMeters, want)
	}
	if want := pathLength(points, ids(points), nil, &parkGuell); math.Abs(toHill.BeforeMeters-want) > 0.01 {
		t.Errorf("before = %.1f m, want %.1f m with the end's leg", toHill.BeforeMeters, want)
	}
}

func TestSuggestProperties(t *testing.T) {
	rng := rand.New(rand.NewSource(20261202))
	for i := 0; i < 400; i++ {
		n := 2 + rng.Intn(24)
		points := randomPoints(rng, n)
		var origin, end *Position
		if rng.Intn(2) == 0 {
			origin = &Position{41.35 + rng.Float64()*0.1, 2.10 + rng.Float64()*0.12}
		}
		if rng.Intn(3) == 0 {
			end = &Position{41.35 + rng.Float64()*0.1, 2.10 + rng.Float64()*0.12}
		}
		got, err := Suggest(points, origin, end)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}

		// A permutation of the ids sent.
		want, have := ids(points), append([]string(nil), got.Order...)
		sort.Strings(want)
		sort.Strings(have)
		if !reflect.DeepEqual(want, have) {
			t.Fatalf("case %d: order %v is not a permutation of the ids sent", i, got.Order)
		}
		// Fixed and unplaced points have not moved.
		for slot, p := range points {
			if (p.Fixed || p.Position == nil) && got.Order[slot] != p.ID {
				t.Fatalf("case %d: %q moved from index %d", i, p.ID, slot)
			}
		}
		// Never longer, and the lengths are those of the orders.
		if got.AfterMeters > got.BeforeMeters {
			t.Fatalf("case %d: after %.2f m is longer than before %.2f m", i, got.AfterMeters, got.BeforeMeters)
		}
		if b := pathLength(points, ids(points), origin, end); math.Abs(b-got.BeforeMeters) > 0.01 {
			t.Fatalf("case %d: before = %.2f m, measured %.2f m", i, got.BeforeMeters, b)
		}
		if a := pathLength(points, got.Order, origin, end); math.Abs(a-got.AfterMeters) > 0.01 {
			t.Fatalf("case %d: after = %.2f m, measured %.2f m", i, got.AfterMeters, a)
		}
		// A changed order is worth the change.
		if !reflect.DeepEqual(got.Order, ids(points)) {
			gain := got.BeforeMeters - got.AfterMeters
			if gain < MinGainMeters || gain < MinGainFraction*got.BeforeMeters {
				t.Fatalf("case %d: reordered to save only %.2f of %.2f m", i, gain, got.BeforeMeters)
			}
		}
		// Deterministic.
		again, _ := Suggest(points, origin, end)
		if !reflect.DeepEqual(got, again) {
			t.Fatalf("case %d: two runs disagree: %v and %v", i, got.Order, again.Order)
		}
		// With few enough points to check every order: as good as the best,
		// give or take what local search can miss.
		if n <= 7 {
			if best := shortest(points, origin, end); got.AfterMeters > best*1.15+MinGainMeters {
				t.Errorf("case %d: after = %.1f m, the shortest order is %.1f m", i, got.AfterMeters, best)
			}
		}
	}
}

func TestSuggestDoesNotChangeItsInput(t *testing.T) {
	points := barcelona()
	before := ids(points)
	if _, err := Suggest(points, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(points), before) {
		t.Fatalf("input reordered to %v", ids(points))
	}
}

func TestSuggestRejects(t *testing.T) {
	nan := Position{math.NaN(), 2}
	off := Position{91, 2}
	tests := []struct {
		name        string
		points      []Point
		origin, end *Position
		want        error
	}{
		{"duplicate ids", []Point{at("a", sagrada), at("b", casaMila), at("a", boqueria)}, nil, nil, ErrDuplicateID},
		{"duplicate ids on unplaced points", []Point{unplaced("a"), unplaced("a")}, nil, nil, ErrDuplicateID},
		{"point off the globe", []Point{at("a", sagrada), at("b", off)}, nil, nil, ErrInvalidPosition},
		{"NaN point", []Point{at("a", sagrada), at("b", nan)}, nil, nil, ErrInvalidPosition},
		{"origin off the globe", barcelona(), &off, nil, ErrInvalidPosition},
		{"NaN end", barcelona(), nil, &nan, ErrInvalidPosition},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Suggest(tt.points, tt.origin, tt.end); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestSuggestSmallInputs(t *testing.T) {
	tests := []struct {
		name   string
		points []Point
		want   []string
	}{
		{"none", nil, []string{}},
		{"one", []Point{at("a", sagrada)}, []string{"a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Suggest(tt.points, &parkGuell, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Order, tt.want) {
				t.Fatalf("order = %v, want %v", got.Order, tt.want)
			}
		})
	}
}

// About a millisecond on a laptop, and tens of times that on a shared CI
// runner counting coverage or looking for races. The limit is there to catch
// a search that blows up, not to time one.
func TestSuggestTwentyFivePointsIsFast(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	var worst time.Duration
	for i := 0; i < 20; i++ {
		points := make([]Point, 25)
		for j := range points {
			p := Position{41.35 + rng.Float64()*0.1, 2.10 + rng.Float64()*0.12}
			points[j] = Point{ID: fmt.Sprintf("p%02d", j), Position: &p}
		}
		var origin *Position
		if i%2 == 0 {
			origin = &sagrada
		}
		// The fastest of three says what the work costs; the others say how
		// busy the machine is.
		var best time.Duration
		for try := range 3 {
			start := time.Now()
			if _, err := Suggest(points, origin, nil); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); try == 0 || d < best {
				best = d
			}
		}
		worst = max(worst, best)
	}
	t.Logf("slowest of 20 sets of 25 points: %s", worst)
	if worst > 200*time.Millisecond {
		t.Fatalf("25 points took %s, want well under 200ms", worst)
	}
}

func BenchmarkSuggest25(b *testing.B) {
	rng := rand.New(rand.NewSource(7))
	points := make([]Point, 25)
	for j := range points {
		p := Position{41.35 + rng.Float64()*0.1, 2.10 + rng.Float64()*0.12}
		points[j] = Point{ID: fmt.Sprintf("p%02d", j), Position: &p}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Suggest(points, nil, nil); err != nil {
			b.Fatal(err)
		}
	}
}
