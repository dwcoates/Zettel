package storagesweep

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock/clocktest"
)

// cacheFile is one entry of the scripted build cache.
type cacheFile struct {
	name string
	mod  time.Time
	size int64
	dir  bool
	// infoErr fails the entry's Info.
	infoErr error
}

func (f cacheFile) Name() string { return f.name }
func (f cacheFile) IsDir() bool  { return f.dir }
func (f cacheFile) Type() fs.FileMode {
	if f.dir {
		return fs.ModeDir
	}
	return 0
}
func (f cacheFile) Info() (fs.FileInfo, error) { return f, f.infoErr }
func (f cacheFile) Size() int64                { return f.size }
func (f cacheFile) Mode() fs.FileMode          { return f.Type() }
func (f cacheFile) ModTime() time.Time         { return f.mod }
func (f cacheFile) Sys() any                   { return nil }

// fakeCacheFS is the scripted filesystem the build cache rule walks: no file
// of it is real.
type fakeCacheFS struct {
	dirs       map[string][]cacheFile
	readErrs   map[string]error
	removeErrs map[string]error
	// touched moves an entry's time on
	// as it is next read, as a build taking it up does.
	touched map[string]time.Time
	read    []string
	// stated is every entry whose size and time were read.
	stated  []string
	removed []string
	// onRemove and onLstat, when set, run as an entry is deleted and read.
	onRemove, onLstat func()
}

func newFakeCacheFS() *fakeCacheFS {
	return &fakeCacheFS{dirs: map[string][]cacheFile{}, readErrs: map[string]error{}, removeErrs: map[string]error{}, touched: map[string]time.Time{}}
}

func (f *fakeCacheFS) ReadDir(dir string) ([]fs.DirEntry, error) {
	f.read = append(f.read, dir)
	if err := f.readErrs[dir]; err != nil {
		return nil, err
	}
	files, found := f.dirs[dir]
	if !found {
		return nil, fs.ErrNotExist
	}
	out := make([]fs.DirEntry, len(files))
	for i, file := range files {
		out[i] = file
	}
	return out, nil
}

func (f *fakeCacheFS) Lstat(path string) (fs.FileInfo, error) {
	f.stated = append(f.stated, path)
	if f.onLstat != nil {
		f.onLstat()
	}
	file := f.file(path)
	if file == nil {
		return nil, fs.ErrNotExist
	}
	if at, moved := f.touched[path]; moved {
		file.mod = at
	}
	return *file, file.infoErr
}

func (f *fakeCacheFS) Remove(path string) error {
	if err := f.removeErrs[path]; err != nil {
		return err
	}
	f.removed = append(f.removed, path)
	f.drop(path)
	if f.onRemove != nil {
		f.onRemove()
	}
	return nil
}

// file is the entry at path, nil when there is none.
func (f *fakeCacheFS) file(path string) *cacheFile {
	files := f.dirs[filepath.Dir(path)]
	i := slices.IndexFunc(files, func(c cacheFile) bool { return c.name == filepath.Base(path) })
	if i < 0 {
		return nil
	}
	return &files[i]
}

// drop takes the entry at path out of the cache.
func (f *fakeCacheFS) drop(path string) {
	dir := filepath.Dir(path)
	f.dirs[dir] = slices.DeleteFunc(f.dirs[dir], func(c cacheFile) bool { return c.name == filepath.Base(path) })
}

const cacheRoot = "/cache/go-build"

// cached gives the sweeper a build cache and puts files in its subdirectory
// sub, answering the subdirectory's path.
func (w *world) cached(sub string, files ...cacheFile) string {
	w.cacheDir = cacheRoot
	path := filepath.Join(cacheRoot, sub)
	if !slices.ContainsFunc(w.cache.dirs[cacheRoot], func(f cacheFile) bool { return f.name == sub }) {
		w.cache.dirs[cacheRoot] = append(w.cache.dirs[cacheRoot], cacheFile{name: sub, dir: true})
	}
	w.cache.dirs[path] = append(w.cache.dirs[path], files...)
	return path
}

func (w *world) trim(dryRun bool) Report {
	w.t.Helper()
	report, err := w.sweeper().TrimBuildCache(context.Background(), dryRun)
	if err != nil {
		w.t.Fatalf("TrimBuildCache: %v", err)
	}
	return report
}

func (w *world) buildCacheRecords(level string) []dlog.Record {
	return dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Level: level, Operation: opBuildCache})
}

// at is an instant in November 2026, whose 9th is a Monday, in zone.
func at(zone *time.Location, dayOfMonth, hour int) time.Time {
	return time.Date(2026, time.November, dayOfMonth, hour, 0, 0, 0, zone)
}

func TestBusinessDaysBefore(t *testing.T) {
	zone := time.FixedZone("host", -5*3600)
	tests := []struct {
		name string
		from time.Time
		want time.Time
	}{
		{"a Monday goes back to the Thursday before", at(zone, 9, 15), at(zone, 5, 15)},
		{"a Tuesday goes back to the Friday before", at(zone, 10, 15), at(zone, 6, 15)},
		{"a Wednesday goes back to the Monday", at(zone, 11, 15), at(zone, 9, 15)},
		{"a Thursday goes back to the Tuesday", at(zone, 12, 15), at(zone, 10, 15)},
		{"a Friday goes back to the Wednesday", at(zone, 13, 15), at(zone, 11, 15)},
		{"a Saturday goes back to the Thursday", at(zone, 14, 15), at(zone, 12, 15)},
		{"a Sunday goes back to the Thursday", at(zone, 15, 15), at(zone, 12, 15)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := businessDaysBefore(tt.from, BuildCacheBusinessDays)

			// Assert.
			if !got.Equal(tt.want) {
				t.Fatalf("businessDaysBefore(%v) = %v, want %v", tt.from, got, tt.want)
			}
		})
	}
}

