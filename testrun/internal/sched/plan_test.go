package sched

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func names(chunk []Item) []string {
	out := []string{}
	for _, it := range chunk {
		out = append(out, it.Name)
	}
	return out
}

func TestPack(t *testing.T) {
	tests := []struct {
		name  string
		items []Item
		k     int
		want  [][]string
	}{
		{
			name:  "longest first onto the lightest chunk",
			items: []Item{{"a", 5}, {"b", 4}, {"c", 3}, {"d", 2}},
			k:     2,
			want:  [][]string{{"a", "d"}, {"b", "c"}},
		},
		{
			name:  "more chunks than items is one item per chunk",
			items: []Item{{"a", 1}, {"b", 1}},
			k:     5,
			want:  [][]string{{"a"}, {"b"}},
		},
		{
			name:  "one chunk holds everything",
			items: []Item{{"b", 1}, {"a", 2}},
			k:     1,
			want:  [][]string{{"a", "b"}},
		},
		{
			name:  "items that take no time leave no chunk empty",
			items: []Item{{"a", 1}, {"b", 0}, {"c", 0}, {"d", 0}},
			k:     3,
			want:  [][]string{{"a"}, {"b", "d"}, {"c"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			chunks := Pack(tt.items, tt.k)

			// Assert
			var got [][]string
			for _, c := range chunks {
				got = append(got, names(c))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("chunks = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPackAndPrepareOrderItemsLongestFirst(t *testing.T) {
	// Arrange
	items := []Item{{"b", 1}, {"c", 3}, {"a", 1}}
	want := []Item{{"c", 3}, {"a", 1}, {"b", 1}}
	tests := []struct {
		name  string
		order func() []Item
	}{
		{"longestFirst", func() []Item { return longestFirst(items) }},
		{"Pack", func() []Item { return Pack(items, 1)[0] }},
		{"prepare", func() []Item { return prepare([]Chunkable{{Items: items}})[0].Items }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.order()

			// Assert
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("order = %v, want %v", got, want)
			}
			if items[0].Name != "b" {
				t.Fatalf("the caller's items are reordered: %v", items)
			}
		})
	}
}

func TestPackIntoZeroChunksPanics(t *testing.T) {
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("Pack into zero chunks did not panic")
		}
	}()

	// Act
	Pack([]Item{{"a", 1}}, 0)
}

func TestPlanRunSplitsASuiteAcrossIdleSlots(t *testing.T) {
	// Arrange: 8 one-second items, cheap overhead, 4 slots.
	var items []Item
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		items = append(items, Item{n, 1})
	}

	// Act
	p, err := PlanRun(nil, []Chunkable{{Group: "ert", Suite: "ert", Items: items, Overhead: 0.1}}, SeatPool(4))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := len(p.Chunks["ert"]); got != 4 {
		t.Fatalf("chunks = %d, want 4 (one per slot)", got)
	}
	if p.Makespan != 2.1 {
		t.Fatalf("makespan = %v, want 2.1", p.Makespan)
	}
}

func TestPlanRunGivesEveryChunkItsGroupsWidth(t *testing.T) {
	// Arrange: 8 one-second items whose chunks are two slots wide, 4 slots.
	var items []Item
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		items = append(items, Item{n, 1})
	}

	// Act
	p, err := PlanRun(nil, []Chunkable{{Group: "it", Suite: "it", Items: items, Overhead: 0.1, Slots: 2}}, SeatPool(4))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := len(p.Chunks["it"]); got != 2 {
		t.Fatalf("chunks = %d, want 2: only two two-wide chunks fit in four slots at once", got)
	}
	for _, u := range p.Units {
		if u.Width() != 2 {
			t.Fatalf("unit %s is %d wide, want its group's 2", u.ID, u.Width())
		}
	}
	if p.Makespan != 4.1 {
		t.Fatalf("makespan = %v, want 4.1", p.Makespan)
	}
}

