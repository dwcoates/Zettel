package storagesweep

import (
	"container/heap"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

// The build cache rule's reasons.
const (
	// ReasonUnusedBuildCache: entries of the Go build cache nothing used for
	// BuildCacheBusinessDays business days. One Removal names a cache
	// subdirectory and counts the entries deleted from it (Removal.Entries);
	// the subdirectory itself stays.
	ReasonUnusedBuildCache Reason = "unused_build_cache"

	// KeepRecentlyUsedBuildCache: a build cache entry something used inside
	// BuildCacheBusinessDays business days.
	KeepRecentlyUsedBuildCache KeepReason = "recently_used_build_cache"

	// ReasonOverBound: the Go build cache's least recently used entries,
	// deleted once it passed its size bound until it was down to its target.
	// One Removal names the cache, which stays, and what was freed.
	ReasonOverBound Reason = "over_bound"
)

// opBounded is the size bound's record.
const opBounded = "daemon.storagesweep.bounded"

// buildCacheName names the cache in the bound's records and reports.
const buildCacheName = "go-build"

// DefaultGoBuildCacheBound is the size past which the host's Go build cache
// is trimmed back. The cache grew to 240 GB and filled the disk twice on
// 2026-11-11: test runs build with many flag sets (coverage, tags, race), and
// cmd/go trims only entries unused for five days. Measured 2026-12-23, with
// about 60 worktrees building, the cache grew 41 GB in 75 minutes, so 64 GiB
// holds about two hours of such building.
const DefaultGoBuildCacheBound int64 = 64 << 30

// DefaultGoBuildCacheTarget is the size a trim cuts the cache back to. The 8
// GiB under the bound is what the cache may grow before it is measured again
// (cacheGrowth): about six minutes at 2026-12-23's average rate.
const DefaultGoBuildCacheTarget int64 = 56 << 30

// buildCacheInUse is how long after its modification time an entry may still be
// in the hands of a running go command, so how long the size bound spares it.
// It is two spans.
//
//   - 1h: cmd/go moves an entry's time on only once it is an hour old (its
//     mtimeInterval), so a use may come up to an hour after the time says.
//   - 8m: a build opens an entry it found at its start as late as its last link.
//     The longest module build the merge gates have archived took 172s
//     (2026-12-26, daemon:build); this is 2.8 times that.
//
// On 2026-12-26 the cache had taken 56 GiB in 52 minutes, and a trim deleted
// 18,667 entries under a merge gate: 135 of its 286 daemon test binaries were
// built, and the rest failed on imports that were "no such file".
const buildCacheInUse = time.Hour + 8*time.Minute

// BuildCacheBusinessDays is how many business days an unused build cache
// entry is kept (owner ruling 2026-11-12). A business day is a weekday, in
// the host's zone; holidays are not counted.
const BuildCacheBusinessDays = 2

// DefaultBuildCacheEvery is the longest the build cache goes between two
// trims. Its growth makes one due sooner (cacheGrowth). An hour alone did not
// hold it: on 2026-12-23, with about 60 worktrees building, the cache reached
// 152 GiB against its 64 GiB bound.
const DefaultBuildCacheEvery = time.Hour

// BuildCacheFS is the filesystem the build cache rule walks and deletes
// through.
type BuildCacheFS interface {
	// ReadDir lists a directory, as os.ReadDir does.
	ReadDir(dir string) ([]fs.DirEntry, error)
	// Lstat reads one file's size and time, as os.Lstat does.
	Lstat(path string) (fs.FileInfo, error)
	// Remove deletes one file, as os.Remove does.
	Remove(path string) error
}

// OSBuildCacheFS is the real filesystem.
type OSBuildCacheFS struct{}

// ReadDir is os.ReadDir.
func (OSBuildCacheFS) ReadDir(dir string) ([]fs.DirEntry, error) { return os.ReadDir(dir) }

// Lstat is os.Lstat.
func (OSBuildCacheFS) Lstat(path string) (fs.FileInfo, error) { return os.Lstat(path) }

// Remove is os.Remove.
func (OSBuildCacheFS) Remove(path string) error { return os.Remove(path) }

// buildCacheSubdir matches the cache's own subdirectories: the first byte of
// an entry's hash, in hex.
var buildCacheSubdir = regexp.MustCompile(`^[0-9a-f]{2}$`)

// isBuildCacheEntry reports whether name is one of the cache's entry files:
// an action record (`<hash>-a`) or its output (`<hash>-d`). Everything else
// in the cache (its README, its trim stamp, the fuzz corpus) is left alone, and
// so is a `-d` that is a directory: an executable `go run` or `go tool` built,
// 84 MB of them on 2026-12-24, which the go command trims itself.
func isBuildCacheEntry(name string) bool {
	return strings.HasSuffix(name, "-a") || strings.HasSuffix(name, "-d")
}

// businessDaysBefore is AT moved back DAYS business days, at the same hour
// of the day in AT's zone: each step back onto a weekday counts as one, and a
// step onto a Saturday or a Sunday counts as none. So from a Monday, two
// business days back is the Thursday before, and from a Saturday or a Sunday
// it is that same Thursday.
func businessDaysBefore(at time.Time, days int) time.Time {
	for days > 0 {
		at = at.AddDate(0, 0, -1)
		if day := at.Weekday(); day != time.Saturday && day != time.Sunday {
			days--
		}
	}
	return at
}

// trimCache holds the Go build cache to its two rules in one pass over it: the
// age rule deletes every entry nothing used for BuildCacheBusinessDays business
// days, and then, past the size bound, the least recently used entries of what
// is left are deleted until the cache is down to its target or holds only what a
// running build may be using (buildCacheInUse). It answers how much
// the cache may grow before it must be measured again (roomUnder), which is the
// least room for one it could not measure whole.
//
// THE MODIFICATION TIME IS THE ENTRY'S LAST USE: the go command moves it
// forward whenever it reads an entry whose stamp is over an hour old, which
// is what its own trim (five days) judges by too. An entry deleted here is
// one the go command rebuilds on its next miss.
//
// ONLY WHAT IS NEW IS READ. Every subdirectory is listed, and an entry the last
// trim already knew is judged by what it knew (cacheMemory, which says why that
// is sound); only a new entry, and one a rule is about to delete, has its size
// and time read.
//
// THE TWO RULES ALWAYS RUN TOGETHER, in the whole sweep and in the build
// cache's own trims. The bound once ran in the daily sweep alone: on
// 2026-12-23 that sweep cut the cache to its 64 GiB at 20:26, and by 21:36 it
// held 110 GB, every trim in between having freed nothing because no entry was
// old enough.
//
// THE CACHE DIRECTORY ITSELF IS NEVER REMOVED, and nothing in it but entry
// files under its two-hex-digit subdirectories is: `go clean -cache` would
// throw away the entries in use as well.
//
// AN ENTRY THAT IS GONE BY THE TIME IT IS READ OR DELETED IS NOT A FAILURE:
// the go command trims the same cache on its own schedule. One that cannot be
// read is a failure and is kept, and is left out of the measured size, which so
// can only be too small: the bound then deletes too little, never too much, and
// the cache is given the least room, since what it holds is not known. One that
// cannot be deleted is a failure too, and still counts for what it holds.
func (s *Sweeper) trimCache(ctx context.Context, now time.Time, report *Report) int64 {
	dir := s.deps.BuildCacheDir
	if dir == "" {
		s.deps.Log.Debug(opBuildCache, "this host has no Go build cache to trim", nil)
		return minBuildCacheRoom
	}
	cutoff := businessDaysBefore(now.In(s.deps.Zone), BuildCacheBusinessDays)
	fields := dlog.Context{
		"dir": dir, "cutoff": cutoff.Format(time.RFC3339), "business_days": BuildCacheBusinessDays, "dry_run": report.DryRun,
	}
	subdirs, err := s.deps.BuildCacheFS.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		s.deps.Log.Debug(opBuildCache, "there is no Go build cache to trim", fields)
		return minBuildCacheRoom
	}
	if err != nil {
		report.Failures++
		report.untrimmed = true
		fields["cause"] = err.Error()
		s.deps.Log.Error(opBuildCache, "the Go build cache could not be listed; nothing in it is trimmed", fields)
		return minBuildCacheRoom
	}
	memory, readable := s.rememberedCache()
	trim := &cacheTrim{s: s, dir: dir, cutoff: cutoff, inUse: now.Add(-buildCacheInUse), memory: memory, unreadable: !readable, report: report, kept: make([]cacheEntry, 0, memory.size())}
	for _, subdir := range subdirs {
		if ctx.Err() != nil {
			break
		}
		if subdir.IsDir() && buildCacheSubdir.MatchString(subdir.Name()) {
			trim.subdir(subdir.Name())
		}
	}
	report.Kept[KeepRecentlyUsedBuildCache] += len(trim.kept)
	report.Failures += trim.failures
	fields["entries"], fields["bytes"], fields["kept"], fields["failures"], fields["read"] = trim.aged, trim.agedBytes, len(trim.kept), trim.failures, trim.read
	message := logsite.Msg("trimmed the Go build cache of the entries nothing used inside the window")
	switch {
	case ctx.Err() != nil:
		message = logsite.Msg("the Go build cache trim stopped with the daemon")
	case report.DryRun:
		message = logsite.Msg("would trim the Go build cache of the entries nothing used inside the window")
	}
	s.deps.Log.Log(dlog.LevelInfo, opBuildCache, message, fields)
	if ctx.Err() != nil {
		return minBuildCacheRoom
	}
	left, size := trim.holdToBound(ctx)
	room := roomUnder(s.deps.BuildCacheBound, size)
	if trim.unmeasured {
		room = minBuildCacheRoom
	}
	// A DRY RUN KEEPS NOTHING: what it would have deleted is still there. A
	// trim that stopped early leaves the last memory, which stays true.
	if report.DryRun || ctx.Err() != nil || !trim.changed(left) {
		return room
	}
	s.rememberCache(left, now)
	return room
}

