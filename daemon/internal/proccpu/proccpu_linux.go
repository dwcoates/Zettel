//go:build linux

package proccpu

import (
	"errors"
	"fmt"
	"time"

	"zettel/logging/procstat"
)

// proc is the host's /proc.
var proc = procstat.New("/proc")

// Spent is the CPU pid and its reaped children have spent.
func Spent(pid int) (time.Duration, error) {
	line, err := proc.Stat(pid)
	if errors.Is(err, procstat.ErrGone) {
		return 0, ErrGone
	}
	if err != nil {
		return 0, fmt.Errorf("proccpu: read the stat of pid %d: %w", pid, err)
	}
	var ticks uint64
	for _, field := range []int{procstat.FieldUtime, procstat.FieldStime, procstat.FieldCutime, procstat.FieldCstime} {
		v, err := line.Uint(field)
		if err != nil {
			return 0, fmt.Errorf("proccpu: read the stat of pid %d: %w", pid, err)
		}
		ticks += v
	}
	return time.Duration(float64(ticks) / procstat.UserHZ * float64(time.Second)), nil
}
