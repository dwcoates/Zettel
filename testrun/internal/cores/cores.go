// Package cores is the cores the host gives its tests, shared by every test
// run on it, however many overlap. One of two things holds them, as the user
// has the CPU governor on or off. While it is off, a fixed budget of cores,
// which the machine's setup sets (budget.go). While it is on, the pool of core
// seats, and the governor (governor.go), which admits each unit only while the
// tests stay within their target, a share of the host, and the whole host
// within its ceiling, a larger one, both following the host's power (Limits)
// (owner rulings 2026-10-20, 2026-10-23, 2026-10-26
// and 2026-11-13: overlapping runs drove the whole host past 100%, a fixed
// share of the cores still let the host pass 90% while the rest of it was
// busy, and a cap on the whole host let the owner's other work eat the
// tests' share).
//
// THE GOVERNOR'S POOL IS OF CORE SEATS, ONE PER CORE, SHARED BY EVERY
// RUN. A unit takes as many seats as it holds core slots (its width) before it
// starts and gives them back when it exits, so the sum of the widths of every
// running unit on the host never exceeds the pool. That is a property of the
// kernel's locks (package seats), not a hope about how many runs overlap: a
// fourth run arriving while three are going waits for seats rather than
// adding its cores to theirs. A run that dies drops its seats with its locks.
package cores

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"zettel/logging/clock"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
)

// DefaultDir is where the host's core seats live; every run on the host
// shares it.
const DefaultDir = "/tmp/zettel-test-cores"

// NestedEnv marks a unit's process tree as holding core seats. A test run
// started inside a unit would take seats from the pool its own enclosing unit
// already holds part of, and could wait forever on its own ancestor; Check
// refuses that run instead.
const NestedEnv = "ZETTEL_TEST_CORE_SEATS_HELD"

// PoolSeats is the size of the host's pool of core seats: the highest target the tests may
// average (ClosedLidLimits) of numCPU rounded down, all a run may hold on an
// otherwise idle host. The pool is sized once for every run sharing it, so
// it is sized for the highest target, and the governor holds back the seats
// the limits in force leave. A host too small to budget a single core is
// refused, never adjusted.
func PoolSeats(numCPU int) (int, error) {
	n := numCPU * ClosedLidLimits.Target / 100
	if n < 1 {
		return 0, fmt.Errorf("this host has %d cores; tests may hold %d%% of them, which is not one whole core", numCPU, ClosedLidLimits.Target)
	}
	return n, nil
}

// Check refuses a run started inside another run's unit (NestedEnv set).
func Check(getenv func(string) string) error {
	if v := getenv(NestedEnv); v != "" {
		return fmt.Errorf("this test run was started inside another run's unit (%s=%s); a nested run would wait on core seats its own ancestor holds", NestedEnv, v)
	}
	return nil
}

// EnvBackground is the marker bin/background.sh exports to every test run:
// nice-<niceness>, the niceness the run was demoted to.
const EnvBackground = "ZETTEL_BACKGROUND_PRIORITY"

// Rank is this run's priority among the runs sharing the host's cores: its
// niceness, as bin/background.sh demoted it (the merge queue's gate 10, a
// run its lead asks for 11, a run of a workspace whose merge the queue works on
// 12, every other run 19). A lower rank gathers first
// (seats.Pool.TakeN), so the order nice gives the runs' CPU is the order they
// get cores in. A run without the marker never got here through
// bin/background.sh, and is refused.
func Rank(getenv func(string) string) (int, error) {
	v := getenv(EnvBackground)
	n, err := strconv.Atoi(strings.TrimPrefix(v, "nice-"))
	if !strings.HasPrefix(v, "nice-") || err != nil || n < 0 {
		return 0, fmt.Errorf("%s=%q is not the nice-<niceness> bin/background.sh sets; a test run ranks for the host's cores by it", EnvBackground, v)
	}
	return n, nil
}

// UngovernedEnv is the marker the daemon sets on a test run the user asked to
// run ungoverned (the daemon's merge.TestUngovernedEnv, the same name): "1"
// gives the run a budget of every core of the host (WholeHost) in a pool of its
// own, with no CPU governor. Any other value is refused, never read as unset.
const UngovernedEnv = "ZETTEL_TEST_UNGOVERNED"

// Plan is how one run holds the host's cores: how many core seats its pool
// has, the directory its cores are held in, and whether it shares them, and so
// obeys the user's governor or budget.
type Plan struct {
	Seats  int
	Dir    string
	Shared bool
}