// trimBuildCache runs one pass over the build cache (trimCache).
//
// A PASS THAT ENDED RECORDS WHAT IT LEFT (recordPass), whoever ran it, so the
// next trim is due by the cache's growth since. A dry run left the cache as it
// was, so it records nothing.
func (s *Sweeper) trimBuildCache(ctx context.Context, now time.Time, report *Report) {
	recorded := !report.DryRun && s.deps.BuildCacheDir != ""
	var before freeSpace
	if recorded {
		before = s.freeBeforePass()
	}
	removedBefore := report.Bytes()
	room := s.trimCache(ctx, now, report)
	if ctx.Err() == nil && recorded {
		s.recordPass(before, report.Bytes()-removedBefore, room)
	}
}

// cacheTrim is one trim of the build cache under way.
type cacheTrim struct {
	s      *Sweeper
	dir    string
	cutoff time.Time
	// inUse is the time from which on an entry may be in use by a running build.
	inUse  time.Time
	memory cacheMemory
	// unreadable reports that the last trim's memory could not be read.
	unreadable bool
	report     *Report

	// kept is every entry the age rule kept.
	kept []cacheEntry
	// aged and agedBytes are what the age rule deleted, read how many entries'
	// size and time were read, and failures the age rule's failed steps.
	aged, read, failures int
	agedBytes            int64
	// stuckBytes is what the entries the age rule could not delete hold.
	stuckBytes int64
	// unmeasured reports a subdirectory or an entry that could not be read, so
	// the measured size leaves out what it holds.
	unmeasured bool
}

