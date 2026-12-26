package dlog

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"zettel/logging/logsite"
)

// lockedBack is a Holdback on a lock the test takes and releases by hand.
type lockedBack struct {
	*Holdback
	locked bool
}

func newLockedBack() *lockedBack {
	l := &lockedBack{}
	l.Holdback = NewHoldback(func() bool { return l.locked })
	return l
}

// release ends the hold as the lock's owner does.
func (l *lockedBack) release() {
	kept := l.Take()
	l.locked = false
	kept.Write()
}

// TestAKeptRecordIsTheRecordItsCallMade: whichever method made it, and whether it
// was kept back or not, a record is the one the logger beneath would have taken.
func TestAKeptRecordIsTheRecordItsCallMade(t *testing.T) {
	ctx := Context{"count": 3}
	tests := []struct {
		name string
		log  func(l Logger)
	}{
		{name: "debug", log: func(l Logger) { l.Debug("test.op", "took {count}", ctx) }},
		{name: "info", log: func(l Logger) { l.Info("test.op", "took {count}", ctx) }},
		{name: "warn", log: func(l Logger) { l.Warn("test.op", "took {count}", ctx) }},
		{name: "error", log: func(l Logger) { l.Error("test.op", "took {count}", ctx) }},
		{name: "a forwarded message", log: func(l Logger) { l.Log(LevelWarn, "test.op", logsite.Msg("took {count}"), ctx) }},
		{name: "a derived logger", log: func(l Logger) { l.With(Context{"who": "me"}).Info("test.op", "took {count}", ctx) }},
		{name: "a measuring logger", log: func(l Logger) { l.Measuring("count").Info("test.op", "took {count}", ctx) }},
	}
	for _, tt := range tests {
		for _, locked := range []bool{true, false} {
			t.Run(tt.name+map[bool]string{true: ", the lock held", false: ", the lock free"}[locked], func(t *testing.T) {
				// Arrange.
				direct, through := NewTestSurfaces(), NewTestSurfaces()
				back := newLockedBack()
				back.locked = locked
				tt.log(direct.Global())

				// Act.
				tt.log(back.Surfaces(through).Global())

				// Assert.
				if locked {
					if got := through.Records(); len(got) != 0 || !back.Pending() {
						t.Fatalf("records = %+v with the lock held, want none and one pending", got)
					}
					back.release()
				}
				if got, want := through.Records(), direct.Records(); !reflect.DeepEqual(got, want) || back.Pending() {
					t.Fatalf("records = %+v, want %+v", got, want)
				}
			})
		}
	}
}

func TestAKeptRecordHasTheContextItsCallGave(t *testing.T) {
	// Arrange.
	surfaces, back := NewTestSurfaces(), newLockedBack()
	back.locked = true
	ctx := Context{"count": 1}

	// Act: the caller goes on to change its own map.
	back.Surfaces(surfaces).Global().Info("test.op", "counted", ctx)
	ctx["count"] = 2
	back.release()

	// Assert.
	if got := surfaces.Records()[0].Context["count"]; got != 1 {
		t.Fatalf("count = %v, want the 1 it was logged with", got)
	}
}

func TestAKeptRecordIsStampedWithTheInstantOfItsCall(t *testing.T) {
	// Arrange: the holder's call is made a second before the lock is released.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	back := newLockedBack()
	now := time.UnixMilli(1_700_000_000_000)
	clock := func() time.Time { return now }
	back.now, s.now = clock, clock
	log, err := back.Surfaces(s).Workspace(dir)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	back.locked = true
	log.Info("test.held", "made under the lock", nil)
	made := now

	// Act.
	now = now.Add(time.Second)
	back.release()

	// Assert.
	for _, rec := range workspaceRecords(t, dir, "daemon") {
		if rec["operation"] != "test.held" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, rec["timestamp"].(string))
		if err != nil || !at.Equal(made) {
			t.Fatalf("timestamp = %v (%v), want %v, the instant of the call", rec["timestamp"], err, made)
		}
		return
	}
	t.Fatal("the record is not in the workspace's log")
}

func TestADroppedLevelIsNotKept(t *testing.T) {
	// Arrange.
	back := newLockedBack()
	back.locked = true
	log := heldBack{base: WithoutDebug(NewTestLogger()), back: back.Holdback}

	// Act.
	log.Debug("test.op", "dropped", nil)

	// Assert.
	if back.Pending() || Enabled(log, LevelDebug) || !Enabled(log, LevelInfo) {
		t.Fatal("a level the logger beneath drops was kept back")
	}
}

// refusingSurfaces refuses every workspace's own sink.
type refusingSurfaces struct {
	*TestSurfaces
	cause error
}

func (s refusingSurfaces) Workspace(string) (Logger, error) { return nil, s.cause }

func TestHeldBackSurfacesKeepAWorkspacesRecords(t *testing.T) {
	// Arrange.
	surfaces, back := NewTestSurfaces(), newLockedBack()
	through := back.Surfaces(surfaces)
	own, err := through.Workspace("/tmp/ws")
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	back.locked = true

	// Act.
	own.Info("test.own", "own", nil)
	through.WorkspaceOrCentral("/tmp/ws").Info("test.either", "either", nil)

	// Assert.
	if got := surfaces.Records(); len(got) != 0 {
		t.Fatalf("records = %+v with the lock held, want none", got)
	}
	back.release()
	if got := surfaces.Records(); len(got) != 2 || got[0].Operation != "test.own" || got[1].Operation != "test.either" {
		t.Fatalf("records = %+v, want both in order", got)
	}
}

