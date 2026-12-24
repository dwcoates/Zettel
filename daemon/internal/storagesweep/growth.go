package storagesweep

import (
	"errors"
	"io/fs"
	"math"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
)

// DefaultBuildCacheCheckEvery is how often the volume's free space is read
// between the build cache's trims (buildCacheTrimDue). One read is one system
// call. Measured 2026-12-23, with about 60 worktrees building, the cache took
// 1.3 GB in an average minute and 3.7 GB in the worst.
const DefaultBuildCacheCheckEvery = time.Minute

// minBuildCacheRoom is the least the volume must fill by before the cache is
// measured again, so a cache standing just under its bound is not walked at
// every check. A walk of 225,000 files cost 4 CPU-seconds on 2026-12-23.
const minBuildCacheRoom int64 = 4 << 30

// anyGrowth is the room of a pass that measured nothing: no growth is past
// it, so only the cadence makes the next trim due.
const anyGrowth int64 = math.MaxInt64

// cacheGrowth is what the last pass over the caches left behind, from which
// the next one's need is judged: when it ended, how much the caches' volume
// had free then, and how much a bounded cache may still grow (its room).
//
// THE CACHE CANNOT GROW BY MORE THAN ITS VOLUME FILLS, unless something else
// on the volume was freed meanwhile. So while the volume has filled by less
// than the room, the cache's growth has not cost the disk that room, and
// nothing walks the cache to learn it. Growth hidden by other deletions waits
// for the cadence, and takes no disk from anyone until then.
type cacheGrowth struct {
	mu   sync.Mutex
	at   time.Time
	free int64
	room int64
}

// passed records a pass that ended at AT with FREE bytes free and ROOM left.
func (g *cacheGrowth) passed(at time.Time, free, room int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at, g.free, g.room = at, free, room
}

// last answers the last pass's end, free space and room; a zero end is no
// pass yet.
func (g *cacheGrowth) last() (at time.Time, free, room int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.at, g.free, g.room
}

// roomUnder is how much a cache of SIZE bytes may grow before b must be
// measured again.
func roomUnder(b BoundedDir, size int64) int64 {
	return max(b.Bound-size, minBuildCacheRoom)
}

// recordGrowth records the pass that just ended, which left ROOM. A volume
// that cannot be read leaves the next trim to the cadence.
func (s *Sweeper) recordGrowth(room int64) {
	free, read := s.volumeFree()
	if !read {
		room = anyGrowth
	}
	s.growth.passed(s.deps.Clock.Now(), free, room)
}

// volumeFree is what the build cache's volume has free, and whether it could
// be read. A cache that does not exist yet has no volume to read.
func (s *Sweeper) volumeFree() (int64, bool) {
	free, err := s.deps.VolumeFree(s.deps.BuildCacheDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false
	}
	if err != nil {
		s.deps.Log.Error(opBuildCache, "the free space of the Go build cache's volume could not be read; its trims keep to their cadence", dlog.Context{
			"dir": s.deps.BuildCacheDir, "cause": err.Error(),
		})
		return 0, false
	}
	return free, true
}

// buildCacheTrimDue reports whether the caches must be trimmed at NOW: no
// pass has ended yet, the last one ended BuildCacheEvery ago, or the volume
// has filled since by the room it left.
func (s *Sweeper) buildCacheTrimDue(now time.Time) bool {
	at, before, room := s.growth.last()
	if at.IsZero() || now.Sub(at) >= s.deps.BuildCacheEvery {
		return true
	}
	if room == anyGrowth {
		return false
	}
	free, read := s.volumeFree()
	if !read || before-free < room {
		return false
	}
	s.deps.Log.Info(opBuildCache, "the volume filled by as much as the Go build cache may grow; the cache is measured again", dlog.Context{
		"dir": s.deps.BuildCacheDir, "filled": before - free, "room": room, "free": free, "since": now.Sub(at).String(),
	})
	return true
}