func TestSpan(t *testing.T) {
	tests := []struct {
		name         string
		sum, longest float64
		overlap      int
		want         float64
	}{
		{"items run one after another take their sum", 12, 5, 1, 12},
		{"no overlap declared is one after another", 12, 5, 0, 12},
		{"overlapped items take an even share of their sum", 160, 5, 8, 20},
		{"never less than the longest item", 16, 5, 8, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Span(tt.sum, tt.longest, tt.overlap)

			// Assert
			if got != tt.want {
				t.Fatalf("Span(%v, %v, %d) = %v, want %v", tt.sum, tt.longest, tt.overlap, got, tt.want)
			}
		})
	}
}

func TestPlanRunCostsAnOverlappedChunkAtItsSpan(t *testing.T) {
	// Arrange: 32s of items a chunk runs eight at a time, in one slot.
	var items []Item
	for i := range 16 {
		items = append(items, Item{Name: fmt.Sprint(i), Est: 2})
	}

	// Act
	p, err := PlanRun(nil, []Chunkable{{Group: "g", Suite: "s", Items: items, Overhead: 1, Overlap: 8}}, SeatPool(1))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Units) != 1 || p.Units[0].Est != 5 || p.Makespan != 5 {
		t.Fatalf("plan = %+v; want one chunk of its 1s overhead and 32s/8", p)
	}
}

func TestPlanRunSplitsTheChainAnOverlappedGroupNoLongerHides(t *testing.T) {
	// Arrange: the shape of a daemon gate. A build unblocks a serial package
	// of 100s, beside an overlapped group whose items sum to 400s and run in
	// 50. Costed at its sum, the group's length made splitting the package
	// look useless and started the group ahead of the build.
	var serial, overlapped []Item
	for i := range 100 {
		serial = append(serial, Item{Name: fmt.Sprint("s", i), Est: 1})
		overlapped = append(overlapped, Item{Name: fmt.Sprint("o", i), Est: 4})
	}

	// Act
	p, err := PlanRun([]Unit{{ID: "build", Est: 80}}, []Chunkable{
		{Group: "serial", Items: serial, Overhead: 1, Deps: []string{"build"}},
		{Group: "overlapped", Items: overlapped, Overlap: 8},
	}, SeatPool(4))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := len(p.Chunks["serial"]); got < 2 {
		t.Fatalf("the package behind the build is %d chunk, want it split", got)
	}
	q, err := NewQueue(p.Units, SeatPool(4))
	if err != nil {
		t.Fatal(err)
	}
	if first, ok := q.Next(4); !ok || first.ID != "build" {
		t.Fatalf("the first unit is %q, want the build the longest chain waits on", first.ID)
	}
}

func TestPlanRunKeepsOneChunkWhenSplittingSavesLessThanTheSlack(t *testing.T) {
	// Arrange: three chunks would finish 0.2s sooner (0.4%) for 100s more work.
	items := []Item{{"a", 0.1}, {"b", 0.1}, {"c", 0.1}}

	// Act
	p, err := PlanRun(nil, []Chunkable{{Group: "g", Suite: "s", Items: items, Overhead: 50}}, SeatPool(8))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := len(p.Chunks["g"]); got != 1 {
		t.Fatalf("chunks = %d, want 1", got)
	}
}

