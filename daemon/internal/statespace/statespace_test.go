package statespace

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/filestate"
	"zettel/logging/clock/clocktest"
)

const (
	pageSize = 4096
	live     = 100 << 20
)

var (
	epoch   = time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	errFake = errors.New("the fake refused")
)

// spaceOf is a file of LIVE bytes in use and FREE bytes free.
func spaceOf(free int64, incremental bool) filestate.FileSpace {
	return filestate.FileSpace{PageSize: pageSize, Pages: (live + free) / pageSize, FreePages: free / pageSize, Incremental: incremental}
}

// fixture is a keeper over a store, a rollout slot and a disk the test
// arranges. Its default is a file that needs the compaction and a moment that
// allows it.
type fixture struct {
	space                           filestate.FileSpace
	promoted, alone                 chan struct{}
	moved                           filestate.StoredRowMoves
	spaceErr, freeErr               error
	compactErr, returnErr, resetErr error
	free                            map[string]uint64
	working                         func() string
	slotTaken                       bool
	holding                         bool
	compactedHolding                []bool
	did                             []string
	onCompact                       func()
	clock                           *clocktest.Fake
	log                             *dlog.TestLogger
	keeper                          *Keeper
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		space: spaceOf(3<<30, false), promoted: make(chan struct{}), alone: make(chan struct{}), moved: filestate.StoredRowsMoved,
		free:    map[string]uint64{"/state": roomFactor * live, "/tmp": roomFactor * live},
		working: func() string { return "" },
		clock:   clocktest.NewFake(t, epoch), log: dlog.NewTestLogger(),
	}
	close(f.promoted)
	close(f.alone)
	f.keeper = New(Deps{
		DB: f, Working: func() string { return f.working() }, Volumes: []string{"/state", "/tmp"},
		HoldRollouts: func() (func(), bool) {
			if f.slotTaken {
				return nil, false
			}
			f.did, f.holding = append(f.did, "hold"), true
			return func() { f.did, f.holding = append(f.did, "release"), false }, true
		},
		Free:  func(dir string) (uint64, error) { return f.free[dir], f.freeErr },
		Clock: f.clock, Log: f.log,
	})
	return f
}

func (f *fixture) Promoted() <-chan struct{} { return f.promoted }
func (f *fixture) Alone() <-chan struct{}    { return f.alone }
func (f *fixture) StoredRowMoves() filestate.StoredRowMoves {
	return f.moved
}

func (f *fixture) FileSpace(context.Context) (filestate.FileSpace, error) {
	f.did = append(f.did, "look")
	return f.space, f.spaceErr
}

func (f *fixture) Compact(context.Context) (before, after filestate.FileSpace, err error) {
	f.did = append(f.did, "compact")
	f.compactedHolding = append(f.compactedHolding, f.holding)
	if f.onCompact != nil {
		f.onCompact()
	}
	if before = f.space; f.compactErr != nil {
		return before, filestate.FileSpace{}, f.compactErr
	}
	f.space = spaceOf(0, true)
	return before, f.space, nil
}

func (f *fixture) ReturnFreePages(context.Context) (int64, error) {
	f.did = append(f.did, "return")
	return 1, f.returnErr
}

func (f *fixture) ResetLog(context.Context) (bool, error) {
	f.did = append(f.did, "reset")
	return true, f.resetErr
}

// count answers how often the keeper asked for WHAT.
func (f *fixture) count(what string) int {
	n := 0
	for _, did := range f.did {
		if did == what {
			n++
		}
	}
	return n
}

func TestTheCompactionRunsOnceHoldingTheRolloutSlot(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	waits := []time.Duration{f.keeper.look(context.Background()), f.keeper.look(context.Background())}

	// Assert
	if want := []string{"look", "hold", "compact", "release", "look"}; !slices.Equal(f.did, want) {
		t.Fatalf("did %v, want %v", f.did, want)
	}
	if !slices.Equal(f.compactedHolding, []bool{true}) || !slices.Equal(waits, []time.Duration{lookEvery, lookEvery}) {
		t.Fatalf("compacted holding the slot: %v, next looks in %v; want it held, and the ordinary pace", f.compactedHolding, waits)
	}
}

