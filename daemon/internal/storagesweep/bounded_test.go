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
)

// goCache lays out a Go build cache under the world's root: its bookkeeping
// files at the top, and three entries of 10 bytes last used 3, 2 and 1 days
// ago, in two of its subdirectories.
func (w *world) goCache() (dir, oldest, middle, newest string) {
	w.t.Helper()
	dir = filepath.Join(w.root, "go-build")
	w.write(filepath.Join(dir, "trim.txt"), "1700000000", now.Add(-30*day))
	w.write(filepath.Join(dir, "README"), "cache", now.Add(-30*day))
	oldest, middle, newest = filepath.Join(dir, "0a", "aaa-a"), filepath.Join(dir, "0b", "bbb-d"), filepath.Join(dir, "0a", "ccc-d")
	w.write(oldest, "0123456789", now.Add(-3*day))
	w.write(middle, "0123456789", now.Add(-2*day))
	w.write(newest, "0123456789", now.Add(-1*day))
	return dir, oldest, middle, newest
}

func TestTheBoundedRule(t *testing.T) {
	tests := []struct {
		name      string
		bound     int64
		target    int64
		dryRun    bool
		wantGone  []int
		wantFreed int64
	}{
		{name: "a cache within its bound is only measured, though past its target", bound: 30, target: 10},
		{name: "a cache past its bound loses its least recently used entries until it is down to its target", bound: 29, target: 15, wantGone: []int{0, 1}, wantFreed: 20},
		{name: "a cache whose target is its bound loses only what is past it", bound: 20, target: 20, wantGone: []int{0}, wantFreed: 10},
		{name: "a dry run deletes nothing and reports what would go", bound: 29, target: 15, dryRun: true, wantFreed: 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			dir, oldest, middle, newest := w.goCache()
			entries := []string{oldest, middle, newest}
			w.bounded = []BoundedDir{{Name: "go-build", Dir: dir, Bound: tt.bound, Target: tt.target}}

			// Act
			report := w.sweep(tt.dryRun)

			// Assert
			if len(report.Measured) != 1 || report.Measured[0] != (Measured{Name: "go-build", Dir: dir, Bytes: 30, Bound: tt.bound}) {
				t.Fatalf("measured %+v, want the cache's 30 bytes of entries against its bound", report.Measured)
			}
			gone := map[int]bool{}
			for _, i := range tt.wantGone {
				gone[i] = true
			}
			for i, e := range entries {
				if exists(e) == gone[i] {
					t.Errorf("entry %s exists %v, want gone %v", e, exists(e), gone[i])
				}
			}
			if !exists(filepath.Join(dir, "trim.txt")) || !exists(filepath.Join(dir, "README")) {
				t.Errorf("the cache's own bookkeeping was deleted")
			}
			if tt.wantFreed == 0 {
				if len(report.Removed) != 0 {
					t.Fatalf("removed %+v, want none", report.Removed)
				}
				return
			}
			if len(report.Removed) != 1 || report.Removed[0] != (Removal{Path: dir, Reason: ReasonOverBound, Bytes: tt.wantFreed}) {
				t.Fatalf("removed %+v, want one removal of the cache freeing %d bytes", report.Removed, tt.wantFreed)
			}
		})
	}
}

// TestTheBuildCachesOwnTrimsKeepItUnderItsBound pins that the size bound holds
// at the trims' cadence and not only in the daily sweep: every entry here is
// inside the age rule's window.
func TestTheBuildCachesOwnTrimsKeepItUnderItsBound(t *testing.T) {
	// Arrange
	w := newWorld(t)
	dir, oldest, middle, newest := w.goCache()
	w.bounded = []BoundedDir{{Name: "go-build", Dir: dir, Bound: 15, Target: 15}}

	// Act
	report := w.trim(false)

	// Assert
	if exists(oldest) || exists(middle) || !exists(newest) {
		t.Fatalf("entries exist %v %v %v, want only the newest kept", exists(oldest), exists(middle), exists(newest))
	}
	if want := []Removal{{Path: dir, Reason: ReasonOverBound, Bytes: 20}}; !slices.Equal(report.Removed, want) {
		t.Fatalf("removed %+v, want %+v", report.Removed, want)
	}
}