func TestPlanRunCutsAGroupIntoItsLeastChunks(t *testing.T) {
	// Arrange: a long atomic unit sets the makespan, so the planner alone
	// would leave the group in one chunk.
	atomic := []Unit{{ID: "long", Suite: "x", Est: 100}}
	items := []Item{{"a", 4}, {"b", 3}, {"c", 2}, {"d", 2}}
	tests := []struct {
		name     string
		least    int
		capacity Capacity
		want     [][]Item
	}{
		{"no floor leaves one chunk", 0, SeatPool(8), [][]Item{{{"a", 4}, {"b", 3}, {"c", 2}, {"d", 2}}}},
		{"the floor is met with even chunks", 2, SeatPool(8), [][]Item{{{"a", 4}, {"d", 2}}, {{"b", 3}, {"c", 2}}}},
		{"more than the items is one chunk an item", 9, SeatPool(8), [][]Item{{{"a", 4}}, {{"b", 3}}, {{"c", 2}}, {{"d", 2}}}},
		{"more than the slots is as many as the slots", 4, SeatPool(2), [][]Item{{{"a", 4}, {"d", 2}}, {{"b", 3}, {"c", 2}}}},
		{"more than the core budget holds is as many as it holds", 4, CoreBudget(5), [][]Item{{{"a", 4}, {"d", 2}}, {{"b", 3}, {"c", 2}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := PlanRun(atomic, []Chunkable{{Group: "g", Suite: "s", Items: items, Overhead: 1, Cores: 2, MinChunks: tt.least}}, tt.capacity)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Chunks["g"]; !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("chunks = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPlanRunFillsAroundALongAtomicUnit(t *testing.T) {
	// Arrange: a 10s atomic unit holds one of two slots for the whole run, so
	// the splittable suite gets one slot and splitting it buys nothing.
	atomic := []Unit{{ID: "long", Suite: "x", Est: 10}}
	items := []Item{{"a", 2}, {"b", 2}, {"c", 2}}

	// Act
	p, err := PlanRun(atomic, []Chunkable{{Group: "g", Suite: "s", Items: items, Overhead: 1}}, SeatPool(2))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if p.Makespan != 10 {
		t.Fatalf("makespan = %v, want 10", p.Makespan)
	}
	if got := len(p.Chunks["g"]); got != 1 {
		t.Fatalf("chunks = %d, want 1: an equal makespan goes to less work", got)
	}
}

func TestPlanRunExpandsAGroupDependencyToEveryChunk(t *testing.T) {
	// Arrange
	atomic := []Unit{
		{ID: "build", Suite: "e2e", Est: 1},
		{ID: "report", Suite: "e2e", Est: 1, Deps: []string{"e2e"}},
	}
	items := []Item{{"a", 4}, {"b", 4}}

	// Act
	p, err := PlanRun(atomic, []Chunkable{{Group: "e2e", Suite: "e2e", Items: items, Overhead: 0, Deps: []string{"build"}}}, SeatPool(2))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Unit{}
	for _, u := range p.Units {
		byID[u.ID] = u
	}
	if got, want := byID["report"].Deps, []string{"e2e#00", "e2e#01"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("report deps = %v, want %v", got, want)
	}
	if got, want := byID["e2e#01"].Deps, []string{"build"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("chunk deps = %v, want %v", got, want)
	}
	if p.Makespan != 6 {
		t.Fatalf("makespan = %v, want 6", p.Makespan)
	}
}

func TestPlanRunRefusesAnInvalidInput(t *testing.T) {
	tests := []struct {
		name       string
		atomic     []Unit
		chunkables []Chunkable
		slots      int
		want       string
	}{
		{"no capacity", nil, nil, 0, "some capacity, got 0"},
		{"empty group", nil, []Chunkable{{Group: "g"}}, 2, "no items"},
		{"duplicate group", nil, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}}, {Group: "g", Items: []Item{{"b", 1}}}}, 2, "duplicate splittable group"},
		{"hash in an atomic ID", []Unit{{ID: "a#1"}}, nil, 2, "may not contain"},
		{"a unit wider than the host", []Unit{{ID: "w", Slots: 3}}, nil, 2, `unit "w" needs 3 core slots but this host has only 2`},
		{"chunks wider than the host", nil, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}, Slots: 3}}, 2, `group "g"'s chunks need 3 core slots but this host has only 2`},
		{"chunks of a negative width", nil, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}, Slots: -1}}, 2, "negative width"},
		{"a negative least chunk count", nil, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}, MinChunks: -1}}, 2, "negative least chunk count"},
		{"an unknown dependency", nil, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}, Deps: []string{"stranger"}}}, 2, `depends on unknown unit "stranger"`},
		{"a cycle through a group", []Unit{{ID: "a", Deps: []string{"g"}}}, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}, Deps: []string{"a"}}}, 2, "dependency cycle"},
		{"a cycle of atomic units a group waits on", []Unit{{ID: "a", Deps: []string{"b"}}, {ID: "b", Deps: []string{"a"}}}, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}, Deps: []string{"a"}}}, 2, "dependency cycle"},
		{"a negative estimate", []Unit{{ID: "a", Est: -1}}, []Chunkable{{Group: "g", Items: []Item{{"a", 1}}}}, 2, "negative estimate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := PlanRun(tt.atomic, tt.chunkables, SeatPool(tt.slots))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("PlanRun error = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestPlanRunLargeIndependentRosterFinishesPromptly(t *testing.T) {
	// Arrange: this is the shape that exposed quadratic ready-queue sorting
	// and retention of every complete candidate plan in a full test-all run.
	items := make([]Item, 1200)
	for i := range items {
		items[i] = Item{Name: fmt.Sprintf("test-%04d", i), Est: 1}
	}

	// Act
	start := time.Now()
	p, err := PlanRun(nil, []Chunkable{{Group: "large", Suite: "large", Items: items, Overhead: 0.1}}, SeatPool(14))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Units) == 0 {
		t.Fatal("large roster produced no units")
	}
	if got := len(p.Chunks["large"]); got > 14 {
		t.Fatalf("large roster used %d chunks on 14 slots", got)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("planning 1200 independent items took %s, want at most 5s", elapsed)
	}
}

