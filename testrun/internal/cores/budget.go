package cores

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"zettel/logging/hostpower"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
)

// THE CORE BUDGET (owner ruling, 2026-12-25): while the CPU governor is off,
// the tests of every run on the host together hold a fixed number of cores,
// which the machine's setup sets, and a unit starts when the cores it is
// expected to use (ExpectedCores) fit what is left of it. It replaces a share
// of the core seats, under which a unit held one or two seats whatever it
// used, so the tests used 6 of 16 cores on average and anything from 0 to 12
// (three gates, 2026-12-25). While the governor is on, the core seats and its
// admission hold instead (governor.go).
//
// IT IS FIXED, NOT A GOVERNOR. The budget never follows the host's load: only
// the setup changes it, read again at every ask, so unplugging the machine or
// opening its lid changes it for the next unit that starts, and a running unit
// is never paused.
//
// NO TWO RUNS CAN TAKE THE SAME CORES. A unit holds a budget seat
// (seats.Pool.Admit) that names its cores. A taker reads every held seat and
// takes its own in one step, under a lock of the kernel's that one process on
// the host holds at a time, and the kernel lets a dead run's seats go.
//
// WHICH UNIT STARTS is decided in that same step, by the run (Ask), so a unit
// that became ready while the run waited is weighed with the rest. Each seat
// states when its unit is expected to end, by which a unit too big for what is
// left has its cores reserved (sched.Queue.Pick).

// The budget by the machine's setup, in cores of a host of BudgetHostCores.
// This table is its one home: a number changed here changes everything sized
// by it.
const (
	// PluggedInBudget is on AC power, with the lid closed and the machine
	// kept awake (persistent Wi-Fi).
	PluggedInBudget = 12
	// BatteryBudget is on battery, with the lid closed and the machine kept
	// awake.
	BatteryBudget = 8
	// LidOpenBudget is with the lid open, plugged in or not.
	LidOpenBudget = 6

	// BudgetHostCores is the host the budgets are stated for: one with other
	// than 16 cores has the same shares of them.
	BudgetHostCores = 16
)

// Budget is the tests' core budget on a host of numCPU cores with p's setup.
func (p HostPower) Budget(numCPU int) float64 {
	budget := LidOpenBudget
	switch {
	case p.LidClosedAwake && p.Source == hostpower.PowerAC:
		budget = PluggedInBudget
	case p.LidClosedAwake:
		budget = BatteryBudget
	}
	return float64(budget) * float64(numCPU) / BudgetHostCores
}

// setup names what of p the budget follows.
func (p HostPower) setup() string {
	if !p.LidClosedAwake {
		return "the lid open"
	}
	return fmt.Sprintf("%s power and the lid closed under persistent Wi-Fi", p.Source)
}

// InForce is what holds the tests at one moment: the CPU governor, or a budget
// of cores.
type InForce struct {
	Governed bool
	// Budget is the cores the tests hold together while not Governed, and Why
	// what sets it.
	Budget float64
	Why    string
}

// Capacity is what a run plans on while f is in force: the budget, or the pool
// of core seats, which hold back an unknown number (each second's CPU says).
func (f InForce) Capacity(seats int) sched.Capacity {
	if f.Governed {
		return sched.SeatPool(seats)
	}
	return sched.CoreBudget(f.Budget)
}

// Said names f for the log.
func (f InForce) Said() string {
	if f.Governed {
		return fmt.Sprintf("the CPU governor holds %s", LimitsSaid())
	}
	return fmt.Sprintf("the tests hold up to %.1f cores together, with %s", f.Budget, f.Why)
}

