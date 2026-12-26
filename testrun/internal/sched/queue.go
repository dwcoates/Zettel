// Package sched decides WHAT runs WHEN on the cores the host gives its tests: a
// budget of cores (room.go), or, while the CPU governor is on, a pool of core
// seats.
//
// The model, and every rule the runner obeys on the seats, is here:
//
//   - A Unit is one process that occupies a fixed number of core slots, its
//     WIDTH, for its whole life. Almost every unit is one slot wide, pinned to
//     one core by the suite that builds it (`go test -p 1 -parallel 1`, vitest
//     `--maxWorkers=1`, a single-threaded Emacs). A unit that cannot be pinned
//     to one core (a sandbox container) is capped to exactly its width by its
//     own command line instead. Either way "a unit uses the cores it holds" is
//     a property of the command line, not a hope about it.
//   - A unit starts only when its whole width is free. When the
//     highest-priority ready unit does not fit, nothing narrower overtakes it:
//     the free slots wait for it, so a wide unit can never be starved by a
//     stream of narrow ones.
//   - Units form a DAG through Deps. A unit is READY when every dependency
//     finished successfully; a unit whose dependency failed is CANCELLED, never
//     run, because its input is known to be missing.
//   - Among ready units the one with the highest PRIORITY starts first: the
//     least time the run needs once it starts, which is its own estimate plus
//     the longer of two things that wait on it, the longest estimated chain of
//     units, and all of their work spread over the whole capacity. For independent
//     units that is plain longest-processing-time-first; a build that unblocks
//     a long chain, or hundreds of short units, jumps ahead of a longer leaf.
//     On the chain alone, `daemon:build` (15s, with some 250 short packages
//     behind it) was admitted 134s into a 177s gate (2026-12-23).
//
// The same Queue drives both the real run and Simulate, so the planner's
// predicted makespan is the makespan of the runner's own policy. One thing is
// the runner's alone, on the seats: it takes its next unit before that unit's
// seats are free on the host, so a unit that becomes ready during the wait runs
// after it. On the budget it takes the unit as its cores are granted (Pick).
package sched

import (
	"fmt"
	"slices"
	"sort"
	"sync"
)

// Unit is one schedulable process.
type Unit struct {
	// ID is unique across the whole run.
	ID string
	// Suite is the roster suite the unit belongs to; a suite passes when every
	// one of its units does.
	Suite string
	// Deps are unit IDs that must finish successfully before this one starts.
	Deps []string
	// Est is the estimated wall time in seconds.
	Est float64
	// Slots is how many core slots the unit holds while it runs. Zero is the
	// one-slot unit every pinned process is; a negative width is an error.
	Slots int
	// Cores is how many cores the unit is expected to use while it runs
	// (cores.ExpectedCores: its own measured history, or a default a slot).
	Cores float64
	// Abreast is how many packages the unit's go command works on at a time,
	// where the core budget decides it (Wider); zero is as the unit's own
	// environment pins it, which is how every unit runs on core seats.
	Abreast int
	// Wider are the ways the unit runs on a budget of cores that allows it more
	// than its own, the smallest budget first. Est and Cores are for a run as
	// wide as Slots; each of these has its own.
	Wider []Wider
}

// Wider is one wider way a unit may run, on a budget of at least Budget cores.
type Wider struct {
	Budget  float64
	Abreast int
	Est     float64
	Cores   float64
}

// On is u as it runs on a budget of cores: the widest of Wider the budget
// allows, or u itself. WHO GIVES A UNIT CORES OF A BUDGET GIVES THEM TO THIS, read
// from the budget that lets it start, so no unit runs at a width that another
// budget, or the core seats, would not give it. What it answers has no Wider:
// it is settled.
func (u Unit) On(budget float64) Unit {
	for _, w := range u.Wider {
		if w.Budget <= budget+coresSlack {
			u.Abreast, u.Est, u.Cores = w.Abreast, w.Est, w.Cores
		}
	}
	u.Wider = nil
	return u
}

// checkWider refuses a unit whose wider ways On cannot choose among: each must
// need a larger budget than the one before and be wider, with an estimate and
// cores of its own.
func (u Unit) checkWider() error {
	last := Wider{Budget: 0, Abreast: u.Abreast}
	for _, w := range u.Wider {
		if w.Budget <= last.Budget || w.Abreast <= last.Abreast {
			return fmt.Errorf("sched: unit %q may run %d abreast on %v cores after %d on %v; each wider way needs a larger budget", u.ID, w.Abreast, w.Budget, last.Abreast, last.Budget)
		}
		if w.Est < 0 || w.Cores <= 0 {
			return fmt.Errorf("sched: unit %q has no estimate of its run %d abreast (%vs on %v cores)", u.ID, w.Abreast, w.Est, w.Cores)
		}
		last = w
	}
	return nil
}