func TestAFileThatVacuumsIncrementallyIsNeverCompacted(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.space = spaceOf(3<<30, true)

	// Act
	f.keeper.look(context.Background())

	// Assert: its free space goes back in short steps, whatever its size.
	if want := []string{"look", "return"}; !slices.Equal(f.did, want) {
		t.Fatalf("did %v, want %v", f.did, want)
	}
}

func TestEachConditionAloneKeepsTheCompactionFromRunning(t *testing.T) {
	tests := []struct {
		name       string
		unmet      func(f *fixture)
		met        func(f *fixture)
		wantReason string
		wantWait   time.Duration
	}{
		{name: "an older daemon may run", wantReason: "another daemon may still have the file open", wantWait: lookEvery,
			unmet: func(f *fixture) { f.alone = make(chan struct{}) }, met: func(f *fixture) { close(f.alone) }},
		{name: "stored rows still move", wantReason: "stored rows are still being moved to their newer form", wantWait: lookEvery,
			unmet: func(f *fixture) { f.moved = filestate.StoredRowsMoving }, met: func(f *fixture) { f.moved = filestate.StoredRowsMoved }},
		{name: "their move failed", wantReason: "the move of the stored rows ended early; the next daemon goes on with it", wantWait: lookEvery,
			unmet: func(f *fixture) { f.moved = filestate.StoredRowMoveFailed }, met: func(f *fixture) { f.moved = filestate.StoredRowsMoved }},
		{name: "a byte short of room beside the file", wantReason: "too little disk is free", wantWait: lookEvery,
			unmet: func(f *fixture) { f.free["/state"]-- }, met: func(f *fixture) { f.free["/state"]++ }},
		{name: "a byte short of room for the temporary copy", wantReason: "too little disk is free", wantWait: lookEvery,
			unmet: func(f *fixture) { f.free["/tmp"]-- }, met: func(f *fixture) { f.free["/tmp"]++ }},
		{name: "a prompt is being sent", wantReason: "a prompt is being sent", wantWait: retryEvery,
			unmet: func(f *fixture) { f.working = func() string { return "a prompt is being sent" } },
			met:   func(f *fixture) { f.working = func() string { return "" } }},
		{name: "a rollout holds the slot", wantReason: "a rollout is in flight or a workspace is being adopted", wantWait: retryEvery,
			unmet: func(f *fixture) { f.slotTaken = true }, met: func(f *fixture) { f.slotTaken = false }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			tt.unmet(f)

			// Act
			wait := f.keeper.look(context.Background())
			held, compacted := f.count("hold"), f.count("compact")
			tt.met(f)
			f.keeper.look(context.Background())

			// Assert
			if compacted != 0 || held != 0 || wait != tt.wantWait {
				t.Fatalf("compacted %d times, held the slot %d, next look in %v; want nothing taken and %v", compacted, held, wait, tt.wantWait)
			}
			rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opCompaction})
			if !ok || rec.Context["reason"] != tt.wantReason || rec.Context["live_bytes"] != int64(live) {
				t.Fatalf("record = %v, want the wait at INFO for %q", rec, tt.wantReason)
			}
			if f.count("compact") != 1 {
				t.Fatalf("compacted %d times once the condition was met, want once", f.count("compact"))
			}
		})
	}
}

func TestTheMomentIsLookedAtAgainWithTheSlotHeld(t *testing.T) {
	// Arrange: a turn starts between the first look and the slot.
	f := newFixture(t)
	f.working = func() string {
		if f.holding {
			return "a prompt is being sent"
		}
		return ""
	}

	// Act
	wait := f.keeper.look(context.Background())

	// Assert
	if want := []string{"look", "hold", "release"}; !slices.Equal(f.did, want) || wait != retryEvery {
		t.Fatalf("did %v, next look in %v; want %v and %v", f.did, wait, want, retryEvery)
	}
}