// PlanFor answers the run's Plan. An ordinary run shares SHAREDDIR with every
// other run on the host. An ungoverned one (UngovernedEnv) holds the whole host
// from OWNDIR, which no other run shares, so nothing another run holds can wait
// it.
func PlanFor(getenv func(string) string, numCPU int, sharedDir, ownDir string) (Plan, error) {
	seats, err := PoolSeats(numCPU)
	if err != nil {
		return Plan{}, err
	}
	switch v := getenv(UngovernedEnv); v {
	case "":
		return Plan{Seats: seats, Dir: sharedDir, Shared: true}, nil
	case "1":
		return Plan{Seats: seats, Dir: ownDir}, nil
	default:
		return Plan{}, fmt.Errorf("%s=%q is not the \"1\" the daemon sets on an ungoverned run", UngovernedEnv, v)
	}
}

// Logger is what Host says on.
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Host hands out the host's cores.
type Host struct {
	// Pool is the core seats, which the units hold while the governor is on.
	Pool seats.Pool
	// InForce reads what holds the tests: the governor, or a budget of cores.
	InForce func() (InForce, error)
	// Rank is this run's (Rank).
	Rank int
	// Pid is this run's process, which names its units' tags (UnitTag).
	Pid int
	Log Logger
	Now func() time.Time
	// Cut closes once the run is cut: a wait for cores ends then, none are
	// taken after it, and Next and Hold answer seats.ErrCut. A nil Cut never
	// closes.
	Cut <-chan struct{}
	// WaitingForCPU, when set, is told a unit begins to wait while the CPU
	// governor holds units back, and CPUWaitEnded when it has its seats.
	WaitingForCPU func(id string, state CPUState)
	CPUWaitEnded  func(id string, waited time.Duration)
	// budget is the budget seats, held while the governor is off.
	budget   seats.Pool
	after    func(time.Duration) <-chan time.Time
	hand     *budgetHand
	ledger   *ledger
	admitted *admissions
}

// NewHost is the cores of a host of numCPU cores held in p's directory, taken
// at rank by the run whose process is pid, while inForce says what holds them.
func NewHost(p Plan, numCPU, rank, pid int, inForce func() (InForce, error), log Logger) Host {
	return Host{Pool: seats.Pool{Dir: p.Dir, Prefix: "core", N: p.Seats, What: "core"}, InForce: inForce, Rank: rank, Pid: pid, Log: log, Now: time.Now,
		budget: budgetPool(p.Dir, numCPU), after: clock.System{}.After, hand: &budgetHand{}, ledger: &ledger{dir: p.Dir}, admitted: &admissions{}}
}

// Ask is a run's ask for the cores of its next unit, whichever that is once
// there are cores for it.
type Ask struct {
	// Budget answers the unit that starts in room at now, as it runs on that
	// room's budget (sched.Queue.Pick),
	// not ok when each must wait, and whether it goes ahead of one whose cores
	// stay reserved. It is asked while no other taker on the host
	// can take cores, and the unit it answers is taken.
	Budget func(room sched.Room, now float64) (u sched.Unit, ahead, ok bool)
	// Seats answers the unit that waits for its core seats next while the
	// governor is on, false when none may until a unit of the run ends.
	Seats func() (sched.Unit, bool)
	// Head names the unit the ask is for as far as it is known, for the log.
	Head func() string
	// Lone is whether the ask is for one unit alone, which every answer is.
	Lone bool
	// Changed, when set, receives when Budget may answer otherwise with no
	// cores given back.
	Changed <-chan struct{}
}

// Grant is a unit that has its cores, and what gives them back. THE UNIT IS AS
// IT MUST RUN: how many packages it works on at a time (sched.Unit.Abreast) was
// read from what was in force as it got its cores, a budget or the core seats,
// so the governor switched, or the lid moved, since the plan changes it too.
type Grant struct {
	Unit    sched.Unit
	Release func() error
}

// ErrNoUnit is an ask none of the run's units may be answered with until one of
// them ends.
var ErrNoUnit = errors.New("no unit of the run fits its own core seats")

// Next takes the cores of the run's next unit, waiting until it has them, and
// answers which it is. An error names the unit it was for when that was known
// (Grant.Unit), whose cores nobody then holds. One goroutine calls it at a time.
//
// THE RUN KEEPS ITS PLACE BETWEEN ITS ASKS (seats.Place): a worse rank gets no
// cores while the run has a unit to ask for, and no run of its rank takes the
// cores reserved for one of its units, whichever of its smaller ones start
// meanwhile. So a run with nothing to ask for leaves (Leave).
func (h Host) Next(a Ask) (Grant, error) { return h.take(a, &h.hand.place) }