func TestMeasuringABoundedCache(t *testing.T) {
	const dir = "/cache"
	unreadable := errors.New("input/output error")
	entry := cacheFile{name: "h1-d", size: 7, mod: now}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		path    string
		file    cacheFile
		walkErr error
		want    []boundedEntry
		wantErr error
	}{
		{name: "an entry is measured", path: "/cache/0a/h1-d", file: entry, want: []boundedEntry{{path: "/cache/0a/h1-d", bytes: 7, used: now}}},
		{name: "the cache's own bookkeeping is not an entry", path: "/cache/trim.txt", file: cacheFile{name: "trim.txt", size: 9}},
		{name: "a subdirectory gone before it is listed is passed over", path: "/cache/0a", file: cacheFile{name: "0a", dir: true}, walkErr: fs.ErrNotExist},
		{name: "an entry gone before it is read is passed over", path: "/cache/0a/h1-d", file: cacheFile{name: "h1-d", infoErr: fs.ErrNotExist}},
		{name: "the cache itself missing ends the walk", path: dir, file: cacheFile{name: "cache", dir: true}, walkErr: fs.ErrNotExist, wantErr: fs.ErrNotExist},
		{name: "a subdirectory that cannot be listed ends the walk", path: "/cache/0a", file: cacheFile{name: "0a", dir: true}, walkErr: unreadable, wantErr: unreadable},
		{name: "an entry that cannot be read ends the walk", path: "/cache/0a/h1-d", file: cacheFile{name: "h1-d", infoErr: unreadable}, wantErr: unreadable},
		{name: "a context that ended ends the walk", ctx: cancelled, path: "/cache/0a/h1-d", file: entry, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var got []boundedEntry
			ctx := cmp.Or(tt.ctx, context.Background())

			// Act
			err := measuring(ctx, dir, func(e boundedEntry) { got = append(got, e) })(tt.path, tt.file, tt.walkErr)

			// Assert
			if !errors.Is(err, tt.wantErr) || !slices.Equal(got, tt.want) {
				t.Fatalf("measuring = %v with %+v, want %v with %+v", err, got, tt.wantErr, tt.want)
			}
		})
	}
}

// boundedMessages is the bounded rule's records, by message.
func (w *world) boundedMessages() []string {
	var out []string
	for _, r := range w.log.Records() {
		if r.Operation == opBounded {
			out = append(out, r.Message)
		}
	}
	return out
}

func TestABoundedTrimStopsWithItsContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		act  func(*Sweeper, BoundedDir, []boundedEntry, *Report)
		want string
	}{
		{
			name: "while the cache is measured",
			act:  func(s *Sweeper, b BoundedDir, _ []boundedEntry, r *Report) { s.sweepBounded(cancelled, b, r) },
			want: "the trim of a bounded cache stopped with the daemon before it was measured",
		},
		{
			name: "while its entries are deleted",
			act:  func(s *Sweeper, b BoundedDir, e []boundedEntry, r *Report) { s.trimOldest(cancelled, b, e, 20, r) },
			want: "the trim of a bounded cache stopped with the daemon",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			dir, oldest, middle, _ := w.goCache()
			entries := []boundedEntry{{path: oldest, bytes: 10, used: now.Add(-3 * day)}, {path: middle, bytes: 10, used: now.Add(-2 * day)}}
			report := Report{Kept: map[KeepReason]int{}}

			// Act
			tt.act(w.sweeper(), BoundedDir{Name: "go-build", Dir: dir, Bound: 1, Target: 1}, entries, &report)

			// Assert
			if !exists(oldest) || !exists(middle) || report.Failures != 0 || len(report.Removed) != 0 || len(w.errors()) != 0 {
				t.Fatalf("report %+v errors %v, entries exist %v %v; want nothing deleted and no failure", report, w.errors(), exists(oldest), exists(middle))
			}
			if got := w.boundedMessages(); !slices.Equal(got, []string{tt.want}) {
				t.Fatalf("records %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAnEntryUsedSinceItWasMeasuredIsKept(t *testing.T) {
	// Arrange: the oldest entry was measured before a build took it up.
	w := newWorld(t)
	dir, oldest, middle, newest := w.goCache()
	entries := []boundedEntry{
		{path: oldest, bytes: 10, used: now.Add(-4 * day)},
		{path: middle, bytes: 10, used: now.Add(-2 * day)},
		{path: newest, bytes: 10, used: now.Add(-1 * day)},
	}
	report := Report{Kept: map[KeepReason]int{}}

	// Act
	w.sweeper().trimOldest(context.Background(), BoundedDir{Name: "go-build", Dir: dir, Bound: 20, Target: 20}, entries, 30, &report)

	// Assert
	if !exists(oldest) || exists(middle) || !exists(newest) {
		t.Fatalf("entries exist %v %v %v, want the one in use kept and the next oldest deleted", exists(oldest), exists(middle), exists(newest))
	}
}

// TestATrimAnswersTheRoomItLeft trims entries that are already gone, whose
// recorded sizes alone count.
func TestATrimAnswersTheRoomItLeft(t *testing.T) {
	bounded := BoundedDir{Name: "go-build", Bound: 64 * gib, Target: 56 * gib}
	tests := []struct {
		name  string
		sizes []int64
		want  int64
	}{
		{name: "trimmed to its target", sizes: []int64{14 * gib, 56 * gib}, want: 8 * gib},
		{name: "trimmed below its target by the last entry it took", sizes: []int64{20 * gib, 50 * gib}, want: 14 * gib},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			b := bounded
			b.Dir = w.root
			var entries []boundedEntry
			var total int64
			for i, size := range tt.sizes {
				entries = append(entries, boundedEntry{path: filepath.Join(w.root, "0a", string(rune('a'+i))+"-d"), bytes: size, used: now.Add(time.Duration(i-9) * time.Hour)})
				total += size
			}
			report := Report{Kept: map[KeepReason]int{}}

			// Act
			room := w.sweeper().trimOldest(context.Background(), b, entries, total, &report)

			// Assert
			if room != tt.want {
				t.Fatalf("room %d, want %d", room, tt.want)
			}
		})
	}
}

func TestAMissingBoundedCacheIsNothingToMeasure(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.bounded = []BoundedDir{{Name: "go-build", Dir: filepath.Join(w.root, "absent"), Bound: 1, Target: 1}}

	// Act
	report := Report{Kept: map[KeepReason]int{}}
	room := w.sweeper().sweepBounded(context.Background(), w.bounded[0], &report)

	// Assert
	if report.Failures != 0 || len(report.Measured) != 0 || len(w.errors()) != 0 || room != minBuildCacheRoom {
		t.Fatalf("report %+v errors %v room %d, want a quiet rule that measured nothing and left the least room", report, w.errors(), room)
	}
}

func TestAnUnreadableBoundedCacheIsAnErrorAndIsNotTrimmed(t *testing.T) {
	// Arrange: a subdirectory the sweep cannot list.
	w := newWorld(t)
	dir, oldest, _, _ := w.goCache()
	locked := filepath.Join(dir, "0a")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	report := Report{Kept: map[KeepReason]int{}}

	// Act
	room := w.sweeper().sweepBounded(context.Background(), BoundedDir{Name: "go-build", Dir: dir, Bound: 1, Target: 1}, &report)

	// Assert
	if err := os.Chmod(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	errs := w.errors()
	if report.Failures != 1 || len(report.Removed) != 0 || !exists(oldest) || len(errs) != 1 ||
		errs[0].Operation != opBounded || errs[0].Context["name"] != "go-build" || errs[0].Context["dir"] != dir || room != minBuildCacheRoom {
		t.Fatalf("report %+v errors %v room %d, want one recorded failure, nothing deleted and the least room left", report, errs, room)
	}
}

func TestAnEntryThatCannotBeDeletedIsAnErrorAndTheTrimGoesOn(t *testing.T) {
	// Arrange: the oldest entry's directory refuses deletions, so the trim
	// takes the next oldest in its place.
	w := newWorld(t)
	dir, oldest, middle, newest := w.goCache()
	w.write(filepath.Join(dir, "0c", "zzz-d"), "0123456789", now.Add(-4*day))
	stuck := filepath.Join(dir, "0c")
	if err := os.Chmod(stuck, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o755) })
	w.bounded = []BoundedDir{{Name: "go-build", Dir: dir, Bound: 25, Target: 25}}

	// Act
	report := w.sweep(false)

	// Assert
	errs := w.errors()
	if report.Failures != 1 || len(errs) != 1 || errs[0].Context["path"] != filepath.Join(stuck, "zzz-d") {
		t.Fatalf("report %+v errors %v, want the stuck entry's failure recorded", report, errs)
	}
	if exists(oldest) || exists(middle) || !exists(newest) {
		t.Fatalf("oldest %v middle %v newest %v, want the two next oldest deleted in the stuck one's place", exists(oldest), exists(middle), exists(newest))
	}
	if len(report.Removed) != 1 || report.Removed[0].Bytes != 20 {
		t.Fatalf("removed %+v, want 20 bytes freed", report.Removed)
	}
}