func TestAWaitIsSaidOncePerTenMinutes(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.slotTaken = true
	looks := []time.Duration{0, retryEvery, waitSaidEvery - time.Second, waitSaidEvery}

	// Act
	for _, at := range looks {
		f.clock.AdvanceTo(epoch.Add(at))
		f.keeper.look(context.Background())
	}

	// Assert
	var waited []any
	for _, rec := range f.log.Records() {
		waited = append(waited, rec.Context["waited_ms"])
	}
	if want := []any{int64(0), waitSaidEvery.Milliseconds()}; !slices.Equal(waited, want) {
		t.Fatalf("waits said after %v ms, want %v", waited, want)
	}
}

func TestWhatFailsIsNotTriedAgain(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fixture)
		// asked is the call that must have been made once in all.
		asked string
		work  work
	}{
		{name: "the compaction", asked: "compact", work: compacting, arrange: func(f *fixture) { f.compactErr = errFake }},
		{name: "the look at the free disk", asked: "", work: compacting, arrange: func(f *fixture) { f.freeErr = errFake }},
		{name: "a short step", asked: "return", work: returningPages, arrange: func(f *fixture) {
			f.space, f.returnErr = spaceOf(1<<30, true), errFake
		}},
		{name: "the log's reset", asked: "reset", work: resettingLog, arrange: func(f *fixture) {
			f.space, f.resetErr = spaceOf(0, true), errFake
			f.space.LogBytes = 1 << 30
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			tt.arrange(f)

			// Act
			waits := []time.Duration{f.keeper.look(context.Background()), f.keeper.look(context.Background())}

			// Assert
			if tt.asked != "" && f.count(tt.asked) != 1 || tt.asked == "" && f.count("compact") != 0 {
				t.Fatalf("did %v, want %q asked for once", f.did, tt.asked)
			}
			if f.holding || !slices.Equal(waits, []time.Duration{lookEvery, lookEvery}) {
				t.Fatalf("slot held %v, next looks in %v; want it given back and the ordinary pace", f.holding, waits)
			}
			said := 0
			for _, rec := range f.log.Records() {
				if rec.Operation == opKeep && rec.Context["work"] == string(tt.work) {
					said++
				}
			}
			if said != 1 {
				t.Fatalf("records = %v, want %q given up once", f.log.Records(), tt.work)
			}
		})
	}
}

func TestADiskThatCannotBeReadIsRecordedAtError(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.freeErr = errFake

	// Act
	f.keeper.look(context.Background())

	// Assert
	rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opCompaction})
	if !ok || rec.Context["dir"] != "/state" || rec.Context["cause"] != errFake.Error() {
		t.Fatalf("records = %v, want the failure at ERROR with its cause", f.log.Records())
	}
}

func TestOnlyWhatTheFileKeepsPastItsBoundsGoesBack(t *testing.T) {
	tests := []struct {
		name      string
		free, log int64
		want      []string
	}{
		{name: "free space at what it keeps", free: filestate.FreeSpaceKept, want: []string{"look"}},
		{name: "a page more", free: filestate.FreeSpaceKept + pageSize, want: []string{"look", "return"}},
		{name: "a log at what it keeps", log: filestate.LogBytesKept, want: []string{"look"}},
		{name: "a log a byte larger", log: filestate.LogBytesKept + 1, want: []string{"look", "reset"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.space = spaceOf(tt.free, true)
			f.space.LogBytes = tt.log

			// Act
			f.keeper.look(context.Background())

			// Assert
			if !slices.Equal(f.did, tt.want) {
				t.Fatalf("did %v, want %v", f.did, tt.want)
			}
		})
	}
}