// Leave gives up the place the run keeps between its asks, once it has no unit
// to ask for.
func (h Host) Leave() error {
	if err := h.hand.place.Leave(); err != nil {
		return fmt.Errorf("leave the line for the core budget: %w", err)
	}
	return nil
}

// Hold takes the cores of unit id, which is width core seats wide and expected
// to use cores, as Next does but from a place of its own, and answers what gives
// them back. While the governor is on, the unit is costed by its width alone, as
// a unit with no history is.
func (h Host) Hold(id string, width int, cores float64) (func() error, error) {
	// Nobody says how long it will run.
	u := sched.Unit{ID: id, Slots: width, Cores: cores, Est: math.Inf(1)}
	a := askFor(u)
	a.Seats = func() (sched.Unit, bool) {
		seated := u
		seated.Cores = ExpectedCores(width, 0, false)
		return seated, true
	}
	var place seats.Place
	g, err := h.take(a, &place)
	if leaveErr := place.Leave(); leaveErr != nil {
		err = errors.Join(err, fmt.Errorf("leave the line for the core budget after %s: %w", id, leaveErr))
		if g.Release != nil {
			err = errors.Join(err, g.Release())
		}
		return nil, err
	}
	return g.Release, err
}

// askFor is an ask for u alone, which a budget gives its cores as it runs on it
// (sched.Unit.On) and the core seats at its own width.
func askFor(u sched.Unit) Ask {
	return Ask{
		Budget: func(room sched.Room, _ float64) (sched.Unit, bool, bool) {
			on := u.On(room.Budget)
			return on, false, room.Fits(on)
		},
		Seats: func() (sched.Unit, bool) { return u, true },
		Head:  func() string { return u.ID },
		Lone:  true,
	}
}

// take takes the cores a asks for from place.
//
// THE SWITCH IS READ AT EVERY CHECK, and an ask follows it both ways: one that
// waits for the budget moves to the core seats once the governor is turned on,
// and one that waited for core seats gives them back for the budget when the
// governor was turned off meanwhile (holdSeats).
func (h Host) take(a Ask, place *seats.Place) (Grant, error) {
	asked := h.Now()
	// chosen is the unit once it has had its core seats, which no other answer
	// of a's may then replace.
	var chosen sched.Unit
	for {
		g, err := h.nextOfBudget(a, asked, place)
		if !errors.Is(err, errGoverned) {
			if g.Unit.ID == "" {
				g.Unit = chosen
			}
			return g, err
		}
		if err := errors.Join(seats.Beside(err, errGoverned), place.Leave()); err != nil {
			return Grant{Unit: chosen}, fmt.Errorf("leave the line for the core budget, as the CPU governor is on: %w", err)
		}
		u, ok := a.Seats()
		if !ok {
			return Grant{}, ErrNoUnit
		}
		release, err := h.holdSeats(u.ID, u.Width(), u.Cores, asked)
		if !errors.Is(err, errNotGoverned) {
			return Grant{Unit: u, Release: release}, err
		}
		if err := seats.Beside(err, errNotGoverned); err != nil {
			return Grant{Unit: u}, fmt.Errorf("give back unit %s's core seats, as the CPU governor is off: %w", u.ID, err)
		}
		chosen = u
		if !a.Lone {
			a = askFor(u)
		}
	}
}

// unlist takes unit id's record at path off the ledger once its cores are given
// back, which answered err.
func (h Host) unlist(id, path string, err error) error {
	if rmErr := os.Remove(path); rmErr != nil {
		err = errors.Join(err, fmt.Errorf("take unit %s off the core ledger: %w", id, rmErr))
	}
	h.wake(id)
	return err
}

