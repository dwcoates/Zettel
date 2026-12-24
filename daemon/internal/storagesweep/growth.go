package storagesweep

import (
	"errors"
	"io/fs"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/jsonrecord"
)

// DefaultBuildCacheCheckEvery is how often the volume's free space is read
// between the build cache's trims (buildCacheFilled). One read is one system
// call. Measured 2026-12-23, with about 60 worktrees building, the cache took
// 1.3 GB in an average minute and 3.7 GB in the worst.
const DefaultBuildCacheCheckEvery = time.Minute

// minBuildCacheRoom is the least the volume must fill by before the cache is
// measured again, so a cache standing just under its bound is not trimmed at
// every check.
const minBuildCacheRoom int64 = 4 << 30

// freeSpace is a volume's free bytes as one read found them. Known is false
// when the volume could not be read, or holds no cache yet.
type freeSpace struct {
	bytes int64
	known bool
}

// cacheGrowth is what tells that the cache may have grown to its bound before
// its trims' cadence comes round: how much it may grow after the last pass over
// it (its room), and the free space that growth is counted from (the baseline).
//
// THE CACHE CANNOT GROW BY MORE THAN ITS VOLUME FILLS, unless something else
// on the volume is freed meanwhile. So while the volume has filled by less than
// the room, nothing lists the cache to learn that it grew by less.
//
// SPACE FREED BY SOMETHING ELSE MOVES THE BASELINE UP, at the check that sees
// it, so it hides no growth after that check. Growth of the same minute as a
// larger deletion is the one part that waits for the cadence.
//
// IT SURVIVES THE PROCESS (keptGrowth), as the trims' cadence does, so a start
// that is not due still counts what was written while no service ran.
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
// known.
func (g *cacheGrowth) last() (at time.Time, baseline freeSpace, room int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.at, g.baseline, g.room
}

// keptGrowth is the growth's record as a pass left it. A baseline moved up since
// is not in it, so a start may count the growth before it from too low; the
// cadence bounds that.
type keptGrowth struct {
	// Dir is the cache the pass was over.
	Dir string    `json:"dir"`
	At  time.Time `json:"at"`
	// Free is the baseline in bytes, absent when the volume could not be read.
	Free *int64 `json:"free,omitempty"`
	Room int64  `json:"room"`
}

func (s *Sweeper) growthFile() jsonrecord.File[keptGrowth] {
	return jsonrecord.File[keptGrowth]{Path: s.deps.BuildCacheGrowth, What: "the Go build cache's growth"}
}

// loadGrowth takes up what the last process's pass left, unless a pass of this
// one has ended already. No record of this cache is no pass known, and makes a
// trim due at once; so is one that cannot be read, which is an ERROR.
func (s *Sweeper) loadGrowth() {
	kept, found, err := s.growthFile().Load()
	if err != nil {
		s.deps.Log.Error(opBuildCache, "what the last trim left of the Go build cache could not be read; the cache is trimmed at once", dlog.Context{
			"record": s.deps.BuildCacheGrowth, "cause": err.Error(),
		})
		return
	}
	if !found || kept.Dir != s.deps.BuildCacheDir {
		return
	}
	g := &s.growth
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.at.IsZero() {
		return
	}
	g.at, g.room = kept.At, kept.Room
	if kept.Free != nil {
		g.baseline = freeSpace{bytes: *kept.Free, known: true}
	}
}

// keepGrowth keeps what the pass that just ended left, for the next process. One
// that cannot be kept is an ERROR: the next start judges by an older pass, or by
// none and trims at once.
func (s *Sweeper) keepGrowth() {
	at, baseline, room := s.growth.last()
	kept := keptGrowth{Dir: s.deps.BuildCacheDir, At: at, Room: room}
	if baseline.known {
		kept.Free = &baseline.bytes
	}
	if err := s.growthFile().Save(kept); err != nil {
		s.deps.Log.Error(opBuildCache, "what this trim left of the Go build cache could not be kept; the next start judges its growth by an older trim, or trims at once", dlog.Context{
			"record": s.deps.BuildCacheGrowth, "cause": err.Error(),
		})
	}
}

// roomUnder is how much a cache of SIZE bytes may grow before it must be
// measured again against BOUND.
func roomUnder(bound, size int64) int64 {
	return max(bound-size, minBuildCacheRoom)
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

// buildCacheFilled reports whether the cache must be trimmed at NOW though its
// cadence has not come round: the volume has filled by the room the last pass
// left, or no pass is known to say what room there is.
func (s *Sweeper) buildCacheFilled(now time.Time) bool {
	g := &s.growth
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.at.IsZero() {
		return true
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
