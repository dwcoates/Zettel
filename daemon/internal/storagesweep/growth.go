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

// anyGrowth is the room of a pass there is no growth to judge after: nothing is
// bounded, or the trim could not run. Only the cadence makes the next one due.
const anyGrowth int64 = math.MaxInt64

// freeSpace is a volume's free bytes as one read found them. Known is false
// when the volume could not be read, or holds no cache yet.
type freeSpace struct {
	bytes int64
	known bool
}

// cacheGrowth is what the next trim's need is judged from: when the last pass
// over the caches ended, how much a bounded cache may grow after it (its room),
// and the free space that growth is counted from (the baseline).
//
// THE CACHE CANNOT GROW BY MORE THAN ITS VOLUME FILLS, unless something else
// on the volume is freed meanwhile. So while the volume has filled by less than
// the room, nothing walks the cache to learn that it grew by less.
//
// SPACE FREED BY SOMETHING ELSE MOVES THE BASELINE UP, at the check that sees
// it, so it hides no growth after that check. Growth of the same minute as a
// larger deletion is the one part that waits for the cadence.
//
// One mutex is held across each read of the volume and its judgement, so a
// check never judges a pass by space read before that pass ended.
type cacheGrowth struct {
	mu       sync.Mutex
	at       time.Time
	baseline freeSpace
	room     int64
	// failing is whether the volume's last read failed, so that a volume that
	// stays unreadable is recorded once and not at every check.
	failing bool
}

// passed records a pass that ended at AT, leaving ROOM counted from BASELINE.
func (g *cacheGrowth) passed(at time.Time, baseline freeSpace, room int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at, g.baseline, g.room = at, baseline, room
}

// last answers the last pass's end, baseline and room; a zero end is no pass
// yet.
func (g *cacheGrowth) last() (at time.Time, baseline freeSpace, room int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.at, g.baseline, g.room
}

// roomUnder is how much a cache of SIZE bytes may grow before b must be
// measured again.
func roomUnder(b BoundedDir, size int64) int64 {
	return max(b.Bound-size, minBuildCacheRoom)
}

// freeBeforePass is the free space a pass starts from.
func (s *Sweeper) freeBeforePass() freeSpace {
	s.growth.mu.Lock()
	defer s.growth.mu.Unlock()
	return s.volumeFreeLocked()
}

// recordPass records the pass that just ended, which started with BEFORE free,
// freed FREED bytes and left ROOM. Its baseline is counted from before the
// pass, so what a build wrote while the pass walked counts as growth.
func (s *Sweeper) recordPass(before freeSpace, freed, room int64) {
	before.bytes += freed
	s.growth.passed(s.deps.Clock.Now(), before, room)
}

// volumeFreeLocked is what the build cache's volume has free. A cache that does
// not exist yet has no volume to read. The caller holds the growth's mutex.
func (s *Sweeper) volumeFreeLocked() freeSpace {
	free, err := s.deps.VolumeFree(s.deps.BuildCacheDir)
	if errors.Is(err, fs.ErrNotExist) {
		return freeSpace{}
	}
	if err != nil {
		if !s.growth.failing {
			s.deps.Log.Error(opBuildCache, "the free space of the Go build cache's volume cannot be read; until it can, the cache is trimmed at its cadence alone", dlog.Context{
				"dir": s.deps.BuildCacheDir, "cause": err.Error(),
			})
		}
		s.growth.failing = true
		return freeSpace{}
	}
	s.growth.failing = false
	return freeSpace{bytes: free, known: true}
}

// buildCacheTrimDue reports whether the caches must be trimmed at NOW: no
// pass has ended yet, the last one ended BuildCacheEvery ago, or the volume
// has filled since by the room it left.
func (s *Sweeper) buildCacheTrimDue(now time.Time) bool {
	g := &s.growth
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.at.IsZero() || now.Sub(g.at) >= s.deps.BuildCacheEvery {
		return true
	}
	if g.room == anyGrowth {
		return false
	}
	free := s.volumeFreeLocked()
	if !free.known {
		return false
	}
	if !g.baseline.known || free.bytes > g.baseline.bytes {
		g.baseline = free
	}
	filled := g.baseline.bytes - free.bytes
	if filled < g.room {
		return false
	}
	s.deps.Log.Info(opBuildCache, "the volume filled by as much as the Go build cache may grow; the cache is measured again", dlog.Context{
		"dir": s.deps.BuildCacheDir, "filled": filled, "room": g.room, "free": free.bytes, "since": now.Sub(g.at).String(),
	})
	return true
}
