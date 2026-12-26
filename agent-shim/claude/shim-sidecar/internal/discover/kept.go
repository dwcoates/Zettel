package discover

import (
	"time"

	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/filestamp"
)

// kept is one thing read from the disk and the stamps it was read under: the
// answer stands for as long as none of them moves.
type kept[T any] struct {
	value T
	err   error
	// under is each path the answer was read from with its stamp then.
	under []stamped
	// trusted is false for an answer that must be read again however its
	// stamps stand: one was too fresh to believe (filestamp.Margin), or the
	// read itself failed.
	trusted bool
	// pass is the last pass that asked (Discoverer.pass), so one nothing asks
	// about any more is forgotten.
	pass uint64
}

type stamped struct {
	path  string
	stamp filestamp.Stamp
}

// stampAll stats every path, and settled says whether an answer read after it
// may be kept: every path was there and none had changed within
// filestamp.Margin of LOOK, the instant before the first stat.
func (d *Discoverer) stampAll(look time.Time, paths ...string) (under []stamped, settled bool) {
	settled = true
	for _, path := range paths {
		info, err := d.files.Stat(path)
		if err != nil {
			settled = false
			continue
		}
		stamp := filestamp.Of(info)
		settled = settled && stamp.SettledBy(look)
		under = append(under, stamped{path: path, stamp: stamp})
	}
	return under, settled
}

// stands reports whether a kept answer still holds, by one stat per path it
// was read from.
func (k *kept[T]) stands(files disk.FS) bool {
	if !k.trusted {
		return false
	}
	for _, was := range k.under {
		info, err := files.Stat(was.path)
		if err != nil || filestamp.Of(info) != was.stamp {
			return false
		}
	}
	return true
}

// forgetUnasked drops every kept answer no pass since the last one asked for:
// its file is gone.
func forgetUnasked[T any](answers map[string]*kept[T], pass uint64) {
	for path, answer := range answers {
		if answer.pass < pass {
			delete(answers, path)
		}
	}
}