func TestBusinessDaysBeforeNoDaysIsTheSameInstant(t *testing.T) {
	// Arrange.
	from := at(time.UTC, 15, 15)

	// Act.
	got := businessDaysBefore(from, 0)

	// Assert.
	if !got.Equal(from) {
		t.Fatalf("businessDaysBefore(%v, 0) = %v, want it unmoved", from, got)
	}
}

// TestTheBuildCacheRuleCountsBusinessDays runs the rule on each kind of day:
// an entry last used a minute before the cutoff goes, and one last used at
// the cutoff stays.
func TestTheBuildCacheRuleCountsBusinessDays(t *testing.T) {
	tests := []struct {
		name   string
		now    time.Time
		cutoff time.Time
	}{
		{"a Monday run", at(time.UTC, 9, 15), at(time.UTC, 5, 15)},
		{"a Saturday run", at(time.UTC, 14, 15), at(time.UTC, 12, 15)},
		{"a Sunday run", at(time.UTC, 15, 15), at(time.UTC, 12, 15)},
		{"a midweek run", at(time.UTC, 11, 15), at(time.UTC, 9, 15)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			w.clock = clocktest.NewFake(t, tt.now)
			sub := w.cached("0a",
				cacheFile{name: "old-a", mod: tt.cutoff.Add(-time.Minute), size: 4},
				cacheFile{name: "edge-a", mod: tt.cutoff, size: 8},
			)

			// Act.
			report := w.trim(false)

			// Assert.
			if want := []string{filepath.Join(sub, "old-a")}; !slices.Equal(w.cache.removed, want) {
				t.Fatalf("removed %v, want %v", w.cache.removed, want)
			}
			if report.Kept[KeepRecentlyUsedBuildCache] != 1 {
				t.Fatalf("kept %v, want the entry used at the cutoff", report.Kept)
			}
		})
	}
}

func TestTheBuildCacheRuleCountsItsDaysInTheHostsZone(t *testing.T) {
	// Arrange: Monday 01:00 UTC is still Sunday 20:00 on the host, so the
	// cutoff is the host's Thursday 20:00, not the Thursday of the UTC Monday.
	w := newWorld(t)
	w.zone = time.FixedZone("host", -5*3600)
	w.clock = clocktest.NewFake(t, at(time.UTC, 16, 1))
	cutoff := at(w.zone, 12, 20)
	sub := w.cached("0a",
		cacheFile{name: "old-d", mod: cutoff.Add(-time.Minute)},
		cacheFile{name: "kept-d", mod: cutoff.Add(time.Minute)},
	)

	// Act.
	w.trim(false)

	// Assert.
	if want := []string{filepath.Join(sub, "old-d")}; !slices.Equal(w.cache.removed, want) {
		t.Fatalf("removed %v, want %v", w.cache.removed, want)
	}
}

func TestTheBuildCacheRuleDeletesOnlyEntryFilesUnderItsSubdirectories(t *testing.T) {
	// Arrange: everything is long unused; only the two entry files may go.
	w := newWorld(t)
	old := now.Add(-30 * day)
	sub := w.cached("0a",
		cacheFile{name: "h1-a", mod: old, size: 1},
		cacheFile{name: "h1-d", mod: old, size: 2},
		cacheFile{name: "notes.txt", mod: old},
		cacheFile{name: "nested-a", mod: old, dir: true},
	)
	w.cached("fuzz", cacheFile{name: "corpus-a", mod: old})
	w.cached("0a1", cacheFile{name: "h2-a", mod: old})
	w.cache.dirs[cacheRoot] = append(w.cache.dirs[cacheRoot],
		cacheFile{name: "README", mod: old}, cacheFile{name: "trim.txt", mod: old}, cacheFile{name: "ff", mod: old})

	// Act.
	report := w.trim(false)

	// Assert.
	if want := []string{filepath.Join(sub, "h1-a"), filepath.Join(sub, "h1-d")}; !slices.Equal(w.cache.removed, want) {
		t.Fatalf("removed %v, want only %v", w.cache.removed, want)
	}
	if want := []string{cacheRoot, sub}; !slices.Equal(w.cache.read, want) {
		t.Fatalf("listed %v, want only the cache and its one hex subdirectory %v", w.cache.read, want)
	}
	if want := []Removal{{Path: sub, Reason: ReasonUnusedBuildCache, Bytes: 3, Entries: 2}}; !slices.Equal(report.Removed, want) {
		t.Fatalf("report removed %+v, want %+v", report.Removed, want)
	}
}

func TestTheBuildCacheTrimIsRecordedWithItsEntriesAndBytes(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	old := now.Add(-30 * day)
	w.cached("0a", cacheFile{name: "h1-a", mod: old, size: 10}, cacheFile{name: "h2-d", mod: now, size: 99})
	w.cached("0b", cacheFile{name: "h3-d", mod: old, size: 5})

	// Act.
	w.trim(false)

	// Assert.
	infos := w.buildCacheRecords("info")
	if len(infos) != 1 || infos[0].Message != "trimmed the Go build cache of the entries nothing used inside the window" {
		t.Fatalf("want one INFO record of the trim, got %+v", infos)
	}
	c := infos[0].Context
	if c["entries"] != 2 || c["bytes"] != int64(15) || c["kept"] != 1 || c["failures"] != 0 || c["dir"] != cacheRoot || c["dry_run"] != false {
		t.Fatalf("trim record context = %v, want 2 entries, 15 bytes, 1 kept in %s", c, cacheRoot)
	}
	if want := businessDaysBefore(now.In(time.UTC), BuildCacheBusinessDays).Format(time.RFC3339); c["cutoff"] != want {
		t.Fatalf("trim record cutoff = %v, want %s", c["cutoff"], want)
	}
}

