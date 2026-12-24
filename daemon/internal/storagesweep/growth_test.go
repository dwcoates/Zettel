package storagesweep

import (
	"context"
	"errors"
	"io/fs"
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

func TestWhenABuildCacheTrimIsDue(t *testing.T) {
	unreadable := errors.New("input/output error")
	const free = 100 * gib
	tests := []struct {
		name string
		// last is what the last pass left; nil is no pass yet.
		last       *cacheGrowth
		after      time.Duration
		volume     fakeVolume
		want       bool
		wantErrors int
	}{
		{name: "no pass has ended", want: true},
		{name: "the volume filled by less than the room", last: &cacheGrowth{free: free, room: 8 * gib}, after: time.Minute, volume: fakeVolume{free: free - 8*gib + 1}},
		{name: "the volume filled by the room", last: &cacheGrowth{free: free, room: 8 * gib}, after: time.Minute, volume: fakeVolume{free: free - 8*gib}, want: true},
		{name: "the volume was freed", last: &cacheGrowth{free: free, room: 8 * gib}, after: time.Minute, volume: fakeVolume{free: free + 50*gib}},
		{name: "the cadence passed though nothing grew", last: &cacheGrowth{free: free, room: 8 * gib}, after: DefaultBuildCacheEvery, volume: fakeVolume{free: free}, want: true},
		{name: "a pass that measured nothing waits for the cadence", last: &cacheGrowth{room: anyGrowth}, after: time.Minute},
		{name: "a pass that measured nothing is repeated at the cadence", last: &cacheGrowth{room: anyGrowth}, after: DefaultBuildCacheEvery, want: true},
		{name: "a volume that cannot be read is an error and waits for the cadence", last: &cacheGrowth{free: free, room: 8 * gib}, after: time.Minute, volume: fakeVolume{err: unreadable}, wantErrors: 1},
		{name: "a cache removed since waits for the cadence", last: &cacheGrowth{free: free, room: 8 * gib}, after: time.Minute, volume: fakeVolume{err: fs.ErrNotExist}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			w.volume = &tt.volume
			s := w.sweeper()
			if tt.last != nil {
				s.growth.passed(now, tt.last.free, tt.last.room)
			}

			// Act.
			got := s.buildCacheTrimDue(now.Add(tt.after))

			// Assert.
			if got != tt.want {
				t.Fatalf("due = %v, want %v", got, tt.want)
			}
			if errs := w.buildCacheRecords(dlog.LevelError); len(errs) != tt.wantErrors {
				t.Fatalf("error records %+v, want %d", errs, tt.wantErrors)
			}
		})
	}
}

func TestATrimMadeDueByGrowthIsRecordedWithWhatFilled(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cacheDir = cacheRoot
	w.volume.free = 90 * gib
	s := w.sweeper()
	s.growth.passed(now, 100*gib, 8*gib)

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
	tests := []struct {
		name     string
		bounded  func(dir string) []BoundedDir
		dryRun   bool
		volume   fakeVolume
		wantRoom int64
		wantNone bool
	}{
		{name: "the room the trimmed cache has left", bounded: func(dir string) []BoundedDir {
			return []BoundedDir{{Name: "go-build", Dir: dir, Bound: 8 * gib, Target: 8 * gib}}
		}, volume: fakeVolume{free: 7}, wantRoom: 8*gib - 30},
		{name: "the least room of several caches", bounded: func(dir string) []BoundedDir {
			return []BoundedDir{{Name: "a", Dir: dir, Bound: 8 * gib, Target: 8 * gib}, {Name: "b", Dir: dir, Bound: 6 * gib, Target: 6 * gib}}
		}, volume: fakeVolume{free: 7}, wantRoom: 6*gib - 30},
		{name: "nothing bounded leaves any growth", bounded: func(string) []BoundedDir { return nil }, volume: fakeVolume{free: 7}, wantRoom: anyGrowth},
		{name: "a volume that cannot be read leaves any growth", bounded: func(dir string) []BoundedDir {
			return []BoundedDir{{Name: "go-build", Dir: dir, Bound: 8 * gib, Target: 8 * gib}}
		}, volume: fakeVolume{err: errors.New("input/output error")}, wantRoom: anyGrowth},
		{name: "a dry run records nothing", bounded: func(dir string) []BoundedDir {
			return []BoundedDir{{Name: "go-build", Dir: dir, Bound: 8 * gib, Target: 8 * gib}}
		}, dryRun: true, wantNone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			dir, _, _, _ := w.goCache()
			w.bounded = tt.bounded(dir)
			w.cacheDir = cacheRoot
			w.volume = &tt.volume
			s := w.sweeper()

			// Act.
			if _, err := s.TrimBuildCache(context.Background(), tt.dryRun); err != nil {
				t.Fatalf("TrimBuildCache: %v", err)
			}

			// Assert.
			at, free, room := s.growth.last()
			if tt.wantNone {
				if !at.IsZero() || tt.volume.reads != 0 {
					t.Fatalf("a pass was recorded at %v after %d reads, want none", at, tt.volume.reads)
				}
				return
			}
			if !at.Equal(now) || free != tt.volume.free || room != tt.wantRoom {
				t.Fatalf("recorded (%v, %d, %d), want (%v, %d, %d)", at, free, room, now, tt.volume.free, tt.wantRoom)
			}
		})
	}
}

func TestACacheThatCouldNotBeMeasuredLeavesAnyGrowth(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	missing := BoundedDir{Name: "go-build", Dir: w.root + "/absent", Bound: 1, Target: 1}
	report := Report{Kept: map[KeepReason]int{}}

	// Act.
	room := w.sweeper().sweepBounded(context.Background(), missing, &report)

	// Assert.
	if room != anyGrowth {
		t.Fatalf("room %d, want any growth", room)
	}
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s := w.sweeper()
	trims := func() int { return len(w.boundedMessages()) }

	// Act.
	go func() {
		defer close(done)
		s.runBuildCacheTrims(ctx)
	}()
	<-w.clock.Asked
	atStart := trims()
	w.clock.Fire <- now
	<-w.clock.Asked
	notGrown := trims()
	w.volume.free -= 8 * gib
	w.clock.Fire <- now
	<-w.clock.Asked
	grown := trims()
	cancel()
	<-done

	// Assert.
	if atStart != 1 || notGrown != 1 || grown != 2 {
		t.Fatalf("trims %d at the start, %d with nothing grown, %d once the volume filled; want 1, 1 and 2", atStart, notGrown, grown)
	}
}
