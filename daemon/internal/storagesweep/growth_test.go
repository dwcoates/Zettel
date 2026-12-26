package storagesweep

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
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
			got := roomUnder(64*gib, tt.size)

			// Assert.
			if got != tt.want {
				t.Fatalf("roomUnder(%d) = %d, want %d", tt.size, got, tt.want)
			}
		})
	}
}

func known(bytes int64) freeSpace { return freeSpace{bytes: bytes, known: true} }

func TestWhenTheVolumeHasFilledByTheRoom(t *testing.T) {
	const free = 100 * gib
	filling := &cacheGrowth{baseline: known(free), room: 8 * gib}
	tests := []struct {
		name string
		// last is what the last pass left; nil is no pass yet.
		last   *cacheGrowth
		volume fakeVolume
		want   bool
	}{
		{name: "no pass has ended", want: true},
		{name: "the volume filled by less than the room", last: filling, volume: fakeVolume{free: free - 8*gib + 1}},
		{name: "the volume filled by the room", last: filling, volume: fakeVolume{free: free - 8*gib}, want: true},
		{name: "the volume was freed", last: filling, volume: fakeVolume{free: free + 50*gib}},
		{name: "a volume that cannot be read waits for the cadence", last: filling, volume: fakeVolume{err: errors.New("input/output error")}},
		{name: "a cache removed since waits for the cadence", last: filling, volume: fakeVolume{err: fs.ErrNotExist}},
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
			got := s.buildCacheFilled(now.Add(time.Minute))

			// Assert.
			if got != tt.want {
				t.Fatalf("filled = %v, want %v", got, tt.want)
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
				due = append(due, s.buildCacheFilled(now.Add(time.Duration(i+1)*time.Minute)))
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
	s.buildCacheFilled(now.Add(time.Minute))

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
	s.buildCacheFilled(now.Add(2 * time.Minute))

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
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	trim := func(ctx context.Context, s *Sweeper) (Report, error) { return s.TrimBuildCache(ctx, false) }
	unlistable := func(w *world) { w.cache.readErrs[cacheRoot] = errors.New("input/output error") }
	tests := []struct {
		name          string
		bound, target int64
		// unused is a file the age rule deletes, of so many bytes; zero is none.
		unused       int64
		arrange      func(*world)
		volume       fakeVolume
		ctx          context.Context
		pass         func(context.Context, *Sweeper) (Report, error)
		wantErr      error
		wantBaseline freeSpace
		wantRoom     int64
		// wantNone is a pass that recorded nothing, and wantUnkept one whose
		// record this process alone goes by.
		wantNone, wantUnkept bool
	}{
		{name: "the room under the bound of a cache that needed no trim", bound: 8 * gib, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700), wantRoom: 8*gib - 30},
		{name: "what both rules deleted is free space the pass leaves", bound: 15, unused: 5, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700 + 5 + 20), wantRoom: minBuildCacheRoom},
		{name: "a cache trimmed to its target may grow to its bound", bound: 64 * gib, target: 56 * gib, arrange: func(w *world) {
			w.cached("0c", cacheFile{name: "big-a", mod: now.Add(-day - time.Hour), size: 14 * gib}, cacheFile{name: "bigger-d", mod: now, size: 56*gib - 10})
		}, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700 + 20 + 14*gib), wantRoom: 8 * gib},
		{name: "a cache trimmed below its target by the last entry it took", bound: 64 * gib, target: 56 * gib, arrange: func(w *world) {
			w.cached("0c", cacheFile{name: "big-a", mod: now.Add(-day - time.Hour), size: 20 * gib}, cacheFile{name: "bigger-d", mod: now, size: 50*gib - 10})
		}, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700 + 20 + 20*gib), wantRoom: 14 * gib},
		{name: "an entry that cannot be read leaves the least room", bound: 64 * gib, arrange: func(w *world) {
			w.cached("0c", cacheFile{name: "h1-a", mod: now, size: 50 * gib, infoErr: errors.New("input/output error")})
		}, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700), wantRoom: minBuildCacheRoom},
		{name: "a subdirectory that cannot be listed leaves the least room", bound: 64 * gib, arrange: func(w *world) {
			w.cache.readErrs[w.cached("0c", cacheFile{name: "h1-a", mod: now, size: 50 * gib})] = errors.New("input/output error")
		}, volume: fakeVolume{free: 700}, pass: trim, wantBaseline: known(700), wantRoom: minBuildCacheRoom},
		{name: "a volume that cannot be read leaves the room without a baseline", bound: 8 * gib, volume: fakeVolume{err: errors.New("input/output error")}, pass: trim, wantRoom: 8*gib - 30},
		{name: "the whole sweep records its pass too", bound: 8 * gib, volume: fakeVolume{free: 700},
			pass: func(ctx context.Context, s *Sweeper) (Report, error) { return s.Sweep(ctx, false) }, wantBaseline: known(700), wantRoom: 8*gib - 30},
		{name: "a missing cache leaves the least room", bound: 8 * gib, arrange: func(w *world) { delete(w.cache.dirs, cacheRoot) }, volume: fakeVolume{err: fs.ErrNotExist}, pass: trim, wantRoom: minBuildCacheRoom},
		{name: "a cache that cannot be listed leaves the least room, for this process alone", bound: 8 * gib, arrange: unlistable, volume: fakeVolume{free: 700}, pass: trim,
			wantBaseline: known(700), wantRoom: minBuildCacheRoom, wantUnkept: true},
		{name: "a dry run records nothing", bound: 8 * gib,
			pass: func(ctx context.Context, s *Sweeper) (Report, error) { return s.TrimBuildCache(ctx, true) }, wantNone: true},
		{name: "a pass stopped with its context records nothing", bound: 8 * gib, ctx: cancelled, pass: trim, wantErr: context.Canceled, wantNone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			w.threeEntries()
			w.bound, w.target = tt.bound, tt.target
			if tt.unused > 0 {
				w.cached("0d", cacheFile{name: "h1-a", mod: now.Add(-30 * day), size: tt.unused})
			}
			if tt.arrange != nil {
				tt.arrange(w)
			}
			w.volume = &tt.volume
			s := w.sweeper()

			// Act.
			_, err := tt.pass(cmp.Or(tt.ctx, context.Background()), s)

			// Assert.
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("the pass answered %v, want %v", err, tt.wantErr)
			}
			if kept := exists(w.growthPath()); kept != (!tt.wantNone && !tt.wantUnkept) {
				t.Fatalf("a record for the next process was kept: %v", kept)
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
			if tt.wantUnkept {
				return
			}
			next := w.sweeper()
			next.loadGrowth()
			if keptAt, keptBaseline, keptRoom := next.growth.last(); !keptAt.Equal(at) || keptBaseline != baseline || keptRoom != room {
				t.Fatalf("the next process takes up (%v, %+v, %d), want what the pass left", keptAt, keptBaseline, keptRoom)
			}
		})
	}
}