// ReadInForce answers what reads what is in force on a host of numCPU cores:
// off reads whether the user has turned the CPU governor off, and power the
// machine's setup, whose energy mode the budget does not follow.
func ReadInForce(numCPU int, off func() (bool, error), power func() (HostPower, error)) func() (InForce, error) {
	return func() (InForce, error) {
		isOff, err := off()
		if err != nil {
			return InForce{}, fmt.Errorf("read whether the user has turned the CPU governor off: %w", err)
		}
		if !isOff {
			return InForce{Governed: true}, nil
		}
		p, err := power()
		if err != nil {
			return InForce{}, fmt.Errorf("read the machine's setup: %w", err)
		}
		return InForce{Budget: p.Budget(numCPU), Why: p.setup()}, nil
	}
}

// WholeHost is what an ungoverned run (UngovernedEnv) is held to: every core of
// the host, whatever its setup.
func WholeHost(numCPU int) func() (InForce, error) {
	return func() (InForce, error) {
		return InForce{Budget: float64(numCPU), Why: "the run told to use the whole host"}, nil
	}
}

// budgetPool is the budget seats under dir on a host of numCPU cores: as many
// as units of the least cost fill the whole host, so the cores always run out
// before the seats do, whatever the setup.
func budgetPool(dir string, numCPU int) seats.Pool {
	return seats.Pool{Dir: dir, Prefix: "budget", N: int(float64(numCPU) / sched.MinCores), What: "core budget"}
}

// perCore is a budget seat's Size: a unit's cores in thousandths.
const perCore = 1000

// holding is what the holder of a budget seat states.
func holding(h seats.Holder) sched.Holding {
	ends := math.Inf(1)
	if h.Ends != 0 {
		ends = float64(h.Ends) / 1000
	}
	return sched.Holding{Cores: float64(h.Size) / perCore, Ends: ends}
}