func TestADryRunTrimDeletesNothingAndReportsWhatWouldGo(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	sub := w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day), size: 10})

	// Act.
	report := w.trim(true)

	// Assert.
	if len(w.cache.removed) != 0 {
		t.Fatalf("a dry run removed %v", w.cache.removed)
	}
	if want := []Removal{{Path: sub, Reason: ReasonUnusedBuildCache, Bytes: 10, Entries: 1}}; !report.DryRun || !slices.Equal(report.Removed, want) {
		t.Fatalf("dry run report %+v, want %+v", report, want)
	}
	infos := w.buildCacheRecords("info")
	if len(infos) != 1 || infos[0].Message != "would trim the Go build cache of the entries nothing used inside the window" || infos[0].Context["dry_run"] != true {
		t.Fatalf("want one INFO record of what would go, got %+v", infos)
	}
}

func TestABuildCacheEntryThatCannotBeDeletedIsAnErrorAndTheTrimGoesOn(t *testing.T) {
	// Arrange: two entries refuse, a third goes.
	w := newWorld(t)
	old := now.Add(-30 * day)
	sub := w.cached("0a",
		cacheFile{name: "h1-a", mod: old, size: 1},
		cacheFile{name: "h2-a", mod: old, size: 2},
		cacheFile{name: "h3-a", mod: old, size: 4},
	)
	w.cache.removeErrs[filepath.Join(sub, "h1-a")] = errors.New("permission denied")
	w.cache.removeErrs[filepath.Join(sub, "h2-a")] = errors.New("busy")

	// Act.
	report := w.trim(false)

	// Assert.
	if want := []string{filepath.Join(sub, "h3-a")}; !slices.Equal(w.cache.removed, want) {
		t.Fatalf("removed %v, want %v", w.cache.removed, want)
	}
	if want := []Removal{{Path: sub, Reason: ReasonUnusedBuildCache, Bytes: 4, Entries: 1}}; report.Failures != 2 || !slices.Equal(report.Removed, want) {
		t.Fatalf("report %+v, want 2 failures and %+v", report, want)
	}
	errs := w.buildCacheRecords("error")
	if len(errs) != 1 {
		t.Fatalf("want one ERROR record for the subdirectory, got %+v", errs)
	}
	c := errs[0].Context
	if c["subdir"] != sub || c["failures"] != 2 || c["first_path"] != filepath.Join(sub, "h1-a") || c["first_cause"] != "permission denied" {
		t.Fatalf("failure record context = %v", c)
	}
}

func TestAnEntryWhoseAgeCannotBeReadIsAnErrorAndIsKept(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	sub := w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day), infoErr: errors.New("input/output error")})

	// Act.
	report := w.trim(false)

	// Assert.
	if len(w.cache.removed) != 0 || report.Failures != 1 || len(report.Removed) != 0 {
		t.Fatalf("removed %v, report %+v; want nothing removed and one failure", w.cache.removed, report)
	}
	errs := w.buildCacheRecords("error")
	if len(errs) != 1 || errs[0].Context["first_path"] != filepath.Join(sub, "h1-a") || errs[0].Context["first_cause"] != "input/output error" {
		t.Fatalf("want one ERROR record naming the unreadable entry, got %+v", errs)
	}
}

func TestAnEntryTheGoCommandAlreadyTrimmedIsNoFailure(t *testing.T) {
	// Arrange: one entry vanishes before it is read, another before it is
	// deleted.
	w := newWorld(t)
	old := now.Add(-30 * day)
	sub := w.cached("0a",
		cacheFile{name: "h1-a", mod: old, infoErr: fs.ErrNotExist},
		cacheFile{name: "h2-a", mod: old, size: 3},
	)
	w.cache.removeErrs[filepath.Join(sub, "h2-a")] = fs.ErrNotExist

	// Act.
	report := w.trim(false)

	// Assert.
	if report.Failures != 0 || len(report.Removed) != 0 || len(w.buildCacheRecords("error")) != 0 {
		t.Fatalf("report %+v, errors %+v; want no failure and nothing counted", report, w.buildCacheRecords("error"))
	}
}

func TestAnUnlistableCacheSubdirectoryIsAnErrorAndTheTrimGoesOn(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	bad := w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day)})
	good := w.cached("0b", cacheFile{name: "h2-a", mod: now.Add(-30 * day)})
	w.cache.readErrs[bad] = errors.New("permission denied")

	// Act.
	report := w.trim(false)

	// Assert.
	if want := []string{filepath.Join(good, "h2-a")}; report.Failures != 1 || !slices.Equal(w.cache.removed, want) {
		t.Fatalf("removed %v with %d failures, want %v and one failure", w.cache.removed, report.Failures, want)
	}
	errs := w.buildCacheRecords("error")
	if len(errs) != 1 || errs[0].Context["subdir"] != bad || errs[0].Context["first_cause"] != "permission denied" {
		t.Fatalf("want one ERROR record naming the unlistable subdirectory, got %+v", errs)
	}
}

func TestACacheSubdirectoryGoneBeforeItIsListedIsNoFailure(t *testing.T) {
	// Arrange: the cache names a subdirectory that is no longer there.
	w := newWorld(t)
	w.cacheDir = cacheRoot
	w.cache.dirs[cacheRoot] = []cacheFile{{name: "0a", dir: true}}

	// Act.
	report := w.trim(false)

	// Assert.
	if report.Failures != 0 || len(w.buildCacheRecords("error")) != 0 {
		t.Fatalf("report %+v, errors %+v; want no failure", report, w.buildCacheRecords("error"))
	}
}

func TestAnUnlistableBuildCacheIsAnErrorAndNothingIsTrimmed(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day)})
	w.cache.readErrs[cacheRoot] = errors.New("permission denied")

	// Act.
	report := w.trim(false)

	// Assert.
	if report.Failures != 1 || len(w.cache.removed) != 0 {
		t.Fatalf("removed %v with %d failures, want nothing and one failure", w.cache.removed, report.Failures)
	}
	errs := w.buildCacheRecords("error")
	if len(errs) != 1 || errs[0].Context["dir"] != cacheRoot || errs[0].Context["cause"] != "permission denied" {
		t.Fatalf("want one ERROR record naming the cache and the cause, got %+v", errs)
	}
}

