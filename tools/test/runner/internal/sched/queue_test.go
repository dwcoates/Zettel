package sched

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func ids(units []Unit) []string {
	out := []string{}
	for _, u := range units {
		out = append(out, u.ID)
	}
	return out
}

func drainOrder(t *testing.T, q *Queue) []string {
	t.Helper()
	var order []string
	for {
		u, ok := q.Next(1)
		if !ok {
			break
		}
		order = append(order, u.ID)
		q.Done(u.ID, true)
	}
	return order
}

func TestNewQueueRefusesAnInvalidDAG(t *testing.T) {
	tests := []struct {
		name  string
		units []Unit
		want  string
	}{
		{"empty id", []Unit{{Suite: "s"}}, "has no ID"},
		{"duplicate id", []Unit{{ID: "a"}, {ID: "a"}}, "duplicate unit ID"},
		{"negative estimate", []Unit{{ID: "a", Est: -1}}, "negative estimate"},
		{"negative width", []Unit{{ID: "a", Slots: -1}}, "negative width"},
		{"unknown dependency", []Unit{{ID: "a", Deps: []string{"b"}}}, "unknown unit"},
		{"cycle", []Unit{{ID: "a", Deps: []string{"b"}}, {ID: "b", Deps: []string{"a"}}}, "cycle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := NewQueue(tt.units, SeatPool(1))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewQueue error = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestQueueOrder(t *testing.T) {
	tests := []struct {
		name  string
		units []Unit
		want  []string
	}{
		{
			name:  "independent units run longest first",
			units: []Unit{{ID: "short", Est: 1}, {ID: "long", Est: 9}, {ID: "mid", Est: 5}},
			want:  []string{"long", "mid", "short"},
		},
		{
			name:  "equal estimates break ties on ID",
			units: []Unit{{ID: "b", Est: 2}, {ID: "a", Est: 2}},
			want:  []string{"a", "b"},
		},
		{
			name: "a build unblocking a long chain beats a longer leaf",
			units: []Unit{
				{ID: "leaf", Est: 5},
				{ID: "build", Est: 2},
				{ID: "after", Est: 10, Deps: []string{"build"}},
			},
			want: []string{"build", "after", "leaf"},
		},
		{
			name: "a dependent waits for every dependency",
			units: []Unit{
				{ID: "merge", Est: 1, Deps: []string{"x", "y"}},
				{ID: "x", Est: 3},
				{ID: "y", Est: 2},
			},
			want: []string{"x", "y", "merge"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			q, err := NewQueue(tt.units, SeatPool(1))
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got := drainOrder(t, q)

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("order = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestQueuePriorityIsTheLeastTimeAUnitLeavesTheRun(t *testing.T) {
	// Arrange: a build with ten 3s packages behind it, and a leaf longer than
	// the build and any one of them.
	packages := []Unit{{ID: "build", Est: 5}, {ID: "leaf", Est: 20}}
	for i := range 10 {
		packages = append(packages, Unit{ID: fmt.Sprint("p", i), Est: 3, Deps: []string{"build"}})
	}
	tests := []struct {
		name  string
		units []Unit
		slots int
		id    string
		want  float64
	}{
		{"work behind a unit is spread over every slot", packages, 1, "build", 5 + 30},
		{"its longest chain bounds it when the work spreads thinner", packages, 100, "build", 5 + 3},
		{"a leaf is its own estimate", packages, 1, "leaf", 20},
		{"work behind two chains is counted once", []Unit{
			{ID: "a", Est: 1},
			{ID: "b", Est: 2, Deps: []string{"a"}},
			{ID: "c", Est: 2, Deps: []string{"a"}},
			{ID: "d", Est: 4, Deps: []string{"b", "c"}},
		}, 1, "a", 1 + 2 + 2 + 4},
		{"a wide unit's work counts at its width", []Unit{
			{ID: "a", Est: 1},
			{ID: "wide", Est: 6, Slots: 2, Deps: []string{"a"}},
			{ID: "narrow", Est: 2, Deps: []string{"a"}},
		}, 2, "a", 1 + (6*2+2)/2.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			q, err := NewQueue(tt.units, SeatPool(tt.slots))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := q.Priority(tt.id); got != tt.want {
				t.Fatalf("priority of %s = %v, want %v", tt.id, got, tt.want)
			}
		})
	}
}

func TestNewQueueRefusesARunOfNoCapacity(t *testing.T) {
	// Act
	_, err := NewQueue([]Unit{{ID: "a"}}, SeatPool(0))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "some capacity, got 0") {
		t.Fatalf("NewQueue on none = %v, want it refused", err)
	}
}

func TestQueueDependentIsNotReadyUntilItsDependencyFinishes(t *testing.T) {
	// Arrange
	q, err := NewQueue([]Unit{{ID: "build", Est: 1}, {ID: "test", Est: 1, Deps: []string{"build"}}}, SeatPool(1))
	if err != nil {
		t.Fatal(err)
	}
	q.Next(1)

	// Act
	_, ok := q.Next(1)

	// Assert
	if ok {
		t.Fatal("a unit was handed out while its dependency was still running")
	}
}

func TestQueueFailureCancelsEverythingDownstream(t *testing.T) {
	// Arrange
	q, err := NewQueue([]Unit{
		{ID: "build", Est: 3},
		{ID: "chunk", Est: 2, Deps: []string{"build"}},
		{ID: "report", Est: 1, Deps: []string{"chunk"}},
		{ID: "other", Est: 1},
	}, SeatPool(1))
	if err != nil {
		t.Fatal(err)
	}
	u, _ := q.Next(1)

	// Act
	cancelled := q.Done(u.ID, false)

	// Assert
	if got, want := ids(cancelled), []string{"chunk", "report"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cancelled = %v, want %v", got, want)
	}
	if next, _ := q.Next(1); next.ID != "other" {
		t.Fatalf("next = %q, want the unrelated unit", next.ID)
	}
	q.Done("other", true)
	if p := q.Pending(); p != 0 {
		t.Fatalf("pending = %d after every runnable unit finished", p)
	}
}

func TestQueueDoneOnAUnitThatIsNotRunningPanics(t *testing.T) {
	// Arrange
	q, err := NewQueue([]Unit{{ID: "a"}}, SeatPool(1))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("Done on an unstarted unit did not panic")
		}
	}()

	// Act
	q.Done("a", true)
}

func TestQueuePanicsOnAUnitItDoesNotHold(t *testing.T) {
	tests := []struct {
		name string
		ask  func(q *Queue)
	}{
		{"Done", func(q *Queue) { q.Done("stranger", true) }},
		{"Priority", func(q *Queue) { q.Priority("stranger") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			q, err := NewQueue([]Unit{{ID: "a"}}, SeatPool(1))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				// Assert
				if said := fmt.Sprint(recover()); !strings.Contains(said, `holds no unit "stranger"`) {
					t.Fatalf("it said %q, want a panic naming the unit", said)
				}
			}()

			// Act
			tt.ask(q)
		})
	}
}

func TestSimulate(t *testing.T) {
	tests := []struct {
		name  string
		units []Unit
		slots int
		want  float64
	}{
		{"one slot sums everything", []Unit{{ID: "a", Est: 2}, {ID: "b", Est: 3}}, 1, 5},
		{"enough slots is the longest unit", []Unit{{ID: "a", Est: 2}, {ID: "b", Est: 3}}, 4, 3},
		{"LPT packs short units behind long ones", []Unit{{ID: "a", Est: 4}, {ID: "b", Est: 2}, {ID: "c", Est: 2}}, 2, 4},
		{"a chain is serial whatever the slots", []Unit{{ID: "a", Est: 2}, {ID: "b", Est: 3, Deps: []string{"a"}}}, 8, 5},
		{"no units is zero", nil, 3, 0},
		{"a wide unit holds every slot it names", []Unit{{ID: "w", Est: 4, Slots: 2}, {ID: "a", Est: 1}}, 2, 5},
		{"a narrow unit runs beside a wide one in the slot it leaves", []Unit{{ID: "w", Est: 4, Slots: 2}, {ID: "a", Est: 4}}, 3, 4},
		{"a narrower unit never overtakes a wide one waiting for its slots", []Unit{{ID: "a", Est: 3}, {ID: "w", Est: 2, Slots: 2}, {ID: "b", Est: 1}}, 2, 6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Simulate(tt.units, SeatPool(tt.slots))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("makespan = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestQueueNext(t *testing.T) {
	tests := []struct {
		name   string
		units  []Unit
		free   int
		wantID string
		wantOK bool
	}{
		{"a one-slot unit fits one free slot", []Unit{{ID: "a"}}, 1, "a", true},
		{"a wide unit fits exactly its width", []Unit{{ID: "w", Slots: 3}}, 3, "w", true},
		{"a wide unit does not fit fewer slots", []Unit{{ID: "w", Slots: 3}}, 2, "", false},
		{"no free slot starts nothing", []Unit{{ID: "a"}}, 0, "", false},
		{"a narrow unit behind a wide one that does not fit waits", []Unit{{ID: "w", Est: 5, Slots: 3}, {ID: "a", Est: 1}}, 2, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			q, err := NewQueue(tt.units, SeatPool(1))
			if err != nil {
				t.Fatal(err)
			}

			// Act
			u, ok := q.Next(tt.free)

			// Assert
			if ok != tt.wantOK || u.ID != tt.wantID {
				t.Fatalf("Next(%d) = %q, %v; want %q, %v", tt.free, u.ID, ok, tt.wantID, tt.wantOK)
			}
		})
	}
}

func TestCheckWidths(t *testing.T) {
	tests := []struct {
		name    string
		units   []Unit
		slots   int
		wantErr string
	}{
		{"every width fits", []Unit{{ID: "a"}, {ID: "w", Slots: 4}}, 4, ""},
		{"a unit wider than the host", []Unit{{ID: "w", Slots: 5}}, 4, `unit "w" needs 5 core slots but this host has only 4`},
		{"a negative width", []Unit{{ID: "n", Slots: -2}}, 4, `unit "n" has a negative width -2`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := CheckWidths(tt.units, tt.slots)

			// Assert
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("CheckWidths = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestUnitWidth(t *testing.T) {
	for slots, want := range map[int]int{0: 1, 1: 1, 4: 4} {
		if got := (Unit{Slots: slots}).Width(); got != want {
			t.Errorf("Unit{Slots: %d}.Width() = %d, want %d", slots, got, want)
		}
	}
}

func TestSimulateRefusesZeroSlots(t *testing.T) {
	// Act
	_, err := Simulate([]Unit{{ID: "a"}}, SeatPool(0))

	// Assert
	if err == nil {
		t.Fatal("Simulate accepted zero slots")
	}
}

// abreastUnit runs 3, 4 or 6 abreast on budgets of 6, 8 and 12 cores.
func abreastUnit(id string) Unit {
	return Unit{ID: id, Est: 60, Cores: 1, Slots: 2, Wider: []Wider{
		{Budget: 6, Abreast: 3, Est: 40, Cores: 1.5}, {Budget: 8, Abreast: 4, Est: 30, Cores: 2}, {Budget: 12, Abreast: 6, Est: 20, Cores: 3},
	}}
}

func TestUnitOnABudget(t *testing.T) {
	tests := []struct {
		name   string
		budget float64
		want   Unit
	}{
		{"the largest budget", 12, Unit{ID: "b", Est: 20, Cores: 3, Slots: 2, Abreast: 6}},
		{"the middle one", 8, Unit{ID: "b", Est: 30, Cores: 2, Slots: 2, Abreast: 4}},
		{"the smallest", 6, Unit{ID: "b", Est: 40, Cores: 1.5, Slots: 2, Abreast: 3}},
		{"one between two widths' gets the lower", 11.9, Unit{ID: "b", Est: 30, Cores: 2, Slots: 2, Abreast: 4}},
		{"one past every width's gets the widest", 16, Unit{ID: "b", Est: 20, Cores: 3, Slots: 2, Abreast: 6}},
		{"one below every width's leaves the unit as it is", 5, Unit{ID: "b", Est: 60, Cores: 1, Slots: 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := abreastUnit("b").On(tt.budget)

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("On(%v) = %+v, want %+v", tt.budget, got, tt.want)
			}
		})
	}
}

func TestNewQueueRefusesWiderWaysItCannotChooseAmong(t *testing.T) {
	tests := []struct {
		name  string
		wider []Wider
		want  string
	}{
		{"a wider one on no larger a budget", []Wider{{Budget: 6, Abreast: 3, Cores: 1}, {Budget: 6, Abreast: 4, Cores: 1}}, "may run 4 abreast on 6 cores after 3 on 6"},
		{"a larger budget for no wider one", []Wider{{Budget: 6, Abreast: 3, Cores: 1}, {Budget: 8, Abreast: 3, Cores: 1}}, "may run 3 abreast on 8 cores after 3 on 6"},
		{"one that costs nothing", []Wider{{Budget: 6, Abreast: 3}}, "no estimate of its run 3 abreast"},
		{"one that takes less than no time", []Wider{{Budget: 6, Abreast: 3, Cores: 1, Est: -1}}, "no estimate of its run 3 abreast"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := NewQueue([]Unit{{ID: "b", Cores: 1, Wider: tt.wider}}, CoreBudget(12))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewQueue = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestQueueNextGivesCoreSeatsToAUnitAtItsOwnWidth(t *testing.T) {
	// Arrange: the run was planned on the largest budget.
	q, err := NewQueue([]Unit{abreastUnit("b")}, CoreBudget(12))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	u, ok := q.Next(2)

	// Assert
	if !ok || u.Abreast != 0 || u.Cores != 1 || u.Est != 60 {
		t.Fatalf("Next = %+v, %v; want the unit as its environment pins it", u, ok)
	}
}
