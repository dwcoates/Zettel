package storagesweep

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// fakeVolume is the scripted volume the build cache lies on.
type fakeVolume struct {
	free  int64
	err   error
	reads int
}

func (v *fakeVolume) readFree(string) (int64, error) {
	v.reads++
	return v.free, v.err
}

const gib int64 = 1 << 30

func TestRoomUnderABound(t *testing.T) {
	bounded := BoundedDir{Bound: 64 * gib, Target: 56 * gib}
	tests := []struct {
		name string
		size int64
		want int64
	}{
		{"an empty cache may grow to its bound", 0, 64 * gib},
		{"a cache at its target may grow to its bound", 56 * gib, 8 * gib},
		{"a cache just under its bound still has the least room", 63 * gib, minBuildCacheRoom},
		{"a cache left past its bound has the least room", 70 * gib, minBuildCacheRoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := roomUnder(bounded, tt.size)

			// Assert.
			if got != tt.want {
				t.Fatalf("roomUnder(%d) = %d, want %d", tt.size, got, tt.want)
			}
		})
	}
}

func known(bytes int64) freeSpace { return freeSpace{bytes: bytes, known: true} }

func TestWhenABuildCacheTrimIsDue(t *testing.T) {
	const free = 100 * gib
	filling := &cacheGrowth{baseline: known(free), room: 8 * gib}
	tests := []struct {
		name string
		// last is what the last pass left; nil is no pass yet.
		last   *cacheGrowth
		after  time.Duration
		volume fakeVolume
		want   bool
	}{
		{name: "no pass has ended", want: true},
		{name: "the volume filled by less than the room", last: filling, after: time.Minute, volume: fakeVolume{free: free - 8*gib + 1}},
		{name: "the volume filled by the room", last: filling, after: time.Minute, volume: fakeVolume{free: free - 8*gib}, want: true},
		{name: "the volume was freed", last: filling, after: time.Minute, volume: fakeVolume{free: free + 50*gib}},
		{name: "the cadence passed though nothing grew", last: filling, after: DefaultBuildCacheEvery, volume: fakeVolume{free: free}, want: true},
		{name: "a pass with no growth to judge waits for the cadence", last: &cacheGrowth{room: anyGrowth}, after: time.Minute},
		{name: "a pass with no growth to judge is repeated at the cadence", last: &cacheGrowth{room: anyGrowth}, after: DefaultBuildCacheEvery, want: true},
		{name: "a volume that cannot be read waits for the cadence", last: filling, after: time.Minute, volume: fakeVolume{err: errors.New("input/output error")}},
		{name: "a cache removed since waits for the cadence", last: filling, after: time.Minute, volume: fakeVolume{err: fs.ErrNotExist}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			w.volume = &tt.volume
			s := w.sweeper()
			if tt.last != nil {
				s.growth.passed(now, tt.last.baseline, tt.last.room)
			}

			// Act.
			got := s.buildCacheTrimDue(now.Add(tt.after))

			// Assert.
			if got != tt.want {
				t.Fatalf("due = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestGrowthIsCountedAcrossChecks reads the volume at several checks in a row
// after a pass that left 100 GiB free and 8 GiB of room.
func TestGrowthIsCountedAcrossChecks(t *testing.T) {
	unreadable := fakeVolume{err: errors.New("input/output error")}
	missing := fakeVolume{err: fs.ErrNotExist}
	at := func(gibs int64) fakeVolume { return fakeVolume{free: gibs * gib} }
	tests := []struct {
		name     string
		baseline freeSpace
		reads    []fakeVolume
		// want is whether the last check makes a trim due; no earlier one does.
		want       bool
		wantErrors int
	}{
		{name: "growth is counted from the pass, not from the check before", baseline: known(100 * gib), reads: []fakeVolume{at(96), at(92)}, want: true},
		{name: "space freed by something else hides no later growth", baseline: known(100 * gib), reads: []fakeVolume{at(150), at(142)}, want: true},
		{name: "space freed by something else is not growth", baseline: known(100 * gib), reads: []fakeVolume{at(150), at(143)}},
		{name: "a failed read keeps what growth is counted from", baseline: known(100 * gib), reads: []fakeVolume{unreadable, at(92)}, want: true, wantErrors: 1},
		{name: "a pass that could not read the volume counts from the first read", reads: []fakeVolume{at(100), at(92)}, want: true},
		{name: "a cache made after the pass counts from the first read", reads: []fakeVolume{missing, at(100), at(92)}, want: true},
		{name: "a volume that stays unreadable is one error", baseline: known(100 * gib), reads: []fakeVolume{unreadable, unreadable, unreadable}, wantErrors: 1},
		{name: "a volume that fails again after a read is a second error", baseline: known(100 * gib), reads: []fakeVolume{unreadable, at(100), unreadable}, wantErrors: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			s := w.sweeper()
			s.growth.passed(now, tt.baseline, 8*gib)

			// Act.
			var due []bool
			for i, read := range tt.reads {
				*w.volume = read
				due = append(due, s.buildCacheTrimDue(now.Add(time.Duration(i+1)*time.Minute)))
			}

			// Assert.
			want := make([]bool, len(tt.reads))
			want[len(want)-1] = tt.want
			if !slices.Equal(due, want) {
				t.Fatalf("due at each check %v, want %v", due, want)
			}
			if errs := w.buildCacheRecords(dlog.LevelError); len(errs) != tt.wantErrors {
				t.Fatalf("error records %+v, want %d", errs, tt.wantErrors)
			}
		})
	}
}

func TestAnUnreadableVolumeIsRecordedWithItsCause(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cacheDir = cacheRoot
	w.volume.err = errors.New("input/output error")
	s := w.sweeper()
	s.growth.passed(now, known(100*gib), 8*gib)

	// Act.
	s.buildCacheTrimDue(now.Add(time.Minute))

	// Assert.
	errs := w.buildCacheRecords(dlog.LevelError)
	if len(errs) != 1 || errs[0].Context["dir"] != cacheRoot || errs[0].Context["cause"] != "input/output error" {
		t.Fatalf("error records %+v, want one naming the cache and the cause", errs)
	}
}

func TestATrimMadeDueByGrowthIsRecordedWithWhatFilled(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cacheDir = cacheRoot
	w.volume.free = 90 * gib
	s := w.sweeper()
	s.growth.passed(now, known(100*gib), 8*gib)

	// Act.
	s.buildCacheTrimDue(now.Add(2 * time.Minute))

	// Assert.
	records := w.buildCacheRecords(dlog.LevelInfo)
	if len(records) != 1 {
		t.Fatalf("records %+v, want one", records)
	}
	want := map[string]any{"dir": cacheRoot, "filled": 10 * gib, "room": 8 * gib, "free": 90 * gib, "since": "2m0s"}
	for key, value := range want {
		if records[0].Context[key] != value {
			t.Errorf("record's %s = %v, want %v", key, records[0].Context[key], value)
		}
	}
}

func TestWhatAPassRecordsForTheNextTrim(t *testing.T) {
	one := func(dir string) []BoundedDir {
		return []BoundedDir{{Name: "go-build", Dir: dir, Bound: 8 * gib, Target: 8 * gib}}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	trim := func(ctx context.Context, s *Sweeper) (Report, error) { return s.TrimBuildCache(ctx, false) }
	tests := []struct {
		name    string
		bounded func(dir string) []BoundedDir
		// unused is a file the age rule deletes, of so many bytes; zero is none.
		unused       int64
		volume       fakeVolume
		ctx          context.Context
		pass         func(context.Context, *Sweeper) (Report, error)
		wantErr      error
		wantBaseline freeSpace
		wantRoom     int64
		wantNone     bool
	}{
		{name: "the room under the bound of a cache that needed no trim", bounded: one, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700), wantRoom: 8*gib - 30},
		{name: "the least room of several caches", bounded: func(dir string) []BoundedDir {
			return []BoundedDir{{Name: "a", Dir: dir, Bound: 8 * gib, Target: 8 * gib}, {Name: "b", Dir: dir, Bound: 6 * gib, Target: 6 * gib}}
		}, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700), wantRoom: 6*gib - 30},
		{name: "what both rules deleted is free space the pass leaves", bounded: func(dir string) []BoundedDir {
			return []BoundedDir{{Name: "go-build", Dir: dir, Bound: 15, Target: 15}}
		}, unused: 5, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700 + 5 + 20), wantRoom: minBuildCacheRoom},
		{name: "nothing bounded leaves any growth", bounded: func(string) []BoundedDir { return nil }, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700), wantRoom: anyGrowth},
		{name: "a volume that cannot be read leaves the room without a baseline", bounded: one, volume: fakeVolume{err: errors.New("input/output error")}, pass: trim, wantRoom: 8*gib - 30},
		{name: "the whole sweep records its pass too", bounded: one, volume: fakeVolume{free: 700},
			pass: func(ctx context.Context, s *Sweeper) (Report, error) { return s.Sweep(ctx, false) }, wantBaseline: known(700), wantRoom: 8*gib - 30},
		{name: "a dry run records nothing", bounded: one,
			pass: func(ctx context.Context, s *Sweeper) (Report, error) { return s.TrimBuildCache(ctx, true) }, wantNone: true},
		{name: "a pass stopped with its context records nothing", bounded: one, ctx: cancelled, pass: trim, wantErr: context.Canceled, wantNone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			dir, _, _, _ := w.goCache()
			w.bounded = tt.bounded(dir)
			w.cached("0a")
			if tt.unused > 0 {
				w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day), size: tt.unused})
			}
			w.volume = &tt.volume
			s := w.sweeper()

			// Act.
			_, err := tt.pass(cmp.Or(tt.ctx, context.Background()), s)

			// Assert.
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("the pass answered %v, want %v", err, tt.wantErr)
			}
			at, baseline, room := s.growth.last()
			if tt.wantNone {
				if !at.IsZero() {
					t.Fatalf("a pass was recorded at %v, want none", at)
				}
				return
			}
			if !at.Equal(now) || baseline != tt.wantBaseline || room != tt.wantRoom {
				t.Fatalf("recorded (%v, %+v, %d), want (%v, %+v, %d)", at, baseline, room, now, tt.wantBaseline, tt.wantRoom)
			}
		})
	}
}