func TestAMissingBuildCacheIsNothingToTrim(t *testing.T) {
	// Arrange: the host names a cache directory nothing has made yet.
	w := newWorld(t)
	w.cacheDir = cacheRoot

	// Act.
	report := w.trim(false)

	// Assert.
	if report.Failures != 0 || len(report.Removed) != 0 || len(w.buildCacheRecords("error")) != 0 {
		t.Fatalf("report %+v, want nothing", report)
	}
}

func TestAHostWithNoBuildCacheListsNothing(t *testing.T) {
	// Arrange: no cache directory was given (GOCACHE=off).
	w := newWorld(t)

	// Act.
	report := w.trim(false)

	// Assert.
	if len(w.cache.read) != 0 || len(report.Removed) != 0 {
		t.Fatalf("listed %v, report %+v; want nothing asked of the filesystem", w.cache.read, report)
	}
}

func TestATrimStoppedWithTheDaemonSaysSoAndAnswersTheContextsError(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day)})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	_, err := w.sweeper().TrimBuildCache(ctx, false)

	// Assert.
	if !errors.Is(err, context.Canceled) || len(w.cache.removed) != 0 {
		t.Fatalf("TrimBuildCache = %v, removed %v; want context.Canceled and nothing removed", err, w.cache.removed)
	}
	infos := w.buildCacheRecords("info")
	if len(infos) != 1 || infos[0].Message != "the Go build cache trim stopped with the daemon" {
		t.Fatalf("want one INFO record that the trim stopped, got %+v", infos)
	}
}

func TestTheWholeSweepTrimsTheBuildCacheToo(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	sub := w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day), size: 6})

	// Act.
	report := w.sweep(false)

	// Assert.
	if want := []Removal{{Path: sub, Reason: ReasonUnusedBuildCache, Bytes: 6, Entries: 1}}; !slices.Equal(report.Removed, want) {
		t.Fatalf("sweep removed %+v, want %+v", report.Removed, want)
	}
}

func TestATrimAloneSweepsNothingElse(t *testing.T) {
	// Arrange: a shim directory the whole sweep would delete.
	w := newWorld(t)
	dir := w.shim("deadbeef", now)
	w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day)})

	// Act.
	w.trim(false)

	// Assert.
	if !exists(dir) {
		t.Fatal("a build cache trim deleted shim state")
	}
}

func TestATrimHeldByAnotherDaemonDeletesNothing(t *testing.T) {
	// Arrange: a second sweeper on the same lock trims while the first runs.
	w := newWorld(t)
	w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day)})
	outer := w.sweeper()
	inner := w.sweeper()
	var err error

	// Act.
	outer.guard.Do(w.log, func() { _, err = inner.TrimBuildCache(context.Background(), false) })

	// Assert.
	if !errors.Is(err, ErrHeldElsewhere) || len(w.cache.removed) != 0 {
		t.Fatalf("TrimBuildCache = %v, removed %v; want ErrHeldElsewhere and nothing removed", err, w.cache.removed)
	}
}

func TestTheBuildCacheIsTrimmedAtTheStartAndThenOnItsCadence(t *testing.T) {
	// Arrange: one entry to take at the start, and one to take an hour on.
	w := newWorld(t)
	sub := w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day)})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s := w.sweeper()

	// Act.
	go func() {
		defer close(done)
		s.runBuildCacheTrims(ctx)
	}()
	firstWait := w.clock.NextAsked()
	secondWait := w.clock.NextAsked()
	afterStart := slices.Clone(w.cache.removed)
	w.cache.dirs[sub] = append(w.cache.dirs[sub], cacheFile{name: "h2-a", mod: now.Add(-30 * day)})
	w.clock.AdvanceTo(now.Add(DefaultBuildCacheEvery))
	thirdWait := w.clock.NextAsked()
	cancel()
	<-done

	// Assert.
	if firstWait != 0 || secondWait != DefaultBuildCacheCheckEvery || thirdWait != DefaultBuildCacheCheckEvery {
		t.Fatalf("waits %v, %v, %v, want none and then a check every %v", firstWait, secondWait, thirdWait, DefaultBuildCacheCheckEvery)
	}
	if want := []string{filepath.Join(sub, "h1-a")}; !slices.Equal(afterStart, want) {
		t.Fatalf("removed at the start %v, want %v", afterStart, want)
	}
	if want := filepath.Join(sub, "h2-a"); !slices.Contains(w.cache.removed, want) {
		t.Fatalf("removed %v, want the cadence's trim to take %s", w.cache.removed, want)
	}
}

// TestAStartTrimsOnlyWhenATrimIsDue pins that a restart does not go over the
// cache again: what counts is when a trim last completed, a whole sweep being
// one, and how far the volume has filled since, whichever process ran it.
func TestAStartTrimsOnlyWhenATrimIsDue(t *testing.T) {
	tests := []struct {
		name string
		// before is what an earlier process did, ten minutes before the start.
		before func(*world)
		// filled is how much of the volume was written since.
		filled int64
		want   bool
	}{
		{name: "after another process's trim", before: func(w *world) { w.trim(false) }},
		{name: "after a whole sweep", before: func(w *world) { w.sweep(false) }},
		{name: "after a trim the volume filled by less than the room since", before: func(w *world) { w.trim(false) }, filled: 8*gib - 11},
		{name: "after a trim the volume filled by the room since", before: func(w *world) { w.trim(false) }, filled: 8*gib - 10, want: true},
		{name: "after a trim that left no record of its room", before: func(w *world) {
			w.trim(false)
			if err := os.Remove(w.growthPath()); err != nil {
				w.t.Fatal(err)
			}
		}, want: true},
		{name: "after a trim of another cache", before: func(w *world) {
			w.trim(false)
			w.keepGrowth(keptGrowth{Dir: "/elsewhere", At: now, Room: 8 * gib})
		}, want: true},
		{name: "a dry run is no trim", before: func(w *world) { w.trim(true) }, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-day), size: 10})
			w.bound = 8 * gib
			w.volume.free = 100 * gib
			tt.before(w)
			w.clock.AdvanceTo(now.Add(10 * time.Minute))
			w.volume.free -= tt.filled
			w.cache.read = nil

			// Act: the schedule's first look.
			run := w.schedule(w.sweeper())
			run.end()

			// Assert.
			if trimmed := len(w.cache.read) > 0; trimmed != tt.want {
				t.Fatalf("the start trimmed: %v, want %v", trimmed, tt.want)
			}
			if errs := w.errors(); len(errs) != 0 {
				t.Fatalf("errors %+v, want none", errs)
			}
		})
	}
}