// holdSeats takes width core seats for unit id, asked for at asked and expected
// to use cores, waiting while the pool is spent or the CPU governor holds it back, and answers
// the function that gives them back. The unit is on the ledger from before it
// asks until it gives its seats back (ledger.go), and every change wakes the
// governor. A wait says whether it is for the CPU.
func (h Host) holdSeats(id string, width int, cores float64, asked time.Time) (func() error, error) {
	rec := UnitRecord{Unit: id, Rank: h.Rank, Width: width, Cores: cores, Tag: UnitTag(h.Pid, id), Asked: asked}
	path, err := h.ledger.post(rec)
	if err != nil {
		return nil, fmt.Errorf("state unit %s on the core ledger: %w", id, err)
	}
	h.wake(id)
	unlist := func(err error) error { return h.unlist(id, path, err) }
	var start time.Time
	waited, forCPU := false, false
	var stateErr error
	held, err := h.Pool.TakeN(h.Cut, width, h.Rank, func() {
		waited, start = true, h.Now()
		state, err := ReadState(h.Pool.Dir)
		if err != nil {
			stateErr = err
			h.Log.Infof("core seats: unit %s waits for %d of the host's %d, and cannot tell whether for the CPU: %v", id, width, h.Pool.N, err)
			return
		}
		if state.WaitingForCPU {
			forCPU = true
			h.Log.Infof("core seats: unit %s is waiting for CPU; the tests use %.0f%% of the host against their %d%% target and the host is %.0f%% busy against its %d%% ceiling", id, state.TestsPercent, state.CapPercent, state.BusyPercent, state.CeilingPercent)
			if h.WaitingForCPU != nil {
				h.WaitingForCPU(id, state)
			}
			return
		}
		h.Log.Infof("core seats: unit %s waits for %d of the host's %d, for the CPU governor to admit it, for seats test runs hold, or behind a run that outranks this one (rank %d)", id, width, h.Pool.N, h.Rank)
	})
	if err != nil {
		return nil, unlist(errors.Join(fmt.Errorf("hold %d core seat(s) for unit %s: %w", width, id, err), stateErr))
	}
	if stateErr != nil {
		return nil, unlist(errors.Join(fmt.Errorf("unit %s waited for core seats but could not tell why: %w", id, stateErr), held.Release()))
	}
	rec.Started = h.Now()
	if err := writeRecord(path, rec); err != nil {
		return nil, unlist(errors.Join(fmt.Errorf("state unit %s's start on the core ledger: %w", id, err), held.Release()))
	}
	if forCPU && h.CPUWaitEnded != nil {
		h.CPUWaitEnded(id, h.Now().Sub(start))
	}
	// THE SWITCH IS READ AGAIN ONCE THE START IS STATED. A governor turned off
	// lets every seat go, so a unit that waited for some gets them, whatever the
	// budget holds by then. Read in this order, no unit starts uncounted: a taker
	// of the budget reads the switch, then the ledger (Host.room), so one that
	// found the governor off after this unit found it on finds its start too. A
	// switch that cannot be read starts nothing: the unit asks anew.
	f, err := h.InForce()
	if err != nil {
		h.Log.Errorf("core seats: unit %s gives its %d back and asks anew, since it cannot %v", id, width, err)
	}
	if err != nil || !f.Governed {
		return nil, errors.Join(errNotGoverned, unlist(held.Release()))
	}
	h.wake(id)
	h.admitted.add(Admission{Unit: id, Tag: rec.Tag, Asked: asked, Admitted: rec.Started})
	if waited {
		h.Log.Infof("core seats: unit %s took %d after %s", id, width, h.Now().Sub(start).Round(time.Millisecond))
	}
	return func() error { return unlist(held.Release()) }, nil
}

// Admission measures the admissions of the COMPLETED units against the
// governor's journal (admission.go): every other run's admissions come from
// the journal, this run's from what this Host saw. THE REST OF THIS RUN COUNTS
// AS WELL, though the report is not about it: cores one of the units gave back
// can go to a listing of the run's planning, or to its other phase. A unit this Host never
// admitted (its hold failed, so it never started) has no admission, and is
// not in the report.
// The report's Decisions are the governor's over [FROM, TO].
func (h Host) Admission(completed []Completion, from, to time.Time) (AdmissionReport, error) {
	reported := map[string]bool{}
	for _, c := range completed {
		reported[c.Unit] = true
	}
	var admitted Admissions
	for _, a := range h.admitted.all() {
		if reported[a.Unit] {
			admitted.Reported = append(admitted.Reported, a)
		} else {
			admitted.RestOfRun = append(admitted.RestOfRun, a)
		}
	}
	journal, err := ReadJournal(h.Pool.Dir)
	if err != nil {
		return AdmissionReport{}, err
	}
	admitted.OtherRuns = othersAdmitted(journal, UnitTag(h.Pid, ""))
	rep := Summarize(admitted, journal, completed)
	rep.Decisions = DecisionsBetween(journal, from, to)
	return rep, nil
}

// wake wakes the governor. A governor not woken still decides at its next
// read, so a failure costs the unit up to a Tick and is said, not returned.
func (h Host) wake(id string) {
	if err := wakeGovernor(h.Pool.Dir); err != nil {
		h.Log.Errorf("core seats: unit %s cannot wake the CPU governor, which decides on it at its next read instead: %v", id, err)
	}
}
