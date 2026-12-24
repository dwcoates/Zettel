package cores

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
	"zettel/logging/hostpower"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
)

func TestHostPowerBudget(t *testing.T) {
	cases := []struct {
		name   string
		power  HostPower
		numCPU int
		want   float64
	}{
		{name: "plugged in with the lid closed", power: HostPower{Source: hostpower.PowerAC, LidClosedAwake: true}, numCPU: 16, want: PluggedInBudget},
		{name: "on battery with the lid closed", power: HostPower{Source: hostpower.PowerBattery, LidClosedAwake: true}, numCPU: 16, want: BatteryBudget},
		{name: "plugged in with the lid open", power: HostPower{Source: hostpower.PowerAC}, numCPU: 16, want: LidOpenBudget},
		{name: "on battery with the lid open", power: HostPower{Source: hostpower.PowerBattery}, numCPU: 16, want: LidOpenBudget},
		{name: "the energy mode changes nothing", power: HostPower{Source: hostpower.PowerAC, EnergyMode: hostpower.EnergyModeLowPower, LidClosedAwake: true}, numCPU: 16, want: PluggedInBudget},
		{name: "a host of half the cores has half the budget", power: HostPower{Source: hostpower.PowerAC, LidClosedAwake: true}, numCPU: 8, want: PluggedInBudget / 2.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := tc.power.Budget(tc.numCPU)

			// Assert
			if got != tc.want {
				t.Fatalf("Budget(%d) = %v, want %v", tc.numCPU, got, tc.want)
			}
		})
	}
}