func TestAHostWithNoBuildCacheSchedulesNoTrims(t *testing.T) {
	// Arrange.
	w := newWorld(t)

	// Act.
	w.sweeper().runBuildCacheTrims(context.Background())

	// Assert.
	if len(w.clock.Asked()) != 0 {
		t.Fatal("a host with no build cache waited for a trim")
	}
}

func TestRunStartsBothSchedulesAndReturnsWhenTheyStop(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cached("0a", cacheFile{name: "h1-a", mod: now.Add(-30 * day)})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	s := w.sweeper()

	// Act.
	go func() { result <- s.Run(ctx) }()
	// The build cache's zero wait is over at once, so its first check's wait may
	// be asked before the sweep's: that one is passed over.
	var waits []time.Duration
	for !slices.Contains(waits, 0) || !slices.Contains(waits, DefaultStartDelay) {
		if d := w.clock.NextAsked(); d != DefaultBuildCacheCheckEvery {
			waits = append(waits, d)
		}
	}
	cancel()
	err := <-result

	// Assert.
	slices.Sort(waits)
	if want := []time.Duration{0, DefaultStartDelay}; !slices.Equal(waits, want) {
		t.Fatalf("waits %v, want the build cache's trim at once and the sweep's start delay %v", waits, want)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
}

// --- the size bound ------------------------------------------------------

// threeEntries gives the sweeper a build cache of three entries of 10 bytes
// last used 3, 2 and 1 days ago, in two of its subdirectories.
func (w *world) threeEntries() (oldest, middle, newest string) {
	a := w.cached("0a", cacheFile{name: "aaa-a", mod: now.Add(-3 * day), size: 10}, cacheFile{name: "ccc-d", mod: now.Add(-1 * day), size: 10})
	b := w.cached("0b", cacheFile{name: "bbb-d", mod: now.Add(-2 * day), size: 10})
	w.cache.dirs[cacheRoot] = append(w.cache.dirs[cacheRoot], cacheFile{name: "trim.txt", mod: now.Add(-30 * day), size: 100})
	return filepath.Join(a, "aaa-a"), filepath.Join(b, "bbb-d"), filepath.Join(a, "ccc-d")
}

// boundedMessages is the size bound's records, by message.
func (w *world) boundedMessages() []string {
	var out []string
	for _, r := range w.log.Records() {
		if r.Operation == opBounded {
			out = append(out, r.Message)
		}
	}
	return out
}

func TestTheSizeBound(t *testing.T) {
	runs := []struct {
		name string
		run  func(*world, bool) Report
	}{
		{"in the whole sweep", (*world).sweep},
		// THE BOUND HOLDS AT THE TRIMS' CADENCE and not only in the daily
		// sweep: every entry here is inside the age rule's window.
		{"in the build cache's own trim", (*world).trim},
	}
	tests := []struct {
		name        string
		bound       int64
		target      int64
		dryRun      bool
		wantGone    int
		wantRemoved []Removal
		wantMessage string
	}{
		{name: "a cache within its bound is only measured, though past its target", bound: 30, target: 10,
			wantMessage: "a bounded cache is within its bound"},
		{name: "a cache past its bound loses its least recently used entries until it is down to its target", bound: 29, target: 15, wantGone: 2,
			wantRemoved: []Removal{{Path: cacheRoot, Reason: ReasonOverBound, Bytes: 20}},
			wantMessage: "trimmed a bounded cache's least recently used entries down to its target"},
		{name: "a dry run deletes nothing and reports what would go", bound: 29, target: 15, dryRun: true,
			wantRemoved: []Removal{{Path: cacheRoot, Reason: ReasonOverBound, Bytes: 20}},
			wantMessage: "would trim a bounded cache's least recently used entries down to its target"},
		{name: "a cache whose target is its bound loses only what is past it", bound: 20, target: 20, wantGone: 1,
			wantRemoved: []Removal{{Path: cacheRoot, Reason: ReasonOverBound, Bytes: 10}},
			wantMessage: "trimmed a bounded cache's least recently used entries down to its target"},
	}
	for _, r := range runs {
		for _, tt := range tests {
			t.Run(r.name+"/"+tt.name, func(t *testing.T) {
				// Arrange
				w := newWorld(t)
				oldest, middle, newest := w.threeEntries()
				w.bound, w.target = tt.bound, tt.target

				// Act
				report := r.run(w, tt.dryRun)

				// Assert
				if want := []Measured{{Name: "go-build", Dir: cacheRoot, Bytes: 30, Bound: tt.bound}}; !slices.Equal(report.Measured, want) {
					t.Fatalf("measured %+v, want %+v", report.Measured, want)
				}
				if want := []string{oldest, middle, newest}[:tt.wantGone]; !slices.Equal(w.cache.removed, want) {
					t.Fatalf("deleted %v, want %v", w.cache.removed, want)
				}
				if !slices.Equal(report.Removed, tt.wantRemoved) {
					t.Fatalf("removed %+v, want %+v", report.Removed, tt.wantRemoved)
				}
				if got := w.boundedMessages(); !slices.Equal(got, []string{tt.wantMessage}) {
					t.Fatalf("records %q, want %q", got, tt.wantMessage)
				}
			})
		}
	}
}

// TestTheSizeBoundSparesWhatARunningBuildMayHold: cmd/go does not say that it
// uses an entry less than an hour old, so the bound takes none that young, nor
// one a build that long after its time may still open.
func TestTheSizeBoundSparesWhatARunningBuildMayHold(t *testing.T) {
	const (
		toTarget = "trimmed a bounded cache's least recently used entries down to its target"
		held     = "trimmed a bounded cache as far as the entries a running build may be using, which leaves it past its target"
	)
	tests := []struct {
		name string
		// ages are the entries' ages, each entry 10 bytes, the oldest first.
		ages        []time.Duration
		dryRun      bool
		wantGone    int
		wantMessage string
	}{
		{name: "an entry just past the span goes", ages: []time.Duration{buildCacheInUse + time.Nanosecond, 0}, wantGone: 1, wantMessage: toTarget},
		{name: "an entry at the span's end is kept", ages: []time.Duration{buildCacheInUse, 0}, wantMessage: held},
		{name: "an entry younger than cmd/go's hour is kept", ages: []time.Duration{52 * time.Minute, 0}, wantMessage: held},
		{name: "what is older goes, though the cache stays past its target", ages: []time.Duration{day, 52 * time.Minute, 0}, wantGone: 1, wantMessage: held},
		{name: "a dry run spares the same entries", ages: []time.Duration{day, 52 * time.Minute, 0}, dryRun: true, wantGone: 1,
			wantMessage: "would trim a bounded cache's least recently used entries down to its target"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			var paths []string
			for i, age := range tt.ages {
				name := fmt.Sprintf("h%d-d", i)
				paths = append(paths, filepath.Join(w.cached("0a", cacheFile{name: name, mod: now.Add(-age), size: 10}), name))
			}
			w.bound = 10

			// Act.
			report := w.trim(tt.dryRun)

			// Assert.
			want := paths[:tt.wantGone]
			if tt.dryRun {
				want = nil
			}
			if !slices.Equal(w.cache.removed, want) || report.Failures != 0 {
				t.Fatalf("deleted %v (report %+v), want %v", w.cache.removed, report, want)
			}
			if freed := report.Bytes(); freed != int64(10*tt.wantGone) {
				t.Fatalf("reported %d bytes freed, want %d", freed, 10*tt.wantGone)
			}
			if got := w.boundedMessages(); !slices.Equal(got, []string{tt.wantMessage}) {
				t.Fatalf("records %q, want %q", got, tt.wantMessage)
			}
		})
	}
}

