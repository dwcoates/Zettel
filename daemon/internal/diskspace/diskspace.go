// Package diskspace answers how much of a volume is free: the one reading of a
// file system's size the daemon makes, for its metrics (procmetrics) and for
// work that must not start without room (statespace).
package diskspace

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Volume is what the volume a path lies on holds.
type Volume struct {
	// FreeBytes is what an unprivileged process can still write, and TotalBytes
	// the volume's size.
	FreeBytes, TotalBytes uint64
}

// Of answers the volume PATH lies on.
func Of(path string) (Volume, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return Volume{}, fmt.Errorf("diskspace: statfs %s: %w", path, err)
	}
	return Volume{FreeBytes: fs.Bavail * uint64(fs.Bsize), TotalBytes: fs.Blocks * uint64(fs.Bsize)}, nil
}