func TestReadInForce(t *testing.T) {
	failed := errors.New("answered EIO")
	plugged := HostPower{Source: hostpower.PowerAC, LidClosedAwake: true}
	cases := []struct {
		name     string
		off      bool
		offErr   error
		power    HostPower
		powerErr error
		want     InForce
		wantErr  string
	}{
		{name: "the governor on, whatever the setup reads", powerErr: failed, want: InForce{Governed: true}},
		{name: "the governor off is a budget by the setup", off: true, power: plugged,
			want: InForce{Budget: PluggedInBudget, Why: "AC power and the lid closed under persistent Wi-Fi"}},
		{name: "the lid open", off: true, power: HostPower{Source: hostpower.PowerAC}, want: InForce{Budget: LidOpenBudget, Why: "the lid open"}},
		{name: "a switch that cannot be read", offErr: failed, wantErr: "read whether the user has turned the CPU governor off: answered EIO"},
		{name: "a setup that cannot be read", off: true, powerErr: failed, wantErr: "read the machine's setup: answered EIO"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			read := ReadInForce(16, func() (bool, error) { return tc.off, tc.offErr }, func() (HostPower, error) { return tc.power, tc.powerErr })

			// Act
			got, err := read()

			// Assert
			if tc.wantErr != "" && (err == nil || err.Error() != tc.wantErr) || tc.wantErr == "" && err != nil {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if !strings.EqualFold(got.Why, tc.want.Why) || got.Budget != tc.want.Budget || got.Governed != tc.want.Governed {
				t.Fatalf("in force = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestInForceCapacity(t *testing.T) {
	cases := []struct {
		name  string
		force InForce
		want  sched.Capacity
	}{
		{"the governor holds a pool of seats", InForce{Governed: true}, sched.SeatPool(11)},
		{"the budget is cores", InForce{Budget: 12}, sched.CoreBudget(12)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := tc.force.Capacity(11)

			// Assert
			if got != tc.want {
				t.Fatalf("Capacity = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWholeHostIsEveryCore(t *testing.T) {
	// Act
	got, err := WholeHost(16)()

	// Assert
	if err != nil || got.Governed || got.Budget != 16 {
		t.Fatalf("in force = %+v, %v; want a budget of 16 cores", got, err)
	}
}

// setup is what is in force, which a test changes as it runs.
type setup struct {
	mu    sync.Mutex
	force InForce
	err   error
}

func (s *setup) set(force InForce, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.force, s.err = force, err
}

func (s *setup) read() (InForce, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.force, s.err
}

func budgetOf(cores float64) *setup { return &setup{force: InForce{Budget: cores, Why: "a test"}} }

// budgetRun is one run's host over the budget in dir, on a clock that stands
// still and with a recheck the test fires.
type budgetRun struct {
	Host
	log   *recLog
	clock *clocktest.Fake
}

var budgetEpoch = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

func newBudgetRun(t *testing.T, dir string, pid int, s *setup) budgetRun {
	log := &recLog{waits: make(chan struct{}, 8)}
	h := NewHost(Plan{Seats: 11, Dir: dir, Shared: true}, 16, 19, pid, s.read, log)
	c := clocktest.NewFake(t, budgetEpoch)
	h.Now = func() time.Time { return budgetEpoch }
	h.clock = c
	return budgetRun{Host: h, log: log, clock: c}
}

// tick fires the recheck the run's ask waits on, once it stands in it.
func (r budgetRun) tick() {
	r.clock.AwaitArmed(Tick)
	r.clock.Advance(Tick)
}

// asked is the answer of one ask.
type asked struct {
	grant Grant
	err   error
}

// askFor asks for units in their queue's order.
func (r budgetRun) askFor(t *testing.T, units ...sched.Unit) <-chan asked {
	t.Helper()
	q, err := sched.NewQueue(units, sched.CoreBudget(12))
	if err != nil {
		t.Fatal(err)
	}
	return r.ask(askOf(q))
}

// askOf asks for the units of q in its order, as a run of eleven slots does.
func askOf(q *sched.Queue) Ask {
	return Ask{Budget: q.Pick, Seats: func() (sched.Unit, bool) { return q.Next(11) }, Head: func() string { u, _ := q.Head(); return u.ID }}
}

// ask asks for a, and leaves with the answer, as a run with nothing more to ask
// for does.
func (r budgetRun) ask(a Ask) <-chan asked {
	got := make(chan asked, 1)
	go func() {
		g, err := r.Next(a)
		got <- asked{g, errors.Join(err, r.Leave())}
	}()
	return got
}

// started is a unit of cores that is running, whose cores RELEASE gives back.
func (r budgetRun) started(t *testing.T, id string, cores, est float64) func() {
	t.Helper()
	got := <-r.askFor(t, sched.Unit{ID: id, Cores: cores, Est: est})
	if got.err != nil {
		t.Fatalf("start %s: %v", id, got.err)
	}
	return func() {
		if err := got.grant.Release(); err != nil {
			t.Errorf("give back %s's cores: %v", id, err)
		}
	}
}

func TestNextOfTheBudgetStatesTheUnitItTook(t *testing.T) {
	// Arrange
	r := newBudgetRun(t, t.TempDir(), 4242, budgetOf(12))

	// Act
	got := <-r.askFor(t, sched.Unit{ID: "u1", Cores: 1.4, Est: 30, Slots: 2})

	// Assert
	if got.err != nil || got.grant.Unit.ID != "u1" {
		t.Fatalf("Next = %+v, %v; want u1", got.grant, got.err)
	}
	holders := budgetHolders(t, r.Host)
	if want := (seats.Holder{Pid: 4242, Rank: 19, Size: 1400, Ends: budgetEpoch.Add(30 * time.Second).UnixMilli()}); len(holders) != 1 || holders[0] != want {
		t.Fatalf("the budget is held by %+v, want %+v", holders, want)
	}
	recs, err := readLedger(r.Pool.Dir)
	if err != nil || len(recs) != 1 || !recs[0].Budget || recs[0].Cores != 1.4 || !recs[0].Started.Equal(budgetEpoch) || recs[0].Tag != UnitTag(4242, "u1") {
		t.Fatalf("ledger = %+v, %v; want u1 started on the budget at 1.4 cores", recs, err)
	}
	if err := got.grant.Release(); err != nil {
		t.Fatal(err)
	}
	if recs, err := readLedger(r.Pool.Dir); err != nil || len(recs) != 0 || len(budgetHolders(t, r.Host)) != 0 {
		t.Fatalf("after its release the ledger holds %+v, %v, and the budget %+v; want neither", recs, err, budgetHolders(t, r.Host))
	}
}

// budgetHolders is who holds the budget, as the next taker reads it.
func budgetHolders(t *testing.T, h Host) []seats.Holder {
	t.Helper()
	var out []seats.Holder
	stop := errors.New("read")
	_, err := h.budget.Admit(seats.Admission{
		Me:      seats.Holder{Pid: 1},
		Check:   func(held []seats.Holder, _ *seats.Holder) (seats.Why, error) { out = held; return seats.Refused, stop },
		Waiting: func(seats.Wait) error { return stop },
		Recheck: Tick,
		Clock:   clocktest.NewFake(t, budgetEpoch),
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	return out
}

func TestAUnitWaitsForCoresGivenBack(t *testing.T) {
	// Arrange: another run holds all but one core.
	dir, s := t.TempDir(), budgetOf(12)
	giveBack := newBudgetRun(t, dir, 1, s).started(t, "theirs", 11, 30)
	r := newBudgetRun(t, dir, 2, s)
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 2, Est: 5})
	<-r.log.waits

	// Act
	giveBack()
	answer := <-got

	// Assert
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	defer answer.grant.Release()
	for _, want := range []string{
		"core budget: the tests hold up to 12.0 cores together, with a test",
		"core budget: unit u waits (1.0 of 12.0 cores are left; this run ranks 19)",
		"core budget: unit u took 2.0 cores after",
	} {
		if !strings.Contains(r.log.text(), want) {
			t.Errorf("log = %q, want %q in it", r.log.text(), want)
		}
	}
}

func TestTheBudgetIsNeverOverfilledByRunsThatAskAtOnce(t *testing.T) {
	// Arrange: four runs of twenty units each share twelve cores.
	const budget, runs, units = 12, 4, 20
	dir, s := t.TempDir(), budgetOf(budget)
	var mu sync.Mutex
	held, most, ran := 0.0, 0.0, 0
	count := func(cores float64) {
		mu.Lock()
		defer mu.Unlock()
		held += cores
		most = max(most, held)
		if cores > 0 {
			ran++
		}
	}
	var wg sync.WaitGroup

	// Act: each run asks for one unit after another, and gives a unit's cores
	// back beside its next ask, so no run waits on cores of its own.
	for pid := range runs {
		h := NewHost(Plan{Seats: 11, Dir: dir, Shared: true}, 16, 19, pid+1, s.read, &recLog{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if err := h.Leave(); err != nil {
					t.Error(err)
				}
			}()
			for i := range units {
				u := sched.Unit{ID: fmt.Sprintf("%d-%d", pid, i), Cores: 0.25 + float64(i%5), Est: 1}
				g, err := h.Next(Ask{
					Budget: func(room sched.Room, _ float64) (sched.Unit, bool, bool) { return u, false, room.Fits(u) },
					Head:   func() string { return u.ID },
				})
				if err != nil {
					t.Errorf("unit %s: %v", u.ID, err)
					return
				}
				count(u.Cost())
				wg.Add(1)
				go func() {
					defer wg.Done()
					// Counted off before the cores can be anybody else's.
					count(-u.Cost())
					if err := g.Release(); err != nil {
						t.Error(err)
					}
				}()
			}
		}()
	}
	wg.Wait()

	// Assert
	if ran != runs*units {
		t.Fatalf("%d units ran, want every one of %d", ran, runs*units)
	}
	if most > budget {
		t.Fatalf("the units held %.2f cores at once, past the budget of %d", most, budget)
	}
}

func TestADeadRunsCoresAreFree(t *testing.T) {
	// Arrange: a run died holding the whole budget: the kernel let its seat
	// go, and its record stayed on the ledger.
	dir, s := t.TempDir(), budgetOf(12)
	dead := newBudgetRun(t, dir, 1, s)
	seat, err := dead.budget.Admit(seats.Admission{
		Me:      seats.Holder{Pid: 1, Rank: 19, Size: 12 * perCore},
		Check:   func([]seats.Holder, *seats.Holder) (seats.Why, error) { return seats.Granted, nil },
		Waiting: func(w seats.Wait) error { return fmt.Errorf("waited: %+v", w) },
		Recheck: Tick,
		Clock:   clocktest.NewFake(t, budgetEpoch),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dead.ledger.post(UnitRecord{Unit: "dead", Rank: 19, Width: 1, Cores: 12, Started: budgetEpoch, Budget: true}); err != nil {
		t.Fatal(err)
	}
	if err := seat.Release(); err != nil {
		t.Fatal(err)
	}
	r := newBudgetRun(t, dir, 2, s)

	// Act
	got := <-r.askFor(t, sched.Unit{ID: "u", Cores: 12, Est: 1})

	// Assert
	if got.err != nil || strings.Contains(r.log.text(), "waits") {
		t.Fatalf("Next = %v with the log %q; want the cores at once", got.err, r.log.text())
	}
	got.grant.Release()
}

func TestAChangeOfSetupChangesTheBudgetForTheNextUnit(t *testing.T) {
	// Arrange: the lid is open and six cores run.
	s := budgetOf(6)
	r := newBudgetRun(t, t.TempDir(), 1, s)
	defer r.started(t, "running", 6, 30)()
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 4, Est: 5})
	<-r.log.waits

	// Act: the lid closes on AC power, and the wait's recheck comes.
	s.set(InForce{Budget: 12, Why: "the lid closed"}, nil)
	r.tick()
	answer := <-got

	// Assert
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	defer answer.grant.Release()
	if !strings.Contains(r.log.text(), "core budget: the tests hold up to 12.0 cores together, with the lid closed") {
		t.Fatalf("log = %q, want the new budget said", r.log.text())
	}
}

func TestABudgetThatShrankUnderWhatRunsStartsNothingUntilItFits(t *testing.T) {
	// Arrange: twelve cores run when the lid opens.
	s := budgetOf(12)
	r := newBudgetRun(t, t.TempDir(), 1, s)
	first, second := r.started(t, "first", 8, 30), r.started(t, "second", 4, 30)
	defer second()
	s.set(InForce{Budget: 6, Why: "the lid open"}, nil)
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 2, Est: 5})
	<-r.log.waits

	// Act
	first()
	answer := <-got

	// Assert
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	defer answer.grant.Release()
	if !strings.Contains(r.log.text(), "unit u waits (-6.0 of 6.0 cores are left") {
		t.Fatalf("log = %q, want the wait behind a budget already passed", r.log.text())
	}
}

func TestAUnitWiderThanTheBudgetRunsAlone(t *testing.T) {
	// Arrange: another unit runs, so the wide one waits.
	r := newBudgetRun(t, t.TempDir(), 1, budgetOf(6))
	giveBack := r.started(t, "small", 0.25, 30)
	got := r.askFor(t, sched.Unit{ID: "wide", Cores: 9, Est: 5})
	<-r.log.waits

	// Act
	giveBack()
	answer := <-got

	// Assert
	if answer.err != nil || answer.grant.Unit.ID != "wide" {
		t.Fatalf("Next = %+v, %v; want the wide unit alone", answer.grant, answer.err)
	}
	answer.grant.Release()
}

func TestASetupThatCannotBeReadStartsNothingAndIsSaidOnce(t *testing.T) {
	// Arrange
	s := budgetOf(12)
	r := newBudgetRun(t, t.TempDir(), 1, s)
	defer r.started(t, "earlier", 1, 30)()
	s.set(InForce{}, errors.New("read the machine's setup: answered EIO"))
	reads := make(chan struct{}, 8)
	r.InForce = func() (InForce, error) {
		defer func() { reads <- struct{}{} }()
		return s.read()
	}

	// Act: two reads fail, then one succeeds.
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 1, Est: 5})
	for range 2 {
		// The ask's own read, before it stands in line, and its first check's.
		<-reads
	}
	r.tick()
	<-reads
	s.set(InForce{Budget: 12, Why: "a test"}, nil)
	r.tick()
	answer := <-got

	// Assert
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	defer answer.grant.Release()
	const want = "ERROR core budget: no test unit of this run starts until it can read the machine's setup: answered EIO"
	if n := strings.Count(r.log.text(), want); n != 1 {
		t.Fatalf("the failed read was said %d times in %q, want once", n, r.log.text())
	}
	for said, times := range map[string]int{"core budget: the tests hold up to 12.0 cores together": 2, "unit u waits (until what the budget is decided on can be read; ": 1} {
		if n := strings.Count(r.log.text(), said); n != times {
			t.Errorf("log = %q; %q is in it %d times, want %d: what is in force is said again once it can be read", r.log.text(), said, n, times)
		}
	}
}

func TestALedgerThatCannotBeReadStartsNothingUntilItCan(t *testing.T) {
	// Arrange: a record of a unit that never ended does not read.
	dir := t.TempDir()
	r := newBudgetRun(t, dir, 1, budgetOf(12))
	path, err := r.ledger.post(UnitRecord{Unit: "theirs", Rank: 19, Width: 1, Cores: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 1, Est: 5})
	<-r.log.waits

	// Act
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.tick()
	answer := <-got

	// Assert
	if answer.err != nil || !strings.Contains(r.log.text(), "ERROR core budget: no test unit of this run starts until it can") {
		t.Fatalf("Next = %v with the log %q; want the failure said and the unit started after it", answer.err, r.log.text())
	}
	answer.grant.Release()
}

func TestAUnitThatHoldsCoreSeatsCountsAgainstTheBudget(t *testing.T) {
	// Arrange: a unit started on core seats, before the governor was turned
	// off, uses eleven cores; another only waits for its seats.
	dir := t.TempDir()
	r := newBudgetRun(t, dir, 1, budgetOf(12))
	path, err := r.ledger.post(UnitRecord{Unit: "seated", Rank: 19, Width: 2, Cores: 11, Started: budgetEpoch})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ledger.post(UnitRecord{Unit: "waiting", Rank: 19, Width: 2, Cores: 9}); err != nil {
		t.Fatal(err)
	}
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 2, Est: 5})
	<-r.log.waits

	// Act: it ends, which lets no budget seat go.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.tick()
	answer := <-got

	// Assert
	if answer.err != nil || !strings.Contains(r.log.text(), "1.0 of 12.0 cores are left") {
		t.Fatalf("Next = %v with the log %q; want u to have waited for the seated unit's cores", answer.err, r.log.text())
	}
	answer.grant.Release()
}

func TestAnAskOfTheBudgetMovesToTheSeatsOnceTheGovernorIsOn(t *testing.T) {
	// Arrange
	s := budgetOf(4)
	r := newBudgetRun(t, t.TempDir(), 1, s)
	defer r.started(t, "running", 4, 30)()
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 2, Est: 5, Slots: 2})
	<-r.log.waits

	// Act
	s.set(InForce{Governed: true}, nil)
	r.tick()
	answer := <-got

	// Assert
	if answer.err != nil || answer.grant.Unit.ID != "u" {
		t.Fatalf("Next = %+v, %v; want u on core seats", answer.grant, answer.err)
	}
	defer answer.grant.Release()
	if free(t, r.Pool, 0) || free(t, r.Pool, 1) || !free(t, r.Pool, 2) {
		t.Fatal("want the unit's two core seats held")
	}
	recs, err := readLedger(r.Pool.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if rec.Unit == "u" && rec.Budget {
			t.Fatalf("ledger = %+v; want u stated as holding seats", recs)
		}
	}
}

func TestNextAnswersThatNoUnitFitsTheRunsOwnSeats(t *testing.T) {
	// Arrange
	r := newBudgetRun(t, t.TempDir(), 1, &setup{force: InForce{Governed: true}})

	// Act
	got := <-r.ask(Ask{
		Budget: func(sched.Room, float64) (sched.Unit, bool, bool) {
			t.Error("the budget was asked")
			return sched.Unit{}, false, false
		},
		Seats: func() (sched.Unit, bool) { return sched.Unit{}, false },
		Head:  func() string { return "wide" },
	})

	// Assert
	if !errors.Is(got.err, ErrNoUnit) || got.grant.Release != nil {
		t.Fatalf("Next = %+v, %v; want ErrNoUnit", got.grant, got.err)
	}
	if text := r.log.text(); text != "" {
		t.Fatalf("log = %q; want nothing said of a budget that is not in force", text)
	}
}

func TestAnAskIsWeighedAgainOnceTheRunsUnitsChanged(t *testing.T) {
	// Arrange: the one ready unit does not fit.
	r := newBudgetRun(t, t.TempDir(), 1, budgetOf(4))
	defer r.started(t, "running", 3, 30)()
	var mu sync.Mutex
	ready := sched.Unit{ID: "wide", Cores: 4}
	changed := make(chan struct{})
	pick := func(room sched.Room, _ float64) (sched.Unit, bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		return ready, false, room.Fits(ready)
	}
	got := r.ask(Ask{Budget: pick, Head: func() string { return "wide" }, Changed: changed})
	<-r.log.waits

	// Act: another unit became ready.
	mu.Lock()
	ready = sched.Unit{ID: "small", Cores: 1}
	mu.Unlock()
	changed <- struct{}{}
	answer := <-got

	// Assert
	if answer.err != nil || answer.grant.Unit.ID != "small" {
		t.Fatalf("Next = %+v, %v; want the unit that became ready", answer.grant, answer.err)
	}
	answer.grant.Release()
}

func TestACutRunTakesNoCores(t *testing.T) {
	// Arrange
	cut := make(chan struct{})
	r := newBudgetRun(t, t.TempDir(), 1, budgetOf(4))
	r.Cut = cut
	defer r.started(t, "running", 4, 30)()
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 1, Est: 5})
	<-r.log.waits

	// Act
	close(cut)
	answer := <-got

	// Assert
	if !errors.Is(answer.err, seats.ErrCut) || !strings.Contains(answer.err.Error(), "hold the core budget for unit u") || answer.grant.Release != nil {
		t.Fatalf("Next = %+v, %v; want the cut, naming the unit", answer.grant, answer.err)
	}
	if holders := budgetHolders(t, r.Host); len(holders) != 1 {
		t.Fatalf("the budget is held by %+v, want the running unit alone", holders)
	}
}