func TestTheSizeBoundMeasuresOnlyWhatTheAgeRuleLeft(t *testing.T) {
	// Arrange: an aged entry that alone puts the cache past its bound.
	w := newWorld(t)
	w.threeEntries()
	w.cached("0c", cacheFile{name: "old-d", mod: now.Add(-30 * day), size: 1000})
	w.bound = 30

	// Act
	report := w.trim(false)

	// Assert
	if len(w.cache.removed) != 1 || report.Measured[0].Bytes != 30 {
		t.Fatalf("deleted %v, measured %+v; want the aged entry alone gone and the other 30 bytes measured", w.cache.removed, report.Measured)
	}
}

func TestTheSizeBoundStopsWithItsContext(t *testing.T) {
	// Arrange: the context ends as the first entry is deleted.
	w := newWorld(t)
	oldest, _, _ := w.threeEntries()
	w.bound = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.cache.onRemove = cancel

	// Act
	_, err := w.sweeper().TrimBuildCache(ctx, false)

	// Assert: nothing is remembered and no completion recorded, so the next
	// start trims again.
	if !errors.Is(err, context.Canceled) || !slices.Equal(w.cache.removed, []string{oldest}) {
		t.Fatalf("TrimBuildCache = %v having deleted %v, want it stopped after the first", err, w.cache.removed)
	}
	if got := w.boundedMessages(); !slices.Equal(got, []string{"the trim of a bounded cache stopped with the daemon"}) {
		t.Fatalf("records %q, want the trim stopped", got)
	}
	if exists(w.trimmedPath()) || exists(w.memoryPath()) {
		t.Fatal("a trim that was stopped was recorded as completed or remembered")
	}
}

func TestAnEntryThatCannotBeTakenIsAnErrorAndTheBoundGoesOn(t *testing.T) {
	denied := errors.New("permission denied")
	tests := []struct {
		name  string
		stuck func(*world, string)
	}{
		{"it cannot be deleted", func(w *world, path string) { w.cache.removeErrs[path] = denied }},
		{"it cannot be read again", func(w *world, path string) { w.cache.file(path).infoErr = denied }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the oldest entry is known from an earlier trim, and
			// refuses, so the two next oldest go in its place.
			w := newWorld(t)
			oldest, middle, newest := w.threeEntries()
			w.trim(false)
			w.bound = 5
			tt.stuck(w, oldest)

			// Act
			report := w.trim(false)

			// Assert
			errs := w.errors()
			if report.Failures != 1 || len(errs) != 1 || errs[0].Operation != opBounded || errs[0].Context["path"] != oldest || errs[0].Context["cause"] != "permission denied" {
				t.Fatalf("report %+v errors %v, want the stuck entry's failure recorded", report, errs)
			}
			if want := []string{middle, newest}; !slices.Equal(w.cache.removed, want) {
				t.Fatalf("deleted %v, want %v", w.cache.removed, want)
			}
		})
	}
}