// seconds is t on the clock holdings end on.
func seconds(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

// budgetHand is what a Host remembers between its asks of the budget, for what
// it says.
type budgetHand struct {
	// place is the run's between its asks (Host.Next).
	place seats.Place
	mu    sync.Mutex
	// said is what was last said to be in force; failed the failure last said,
	// empty once a read succeeds.
	said   InForce
	failed string
}

// unreadable says, once per cause, that no unit starts until what the budget is
// decided on can be read.
func (h Host) unreadable(err error) {
	h.hand.mu.Lock()
	defer h.hand.mu.Unlock()
	if h.hand.failed == err.Error() {
		return
	}
	h.hand.failed = err.Error()
	h.Log.Errorf("core budget: no test unit of this run starts until it can %v", err)
}

// inForce says f when it differs from what was said last, and once it can be
// read again.
func (h Host) inForce(f InForce) {
	h.hand.mu.Lock()
	defer h.hand.mu.Unlock()
	if h.hand.said == f && h.hand.failed == "" {
		return
	}
	h.hand.failed = ""
	h.hand.said = f
	h.Log.Infof("core budget: %s", f.Said())
}

// errGoverned ends an ask of the budget: the CPU governor is on.
var errGoverned = errors.New("the CPU governor is on")

// errNotGoverned ends an ask of the core seats: the CPU governor is off, or
// cannot be read to be on.
var errNotGoverned = errors.New("the CPU governor is off")

// room is the budget f with every holding on the host: the budget seats held,
// and every unit that started without one. Those are the units that hold core
// seats, started before the governor was turned off or by a run of an earlier
// testrun, whose end nobody states.
func (h Host) room(f InForce, held []seats.Holder) (sched.Room, error) {
	room := sched.Room{Budget: f.Budget}
	for _, s := range held {
		room.Held = append(room.Held, holding(s))
	}
	records, err := readLedger(h.Pool.Dir)
	if err != nil {
		return sched.Room{}, err
	}
	for _, r := range records {
		if !r.Started.IsZero() && !r.Budget {
			room.Held = append(room.Held, sched.Holding{Cores: max(r.Cores, sched.MinCores), Ends: math.Inf(1)})
		}
	}
	return room, nil
}

// nextOfBudget takes the cores of the run's next unit, asked for at asked, from
// the budget, or answers errGoverned once the governor is on.
func (h Host) nextOfBudget(a Ask, asked time.Time, place *seats.Place) (Grant, error) {
	// A governed run never joins the budget's line. What cannot be read is said,
	// and waited for, by the check below.
	if f, err := h.InForce(); err == nil && f.Governed {
		return Grant{}, errGoverned
	}
	var unit sched.Unit
	var picked, ahead, waited bool
	// blind is why nothing could be decided, nil once it could.
	var blind error
	var room sched.Room
	seat, err := place.Admit(h.budget, seats.Admission{
		Me: seats.Holder{Pid: h.Pid, Rank: h.Rank},
		Check: func(held []seats.Holder, me *seats.Holder) (seats.Why, error) {
			f, err := h.InForce()
			if blind = err; err != nil {
				h.unreadable(err)
				return seats.Refused, nil
			}
			if f.Governed {
				return seats.Refused, errGoverned
			}
			room, err = h.room(f, held)
			if blind = err; err != nil {
				h.unreadable(err)
				return seats.Refused, nil
			}
			h.inForce(f)
			now := seconds(h.Now())
			if unit, ahead, picked = a.Budget(room, now); !picked {
				return seats.Refused, nil
			}
			me.Size = int(math.Round(unit.Cost() * perCore))
			if !math.IsInf(unit.Est, 1) {
				me.Ends = int64((now + unit.Est) * 1000)
			}
			return seats.Granted, nil
		},
		Waiting: func(w seats.Wait) error {
			if waited {
				return nil
			}
			waited = true
			why := fmt.Sprintf("%.1f of %.1f cores are left", room.Left(), room.Budget)
			switch {
			case w.Why == seats.Outranked:
				why = "behind a run that outranks this one"
			case w.Why == seats.InLine:
				why = fmt.Sprintf("behind %d other(s) of this run's rank", w.Ahead)
			case blind != nil:
				why = "until what the budget is decided on can be read"
			}
			h.Log.Infof("core budget: unit %s waits (%s; this run ranks %d)", a.Head(), why, h.Rank)
			return nil
		},
		// The setup, and what a run of an earlier testrun holds, change with
		// no seat let go.
		Recheck: func() <-chan time.Time { return h.after(Tick) },
		Wake:    a.Changed,
		Cut:     h.Cut,
	})
	if errors.Is(err, errGoverned) {
		return Grant{}, err
	}
	if err != nil {
		if picked {
			return Grant{Unit: unit}, fmt.Errorf("hold %.1f cores of the budget for unit %s: %w", unit.Cost(), unit.ID, err)
		}
		return Grant{}, fmt.Errorf("hold the core budget for unit %s: %w", a.Head(), err)
	}
	g := Grant{Unit: unit}
	// The seat is taken and its cores counted, so the next run may ask, unless
	// this one has cores reserved.
	if !ahead {
		if err := place.LetNext(); err != nil {
			return g, errors.Join(fmt.Errorf("let the next run ask for the core budget after %s: %w", unit.ID, err), seat.Release())
		}
	}
	started := h.Now()
	rec := UnitRecord{Unit: unit.ID, Rank: h.Rank, Width: unit.Width(), Cores: unit.Cost(), Tag: UnitTag(h.Pid, unit.ID), Asked: asked, Started: started, Budget: true}
	path, err := h.ledger.post(rec)
	if err != nil {
		return g, errors.Join(fmt.Errorf("state unit %s on the core ledger: %w", unit.ID, err), seat.Release())
	}
	h.wake(unit.ID)
	h.admitted.add(Admission{Unit: unit.ID, Tag: rec.Tag, Asked: asked, Admitted: started})
	if waited {
		h.Log.Infof("core budget: unit %s took %.1f cores after %s", unit.ID, unit.Cost(), started.Sub(asked).Round(time.Millisecond))
	}
	g.Release = func() error { return h.unlist(unit.ID, path, seat.Release()) }
	return g, nil
}
