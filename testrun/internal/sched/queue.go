// Package sched decides WHAT runs WHEN on a fixed number of core slots.
//
// The model, and every rule the runner obeys, is here:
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
//     units, and all of their work spread over every slot. For independent
//     units that is plain longest-processing-time-first; a build that unblocks
//     a long chain, or hundreds of short units, jumps ahead of a longer leaf.
//     On the chain alone, `daemon:build` (15s, with some 250 short packages
//     behind it) was admitted 134s into a 177s gate (2026-12-23).
//
// The same Queue drives both the real run and Simulate, so the planner's
// predicted makespan is the makespan of the runner's own policy. One thing is
// the runner's alone: it takes its next unit before that unit's seats are free
// on the host, so a unit that becomes ready during the wait runs after it.
package sched

import (
	"container/heap"
	"fmt"
	"sort"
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
}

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

// Queue hands out ready units in priority order and tracks completion.
type Queue struct {
	units     map[string]Unit
	priority  map[string]float64
	waiting   map[string]int      // unfinished dependency count
	dependent map[string][]string // dep -> units that wait on it
	ready     readyHeap
	started   map[string]bool
	finished  map[string]bool
	cancelled map[string]bool
}

// NewQueue validates the DAG and computes every unit's priority on a run
// planned for slots slots. An
// unknown dependency, a duplicate ID or a cycle is a planning bug, and is
// returned as an error the caller must fail the run on.
func NewQueue(units []Unit, slots int) (*Queue, error) {
	if slots < 1 {
		return nil, fmt.Errorf("sched: a queue orders its units for at least one slot, got %d", slots)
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
	if err := q.computePriorities(units, slots); err != nil {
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
// the work behind it over slots, and detects cycles.
func (q *Queue) computePriorities(units []Unit, slots int) error {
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
			work += units[d].Est*float64(units[d].Width()) + behind(of, d)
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
			longest = max(longest, behind(i, i)/float64(slots))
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

// readyUnit is a ready unit as the ready heap orders it.
type readyUnit struct {
	id       string
	priority float64
}

// readyHeap holds the ready units, highest priority first; ties break on ID so
// a plan is deterministic. It is a heap because the planner simulates a whole
// run for every chunking it weighs, and sorting the ready list at every
// completion was a third of its CPU (2026-12-23).
type readyHeap []readyUnit

func (h readyHeap) Len() int { return len(h) }
func (h readyHeap) Less(i, j int) bool {
	if h[i].priority != h[j].priority {
		return h[i].priority > h[j].priority
	}
	return h[i].id < h[j].id
}
func (h readyHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *readyHeap) Push(x any)   { *h = append(*h, x.(readyUnit)) }
func (h *readyHeap) Pop() any {
	old := *h
	u := old[len(old)-1]
	*h = old[:len(old)-1]
	return u
}

// makeReady puts id among the ready units.
func (q *Queue) makeReady(id string) {
	heap.Push(&q.ready, readyUnit{id: id, priority: q.priority[id]})
}

// Priority is a unit's priority (the package comment).
func (q *Queue) Priority(id string) float64 { return q.priority[id] }

// Next pops the highest-priority ready unit if it fits in free slots. It
// returns false when nothing is ready or when that unit is wider than free:
// the caller then waits for a unit to finish, never starts a narrower one.
func (q *Queue) Next(free int) (Unit, bool) {
	if len(q.ready) == 0 {
		return Unit{}, false
	}
	u := q.units[q.ready[0].id]
	if u.Width() > free {
		return Unit{}, false
	}
	heap.Pop(&q.ready)
	q.started[u.ID] = true
	return u, true
}

// Done records a started unit's outcome. A success may make dependents ready;
// a failure cancels every unit downstream of it, which Done returns so the
// caller can report each one.
func (q *Queue) Done(id string, ok bool) []Unit {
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
	n := 0
	for id := range q.units {
		if !q.finished[id] && !q.cancelled[id] {
			n++
		}
	}
	return n
}