// TestTheSizeBoundHoldsBesideAFailureOfTheAgeRule: what the age rule could not
// read is left out of the size, what it could not delete is counted in it, and
// the bound runs either way.
func TestTheSizeBoundHoldsBesideAFailureOfTheAgeRule(t *testing.T) {
	denied := errors.New("permission denied")
	tests := []struct {
		name string
		fail func(*world)
		want int64
	}{
		{"an entry it could not read", func(w *world) {
			w.cached("0c", cacheFile{name: "h1-a", mod: now, size: 100, infoErr: denied})
		}, 30},
		{"a subdirectory it could not list", func(w *world) {
			w.cache.readErrs[w.cached("0c", cacheFile{name: "h1-a", mod: now, size: 100})] = denied
		}, 30},
		{"an entry it could not delete", func(w *world) {
			sub := w.cached("0c", cacheFile{name: "h1-a", mod: now.Add(-30 * day), size: 5})
			w.cache.removeErrs[filepath.Join(sub, "h1-a")] = denied
		}, 35},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			oldest, _, _ := w.threeEntries()
			tt.fail(w)
			w.bound = 25

			// Act.
			report := w.trim(false)

			// Assert.
			if report.Failures != 1 || report.Measured[0].Bytes != tt.want || !slices.Equal(w.cache.removed, []string{oldest}) {
				t.Fatalf("deleted %v, report %+v; want one failure, %d bytes measured and the oldest entry gone", w.cache.removed, report, tt.want)
			}
		})
	}
}

func TestTheSizeBoundRecordsTheEntriesItRead(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.threeEntries()
	w.trim(false)
	w.bound = 15

	// Act.
	w.trim(false)

	// Assert: the age rule read nothing it knew, and the bound the two it took.
	records := dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Level: "info", Operation: opBounded})
	ages := w.buildCacheRecords("info")
	if last := records[len(records)-1].Context; last["read"] != 2 || ages[len(ages)-1].Context["read"] != 0 {
		t.Fatalf("the bound's record %v and the age rule's %v, want 2 and 0 entries read", last, ages[len(ages)-1].Context)
	}
}

// TestTheTrimWorksOnRealFiles holds OSBuildCacheFS to what the scripted
// filesystem stands for.
func TestTheTrimWorksOnRealFiles(t *testing.T) {
	// Arrange: an aged entry, and two of which the older puts the cache over.
	w := newWorld(t)
	w.cacheDir = filepath.Join(w.root, "go-build")
	aged, older, newer := filepath.Join(w.cacheDir, "0a", "h1-a"), filepath.Join(w.cacheDir, "0a", "h2-d"), filepath.Join(w.cacheDir, "0b", "h3-d")
	w.write(aged, "12345", now.Add(-30*day))
	w.write(older, "12345", now.Add(-2*time.Hour))
	w.write(newer, "12345", now)
	w.bound = 5
	s := w.sweeper()
	s.deps.BuildCacheFS = OSBuildCacheFS{}

	// Act.
	report, err := s.TrimBuildCache(context.Background(), false)

	// Assert.
	if err != nil || report.Failures != 0 || exists(aged) || exists(older) || !exists(newer) {
		t.Fatalf("TrimBuildCache = (%+v, %v), left %v %v %v; want only the newest entry left", report, err, exists(aged), exists(older), exists(newer))
	}
}

// --- what a trim remembers -----------------------------------------------

// TestATrimReadsOnlyWhatIsNew is the point of the memory: a second trim lists
// the cache and reads the size and time of nothing it already knows.
func TestATrimReadsOnlyWhatIsNew(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.threeEntries()
	w.trim(false)
	sub := w.cached("0b", cacheFile{name: "new-d", mod: now.Add(-day), size: 5})
	w.cache.stated = nil

	// Act.
	report := w.trim(false)

	// Assert.
	if want := []string{filepath.Join(sub, "new-d")}; !slices.Equal(w.cache.stated, want) {
		t.Fatalf("read %v, want only the new entry", w.cache.stated)
	}
	if report.Measured[0].Bytes != 35 || report.Kept[KeepRecentlyUsedBuildCache] != 4 {
		t.Fatalf("report %+v, want every entry measured and kept", report)
	}
}

// TestAnEntryReadAsItWasWrittenIsReadAgain: the trim outlasts cacheSettle, so
// what is settled is judged by when the entry was read, not by when the trim
// ended.
func TestAnEntryReadAsItWasWrittenIsReadAgain(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	sub := w.cached("0a", cacheFile{name: "young-d", mod: now, size: 1}, cacheFile{name: "whole-d", mod: now.Add(-day), size: 5})
	w.cache.onLstat = func() { w.clock.AdvanceTo(now.Add(2 * cacheSettle)) }
	w.trim(false)
	w.cache.file(filepath.Join(sub, "young-d")).size = 10
	w.cache.stated = nil

	// Act.
	report := w.trim(false)

	// Assert.
	if want := []string{filepath.Join(sub, "young-d")}; !slices.Equal(w.cache.stated, want) || report.Measured[0].Bytes != 15 {
		t.Fatalf("read %v and measured %+v, want the young entry read again and 15 bytes", w.cache.stated, report.Measured)
	}
}

// TestAnEntryThatGrewIsCountedAsTheSizeBoundReachesIt: a build wrote whole an
// entry remembered cut short, so more has to go than was measured.
func TestAnEntryThatGrewIsCountedAsTheSizeBoundReachesIt(t *testing.T) {
	tests := []struct {
		name  string
		used  bool
		bound int64
		// wantGone picks the entries deleted of oldest, middle and newest.
		wantGone func(oldest, middle, newest string) []string
	}{
		{"and is deleted", false, 18, func(oldest, middle, _ string) []string { return []string{oldest, middle} }},
		{"and is in use again", true, 22, func(_, middle, newest string) []string { return []string{middle, newest} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: 10 bytes are remembered of the oldest, which holds 14.
			w := newWorld(t)
			oldest, middle, newest := w.threeEntries()
			w.trim(false)
			w.cache.file(oldest).size = 14
			if tt.used {
				w.cache.touched[oldest] = now
			}
			w.bound = tt.bound

			// Act.
			w.trim(false)

			// Assert.
			if want := tt.wantGone(oldest, middle, newest); !slices.Equal(w.cache.removed, want) {
				t.Fatalf("deleted %v, want %v", w.cache.removed, want)
			}
		})
	}
}

