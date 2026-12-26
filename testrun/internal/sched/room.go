package sched

import (
	"cmp"
	"fmt"
	"math"
	"slices"
)

// THE CORE BUDGET'S ORDER. While the tests are held to a budget of cores
// (cores.HostPower.Budget), a unit starts when the cores it is expected to use
// fit what is left of it, and Pick chooses which:
//
//   - The highest-priority ready unit starts as soon as it fits.
//   - While it does not fit, THE CORES IT NEEDS ARE RESERVED for the moment
//     the running units are expected to have given back enough of them, and a
//     lower unit starts meanwhile only if it cannot put that moment off: it is
//     expected to have ended by then, or it fits beside the reserved unit.
//   - While nothing runs, the highest-priority unit starts whatever it costs,
//     so one that costs more than the budget runs alone.
//
// NO UNIT STARVES. Only units of the same queue go ahead of a reserved one, and
// a queue is finite: a run whose unit is reserved keeps its turn until that unit
// has started (cores.Host.Next), so no other run of its rank or a worse one
// takes the cores in between. A better rank does go first.
//
// Measured on three recorded gates of about 950 units (2026-12-25), replayed
// at 12 cores: 172 to 184s at 11.7 to 11.8 cores, against 193 to 202s when
// nothing may go ahead, and 189 to 200s, with up to 21s under half the budget,
// when anything that fits may.

// MinCores is the least a unit is costed: one measured at next to nothing
// still starts processes and holds memory, and the budget is what bounds how
// many run at once.
const MinCores = 0.25

// coresSlack forgives the rounding of a sum of cores.
const coresSlack = 1e-6

// Holding is one unit that runs on the host: the cores it is costed, and when
// it is expected to end, in seconds on the clock Pick is asked on; +Inf when
// nobody knows.
type Holding struct {
	Cores float64
	Ends  float64
}

// Room is the budget in force and what of it is held.
type Room struct {
	Budget float64
	Held   []Holding
}

// Left is the cores nobody holds, below zero after the budget shrank under
// the units that run.
func (r Room) Left() float64 {
	left := r.Budget
	for _, h := range r.Held {
		left -= h.Cores
	}
	return left
}

// Fits is whether u may start in r.
func (r Room) Fits(u Unit) bool { return r.fits(u.Cost(), r.Left()) }

// fits is whether a unit of cores may start in what is left: always while
// nothing runs.
func (r Room) fits(cores, left float64) bool {
	return len(r.Held) == 0 || cores <= left+coresSlack
}

// reserve answers when a unit of cores, which does not fit what is left, is
// expected to, and how many cores are then left beside it. A unit costed past
// the whole budget waits for every holding to end.
func (r Room) reserve(cores, left, now float64) (at, spare float64) {
	held := slices.Clone(r.Held)
	slices.SortFunc(held, func(a, b Holding) int { return cmp.Compare(a.Ends, b.Ends) })
	at = now
	for _, h := range held {
		left += h.Cores
		// One past its expected end is expected to end now.
		at = max(at, h.Ends)
		if cores <= left+coresSlack {
			return at, left - cores
		}
	}
	return at, 0
}

// Pick takes the unit that starts next in ROOM at NOW from the ready ones, or
// answers not OK when each must wait. AHEAD is whether it goes ahead of a unit
// whose cores stay reserved. Each unit is weighed, and answered, as it runs on
// ROOM's budget (Unit.On).
func (q *Queue) Pick(room Room, now float64) (u Unit, ahead, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ready) == 0 {
		return Unit{}, false, false
	}
	q.weighOn(room.Budget)
	left := room.Left()
	head := q.ready[0]
	if room.fits(head.cost, left) {
		return q.take(0).On(room.Budget), false, true
	}
	if left+coresSlack < MinCores {
		return Unit{}, false, false
	}
	// When the head's cores are given back is worked out once a unit fits what is
	// left, since a pick that none fits has no use for it.
	reserved, at, spare := false, 0.0, 0.0
	for i := 1; i < len(q.ready); i++ {
		r := &q.ready[i]
		if !room.fits(r.cost, left) {
			continue
		}
		if !reserved {
			at, spare = room.reserve(head.cost, left, now)
			reserved = true
		}
		if now+r.est <= at || r.cost <= spare+coresSlack {
			return q.take(i).On(room.Budget), true, true
		}
	}
	return Unit{}, false, false
}

// Capacity is what a run's units share, as a plan simulates it: a budget of
// cores, each unit costed the cores it is expected to use, or, while the CPU
// governor is on, core seats, each unit costed its width and none starting
// ahead of a wider one that waits.
type Capacity struct {
	Size float64
	// Seats is whether Size counts core seats.
	Seats bool
}

// CoreBudget is a capacity of cores.
func CoreBudget(cores float64) Capacity { return Capacity{Size: cores} }

// SeatPool is a capacity of n core seats.
func SeatPool(n int) Capacity { return Capacity{Size: float64(n), Seats: true} }

// String names the capacity for the log.
func (c Capacity) String() string {
	if c.Seats {
		return fmt.Sprintf("%.0f core slots", c.Size)
	}
	return fmt.Sprintf("%.1f cores", c.Size)
}

// Unit is u as it runs on the capacity: at its own width on core seats, and as
// wide as a budget of cores allows it (Unit.On).
func (c Capacity) Unit(u Unit) Unit {
	if c.Seats {
		return u
	}
	return u.On(c.Size)
}

// Cost is what u takes of the capacity while it runs.
func (c Capacity) Cost(u Unit) float64 {
	if c.Seats {
		return float64(u.Width())
	}
	return u.Cost()
}

// abreast is how many units of u's cost run side by side, and never none: one
// wider than a budget of cores runs alone.
func (c Capacity) abreast(u Unit) int {
	return max(1, int(math.Floor(c.Size/c.Cost(u)+coresSlack)))
}
