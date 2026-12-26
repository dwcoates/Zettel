package lockwatch

import (
	"slices"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

const opHeld = "daemon.test.lock_held"

// timed is one TimedMutex on a clock the test moves by hand.
type timed struct {
	m   TimedMutex
	at  time.Time
	log *dlog.TestLogger
}

func newTimed() *timed {
	f := &timed{at: t0, log: dlog.NewTestLogger()}
	f.m.Watch(nil, "test.lock", Holds{
		Log: f.log, Operation: opHeld, Message: logsite.Msg("the test's lock was held past its budget"),
		Now: func() time.Time { return f.at },
	})
	return f
}

// holdFor takes the mutex, lets HELD pass, and releases it.
func (f *timed) holdFor(held time.Duration) {
	f.m.Lock()
	f.at = f.at.Add(held)
	f.m.Unlock()
}

func TestAHoldPastItsBudgetIsRecorded(t *testing.T) {
	tests := []struct {
		name string
		held time.Duration
		want int
	}{
		{name: "a hold under the budget records nothing", held: HoldBudget - time.Millisecond, want: 0},
		{name: "a hold at the budget is recorded once", held: HoldBudget, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newTimed()

			// Act.
			f.holdFor(tt.held)

			// Assert.
			records := of(f.log, dlog.LevelInfo, opHeld)
			if len(records) != tt.want || len(f.log.Records()) != tt.want {
				t.Fatalf("records = %+v, want %d of %s and nothing else", f.log.Records(), tt.want, opHeld)
			}
			if tt.want == 0 {
				return
			}
			got := records[0].Context
			if got["held_ms"] != tt.held.Milliseconds() || got["budget_ms"] != HoldBudget.Milliseconds() ||
				got["long_holds_since_last"] != 0 || got["longest_since_last_ms"] != int64(0) {
				t.Fatalf("context = %+v, want held %dms against %dms and nothing absorbed", got, tt.held.Milliseconds(), HoldBudget.Milliseconds())
			}
		})
	}
}

func TestALongHoldNamesWhoReleasedItAndWhoCalled(t *testing.T) {
	const pkg = "zettel/daemon/internal/lockwatch."
	tests := []struct {
		name   string
		hold   func(f *timed)
		wantBy string
	}{
		{name: "released by a call", hold: (*timed).callsUnlock, wantBy: pkg + "(*timed).callsUnlock"},
		{name: "released by a defer", hold: (*timed).defersUnlock, wantBy: pkg + "(*timed).defersUnlock"},
		{name: "taken by a TryLock", hold: (*timed).triesLock, wantBy: pkg + "(*timed).triesLock"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newTimed()

			// Act.
			tt.hold(f)

			// Assert.
			records := of(f.log, dlog.LevelInfo, opHeld)
			if len(records) != 1 {
				t.Fatalf("records = %+v, want one", f.log.Records())
			}
			callers, _ := records[0].Context["callers"].([]string)
			if records[0].Context["by"] != tt.wantBy || !slices.Contains(callers, pkg+"TestALongHoldNamesWhoReleasedItAndWhoCalled") {
				t.Fatalf("context = %+v, want it by %s and called by this test", records[0].Context, tt.wantBy)
			}
		})
	}
}

// callsUnlock, defersUnlock and triesLock each hold the mutex for the budget.
func (f *timed) callsUnlock() {
	f.m.Lock()
	f.at = f.at.Add(HoldBudget)
	f.m.Unlock()
}

func (f *timed) defersUnlock() {
	f.m.Lock()
	defer f.m.Unlock()
	f.at = f.at.Add(HoldBudget)
}

func (f *timed) triesLock() {
	if !f.m.TryLock() {
		return
	}
	f.at = f.at.Add(HoldBudget)
	f.m.Unlock()
}

func TestLongHoldsInOneIntervalAreAbsorbedIntoTheNextRecord(t *testing.T) {
	// Arrange.
	f := newTimed()

	// Act: three long holds inside one interval, then one past it.
	f.holdFor(HoldBudget)
	f.holdFor(2 * HoldBudget)
	f.holdFor(HoldBudget)
	f.at = f.at.Add(holdEvery)
	f.holdFor(HoldBudget)

	// Assert.
	records := of(f.log, dlog.LevelInfo, opHeld)
	if len(records) != 2 {
		t.Fatalf("records = %+v, want one per interval", records)
	}
	if got := records[1].Context; got["long_holds_since_last"] != 2 || got["longest_since_last_ms"] != (2*HoldBudget).Milliseconds() {
		t.Fatalf("context = %+v, want the two absorbed and the longest of them", got)
	}
}

// TestTheRecordIsWrittenAfterTheRelease pins that nothing waits behind the
// record: the log a hold is recorded on finds the mutex free.
func TestTheRecordIsWrittenAfterTheRelease(t *testing.T) {
	// Arrange.
	f := newTimed()
	watching := &heldAtLog{Logger: f.log, m: &f.m.Mutex}
	f.m.report.Log = watching

	// Act.
	f.holdFor(HoldBudget)

	// Assert.
	if watching.calls != 1 || watching.held {
		t.Fatalf("records = %d, written with the mutex held = %v, want one written after the release", watching.calls, watching.held)
	}
}