func TestHeldBackSurfacesPassARefusalOn(t *testing.T) {
	// Arrange.
	cause := errors.New("no such workspace")

	// Act.
	log, err := newLockedBack().Surfaces(refusingSurfaces{NewTestSurfaces(), cause}).Workspace("/tmp/ws")

	// Assert.
	if log != nil || !errors.Is(err, cause) {
		t.Fatalf("Workspace = %v, %v; want the refusal", log, err)
	}
}

// TestAHoldersRecordsAreItsOwnToWrite: the next holder's are not among what the
// first took before its release, so neither writes the other's.
func TestAHoldersRecordsAreItsOwnToWrite(t *testing.T) {
	// Arrange.
	surfaces, back := NewTestSurfaces(), newLockedBack()
	back.locked = true
	log := back.Surfaces(surfaces).Global()
	log.Info("test.first", "the first holder's", nil)
	first := back.Take()
	log.Info("test.second", "the next holder's", nil)

	// Act.
	first.Write()

	// Assert.
	if got := surfaces.Records(); len(got) != 1 || got[0].Operation != "test.first" || !back.Pending() {
		t.Fatalf("records = %+v, want the first holder's alone, the next one's pending", got)
	}
}

// TestWhatIsLeftIsTakenOnlyWithTheLockFree: a release that finds the lock taken
// again leaves the new holder's records to it, the one it may panic after
// included.
func TestWhatIsLeftIsTakenOnlyWithTheLockFree(t *testing.T) {
	// Arrange: the next holder has kept a record as the last one looks for what
	// is left.
	surfaces, back := NewTestSurfaces(), newLockedBack()
	back.locked = true
	back.Surfaces(surfaces).Global().Error("test.second", "the next holder's", nil)

	// Act.
	while := back.TakeLeft()
	back.locked = false
	after := back.TakeLeft()

	// Assert.
	if len(while) != 0 {
		t.Errorf("taken with the lock held = %+v, want none", while)
	}
	if len(after) != 1 || back.Pending() {
		t.Errorf("taken with the lock free = %+v, want the one, none pending", after)
	}
}

func TestDirectWritesWhoeverHoldsTheLock(t *testing.T) {
	plain := NewTestLogger()
	surfaces, back := NewTestSurfaces(), newLockedBack()
	back.locked = true
	tests := []struct {
		name    string
		log     Logger
		records func() []Record
	}{
		{name: "a kept-back logger", log: back.Surfaces(surfaces).Global(), records: surfaces.Records},
		{name: "any other", log: plain, records: plain.Records},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			Direct(tt.log).Error("test.op", "written now", nil)

			// Assert.
			if got := tt.records(); len(got) != 1 {
				t.Fatalf("records = %+v, want the one, written with the lock held", got)
			}
		})
	}
}

// TestNoKeptRecordIsLeftBehind: records made with the lock free race holds of it
// that find nothing to write, and every one is written.
func TestNoKeptRecordIsLeftBehind(t *testing.T) {
	// Arrange.
	const writers, each = 8, 200
	surfaces := NewTestSurfaces()
	var lock sync.Mutex
	back := NewHoldback(func() bool {
		if lock.TryLock() {
			lock.Unlock()
			return false
		}
		return true
	})
	log := back.Surfaces(surfaces).Global()
	var all sync.WaitGroup

	// Act.
	for i := range writers {
		all.Add(1)
		go func() {
			defer all.Done()
			for range each {
				if i%2 == 0 {
					lock.Lock()
				}
				log.Info("test.op", "raced", nil)
				if i%2 == 0 {
					kept := back.Take()
					lock.Unlock()
					kept.Write()
					back.TakeLeft().Write()
				}
			}
		}()
	}
	all.Wait()

	// Assert.
	if got := len(surfaces.Records()); got != writers*each {
		t.Fatalf("records = %d, want %d", got, writers*each)
	}
}

// TestARecordAfterAnEvictionReopensItsLogOffTheLock is the case the Holdback is
// for, on real surfaces: the workspace's sink was evicted, so its next record
// looks its id up again, and it is made under the lock.
func TestARecordAfterAnEvictionReopensItsLogOffTheLock(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	back := newLockedBack()
	log, err := back.Surfaces(s).Workspace(dir)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if err := s.Evict(dir); err != nil {
		t.Fatalf("Evict: %v", err)
	}
	lookups := 0
	s.BindWorkspaceIDs(func(path string) (string, error) {
		lookups++
		if back.locked {
			t.Error("the state database was read while the lock was held")
		}
		return mintedTestID(path), nil
	})

	// Act.
	back.locked = true
	log.Info("test.after_eviction", "written under the lock", nil)
	back.release()

	// Assert.
	if lookups != 1 {
		t.Fatalf("lookups = %d, want the one the reopen makes", lookups)
	}
	if !hasOperation(workspaceRecords(t, dir, "daemon"), "test.after_eviction") {
		t.Fatal("the record is not in the workspace's log")
	}
}
