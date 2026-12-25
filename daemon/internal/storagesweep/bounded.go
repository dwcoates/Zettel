package storagesweep

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

// The bounded rule's record and reason.
const (
	opBounded = "daemon.storagesweep.bounded"

	ReasonOverBound Reason = "over_bound"
)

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

// BoundedDir is a cache directory kept under a size: past Bound, its least
// recently used entries are deleted, oldest first, until it is down to Target.
//
// AN ENTRY IS A FILE INSIDE ONE OF THE DIRECTORY'S SUBDIRECTORIES, as the Go
// build cache lays out its outputs (<cache>/<xx>/<hash>-a, -d). Files directly
// in the directory are its own bookkeeping (cmd/go's trim.txt and README) and
// are never deleted. A file's modification time is its last use: cmd/go
// refreshes it on every hit.
type BoundedDir struct {
	// Name names the cache in records and reports.
	Name string
	// Dir is the cache. A missing one holds nothing to measure.
	Dir string
	// Bound is the size past which entries are deleted, in bytes.
	Bound int64
	// Target is the size a trim cuts the cache back to, in bytes: positive,
	// and no more than Bound.
	Target int64
}

// Measured is a bounded cache's size as one sweep found it.
type Measured struct {
	Name  string
	Dir   string
	Bytes int64
	Bound int64
}

// boundedEntry is one entry of a bounded cache.
type boundedEntry struct {
	path  string
	bytes int64
	used  time.Time
}

// measuring walks the cache at dir, handing ADD each of its entries. What is
// gone by the time the walk reaches it is passed over; the cache itself
// missing, anything unreadable, or ctx's end, ends the walk.
func measuring(ctx context.Context, dir string, add func(boundedEntry)) fs.WalkDirFunc {
	return func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if path != dir && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || filepath.Dir(path) == dir {
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		add(boundedEntry{path: path, bytes: info.Size(), used: info.ModTime()})
		return nil
	}
}

// sweepBounded measures one bounded cache and, past its bound, deletes its
// least recently used entries until it is down to its target. It answers how
// much the cache may grow before it must be measured again (roomUnder), which
// is the least room for one it could not measure. The whole trim is one
// removal naming the cache and what was freed. An entry gone before it is
// measured is no failure: the cache's own writer trims it too. The pass stops,
// at the entry it has reached, with ctx: the service that runs it stops within
// a bound far shorter than a pass.
func (s *Sweeper) sweepBounded(ctx context.Context, b BoundedDir, report *Report) int64 {
	var entries []boundedEntry
	var total int64
	err := filepath.WalkDir(b.Dir, measuring(ctx, b.Dir, func(e boundedEntry) {
		entries = append(entries, e)
		total += e.bytes
	}))
	if os.IsNotExist(err) {
		s.deps.Log.Debug(opBounded, "a bounded cache does not exist; nothing to measure", dlog.Context{"name": b.Name, "dir": b.Dir})
		return minBuildCacheRoom
	}
	if ctx.Err() != nil {
		s.deps.Log.Info(opBounded, "the trim of a bounded cache stopped with the daemon before it was measured", dlog.Context{"name": b.Name, "dir": b.Dir})
		return minBuildCacheRoom
	}
	if err != nil {
		report.Failures++
		s.deps.Log.Error(opBounded, "a bounded cache could not be measured; it is not trimmed", dlog.Context{
			"name": b.Name, "dir": b.Dir, "cause": err.Error(),
		})
		return minBuildCacheRoom
	}
	report.Measured = append(report.Measured, Measured{Name: b.Name, Dir: b.Dir, Bytes: total, Bound: b.Bound})
	if total <= b.Bound {
		s.deps.Log.Info(opBounded, "a bounded cache is within its bound", dlog.Context{
			"name": b.Name, "dir": b.Dir, "bytes": total, "bound": b.Bound, "entries": len(entries),
		})
		return roomUnder(b, total)
	}
	return s.trimOldest(ctx, b, entries, total, report)
}

// trimOldest deletes the least recently used of ENTRIES, the cache as it was
// measured at TOTAL bytes, until the cache is down to its target, and answers
// how much the cache may grow after it (roomUnder).
//
// AN ENTRY WHOSE TIME MOVED SINCE IT WAS MEASURED IS KEPT. Its writer moves
// the time forward as it takes the entry up, and may open it a moment later, so
// each entry's time is read again right before its deletion. cmd/go moves a
// time only once it is an hour old, so a use of a younger entry goes unseen; a
// trim reaches one only when the whole target was written within the hour.
func (s *Sweeper) trimOldest(ctx context.Context, b BoundedDir, entries []boundedEntry, total int64, report *Report) int64 {
	slices.SortStableFunc(entries, func(x, y boundedEntry) int { return x.used.Compare(y.used) })
	var freed int64
	deleted, reused, reached := 0, 0, 0
	for _, e := range entries {
		if total-freed <= b.Target || ctx.Err() != nil {
			break
		}
		reached++
		if info, err := os.Lstat(e.path); err == nil && info.ModTime().After(e.used) {
			reused++
			continue
		}
		if !report.DryRun {
			if err := os.Remove(e.path); err != nil && !os.IsNotExist(err) {
				report.Failures++
				s.deps.Log.Error(opBounded, "a bounded cache's entry could not be deleted; it is kept", dlog.Context{
					"name": b.Name, "path": e.path, "cause": err.Error(),
				})
				continue
			}
		}
		freed += e.bytes
		deleted++
	}
	if deleted > 0 {
		report.Removed = append(report.Removed, Removal{Path: b.Dir, Reason: ReasonOverBound, Bytes: freed})
	}
	message := logsite.Msg("trimmed a bounded cache's least recently used entries down to its target")
	switch {
	case ctx.Err() != nil:
		message = logsite.Msg("the trim of a bounded cache stopped with the daemon")
	case report.DryRun:
		message = logsite.Msg("would trim a bounded cache's least recently used entries down to its target")
	}
	s.deps.Log.Log(dlog.LevelInfo, opBounded, message, dlog.Context{
		"name": b.Name, "dir": b.Dir, "bytes": total, "bound": b.Bound, "target": b.Target, "freed": freed, "deleted": deleted, "reused": reused,
		"remaining": total - freed, "dry_run": report.DryRun, "oldest_kept": oldestKept(entries, reached),
	})
	return roomUnder(b, total-freed)
}

// oldestKept is the last use of the oldest of ENTRIES (oldest first) a trim
// that judged the first REACHED of them never came to, "" when it came to all.
func oldestKept(entries []boundedEntry, reached int) string {
	if reached >= len(entries) {
		return ""
	}
	return entries[reached].used.UTC().Format(time.RFC3339)
}