// heldAtLog notes whether its mutex was held as a record was written.
type heldAtLog struct {
	dlog.Logger
	m     *Mutex
	calls int
	held  bool
}

func (l *heldAtLog) Log(level, operation string, message logsite.Message, ctx dlog.Context) {
	l.calls++
	l.held = l.held || l.m.Held()
	l.Logger.Log(level, operation, message, ctx)
}

func TestARecordWrittenUnderTheLockWaitsForTheRelease(t *testing.T) {
	// Arrange.
	f := newTimed()
	surfaces := dlog.NewTestSurfaces()
	log := f.m.HoldBack(surfaces).Global()
	surfaces.Observe(func(operation string) {
		if f.m.Held() {
			t.Errorf("%s was written while the lock was held", operation)
		}
	})

	// Act.
	f.m.Lock()
	log.Info("test.first", "first", nil)
	log.Info("test.second", "second", nil)
	f.m.Unlock()

	// Assert.
	records := surfaces.Records()
	if len(records) != 2 || records[0].Operation != "test.first" || records[1].Operation != "test.second" {
		t.Fatalf("records = %+v, want both, in order", records)
	}
}

// TestANestedReleaseWritesNothingOnItsCaller: every write waits for the caller
// to return, so one made on the caller's goroutine would never end.
func TestANestedReleaseWritesNothingOnItsCaller(t *testing.T) {
	// Arrange.
	f := newTimed()
	returned := make(chan struct{})
	surfaces := dlog.NewTestSurfaces()
	surfaces.Observe(func(string) { <-returned })
	f.log.Observe(func(string) { <-returned })
	log := f.m.HoldBack(surfaces).Global()

	// Act.
	f.m.Lock()
	log.Info("test.kept", "kept", nil)
	f.at = f.at.Add(HoldBudget)
	f.m.UnlockNested()
	close(returned)

	// Assert.
	if _, err := f.log.Await(t.Context(), dlog.RecordQuery{Operation: opHeld}); err != nil {
		t.Fatalf("the hold's record: %v", err)
	}
	if got := surfaces.Records(); len(got) != 1 {
		t.Fatalf("records = %+v, want the one kept back, written before the hold's", got)
	}
	by := of(f.log, dlog.LevelInfo, opHeld)[0].Context["by"]
	if by != "zettel/daemon/internal/lockwatch.TestANestedReleaseWritesNothingOnItsCaller" {
		t.Errorf("by = %v, want the caller that released it", by)
	}
}

func TestANestedReleaseWithNothingToWriteFreesTheLock(t *testing.T) {
	// Arrange.
	f := newTimed()

	// Act.
	f.m.Lock()
	f.m.UnlockNested()

	// Assert.
	if f.m.Held() || len(f.log.Records()) != 0 {
		t.Fatalf("held = %v, records = %+v; want it free with nothing recorded", f.m.Held(), f.log.Records())
	}
}

func TestTimedMutexTryLockRefusesWhileHeld(t *testing.T) {
	// Arrange.
	f := newTimed()
	f.m.Lock()

	// Act.
	f.at = f.at.Add(HoldBudget)
	got := f.m.TryLock()
	f.m.Unlock()

	// Assert: refused, and the refusal did not restart the hold's clock.
	if got {
		t.Fatal("TryLock took a mutex that was already held")
	}
	if records := of(f.log, dlog.LevelInfo, opHeld); len(records) != 1 {
		t.Fatalf("records = %+v, want the long hold recorded", f.log.Records())
	}
}

func TestATimedMutexThatReportsToNobodyFailsAtItsFirstLock(t *testing.T) {
	// Arrange.
	var m TimedMutex

	// Act.
	recovered := func() (got any) {
		defer func() { got = recover() }()
		m.Lock()
		return nil
	}()

	// Assert.
	if recovered == nil {
		t.Fatal("a TimedMutex nobody gave a report was locked")
	}
}

func TestTheWatchdogSeesATimedMutex(t *testing.T) {
	// Arrange.
	w := newFixture(t)
	log := dlog.NewTestLogger()
	var m TimedMutex
	m.Watch(w.w, "footer.resolver", Holds{Log: log, Operation: opHeld, Message: logsite.Msg("the watched lock was held past its budget")})
	m.Lock()

	// Act.
	w.ticks(seconds(0, 7)...)

	// Assert.
	got := of(log, dlog.LevelError, opStall)
	if len(got) != 1 || got[0].Context["lock"] != "footer.resolver" {
		t.Fatalf("stall records = %+v, want one naming footer.resolver", got)
	}
}

// TestTimedMutexExcludes pins, under -race, that timing the holds keeps the
// mutex's exclusion, on the real clock Watch gives when none is injected.
func TestTimedMutexExcludes(t *testing.T) {
	// Arrange.
	const workers, rounds = 8, 1000
	var (
		m       TimedMutex
		counter int
		wg      sync.WaitGroup
	)
	m.Watch(nil, "test.lock", Holds{Log: dlog.NewTestLogger(), Operation: opHeld, Message: logsite.Msg("the test's shared lock was held past its budget")})

	// Act.
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				m.Lock()
				counter++
				m.Unlock()
			}
		}()
	}
	wg.Wait()

	// Assert.
	if counter != workers*rounds || m.Held() {
		t.Fatalf("counter = %d, held = %v, want %d and free", counter, m.Held(), workers*rounds)
	}
}