func (t *cacheTrim) path(e cacheEntry) string {
	return filepath.Join(t.dir, e.subdir, unpackName(e.Name))
}

// changed reports whether left, the cache as the trim leaves it, holds anything
// the memory does not already say, or the memory has to be replaced.
func (t *cacheTrim) changed(left []cacheEntry) bool {
	return t.unreadable || len(left) != t.memory.size() || slices.ContainsFunc(left, func(e cacheEntry) bool { return e.fresh })
}

// subdir applies the age rule to one cache subdirectory, appending its Removal
// to the report when anything went. Its failures are recorded once, at ERROR,
// with their count and the first one's path and cause.
func (t *cacheTrim) subdir(name string) {
	subdir := filepath.Join(t.dir, name)
	var failures, deleted int
	var bytes int64
	var firstPath string
	var firstCause error
	failed := func(path string, err error) {
		if failures == 0 {
			firstPath, firstCause = path, err
		}
		failures++
	}
	files, err := t.s.deps.BuildCacheFS.ReadDir(subdir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		failed(subdir, err)
		t.unmeasured = true
	}
	known, cutoff := t.memory.of(name), t.cutoff.UnixNano()
	for _, file := range files {
		if !file.Type().IsRegular() || !isBuildCacheEntry(file.Name()) {
			continue
		}
		packed := packName(file.Name())
		e, remembered := known[packed]
		if !remembered || e.Used < cutoff {
			e = cacheEntry{subdir: name, Name: packed}
			gone, err := t.reread(&e)
			if gone {
				continue
			}
			if err != nil {
				failed(t.path(e), err)
				t.unmeasured = true
				continue
			}
		}
		if e.Used >= cutoff {
			t.kept = append(t.kept, e)
			continue
		}
		if !t.report.DryRun {
			err := t.s.deps.BuildCacheFS.Remove(t.path(e))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				failed(t.path(e), err)
				t.stuckBytes += e.Bytes
				continue
			}
		}
		deleted++
		bytes += e.Bytes
	}
	if failures > 0 {
		t.s.deps.Log.Error(opBuildCache, "entries of the Go build cache could not be trimmed; they are kept", dlog.Context{
			"subdir": subdir, "failures": failures, "first_path": firstPath, "first_cause": firstCause.Error(),
			"cutoff": t.cutoff.Format(time.RFC3339), "dry_run": t.report.DryRun,
		})
	}
	if deleted > 0 {
		t.report.Removed = append(t.report.Removed, Removal{Path: subdir, Reason: ReasonUnusedBuildCache, Bytes: bytes, Entries: deleted})
	}
	t.aged, t.agedBytes, t.failures = t.aged+deleted, t.agedBytes+bytes, t.failures+failures
}