// scheduled is a sweeper's build cache schedule under way.
type scheduled struct {
	w    *world
	stop context.CancelFunc
	done chan struct{}
}

// schedule starts w's build cache schedule and answers once its first trim is
// over.
func (w *world) schedule(s *Sweeper) *scheduled {
	ctx, stop := context.WithCancel(context.Background())
	out := &scheduled{w: w, stop: stop, done: make(chan struct{})}
	go func() {
		defer close(out.done)
		s.runBuildCacheTrims(ctx)
	}()
	<-w.clock.Asked
	return out
}

// check runs one check of the schedule, and answers once it is over.
func (r *scheduled) check() {
	r.w.clock.Fire <- now
	<-r.w.clock.Asked
}

func (r *scheduled) end() {
	r.stop()
	<-r.done
}

// TestTheBuildCacheIsTrimmedAsItsVolumeFills drives the schedule itself: a
// check that finds the volume no fuller trims nothing, and one that finds it
// filled by the room trims at once, long before the cadence.
func TestTheBuildCacheIsTrimmedAsItsVolumeFills(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	dir, _, _, _ := w.goCache()
	w.bounded = []BoundedDir{{Name: "go-build", Dir: dir, Bound: 8 * gib, Target: 8 * gib}}
	w.cached("0a")
	w.volume.free = 100 * gib
	trims := func() int { return len(w.boundedMessages()) }

	// Act.
	run := w.schedule(w.sweeper())
	atStart := trims()
	run.check()
	notGrown := trims()
	w.volume.free -= 8 * gib
	run.check()
	grown := trims()
	run.end()

	// Assert.
	if atStart != 1 || notGrown != 1 || grown != 2 {
		t.Fatalf("trims %d at the start, %d with nothing grown, %d once the volume filled; want 1, 1 and 2", atStart, notGrown, grown)
	}
}