// keepGrowth keeps kept as an earlier process would have.
func (w *world) keepGrowth(kept keptGrowth) {
	w.t.Helper()
	w.cacheDir = cacheRoot
	if err := w.sweeper().growthFile().Save(kept); err != nil {
		w.t.Fatal(err)
	}
}

func TestAPassOfThisProcessStandsOverAnEarlierOnes(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.keepGrowth(keptGrowth{Dir: cacheRoot, At: now.Add(-time.Hour), Room: gib})
	s := w.sweeper()
	s.growth.passed(now, known(100*gib), 8*gib)

	// Act.
	s.loadGrowth()

	// Assert.
	if at, baseline, room := s.growth.last(); !at.Equal(now) || baseline != known(100*gib) || room != 8*gib {
		t.Fatalf("the growth is (%v, %+v, %d), want this process's own pass", at, baseline, room)
	}
}

func TestAGrowthRecordThatCannotBeReadIsAnErrorAndMakesATrimDue(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cacheDir = cacheRoot
	w.write(w.growthPath(), "{", now)
	s := w.sweeper()

	// Act.
	s.loadGrowth()

	// Assert.
	errs := w.buildCacheRecords(dlog.LevelError)
	if len(errs) != 1 || errs[0].Context["record"] != w.growthPath() || errs[0].Context["cause"] == "" {
		t.Fatalf("error records %+v, want one naming the record and the cause", errs)
	}
	if !s.buildCacheFilled(now) {
		t.Fatal("no trim is due though nothing says how far the cache grew")
	}
}

func TestAGrowthRecordThatCannotBeKeptIsAnErrorAndTheTrimStands(t *testing.T) {
	// Arrange: a directory stands where the record goes.
	w := newWorld(t)
	w.threeEntries()
	w.write(filepath.Join(w.growthPath(), "in-the-way"), "", now)
	s := w.sweeper()

	// Act.
	_, err := s.TrimBuildCache(context.Background(), false)

	// Assert.
	errs := w.buildCacheRecords(dlog.LevelError)
	if err != nil || len(errs) != 1 || errs[0].Context["record"] != w.growthPath() || errs[0].Context["cause"] == "" {
		t.Fatalf("TrimBuildCache = %v, error records %+v; want the trim done and one record", err, errs)
	}
	if at, _, _ := s.growth.last(); !at.Equal(now) || !exists(w.trimmedPath()) {
		t.Fatal("the trim is not this process's last pass, or was not recorded as completed")
	}
}

// scheduled is a sweeper's build cache schedule under way.
type scheduled struct {
	w    *world
	stop context.CancelFunc
	done chan struct{}
}

// schedule starts w's build cache schedule and answers once its first look is
// over, and the trim it may have run.
func (w *world) schedule(s *Sweeper) *scheduled {
	ctx, stop := context.WithCancel(context.Background())
	out := &scheduled{w: w, stop: stop, done: make(chan struct{})}
	go func() {
		defer close(out.done)
		s.runBuildCacheTrims(ctx)
	}()
	w.clock.NextAsked()
	w.clock.NextAsked()
	return out
}

// check runs one check of the schedule, and answers once it is over.
func (r *scheduled) check() {
	r.w.clock.Advance(DefaultBuildCacheCheckEvery)
	r.w.clock.NextAsked()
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
	w.cached("0a")
	w.bound = 8 * gib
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
	w.cached("0a")
	w.bound = 8 * gib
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

func TestATrimThatCannotTakeTheLockIsRetriedAfterTheLeastRoom(t *testing.T) {
	// Arrange: a file stands where the lock's directory is.
	w := newWorld(t)
	w.cached("0a")
	if err := os.Remove(filepath.Join(w.root, "run")); err != nil {
		t.Fatal(err)
	}
	w.write(filepath.Join(w.root, "run"), "not a directory", now)
	w.volume.free = 100 * gib
	attempts := func() int {
		return len(dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSweep}))
	}

	// Act.
	run := w.schedule(w.sweeper())
	run.check()
	notGrown := attempts()
	w.volume.free -= minBuildCacheRoom
	run.check()
	grown := attempts()
	run.end()

	// Assert.
	if notGrown != 1 || grown != 2 {
		t.Fatalf("attempts %d with nothing grown and %d once the volume filled by the least room, want 1 and 2", notGrown, grown)
	}
}
