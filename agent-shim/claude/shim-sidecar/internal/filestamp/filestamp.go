// Package filestamp says whether a file or directory changed since it was last
// read, from one stat, and whether that stat can be believed.
//
// A directory's stamp moves when an entry is added to it, removed from it or
// renamed in it, and a file's moves when its bytes are written, so a reader
// that keeps what it read beside the stamp it had reads again only what moved.
//
// ONE GAP IS LEFT, AND SettledBy CLOSES IT. A filesystem records a change at
// some granularity, so a change made just after the read can leave exactly the
// stamp the read was made under. Such a stamp is recognizable: it is no older
// than the read by more than that granularity. What was read under one is used
// but not trusted, and is read again on the next look.
package filestamp

import (
	"fmt"
	"io/fs"
	"syscall"
	"time"
)

// Margin is how much older than a look a stamp must be before what was read
// under it is trusted.
//
// WHY IT IS WIDE ENOUGH. Let a look begin at instant L and find stamp M, and
// let anything change the file afterward, at W >= L. The filesystem records W
// rounded down by at most its granularity G, so the new stamp is at least
// L - G. When L - M > G the new stamp is therefore later than M and cannot
// equal it, whatever the timing. G is a nanosecond on APFS, one kernel tick
// (at most 10ms) on Linux's native filesystems, one second on HFS+ and two
// seconds on FAT and exFAT, the coarsest a local volume has. Three seconds is
// over all of them with a second to spare.
const Margin = 3 * time.Second

// Stamp is what one stat says about a file's identity and its last change.
// Two stamps are compared with ==.
//
// THE CHANGE TIME STANDS BESIDE THE MODIFICATION TIME because the latter can
// be set: a tool that adds a file and restores the directory's old mtime (an
// archive being unpacked) moves only the change time, which no program can set.
type Stamp struct {
	dev, ino     uint64
	size         int64
	mtime, ctime int64 // nanoseconds since the epoch
}

// Of reads the stamp out of a stat's answer. Every filesystem this process
// reads through answers a *syscall.Stat_t, so anything else is a defect in the
// caller and panics.
func Of(info fs.FileInfo) Stamp {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		panic(fmt.Sprintf("filestamp: the stat of %q answers %T, not a *syscall.Stat_t", info.Name(), info.Sys()))
	}
	return Stamp{
		dev: uint64(st.Dev), ino: uint64(st.Ino),
		size: info.Size(), mtime: info.ModTime().UnixNano(), ctime: changeTime(st),
	}
}

// SettledBy reports whether what was read under this stamp can be trusted
// until the stamp moves. LOOK IS THE INSTANT BEFORE THE STAT that answered the
// stamp, which itself came before the read.
func (s Stamp) SettledBy(look time.Time) bool {
	return look.UnixNano()-max(s.mtime, s.ctime) > int64(Margin)
}