func TestAUnitWhoseStartCannotBeStatedGivesItsCoresBack(t *testing.T) {
	// Arrange: the ledger's directory is a file.
	dir := t.TempDir()
	r := newBudgetRun(t, dir, 1, budgetOf(4))
	r.ledger.dir = dir + "/budget-0.lock/none"

	// Act
	got := <-r.askFor(t, sched.Unit{ID: "u", Cores: 1, Est: 5})

	// Assert
	if got.err == nil || got.grant.Unit.ID != "u" || got.grant.Release != nil || !strings.Contains(got.err.Error(), "state unit u on the core ledger") {
		t.Fatalf("Next = %+v, %v; want u's failure to be stated", got.grant, got.err)
	}
	if holders := budgetHolders(t, r.Host); len(holders) != 0 {
		t.Fatalf("the budget is held by %+v, want nobody", holders)
	}
}

func TestHoldTakesCoresOfTheBudgetForAUnitOfNoKnownEnd(t *testing.T) {
	// Arrange
	r := newBudgetRun(t, t.TempDir(), 1, budgetOf(12))

	// Act
	release, err := r.Hold("listing", 1, 1.1)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	holders := budgetHolders(t, r.Host)
	if len(holders) != 1 || holders[0].Size != 1100 || holders[0].Ends != 0 || !math.IsInf(holding(holders[0]).Ends, 1) {
		t.Fatalf("the budget is held by %+v, want 1.1 cores with no end stated", holders)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestTheBudgetPoolHoldsAHostFullOfTheLeastUnits(t *testing.T) {
	// Arrange
	held := slices.Repeat([]sched.Holding{{Cores: sched.MinCores}}, budgetPool("", 16).N)

	// Act
	left := sched.Room{Budget: 16, Held: held}.Left()

	// Assert
	if left > 0 {
		t.Fatalf("%v cores are left once every budget seat is held; want the cores to run out first", left)
	}
}

// queueOf is a run's units in their order.
func queueOf(t *testing.T, units ...sched.Unit) *sched.Queue {
	t.Helper()
	q, err := sched.NewQueue(units, sched.CoreBudget(12))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// next is r's next unit of q, which is there at once.
func (r budgetRun) next(t *testing.T, q *sched.Queue) Grant {
	t.Helper()
	g, err := r.Next(askOf(q))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestNoRunTakesTheCoresAnotherRunsUnitWaitsFor(t *testing.T) {
	// Arrange: a unit of six cores runs, so the first run's unit of ten has its
	// cores reserved, and its short one starts meanwhile.
	dir, s := t.TempDir(), budgetOf(12)
	giveBack := newBudgetRun(t, dir, 1, s).started(t, "running", 6, 30)
	first, second := newBudgetRun(t, dir, 2, s), newBudgetRun(t, dir, 3, s)
	units := queueOf(t, sched.Unit{ID: "wide", Cores: 10, Est: 50}, sched.Unit{ID: "short", Cores: 2, Est: 5})
	short := first.next(t, units)

	// Act: the second run asks for cores that are free, and the wide unit's
	// come free after it asked.
	theirs := second.askFor(t, sched.Unit{ID: "theirs", Cores: 4, Est: 90})
	<-second.log.waits
	giveBack()
	if err := short.Release(); err != nil {
		t.Fatal(err)
	}
	wide := first.next(t, units)
	if err := errors.Join(wide.Release(), first.Leave()); err != nil {
		t.Fatal(err)
	}
	answer := <-theirs

	// Assert
	if short.Unit.ID != "short" || wide.Unit.ID != "wide" || answer.err != nil {
		t.Fatalf("the first run took %s then %s, the second %+v, %v; want short, wide, then the second run's", short.Unit.ID, wide.Unit.ID, answer.grant, answer.err)
	}
	defer answer.grant.Release()
	if !strings.Contains(second.log.text(), "unit theirs waits (behind 1 other(s) of this run's rank; ") {
		t.Fatalf("log = %q; want the second run behind the first, though its cores were free", second.log.text())
	}
}

func TestARunWhoseUnitTookItsTurnLetsAnotherAsk(t *testing.T) {
	// Arrange: the first run has more to ask for, and nothing reserved.
	dir, s := t.TempDir(), budgetOf(12)
	first, second := newBudgetRun(t, dir, 1, s), newBudgetRun(t, dir, 2, s)
	units := queueOf(t, sched.Unit{ID: "a", Cores: 2, Est: 50}, sched.Unit{ID: "b", Cores: 2, Est: 5})
	a := first.next(t, units)

	// Act
	theirs := <-second.askFor(t, sched.Unit{ID: "theirs", Cores: 2, Est: 5})

	// Assert
	if theirs.err != nil || strings.Contains(second.log.text(), "waits") {
		t.Fatalf("Next = %v with the log %q; want the second run's unit at once", theirs.err, second.log.text())
	}
	if err := errors.Join(a.Release(), theirs.grant.Release(), first.Leave()); err != nil {
		t.Fatal(err)
	}
}

func TestAWorseRankWaitsWhileABetterRunHasUnitsToAskFor(t *testing.T) {
	// Arrange: the gate's first unit runs, and it has another to ask for.
	dir, s := t.TempDir(), budgetOf(12)
	gate, worse := newBudgetRun(t, dir, 1, s), newBudgetRun(t, dir, 2, s)
	gate.Rank = 10
	units := queueOf(t, sched.Unit{ID: "a", Cores: 2, Est: 50}, sched.Unit{ID: "b", Cores: 2, Est: 5})
	a := gate.next(t, units)

	// Act
	theirs := worse.askFor(t, sched.Unit{ID: "theirs", Cores: 2, Est: 5})
	<-worse.log.waits
	b := gate.next(t, units)
	if err := gate.Leave(); err != nil {
		t.Fatal(err)
	}
	answer := <-theirs

	// Assert
	if answer.err != nil || !strings.Contains(worse.log.text(), "unit theirs waits (behind a run that outranks this one; ") {
		t.Fatalf("Next = %v with the log %q; want the worse rank to have waited for the gate to leave", answer.err, worse.log.text())
	}
	if err := errors.Join(a.Release(), b.Release(), answer.grant.Release()); err != nil {
		t.Fatal(err)
	}
}

func TestAUnitThatGotItsSeatsAfterTheGovernorWentOffAsksTheBudget(t *testing.T) {
	cases := []struct {
		name string
		// off is what is read once the seats are had, then what is in force.
		off func(*setup)
		// said is what the log then holds.
		said string
	}{
		{name: "the switch is read off", off: func(s *setup) { s.set(InForce{Budget: 4, Why: "a test"}, nil) },
			said: "core budget: unit u waits (0.0 of 4.0 cores are left; "},
		{name: "the switch cannot be read", off: func(s *setup) { s.set(InForce{}, errors.New("read the switch: answered EIO")) },
			said: "ERROR core seats: unit u gives its 2 back and asks anew, since it cannot read the switch: answered EIO"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: every core seat is held while the governor is on, so the
			// unit, which has gone to the seats, waits.
			dir, s := t.TempDir(), &setup{force: InForce{Governed: true}}
			seated := newBudgetRun(t, dir, 1, s)
			giveBack, err := seated.Hold("seated", 11, 11)
			if err != nil {
				t.Fatal(err)
			}
			r := newBudgetRun(t, dir, 2, s)
			got := r.askFor(t, sched.Unit{ID: "u", Cores: 3, Est: 5, Slots: 2}, sched.Unit{ID: "longer", Cores: 1, Est: 4})
			<-r.log.waits

			// Act: the governor goes off, the budget fills, and the seats go.
			s.set(InForce{Budget: 4, Why: "a test"}, nil)
			path, err := r.ledger.post(UnitRecord{Unit: "full", Rank: 19, Width: 2, Cores: 4, Started: budgetEpoch})
			if err != nil {
				t.Fatal(err)
			}
			tc.off(s)
			if err := giveBack(); err != nil {
				t.Fatal(err)
			}
			<-r.log.waits
			// Every seat can be had again, however late the waits for them end.
			seats, err := r.Pool.TakeN(nil, 11, 19, func() {})
			if err != nil {
				t.Fatal(err)
			}
			if err := seats.Release(); err != nil {
				t.Fatal(err)
			}
			s.set(InForce{Budget: 4, Why: "a test"}, nil)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			// Every recheck the ask waits on from here ends as it is asked
			// for, and the one it may stand in already ends now.
			r.clock.ElapseWhen(clocktest.WaitsOf(Tick))
			r.clock.Advance(Tick)
			for answered := false; !answered; {
				select {
				case <-r.log.waits:
				case answer := <-got:
					answered = true

					// Assert
					if answer.err != nil || answer.grant.Unit.ID != "u" {
						t.Fatalf("Next = %+v, %v; want u, which had its seats first", answer.grant, answer.err)
					}
					holders := budgetHolders(t, r.Host)
					if len(holders) != 1 || holders[0].Size != 3*perCore || !strings.Contains(r.log.text(), tc.said) {
						t.Fatalf("the budget is held by %+v with the log %q; want u's three cores, and %q said", holders, r.log.text(), tc.said)
					}
					if err := answer.grant.Release(); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestALineThatCannotBeLeftIsSaidAsTheGovernorTurnsOn(t *testing.T) {
	// Arrange: an ask waits on the budget, and its ticket's file goes.
	dir, s := t.TempDir(), budgetOf(4)
	r := newBudgetRun(t, dir, 1, s)
	defer r.started(t, "running", 4, 30)()
	got := r.askFor(t, sched.Unit{ID: "u", Cores: 2, Est: 5})
	<-r.log.waits
	tickets, err := filepath.Glob(filepath.Join(dir, "budget.ticket-*"))
	if err != nil || len(tickets) != 1 {
		t.Fatalf("tickets = %v, %v; want the ask's own", tickets, err)
	}
	if err := os.Remove(tickets[0]); err != nil {
		t.Fatal(err)
	}

	// Act
	s.set(InForce{Governed: true}, nil)
	r.tick()
	answer := <-got

	// Assert
	if answer.err == nil || answer.grant.Release != nil || !strings.Contains(answer.err.Error(), "leave the line for the core budget, as the CPU governor is on: ") {
		t.Fatalf("Next = %+v, %v; want the line it could not leave", answer.grant, answer.err)
	}
}

// TestARunsPlanningAndItsUnitsShareOneLine is a run that plans some units while
// others ask for their cores (cli's runs of two phases): its planning's hold is
// a copy of the run's Host, cut by itself.
func TestARunsPlanningAndItsUnitsShareOneLine(t *testing.T) {
	cases := []struct {
		name string
		cut  bool
		want error
	}{
		{name: "each has its cores once there are some"},
		{name: "a planning cut in the line holds up no unit", cut: true, want: seats.ErrCut},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: another run holds all but one core, a unit of this one
			// waits for two at the head of the line, and a listing behind it.
			dir, s := t.TempDir(), budgetOf(12)
			giveBack := newBudgetRun(t, dir, 1, s).started(t, "theirs", 11, 30)
			r := newBudgetRun(t, dir, 2, s)
			unit := r.askFor(t, sched.Unit{ID: "u", Cores: 2, Est: 5})
			<-r.log.waits
			stop := make(chan struct{})
			planning := r.Host
			planning.Cut = stop
			listed := make(chan error, 1)
			go func() {
				release, err := planning.Hold("listing", 1, 1.1)
				if err == nil {
					err = release()
				}
				listed <- err
			}()
			<-r.log.waits

			// Act
			var err error
			if tc.cut {
				close(stop)
				err = <-listed
			}
			giveBack()
			got := <-unit
			if !tc.cut {
				err = <-listed
			}

			// Assert
			if !errors.Is(err, tc.want) || tc.want == nil && err != nil {
				t.Fatalf("the listing's hold ended with %v, want %v", err, tc.want)
			}
			if got.err != nil || got.grant.Unit.ID != "u" {
				t.Fatalf("the unit's ask = %+v, %v; want its cores", got.grant, got.err)
			}
			if err := got.grant.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// moduleBuild is a unit as wide as half of what is in force, as a Go module's
// build is.
func moduleBuild() sched.Unit {
	return sched.Unit{ID: "m:build", Cores: 1, Est: 60, Slots: 2, Wider: []sched.Wider{
		{Budget: 6, Abreast: 3, Cores: 1.5, Est: 40}, {Budget: 8, Abreast: 4, Cores: 2, Est: 30}, {Budget: 12, Abreast: 6, Cores: 3, Est: 20},
	}}
}

func TestAUnitsWidthFitsWhatIsInForceAsItGetsItsCores(t *testing.T) {
	// budgetRun's queue is planned on a budget of 12 cores, whatever is in force
	// as the unit asks.
	cases := []struct {
		name  string
		force InForce
		want  int
		cores float64
	}{
		{"plugged in with the lid closed", InForce{Budget: PluggedInBudget}, 6, 3},
		{"on battery", InForce{Budget: BatteryBudget}, 4, 2},
		{"the lid open", InForce{Budget: LidOpenBudget}, 3, 1.5},
		{"the governor turned on since the plan", InForce{Governed: true}, 0, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := newBudgetRun(t.TempDir(), 1, &setup{force: tc.force})

			// Act
			got := <-r.askFor(t, moduleBuild())

			// Assert
			if got.err != nil {
				t.Fatal(got.err)
			}
			defer got.grant.Release()
			if u := got.grant.Unit; u.Abreast != tc.want || u.Cores != tc.cores {
				t.Fatalf("granted %+v, want %d abreast for %v cores", u, tc.want, tc.cores)
			}
			recs, err := readLedger(r.Pool.Dir)
			if err != nil || len(recs) != 1 || recs[0].Cores != tc.cores || recs[0].Budget == tc.force.Governed {
				t.Fatalf("ledger = %+v, %v; want the build at %v cores", recs, err, tc.cores)
			}
		})
	}
}

func TestAUnitThatWaitsForTheBudgetRunsAtItsOwnWidthOnceTheGovernorIsOn(t *testing.T) {
	// Arrange: the build waits for its cores on the budget.
	s := budgetOf(12)
	r := newBudgetRun(t.TempDir(), 1, s)
	defer r.started(t, "running", 12, 30)()
	got := r.askFor(t, moduleBuild())
	<-r.log.waits

	// Act
	s.set(InForce{Governed: true}, nil)
	r.recheck <- time.Time{}
	answer := <-got

	// Assert
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	defer answer.grant.Release()
	if answer.grant.Unit.Abreast != 0 || free(t, r.Pool, 0) || free(t, r.Pool, 1) {
		t.Fatalf("granted %+v; want the build at its own width on two core seats", answer.grant.Unit)
	}
}

func TestAUnitThatGotItsSeatsAfterTheGovernorWentOffRunsAsWideAsTheBudgetAllows(t *testing.T) {
	// Arrange: every core seat is held while the governor is on, so the build
	// waits for its two.
	dir, s := t.TempDir(), &setup{force: InForce{Governed: true}}
	giveBack, err := newBudgetRun(dir, 1, s).Hold("seated", 11, 11)
	if err != nil {
		t.Fatal(err)
	}
	r := newBudgetRun(dir, 2, s)
	got := r.askFor(t, moduleBuild())
	<-r.log.waits

	// Act: the governor goes off, then the seats come.
	s.set(InForce{Budget: 8, Why: "a test"}, nil)
	if err := giveBack(); err != nil {
		t.Fatal(err)
	}
	answer := <-got

	// Assert
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	defer answer.grant.Release()
	if u := answer.grant.Unit; u.Abreast != 4 || u.Cores != 2 {
		t.Fatalf("granted %+v; want the build 4 abreast for 2 cores of the budget of 8", u)
	}
}