// Cost is what the unit takes of a budget of cores (MinCores at least).
func (u Unit) Cost() float64 { return max(u.Cores, MinCores) }

// Width is how many slots the unit holds while it runs.
func (u Unit) Width() int { return max(u.Slots, 1) }

// CheckWidths refuses a unit wider than the n slots a run has: it could
// never start, and the run would end with it silently unrun.
func CheckWidths(units []Unit, n int) error {
	for _, u := range units {
		if u.Slots < 0 {
			return fmt.Errorf("sched: unit %q has a negative width %d", u.ID, u.Slots)
		}
		if u.Width() > n {
			return fmt.Errorf("sched: unit %q needs %d core slots but this host has only %d", u.ID, u.Width(), n)
		}
	}
	return nil
}

// Queue hands out ready units in priority order and tracks completion. The
// runner's loop records completions while its ask for cores picks a unit on
// another goroutine, so every method holds mu.
type Queue struct {
	mu        sync.Mutex
	units     map[string]Unit
	priority  map[string]float64
	waiting   map[string]int      // unfinished dependency count
	dependent map[string][]string // dep -> units that wait on it
	ready     readyList
	started   map[string]bool
	finished  map[string]bool
	cancelled map[string]bool
}

// NewQueue validates the DAG and computes every unit's priority on a run
// planned for capacity. An unknown dependency, a duplicate ID or a cycle is a planning bug, and is
// returned as an error the caller must fail the run on.
func NewQueue(units []Unit, capacity Capacity) (*Queue, error) {
	if capacity.Size <= 0 {
		return nil, fmt.Errorf("sched: a queue orders its units for some capacity, got %v", capacity.Size)
	}
	q := &Queue{
		units:     map[string]Unit{},
		priority:  map[string]float64{},
		waiting:   map[string]int{},
		dependent: map[string][]string{},
		started:   map[string]bool{},
		finished:  map[string]bool{},
		cancelled: map[string]bool{},
	}
	for _, u := range units {
		if u.ID == "" {
			return nil, fmt.Errorf("sched: a unit of suite %q has no ID", u.Suite)
		}
		if _, dup := q.units[u.ID]; dup {
			return nil, fmt.Errorf("sched: duplicate unit ID %q", u.ID)
		}
		if u.Est < 0 {
			return nil, fmt.Errorf("sched: unit %q has a negative estimate %v", u.ID, u.Est)
		}
		if u.Slots < 0 {
			return nil, fmt.Errorf("sched: unit %q has a negative width %d", u.ID, u.Slots)
		}
		if err := u.checkWider(); err != nil {
			return nil, err
		}
		q.units[u.ID] = u
	}
	for _, u := range units {
		for _, d := range u.Deps {
			if _, ok := q.units[d]; !ok {
				return nil, fmt.Errorf("sched: unit %q depends on unknown unit %q", u.ID, d)
			}
			q.dependent[d] = append(q.dependent[d], u.ID)
		}
		q.waiting[u.ID] = len(u.Deps)
	}
	if err := q.computePriorities(units, capacity); err != nil {
		return nil, err
	}
	for _, u := range units {
		if q.waiting[u.ID] == 0 {
			q.makeReady(u.ID)
		}
	}
	return q, nil
}