func TestATrimAnotherSweepRefusedIsRetriedAtTheNextCheck(t *testing.T) {
	// Arrange: another daemon sweeps while the schedule starts.
	w := newWorld(t)
	dir, _, _, _ := w.goCache()
	w.bounded = []BoundedDir{{Name: "go-build", Dir: dir, Bound: 8 * gib, Target: 8 * gib}}
	w.cached("0a")
	s := w.sweeper()
	var run *scheduled

	// Act.
	w.sweeper().guard.Do(w.log, func() { run = w.schedule(s) })
	refused := len(w.boundedMessages())
	run.check()
	retried := len(w.boundedMessages())
	run.end()

	// Assert.
	if refused != 0 || retried != 1 {
		t.Fatalf("trims %d while refused and %d after the next check, want 0 and 1", refused, retried)
	}
}

func TestATrimThatCannotTakeTheLockWaitsForTheCadence(t *testing.T) {
	// Arrange: a file stands where the lock's directory must be made.
	w := newWorld(t)
	w.cached("0a")
	w.write(filepath.Join(w.root, "run"), "not a directory", now)
	s := w.sweeper()

	// Act.
	run := w.schedule(s)
	run.check()
	run.end()

	// Assert.
	if errs := dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSweep}); len(errs) != 1 {
		t.Fatalf("error records %+v, want the first trim's alone", errs)
	}
	if early, due := s.buildCacheTrimDue(now.Add(DefaultBuildCacheEvery-1)), s.buildCacheTrimDue(now.Add(DefaultBuildCacheEvery)); early || !due {
		t.Fatalf("due before the cadence %v and at it %v, want only at it", early, due)
	}
}