func TestAnEntryGoneSinceTheLastTrimIsForgotten(t *testing.T) {
	// Arrange: the go command trimmed one entry itself.
	w := newWorld(t)
	oldest, _, _ := w.threeEntries()
	w.trim(false)
	w.cache.drop(oldest)

	// Act.
	report := w.trim(false)

	// Assert.
	if report.Measured[0].Bytes != 20 || report.Failures != 0 {
		t.Fatalf("report %+v, want the two entries left measured", report)
	}
}

// TestARememberedEntryIsReadAgainBeforeEitherRuleTakesIt pins that nothing is
// deleted on what was remembered: an entry used since the last trim is kept by
// the age rule, and takes its true place in the size bound's order.
func TestARememberedEntryIsReadAgainBeforeEitherRuleTakesIt(t *testing.T) {
	tests := []struct {
		name string
		// later is how long after the first trim the second runs.
		later time.Duration
		bound int64
		// wantGone picks the entries deleted of oldest, middle and newest.
		wantGone func(oldest, middle, newest string) []string
	}{
		{"the age rule", 14 * day, 1000, func(_, middle, newest string) []string { return []string{newest, middle} }},
		{"the size bound", 0, 20, func(_, middle, _ string) []string { return []string{middle} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a build took the oldest entry up after the first trim.
			w := newWorld(t)
			oldest, middle, newest := w.threeEntries()
			w.trim(false)
			w.clock.AdvanceTo(now.Add(tt.later))
			w.cache.touched[oldest] = now.Add(tt.later)
			w.bound = tt.bound

			// Act.
			report := w.trim(false)

			// Assert.
			if want := tt.wantGone(oldest, middle, newest); !slices.Equal(w.cache.removed, want) || report.Failures != 0 {
				t.Fatalf("deleted %v (report %+v), want %v and the entry in use kept", w.cache.removed, report, want)
			}
		})
	}
}

func TestAnEntryGoneAsTheSizeBoundReachesItIsNoFailure(t *testing.T) {
	tests := []struct {
		name string
		gone func(*world, string)
	}{
		{"when it is read", func(w *world, path string) { w.cache.file(path).infoErr = fs.ErrNotExist }},
		{"when it is deleted", func(w *world, path string) { w.cache.removeErrs[path] = fs.ErrNotExist }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the oldest entry is listed and known, and then gone.
			w := newWorld(t)
			oldest, _, _ := w.threeEntries()
			w.trim(false)
			w.bound = 20
			tt.gone(w, oldest)

			// Act.
			report := w.trim(false)

			// Assert: its bytes are gone too, so nothing else has to go.
			if report.Failures != 0 || len(w.cache.removed) != 0 {
				t.Fatalf("deleted %v, report %+v; want nothing more deleted and no failure", w.cache.removed, report)
			}
		})
	}
}

func TestADryRunTrimRemembersNothing(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.threeEntries()

	// Act.
	w.trim(true)

	// Assert.
	if exists(w.memoryPath()) {
		t.Fatal("a dry run kept a memory of the cache")
	}
}

func TestATrimThatLearnedNothingWritesNoMemory(t *testing.T) {
	// Arrange: the memory's time is moved back, so a write would show.
	w := newWorld(t)
	w.threeEntries()
	w.trim(false)
	w.touch(w.memoryPath(), now.Add(-day))

	// Act.
	w.trim(false)

	// Assert.
	info, err := os.Stat(w.memoryPath())
	if err != nil || !info.ModTime().Equal(now.Add(-day)) {
		t.Fatalf("the memory was written again (%v, %v), want it left alone", info, err)
	}
}

func TestAMemoryThatCannotBeReadIsAnErrorAndIsReplaced(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.threeEntries()
	w.write(w.memoryPath(), "not a memory", now)

	// Act.
	first := w.trim(false)
	w.cache.stated = nil
	w.trim(false)

	// Assert: the first trim read everything, and the second had its memory.
	errs := w.errors()
	if len(errs) != 1 || errs[0].Operation != opBuildCache || errs[0].Context["path"] != w.memoryPath() || errs[0].Context["cause"] == "" {
		t.Fatalf("errors %+v, want one naming the memory and the cause", errs)
	}
	if first.Measured[0].Bytes != 30 || len(w.cache.stated) != 0 {
		t.Fatalf("report %+v, then read %v; want everything measured and then nothing read", first, w.cache.stated)
	}
}

func TestAMemoryThatCannotBeReadIsReplacedThoughTheCacheIsEmpty(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.cached("0a")
	w.write(w.memoryPath(), "not a memory", now)

	// Act.
	w.trim(false)
	w.trim(false)

	// Assert.
	if errs := w.errors(); len(errs) != 1 {
		t.Fatalf("errors %+v, want the first trim's alone", errs)
	}
}

func TestAMemoryThatCannotBeKeptIsAnErrorAndTheTrimStands(t *testing.T) {
	// Arrange: the memory's place is a directory.
	w := newWorld(t)
	oldest, _, _ := w.threeEntries()
	w.bound = 20
	s := w.sweeper()
	blocker := filepath.Join(w.root, "blocker")
	w.write(blocker, "", now)
	s.deps.BuildCacheMemory = filepath.Join(blocker, "memory")

	// Act.
	_, err := s.TrimBuildCache(context.Background(), false)

	// Assert.
	errs := w.buildCacheRecords("error")
	if err != nil || !slices.Equal(w.cache.removed, []string{oldest}) || len(errs) != 2 {
		t.Fatalf("TrimBuildCache = %v, deleted %v, errors %+v; want the trim done and its memory's read and write failures recorded", err, w.cache.removed, errs)
	}
	if last := errs[1]; last.Context["path"] != s.deps.BuildCacheMemory || last.Message != "what this trim knows of the Go build cache could not be kept; the next reads more of it" {
		t.Fatalf("record %+v, want the write failure", last)
	}
}