func TestThinned(t *testing.T) {
	const step = 0.0025
	inf := math.Inf(1)
	// A size every hundredth of a percent from 1 to 100.
	var dense []float64
	for s := 1.0; s < 100; s *= 1.0001 {
		dense = append(dense, s)
	}
	tests := []struct {
		name   string
		sizes  []float64
		finest float64
		// want is what is kept, nil where only the rules below are held to it.
		want []float64
		most int
	}{
		{"sizes a simulation tells apart are all kept", []float64{1, 2, 4, inf}, 0, []float64{1, 2, 4, inf}, 4},
		{"of sizes within a step the larger is kept", []float64{1, 1.996, 2, inf}, 0, []float64{1, 2, inf}, 3},
		{"the smallest is kept, within a step or not", []float64{1.996, 2, inf}, 0, []float64{1.996, 2, inf}, 3},
		{"of sizes below the finest the largest is kept", []float64{1, 2, 3, 8, inf}, 5, []float64{3, 8, inf}, 3},
		{"every size below the finest leaves the largest of them", []float64{1, 2, 3, inf}, 50, []float64{3, inf}, 2},
		{"one chunk for everything is always kept", []float64{inf}, 5, []float64{inf}, 1},
		{"groups that take no time", []float64{0, 0, 0, inf}, 0, []float64{0, 0, inf}, 3},
		{"a dense run of sizes", dense, 0, nil, 1850},
		{"a dense run of sizes, half of them below the finest", dense, 10, nil, 930},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := thinned(tt.sizes, step, tt.finest)

			// Assert
			if tt.want != nil && !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("thinned = %v, want %v", got, tt.want)
			}
			if len(got) > tt.most {
				t.Errorf("%d sizes are kept, want at most %d", len(got), tt.most)
			}
			if got[len(got)-1] != tt.sizes[len(tt.sizes)-1] {
				t.Errorf("the largest kept is %v, want the largest there is", got[len(got)-1])
			}
			if smallest := tt.sizes[0]; got[0] != smallest && got[0] >= tt.finest {
				t.Errorf("the smallest kept is %v, want %v or one below %v", got[0], smallest, tt.finest)
			}
			for _, size := range tt.sizes {
				i, _ := slices.BinarySearch(got, size)
				if size >= tt.finest && got[i] > size*(1+step)*(1+1e-12) {
					t.Errorf("size %v is dropped and the next kept is %v, past the step", size, got[i])
				}
			}
		})
	}
}

