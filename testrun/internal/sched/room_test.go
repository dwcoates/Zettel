package sched

import (
	"bufio"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestRoomLeft(t *testing.T) {
	tests := []struct {
		name string
		room Room
		want float64
	}{
		{"nothing held", Room{Budget: 8}, 8},
		{"what is held is taken off", Room{Budget: 8, Held: []Holding{{Cores: 3}, {Cores: 1.5}}}, 3.5},
		{"below zero after the budget shrank under what runs", Room{Budget: 6, Held: []Holding{{Cores: 10}}}, -4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.room.Left()

			// Assert
			if got != tt.want {
				t.Fatalf("Left() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRoomFits(t *testing.T) {
	tests := []struct {
		name string
		room Room
		unit Unit
		want bool
	}{
		{"a unit that costs what is left", Room{Budget: 4, Held: []Holding{{Cores: 2.5}}}, Unit{Cores: 1.5}, true},
		{"a unit that costs more than what is left", Room{Budget: 4, Held: []Holding{{Cores: 2.5}}}, Unit{Cores: 1.6}, false},
		{"thirds of a core that sum to the budget by rounding alone", Room{Budget: 1, Held: []Holding{{Cores: 1.0 / 3}, {Cores: 1.0 / 3}}}, Unit{Cores: 1.0 / 3}, true},
		{"a unit wider than the whole budget, alone", Room{Budget: 4}, Unit{Cores: 9}, true},
		{"a unit wider than the whole budget, beside another", Room{Budget: 4, Held: []Holding{{Cores: 0.25}}}, Unit{Cores: 9}, false},
		{"a unit measured at nothing still costs the least", Room{Budget: 4, Held: []Holding{{Cores: 3.9}}}, Unit{Cores: 0.01}, false},
		{"nothing fits a budget that shrank under what runs", Room{Budget: 2, Held: []Holding{{Cores: 3}}}, Unit{Cores: 0.25}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.room.Fits(tt.unit)

			// Assert
			if got != tt.want {
				t.Fatalf("Fits(%+v) in %+v = %v, want %v", tt.unit, tt.room, got, tt.want)
			}
		})
	}
}

func TestQueuePick(t *testing.T) {
	inf := math.Inf(1)
	const now = 100.0
	tests := []struct {
		name  string
		units []Unit
		room  Room
		want  string
	}{
		{"the head, when it fits", []Unit{{ID: "long", Est: 9, Cores: 2}, {ID: "short", Est: 1, Cores: 1}}, Room{Budget: 4}, "long"},
		{"nothing, when no unit is ready", nil, Room{Budget: 4}, ""},
		{"nothing, when the budget is spent", []Unit{{ID: "a", Est: 1, Cores: 1}}, Room{Budget: 4, Held: []Holding{{4, 110}}}, ""},
		{"a unit that ends before the head's cores are given back goes ahead of it",
			[]Unit{{ID: "wide", Est: 50, Cores: 3}, {ID: "short", Est: 10, Cores: 1}}, Room{Budget: 4, Held: []Holding{{3, 110}}}, "short"},
		{"one that ends after them does not",
			[]Unit{{ID: "wide", Est: 50, Cores: 4}, {ID: "late", Est: 11, Cores: 1}}, Room{Budget: 4, Held: []Holding{{3, 110}}}, ""},
		{"one that ends after them goes ahead when it fits beside the head",
			[]Unit{{ID: "wide", Est: 50, Cores: 3}, {ID: "beside", Est: 40, Cores: 1}}, Room{Budget: 4, Held: []Holding{{3, 110}}}, "beside"},
		{"the one of them that is first in line",
			[]Unit{{ID: "wide", Est: 50, Cores: 4}, {ID: "first", Est: 9, Cores: 1}, {ID: "second", Est: 8, Cores: 1}}, Room{Budget: 4, Held: []Holding{{3, 110}}}, "first"},
		{"one that costs more than is left is passed over",
			[]Unit{{ID: "wide", Est: 50, Cores: 4}, {ID: "too big", Est: 9, Cores: 2}, {ID: "small", Est: 8, Cores: 1}}, Room{Budget: 4, Held: []Holding{{3, 110}}}, "small"},
		{"the head's cores are those of the holdings that end first",
			[]Unit{{ID: "wide", Est: 50, Cores: 2}, {ID: "b", Est: 6, Cores: 1}, {ID: "c", Est: 5, Cores: 1}}, Room{Budget: 4, Held: []Holding{{1, 200}, {1, 105}, {1, 200}}}, "c"},
		{"a holding past its expected end is expected to end now, so nothing goes ahead in its cores",
			[]Unit{{ID: "wide", Est: 50, Cores: 4}, {ID: "b", Est: 1, Cores: 1}}, Room{Budget: 4, Held: []Holding{{3, 90}}}, ""},
		{"a holding nobody states the end of puts the head off for good, so what fits goes ahead",
			[]Unit{{ID: "wide", Est: 50, Cores: 4}, {ID: "b", Est: 40, Cores: 1}}, Room{Budget: 4, Held: []Holding{{3, inf}}}, "b"},
		{"a unit wider than the budget waits for every holding, and what ends by then goes ahead",
			[]Unit{{ID: "huge", Est: 50, Cores: 9}, {ID: "b", Est: 40, Cores: 1}, {ID: "c", Est: 10, Cores: 1}}, Room{Budget: 4, Held: []Holding{{1, 105}, {2, 110}}}, "c"},
		{"a unit wider than the budget starts alone", []Unit{{ID: "huge", Est: 50, Cores: 9}, {ID: "b", Est: 40, Cores: 1}}, Room{Budget: 4}, "huge"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			q, err := NewQueue(tt.units, CoreBudget(4))
			if err != nil {
				t.Fatal(err)
			}

			head, _ := q.Head()

			// Act
			u, ahead, ok := q.Pick(tt.room, now)

			// Assert
			if u.ID != tt.want || ok != (tt.want != "") || ahead != (ok && u.ID != head.ID) {
				t.Fatalf("Pick = %q, ahead %v, %v; want %q, ahead of a reserved unit only when it is not %q", u.ID, ahead, ok, tt.want, head.ID)
			}
		})
	}
}

func TestQueuePickTakesTheUnitItAnswers(t *testing.T) {
	// Arrange: the second unit goes ahead of the first.
	q, err := NewQueue([]Unit{{ID: "wide", Est: 50, Cores: 4}, {ID: "small", Est: 1, Cores: 1}}, CoreBudget(4))
	if err != nil {
		t.Fatal(err)
	}
	room := Room{Budget: 4, Held: []Holding{{3, 10}}}

	// Act
	first, _, _ := q.Pick(room, 0)
	_, _, again := q.Pick(room, 0)

	// Assert
	if first.ID != "small" || again {
		t.Fatalf("the picks answered %q then another (%v), want small alone", first.ID, again)
	}
	q.Done("small", true)
	if head, ok := q.Head(); !ok || head.ID != "wide" {
		t.Fatalf("the head is %q, want the unit it went ahead of", head.ID)
	}
}

// referencePick answers what Pick must, by its rule read plainly: every ready
// unit is looked up and weighed as it runs on the room's budget, and nothing is
// taken.
func referencePick(q *Queue, room Room, now float64) (u Unit, ahead, ok bool) {
	if len(q.ready) == 0 {
		return Unit{}, false, false
	}
	left := room.Left()
	head := q.units[q.index[q.ready[0].id]].unit.On(room.Budget)
	if room.fits(head.Cost(), left) {
		return head, false, true
	}
	if left+coresSlack < MinCores {
		return Unit{}, false, false
	}
	at, spare := room.reserve(head.Cost(), left, now)
	for _, r := range q.ready[1:] {
		u := q.units[q.index[r.id]].unit.On(room.Budget)
		if room.fits(u.Cost(), left) && (now+u.Est <= at || u.Cost() <= spare+coresSlack) {
			return u, true, true
		}
	}
	return Unit{}, false, false
}

func TestQueuePickAnswersAsItsRuleReadPlainly(t *testing.T) {
	const units = 300
	steady := func(budget float64) func(int) float64 { return func(int) float64 { return budget } }
	tests := []struct {
		name string
		// budget is the one in force at pick n.
		budget func(n int) float64
	}{
		{"12 cores", steady(12)},
		{"8 cores", steady(8)},
		{"6 cores", steady(6)},
		{"a budget less than some units use", steady(2)},
		{"a budget that changes at every pick", func(n int) float64 { return []float64{12, 6, 8, 2}[n%4] }},
		{"a budget that shrinks under what runs, and grows back", func(n int) float64 { return []float64{12, 6, 12}[n/100%3] }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a build with half the units behind it, a tenth of them
			// wider on a larger budget, some costed alike and some ended late.
			random := rand.New(rand.NewPCG(1, 2))
			planned := []Unit{{ID: "build", Est: 20, Cores: 2}}
			for i := range units {
				u := Unit{ID: "u" + strconv.Itoa(i), Est: random.ExpFloat64() * 5, Cores: float64(random.IntN(20)) / 4}
				if i%10 == 0 {
					u = abreastUnit(u.ID)
				}
				if i%2 == 0 {
					u.Deps = []string{"build"}
				}
				planned = append(planned, u)
			}
			q, err := NewQueue(planned, CoreBudget(12))
			if err != nil {
				t.Fatal(err)
			}
			type runs struct {
				id   string
				held Holding
			}
			var running []runs
			now, started, wentAhead, waited := 0.0, 0, 0, 0
			for n := 0; started < len(planned) || len(running) > 0; n++ {
				room := Room{Budget: tt.budget(n)}
				for _, r := range running {
					room.Held = append(room.Held, r.held)
				}
				want, wantAhead, wantOK := referencePick(q, room, now)

				// Act
				got, ahead, ok := q.Pick(room, now)

				// Assert
				if !reflect.DeepEqual(got, want) || ahead != wantAhead || ok != wantOK {
					t.Fatalf("pick %d in %+v at %v = %+v, ahead %v, %v; want %+v, ahead %v, %v", n, room, now, got, ahead, ok, want, wantAhead, wantOK)
				}
				if ok {
					started++
					if ahead {
						wentAhead++
					}
					running = append(running, runs{got.ID, Holding{Cores: got.Cost(), Ends: now + got.Est}})
					continue
				}
				waited++
				ended := random.IntN(len(running))
				now = max(now, running[ended].held.Ends)
				q.Done(running[ended].id, true)
				running = append(running[:ended], running[ended+1:]...)
			}
			if wentAhead == 0 || waited == 0 {
				t.Fatalf("%d units went ahead and %d picks found none, want some of each", wentAhead, waited)
			}
		})
	}
}

func TestSimulateABudget(t *testing.T) {
	tests := []struct {
		name  string
		units []Unit
		cores float64
		want  float64
	}{
		{"units run side by side by what they cost, whatever their slots", []Unit{{ID: "a", Est: 2, Cores: 0.5, Slots: 2}, {ID: "b", Est: 2, Cores: 0.5, Slots: 2}}, 1, 2},
		{"a unit wider than the budget runs alone", []Unit{{ID: "w", Est: 3, Cores: 9}, {ID: "a", Est: 2, Cores: 1}}, 4, 5},
		{"a unit that fits goes ahead of one that waits and does not put it off", []Unit{{ID: "a", Est: 5, Cores: 3}, {ID: "w", Est: 4, Cores: 4}, {ID: "b", Est: 3, Cores: 1}}, 4, 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Simulate(tt.units, CoreBudget(tt.cores))

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("makespan = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

// recordedGate is the units a merge gate of 2026-12-25 ran, with nearly every
// suite's changed: how long each took, the cores it used, and the build it
// waited for.
func recordedGate(t *testing.T) []Unit {
	t.Helper()
	f, err := os.Open("testdata/gate-2026-12-25.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var units []Unit
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if strings.HasPrefix(lines.Text(), "#") {
			continue
		}
		fields := strings.Split(lines.Text(), "\t")
		est, estErr := strconv.ParseFloat(fields[0], 64)
		cores, coresErr := strconv.ParseFloat(fields[1], 64)
		if estErr != nil || coresErr != nil {
			t.Fatalf("a recorded unit reads %q", lines.Text())
		}
		u := Unit{ID: strconv.Itoa(len(units)), Est: est, Cores: cores}
		if fields[2] != "-" {
			u.Deps = []string{fields[2]}
		}
		units = append(units, u)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return units
}

// replayed runs units on a budget by the queue's own order, each taking what it
// took, and answers how long they ran, the cores held on average, the seconds
// less than half the budget was held, and the most ever held.
func replayed(t *testing.T, units []Unit, budget float64) (wall, average, underHalf, most float64) {
	t.Helper()
	q, err := NewQueue(units, CoreBudget(budget))
	if err != nil {
		t.Fatal(err)
	}
	type runs struct {
		id    string
		cores float64
		ends  float64
	}
	var running []runs
	now, work := 0.0, 0.0
	for {
		for {
			room := Room{Budget: budget}
			for _, r := range running {
				room.Held = append(room.Held, Holding{Cores: r.cores, Ends: r.ends})
			}
			u, _, ok := q.Pick(room, now)
			if !ok {
				break
			}
			running = append(running, runs{u.ID, u.Cost(), now + u.Est})
		}
		if len(running) == 0 {
			break
		}
		held, first := 0.0, 0
		for i, r := range running {
			held += r.cores
			if r.ends < running[first].ends {
				first = i
			}
		}
		most = max(most, held)
		took := running[first].ends - now
		work += held * took
		if held < budget/2 {
			underHalf += took
		}
		now = running[first].ends
		q.Done(running[first].id, true)
		running = append(running[:first], running[first+1:]...)
	}
	if p := q.Pending(); p != 0 {
		t.Fatalf("%d units never started", p)
	}
	return now, work / now, underHalf, most
}

func TestARecordedGateKeepsItsBudgetFull(t *testing.T) {
	units := recordedGate(t)
	for _, budget := range []float64{12, 8, 6} {
		t.Run(strconv.Itoa(int(budget))+" cores", func(t *testing.T) {
			// Act
			wall, average, underHalf, most := replayed(t, units, budget)

			// Assert
			t.Logf("%d units took %.0fs at %.2f cores on average, %.1fs of it under half, %.2f at most", len(units), wall, average, underHalf, most)
			if most > budget+coresSlack*float64(len(units)) {
				t.Errorf("the units held %.3f cores at once, past the budget", most)
			}
			if average < 0.93*budget {
				t.Errorf("the units held %.2f cores on average, want at least 93%% of the budget", average)
			}
			if underHalf > 0.05*wall {
				t.Errorf("the units held less than half the budget for %.1fs of %.1fs, want at most a twentieth", underHalf, wall)
			}
			if predicted, err := Simulate(units, CoreBudget(budget)); err != nil || math.Abs(predicted-wall) > 1e-6 {
				t.Errorf("Simulate predicted %.3fs, %v; the queue took %.3fs", predicted, err, wall)
			}
		})
	}
}

func TestCapacity(t *testing.T) {
	unit := Unit{Slots: 2, Cores: 3.5}
	tests := []struct {
		name     string
		capacity Capacity
		cost     float64
		abreast  int
		said     string
	}{
		{"a budget of cores costs a unit its cores", CoreBudget(12), 3.5, 3, "12.0 cores"},
		{"a budget narrower than the unit still runs one", CoreBudget(3), 3.5, 1, "3.0 cores"},
		{"a budget it fills exactly", CoreBudget(7), 3.5, 2, "7.0 cores"},
		{"a pool of seats costs a unit its width", SeatPool(11), 2, 5, "11 core slots"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := []any{tt.capacity.Cost(unit), tt.capacity.abreast(unit), tt.capacity.String()}

			// Assert
			if want := []any{tt.cost, tt.abreast, tt.said}; !reflect.DeepEqual(got, want) {
				t.Fatalf("cost, abreast and name = %v, want %v", got, want)
			}
		})
	}
}

func TestPlanRunCutsAGroupToWhatTheBudgetRunsSideBySide(t *testing.T) {
	// Arrange: eight one-second items whose chunks hold two core slots and use
	// one and a half cores.
	var items []Item
	for i := range 8 {
		items = append(items, Item{Name: strconv.Itoa(i), Est: 1})
	}

	// Act
	p, err := PlanRun(nil, []Chunkable{{Group: "it", Suite: "it", Items: items, Overhead: 0.1, Slots: 2, Cores: 1.5}}, CoreBudget(6))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := len(p.Chunks["it"]); got != 4 {
		t.Fatalf("chunks = %d, want the 4 that fit in 6 cores at once", got)
	}
	for _, u := range p.Units {
		if u.Cores != 1.5 {
			t.Fatalf("unit %s is costed %v cores, want its group's 1.5", u.ID, u.Cores)
		}
	}
}

func TestQueuePickSettlesAUnitsWidthByTheRoomItStartsIn(t *testing.T) {
	tests := []struct {
		name    string
		planned Capacity
		units   []Unit
		room    Room
		want    int
		ahead   bool
	}{
		{"planned on the largest budget, started on it", CoreBudget(12), []Unit{abreastUnit("b")}, Room{Budget: 12}, 6, false},
		{"the lid opened since", CoreBudget(12), []Unit{abreastUnit("b")}, Room{Budget: 6}, 3, false},
		{"on battery since", CoreBudget(12), []Unit{abreastUnit("b")}, Room{Budget: 8}, 4, false},
		{"planned on core seats", SeatPool(11), []Unit{abreastUnit("b")}, Room{Budget: 12}, 6, false},
		{"it goes ahead of a unit whose cores stay reserved", CoreBudget(12), []Unit{{ID: "a", Est: 90, Cores: 9}, abreastUnit("b")},
			Room{Budget: 12, Held: []Holding{{Cores: 9, Ends: 30}}}, 6, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			q, err := NewQueue(tt.units, tt.planned)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			u, ahead, ok := q.Pick(tt.room, 0)

			// Assert
			if !ok || u.ID != "b" || u.Abreast != tt.want || ahead != tt.ahead || !reflect.DeepEqual(u, abreastUnit("b").On(tt.room.Budget)) {
				t.Fatalf("Pick = %+v, ahead %v, %v; want b %d abreast, ahead %v", u, ahead, ok, tt.want, tt.ahead)
			}
		})
	}
}

func TestQueuePickWeighsAUnitByTheCoresOfTheWidthItWouldRunAt(t *testing.T) {
	// Arrange: two cores are left, which hold the unit at its own width alone.
	q, err := NewQueue([]Unit{abreastUnit("b")}, CoreBudget(12))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, _, ok := q.Pick(Room{Budget: 12, Held: []Holding{{Cores: 10, Ends: 30}}}, 0)

	// Assert
	if ok {
		t.Fatal("a unit that uses three cores six abreast started in two")
	}
}

func TestSimulateRunsAUnitAtTheWidthItsCapacityGives(t *testing.T) {
	tests := []struct {
		name     string
		capacity Capacity
		want     float64
	}{
		{"the largest budget", CoreBudget(12), 20},
		{"the middle one", CoreBudget(8), 30},
		{"the smallest", CoreBudget(6), 40},
		{"core seats", SeatPool(11), 60},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			units := []Unit{abreastUnit("b")}

			// Act
			got, err := Simulate(units, tt.capacity)
			q, qErr := NewQueue(units, tt.capacity)

			// Assert
			if err != nil || qErr != nil || got != tt.want || q.Priority("b") != tt.want {
				t.Fatalf("Simulate = %v, %v, %v at priority %v; want both %v", got, err, qErr, q.Priority("b"), tt.want)
			}
		})
	}
}