func TestAFailedCompactionsLogIsStillEmptied(t *testing.T) {
	// Arrange: the file has no incremental vacuuming, and the log the failed
	// compaction filled.
	f := newFixture(t)
	f.compactErr = errFake
	f.space.LogBytes = 1 << 30

	// Act
	f.keeper.look(context.Background())
	f.keeper.look(context.Background())

	// Assert
	if f.count("compact") != 1 || f.count("reset") != 1 || f.count("return") != 0 {
		t.Fatalf("did %v, want the log emptied and no step, which would free nothing", f.did)
	}
}

func TestAnOvergrownLogIsEmptiedThoughACompactionWaits(t *testing.T) {
	// Arrange: a reader keeps the log, and the wait is looked at every 5 seconds.
	f := newFixture(t)
	f.slotTaken = true
	f.space.LogBytes = filestate.LogBytesKept + 1
	var resets []int

	// Act
	for _, at := range []time.Duration{0, retryEvery, lookEvery - time.Second, lookEvery} {
		f.clock.AdvanceTo(epoch.Add(at))
		f.keeper.look(context.Background())
		resets = append(resets, f.count("reset"))
	}

	// Assert
	if want := []int{1, 1, 1, 2}; !slices.Equal(resets, want) || f.count("compact") != 0 {
		t.Fatalf("the log was asked for %v times after each look, want %v, once a minute", resets, want)
	}
}

// run starts the keeper's loop and answers how it ended.
func (f *fixture) run(ctx context.Context) <-chan error {
	ended := make(chan error, 1)
	go func() { ended <- f.keeper.Run(ctx) }()
	return ended
}

func TestTheLoopGivesWayWhenTheDaemonEnds(t *testing.T) {
	tests := []struct {
		name string
		// arrange sets the state the daemon ends in, and answers once the loop
		// stands there.
		arrange   func(f *fixture) (standing func())
		wantLooks int
		// wantAsked is how many waits the loop asked for in all.
		wantAsked int
	}{
		{name: "before it writes", arrange: func(f *fixture) func() {
			f.promoted = make(chan struct{})
			return func() {}
		}},
		{name: "while it waits for a quiet moment", wantLooks: 1, wantAsked: 2, arrange: func(f *fixture) func() {
			f.slotTaken = true
			return func() { f.clock.EndNext(); f.clock.NextAsked() }
		}},
		{name: "once it could not look at the file", wantLooks: 1, wantAsked: 1, arrange: func(f *fixture) func() {
			f.spaceErr = errFake
			return func() {
				f.clock.EndNext()
				if _, err := f.log.Await(context.Background(), dlog.RecordQuery{Operation: opKeep}); err != nil {
					panic(err)
				}
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			standing := tt.arrange(f)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := f.run(ctx)
			standing()

			// Act
			cancel()

			// Assert
			if err := <-ended; !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want its context's end", err)
			}
			if f.count("compact") != 0 || f.count("hold") != 0 || f.count("look") != tt.wantLooks || len(f.clock.Asked()) != tt.wantAsked {
				t.Fatalf("did %v with %d waits asked for, want %d looks, %d waits and nothing begun", f.did, len(f.clock.Asked()), tt.wantLooks, tt.wantAsked)
			}
		})
	}
}

func TestACompactionTheDaemonsEndCutShortIsNoFailure(t *testing.T) {
	// Arrange
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.onCompact, f.compactErr = cancel, context.Canceled

	// Act
	f.keeper.look(ctx)

	// Assert
	if f.holding || len(f.log.Records()) != 0 {
		t.Fatalf("slot held %v, records %v; want it given back and nothing said", f.holding, f.log.Records())
	}
}

func TestTheFirstLookWaitsOutTheBoot(t *testing.T) {
	// Arrange
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	ended := f.run(ctx)

	// Act
	first := f.clock.NextAsked()
	f.clock.Advance(first)
	next := f.clock.NextAsked()
	cancel()
	<-ended

	// Assert
	if first != startDelay || next != lookEvery || f.count("compact") != 1 {
		t.Fatalf("looked after %v and then %v, did %v; want %v, %v and one compaction", first, next, f.did, startDelay, lookEvery)
	}
}