func TestLeastMakespan(t *testing.T) {
	items := []Item{{"a", 3}, {"b", 5}}
	tests := []struct {
		name       string
		atomic     []Unit
		chunkables []Chunkable
		capacity   Capacity
		want       float64
	}{
		{"units spread over the cores", []Unit{{ID: "a", Est: 6, Cores: 2}, {ID: "b", Est: 4, Cores: 1}}, nil, CoreBudget(4), 4},
		{"a group is one chunk, its overhead paid once", nil, []Chunkable{{Group: "g", Items: items, Overhead: 2, Cores: 1}}, CoreBudget(2), 5},
		{"a group that overlaps its items takes their share", nil, []Chunkable{{Group: "g", Items: items, Overlap: 4, Cores: 1}}, CoreBudget(1), 2},
		{"a unit wider than the budget takes all of it and no more", []Unit{{ID: "a", Est: 6, Cores: 9}}, nil, CoreBudget(4), 6},
		{"a unit is weighed as wide as the budget runs it", []Unit{abreastUnit("b")}, nil, CoreBudget(12), 5},
		{"core seats count widths", []Unit{{ID: "a", Est: 6, Slots: 2, Cores: 9}}, nil, SeatPool(4), 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := leastMakespan(tt.atomic, tt.chunkables, tt.capacity)

			// Assert
			if got != tt.want {
				t.Fatalf("leastMakespan = %v, want %v", got, tt.want)
			}
		})
	}
}

// gateOf is a run the shape of a large merge gate: a module's build, GROUPS
// packages behind it of a few to a few hundred items each, most of them quick,
// one group nothing waits for that overlaps its items, and some atomic units.
func gateOf(seed uint64, groups int) ([]Unit, []Chunkable) {
	random := rand.New(rand.NewPCG(seed, 0))
	atomic := []Unit{{ID: "build", Est: 30, Cores: 3}}
	for i := range groups / 4 {
		atomic = append(atomic, Unit{ID: fmt.Sprint("vet", i), Est: random.ExpFloat64() * 2, Cores: 1, Deps: []string{"build"}})
	}
	itemsOf := func(n int, mean float64) []Item {
		items := make([]Item, n)
		for i := range items {
			items[i] = Item{Name: fmt.Sprint(i), Est: random.ExpFloat64() * mean}
		}
		return items
	}
	chunkables := []Chunkable{{Group: "integration", Items: itemsOf(300, 1), Overhead: 2, Overlap: 8, Cores: 3}}
	for i := range groups {
		mean := 0.005
		if i%25 == 0 {
			mean = 0.3
		}
		chunkables = append(chunkables, Chunkable{Group: fmt.Sprint("package", i), Items: itemsOf(1+random.IntN(200), mean), Overhead: 0.1 + random.Float64()/2, Cores: random.Float64() * 2, Deps: []string{"build"}})
	}
	return atomic, chunkables
}

func TestPlanRunSimulatesFewCutsOfALargeGate(t *testing.T) {
	// Each cut is a whole run simulated, while no unit of the real one starts,
	// at one or two milliseconds each.
	const most = 200
	atomic, chunkables := gateOf(1, 450)
	for _, capacity := range []Capacity{CoreBudget(12), CoreBudget(8), CoreBudget(6), SeatPool(11)} {
		t.Run(capacity.String(), func(t *testing.T) {
			// Act
			p, err := PlanRun(atomic, chunkables, capacity)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d cuts simulated of %d sizes", p.Simulated, len(candidateSizes(chunkables, capacity)))
			if p.Simulated > most {
				t.Fatalf("%d runs are simulated to plan one of %d groups, want at most %d", p.Simulated, len(chunkables), most)
			}
		})
	}
}