// computePriorities sets each unit's priority (the package comment), counting
// the work behind it over capacity, and detects cycles. Each unit counts as it
// runs on that capacity (Capacity.Unit).
func (q *Queue) computePriorities(planned []Unit, capacity Capacity) error {
	units := make([]Unit, len(planned))
	for i, u := range planned {
		units[i] = capacity.Unit(u)
	}
	index := make(map[string]int, len(units))
	for i, u := range units {
		index[u.ID] = i
	}
	dependents := make([][]int, len(units))
	for i, u := range units {
		for _, d := range q.dependent[u.ID] {
			dependents[i] = append(dependents[i], index[d])
		}
	}
	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]int, len(units))
	priority := make([]float64, len(units))
	// seen marks the units already counted behind the unit it holds the number
	// of, so work reached along two chains is counted once.
	seen := make([]int, len(units))
	for i := range seen {
		seen[i] = -1
	}
	var behind func(of, i int) float64
	behind = func(of, i int) float64 {
		work := 0.0
		for _, d := range dependents[i] {
			if seen[d] == of {
				continue
			}
			seen[d] = of
			work += units[d].Est*capacity.Cost(units[d]) + behind(of, d)
		}
		return work
	}
	var visit func(i int) error
	visit = func(i int) error {
		switch state[i] {
		case done:
			return nil
		case visiting:
			return fmt.Errorf("sched: dependency cycle through unit %q", units[i].ID)
		}
		state[i] = visiting
		longest := 0.0
		for _, d := range dependents[i] {
			if err := visit(d); err != nil {
				return err
			}
			longest = max(longest, priority[d])
		}
		// A leaf has nothing behind it, and a unit with one dependent has
		// that dependent's whole tail in its priority already.
		if len(dependents[i]) > 1 {
			longest = max(longest, behind(i, i)/capacity.Size)
		}
		priority[i] = units[i].Est + longest
		state[i] = done
		return nil
	}
	for i := range units {
		if err := visit(i); err != nil {
			return err
		}
	}
	for i, u := range units {
		q.priority[u.ID] = priority[i]
	}
	return nil
}

// readyUnit is a ready unit as the ready list orders it.
type readyUnit struct {
	id       string
	priority float64
}

// readyList holds the ready units in the order they start in: highest priority
// first, ties by ID so a plan is deterministic. A unit is put in its place as
// it becomes ready, because the planner simulates a whole run for every
// chunking it weighs, and sorting the list at every completion was a third of
// its CPU (2026-12-23); it stays in order because Pick reads past its head.
type readyList []readyUnit

// startsBefore orders two ready units.
func startsBefore(a, b readyUnit) int {
	switch {
	case a.priority > b.priority:
		return -1
	case a.priority < b.priority:
		return 1
	case a.id < b.id:
		return -1
	case a.id > b.id:
		return 1
	}
	return 0
}

// makeReady puts id among the ready units.
func (q *Queue) makeReady(id string) {
	u := readyUnit{id: id, priority: q.priority[id]}
	at, _ := slices.BinarySearchFunc(q.ready, u, startsBefore)
	q.ready = slices.Insert(q.ready, at, u)
}

// take starts the ready unit at index i.
func (q *Queue) take(i int) Unit {
	u := q.units[q.ready[i].id]
	q.ready = slices.Delete(q.ready, i, i+1)
	q.started[u.ID] = true
	return u
}

// Priority is a unit's priority (the package comment).
func (q *Queue) Priority(id string) float64 { return q.priority[id] }

// Head is the highest-priority ready unit, which it does not start.
func (q *Queue) Head() (Unit, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ready) == 0 {
		return Unit{}, false
	}
	return q.units[q.ready[0].id], true
}

// Next takes the highest-priority ready unit if it fits in free slots, at its
// own width (never one of its Wider ways, which are a core budget's). It
// returns false when nothing is ready or when that unit is wider than free:
// the caller then waits for a unit to finish, never starts a narrower one.
func (q *Queue) Next(free int) (Unit, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ready) == 0 || q.units[q.ready[0].id].Width() > free {
		return Unit{}, false
	}
	return q.take(0), true
}

// Done records a started unit's outcome. A success may make dependents ready;
// a failure cancels every unit downstream of it, which Done returns so the
// caller can report each one.
func (q *Queue) Done(id string, ok bool) []Unit {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.started[id] || q.finished[id] {
		panic(fmt.Sprintf("sched: Done(%q) for a unit that is not running", id))
	}
	q.finished[id] = true
	if ok {
		for _, d := range q.dependent[id] {
			q.waiting[d]--
			if q.waiting[d] == 0 && !q.cancelled[d] {
				q.makeReady(d)
			}
		}
		return nil
	}
	var cancelled []Unit
	var cancel func(id string)
	cancel = func(id string) {
		for _, d := range q.dependent[id] {
			if q.cancelled[d] {
				continue
			}
			q.cancelled[d] = true
			cancelled = append(cancelled, q.units[d])
			cancel(d)
		}
	}
	cancel(id)
	sort.Slice(cancelled, func(i, j int) bool { return cancelled[i].ID < cancelled[j].ID })
	return cancelled
}

// Pending is how many units have neither finished nor been cancelled.
func (q *Queue) Pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for id := range q.units {
		if !q.finished[id] && !q.cancelled[id] {
			n++
		}
	}
	return n
}