// reread reads e's size and time from the filesystem, reporting an entry that
// is gone.
func (t *cacheTrim) reread(e *cacheEntry) (gone bool, err error) {
	t.read++
	info, err := t.s.deps.BuildCacheFS.Lstat(t.path(*e))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	e.Bytes, e.Used, e.fresh = info.Size(), info.ModTime().UnixNano(), true
	return false, nil
}

// leastRecentlyUsed is a heap of entries, the one used longest ago first.
type leastRecentlyUsed []cacheEntry

func (h leastRecentlyUsed) Len() int           { return len(h) }
func (h leastRecentlyUsed) Less(i, j int) bool { return h[i].Used < h[j].Used }
func (h leastRecentlyUsed) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *leastRecentlyUsed) Push(x any)        { *h = append(*h, x.(cacheEntry)) }
func (h *leastRecentlyUsed) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}

// holdToBound measures what the age rule left and, past the bound, deletes the
// least recently used of the entries it kept until the cache is down to its
// target. It answers what is left, as far as it could be told, and its size. The
// whole trim is one removal naming the cache and what was freed. It stops, at the
// entry it has reached, with ctx: the service that runs it stops within a bound
// far shorter than a pass.
//
// EVERY ENTRY IS READ AGAIN RIGHT BEFORE ITS DELETION, and one whose time moved
// since takes its true place in the order instead. Its user moves the time
// forward as it takes the entry up, and may open it a moment later.
//
// NO ENTRY A RUNNING BUILD MAY HOLD IS DELETED (buildCacheInUse), because the
// use of a young entry goes unseen. So a cache that took more than its target
// within that span stays past it, and past its bound when it took more than
// that, until its entries have aged; the next trim comes once it has grown by
// the least room.
func (t *cacheTrim) holdToBound(ctx context.Context) (left []cacheEntry, size int64) {
	log, bound, target, read := t.s.deps.Log, t.s.deps.BuildCacheBound, t.s.deps.BuildCacheTarget, t.read
	total := t.stuckBytes
	for _, e := range t.kept {
		total += e.Bytes
	}
	t.report.Measured = append(t.report.Measured, Measured{Name: buildCacheName, Dir: t.dir, Bytes: total, Bound: bound})
	if total <= bound {
		log.Info(opBounded, "a bounded cache is within its bound", dlog.Context{
			"name": buildCacheName, "dir": t.dir, "bytes": total, "bound": bound, "entries": len(t.kept),
		})
		return t.kept, total
	}
	oldest := leastRecentlyUsed(t.kept)
	heap.Init(&oldest)
	remaining := total
	var freed int64
	deleted, reused := 0, 0
	inUse := t.inUse.UnixNano()
	// An entry that could not be deleted is not put back, so the next trim
	// finds it new and reads it again.
	for remaining > target && len(oldest) > 0 && oldest[0].Used < inUse && ctx.Err() == nil {
		e := heap.Pop(&oldest).(cacheEntry)
		judged := e
		gone, err := t.reread(&e)
		// An entry that grew since (cacheMemory) makes the cache larger than
		// was measured.
		remaining += e.Bytes - judged.Bytes
		switch {
		case gone:
			remaining -= e.Bytes
			continue
		case err == nil && e.Used > judged.Used:
			reused++
			heap.Push(&oldest, e)
			continue
		case err == nil && !t.report.DryRun:
			err = t.s.deps.BuildCacheFS.Remove(t.path(e))
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.report.Failures++
			log.Error(opBounded, "a bounded cache's entry could not be deleted; it is kept", dlog.Context{
				"name": buildCacheName, "path": t.path(e), "cause": err.Error(),
			})
			continue
		}
		remaining -= e.Bytes
		freed += e.Bytes
		deleted++
	}
	if deleted > 0 {
		t.report.Removed = append(t.report.Removed, Removal{Path: t.dir, Reason: ReasonOverBound, Bytes: freed})
	}
	message := logsite.Msg("trimmed a bounded cache's least recently used entries down to its target")
	switch {
	case ctx.Err() != nil:
		message = logsite.Msg("the trim of a bounded cache stopped with the daemon")
	case t.report.DryRun:
		message = logsite.Msg("would trim a bounded cache's least recently used entries down to its target")
	case remaining > target && len(oldest) > 0:
		message = logsite.Msg("trimmed a bounded cache as far as the entries a running build may be using, which leaves it past its target")
	}
	oldestKept := ""
	if len(oldest) > 0 {
		oldestKept = time.Unix(0, oldest[0].Used).UTC().Format(time.RFC3339)
	}
	log.Log(dlog.LevelInfo, opBounded, message, dlog.Context{
		"name": buildCacheName, "dir": t.dir, "bytes": total, "bound": bound, "target": target, "freed": freed, "deleted": deleted, "reused": reused,
		"remaining": remaining, "dry_run": t.report.DryRun, "oldest_kept": oldestKept, "in_use_since": t.inUse.UTC().Format(time.RFC3339), "read": t.read - read,
	})
	return oldest, remaining
}