func TestCandidatesOfARunWhoseGroupsWaitOnGroups(t *testing.T) {
	// Arrange: 60 groups, too many cuts to simulate each, whose chunks a cut
	// finer than the slack still shortens at every one of the 60 waits.
	groupsOf := func(dep func(i int) []string) []Chunkable {
		var out []Chunkable
		for i := range 60 {
			items := make([]Item, 120)
			for j := range items {
				items[j] = Item{Name: fmt.Sprint(j), Est: 0.1 + float64(i)/1000}
			}
			out = append(out, Chunkable{Group: fmt.Sprint("g", i), Items: items, Overhead: 0.01, Cores: 1, Deps: dep(i)})
		}
		return out
	}
	after := func(i int, what string) []string {
		if i == 0 {
			return nil
		}
		return []string{what + fmt.Sprint(i-1)}
	}
	var reports []Unit
	for i := range 60 {
		reports = append(reports, Unit{ID: fmt.Sprint("report", i), Deps: []string{fmt.Sprint("g", i)}})
	}
	tests := []struct {
		name       string
		atomic     []Unit
		chunkables []Chunkable
		chained    bool
	}{
		{"none does", nil, groupsOf(func(int) []string { return nil }), false},
		{"an atomic unit alone waits on them", reports, groupsOf(func(int) []string { return nil }), false},
		{"each on the one before", nil, groupsOf(func(i int) []string { return after(i, "g") }), true},
		{"each on a unit that waits on the one before", reports, groupsOf(func(i int) []string { return after(i, "report") }), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			chained := groupsWaitOnGroups(tt.atomic, tt.chunkables)
			cuts := candidates(tt.atomic, tt.chunkables, CoreBudget(12))

			// Assert
			finest := slices.MaxFunc(cuts, func(a, b []int) int { return a[0] - b[0] })
			if chained != tt.chained || (finest[0] == 12) != tt.chained {
				t.Fatalf("chained = %v and the finest cut is %d chunks of a group; want chained %v, and all 12 that fit only then", chained, finest[0], tt.chained)
			}
		})
	}
}

func TestPlanRunChoosesAsWellAsWithEverySizeSimulated(t *testing.T) {
	type gate struct {
		name       string
		atomic     []Unit
		chunkables []Chunkable
		capacity   Capacity
	}
	// Of these two the best cut, (2, 3), is the one size 14.97 gives, and the
	// next larger, 15, gives (2, 2), which takes a quarter longer.
	pair := []Chunkable{
		{Group: "a", Items: []Item{{"1", 14.97}, {"2", 7.485}, {"3", 7.485}}, Overhead: 5, Cores: 1},
		{Group: "b", Items: []Item{{"1", 10}, {"2", 10}, {"3", 10}}, Overhead: 5, Cores: 1},
	}
	tests := []gate{
		{"two groups on 5 cores", nil, pair, CoreBudget(5)},
		{"two groups on 5 seats", nil, pair, SeatPool(5)},
	}
	// Runs of 40 groups can have more cuts than are all simulated.
	for _, run := range []struct {
		groups int
		seeds  uint64
	}{{3, 3}, {12, 3}, {40, 1}} {
		for _, capacity := range []Capacity{CoreBudget(12), CoreBudget(8), CoreBudget(6), SeatPool(11), SeatPool(4)} {
			for seed := range run.seeds {
				atomic, chunkables := gateOf(seed, run.groups)
				tests = append(tests, gate{fmt.Sprintf("%d groups on %s, %d", run.groups, capacity, seed), atomic, chunkables, capacity})
			}
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			prepared := prepare(tt.chunkables)
			every, _ := cutsOf(candidateSizes(prepared, tt.capacity), prepared, tt.capacity, math.MaxInt)
			want, err := choose(tt.atomic, prepared, every, tt.capacity)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := PlanRun(tt.atomic, tt.chunkables, tt.capacity)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			work := 0.0
			for _, u := range got.Units {
				work += u.Est
			}
			if got.Makespan > want.makespan*(1+MakespanSlack) || work > want.work*(1+MakespanSlack) {
				t.Errorf("of %d cuts, %d simulated, the run takes %.2fs with %.1fs of work; want within the slack of %.2fs and %.1fs", len(every), got.Simulated, got.Makespan, work, want.makespan, want.work)
			}
		})
	}
}
