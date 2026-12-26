package sched

import (
	"fmt"
	"reflect"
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