// TrimBuildCache runs the build cache's rules alone (trimBuildCache), under the
// sweep's guard: with dryRun it judges and deletes nothing. It refuses as Sweep
// does.
func (s *Sweeper) TrimBuildCache(ctx context.Context, dryRun bool) (Report, error) {
	return s.guarded(dryRun, func(report *Report) error {
		s.trimBuildCache(ctx, s.deps.Clock.Now(), report)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.trimmed(report)
		return nil
	})
}

// trimmed records a pass over the build cache that ran to its end as the trims'
// last completion, and keeps what it left for the next process. A dry run is not
// one, nor is a pass that could not list the cache.
func (s *Sweeper) trimmed(report *Report) {
	if report.DryRun || report.untrimmed {
		return
	}
	if s.deps.BuildCacheDir != "" {
		s.keepGrowth()
	}
	s.trims.Completed(s.deps.Log)
}

// runBuildCacheTrims is the build cache's own schedule: a trim BuildCacheEvery
// after the last one completed, whichever process ran it, and sooner once the
// cache may have grown to its bound (buildCacheFilled, asked every
// BuildCacheCheckEvery). So a start trims at once only when one is due. A whole
// sweep trims the cache too and counts. It runs beside the daily sweep on its own
// goroutine, so a trim never holds the daemon's start.
//
// A TRIM THAT COULD NOT TAKE THE SWEEP'S LOCK at all left the cache unmeasured,
// so it is tried again once the volume has filled by the least room: the guard
// recorded why at ERROR, and every check would repeat it. One that found a sweep
// running leaves the cache to that sweep, and asks again at the next check.
func (s *Sweeper) runBuildCacheTrims(ctx context.Context) {
	if s.deps.BuildCacheDir == "" {
		s.deps.Log.Debug(opRun, "this host has no Go build cache; its trims are not scheduled", nil)
		return
	}
	s.loadGrowth()
	_ = s.trims.Run(ctx, s.deps.Log, func(ctx context.Context) error {
		_, err := s.TrimBuildCache(ctx, false)
		if err != nil && ctx.Err() == nil && !errors.Is(err, ErrSweepRunning) && !errors.Is(err, ErrHeldElsewhere) {
			s.growth.passed(s.deps.Clock.Now(), freeSpace{}, minBuildCacheRoom)
		}
		return err
	})
}
