//go:build linux

package proctable

import (
	"os"
	"strconv"
	"strings"
)

// OpenFiles answers every process whose descriptors this user may read, most
// first. Reading /proc opens files itself, so on a host whose file table is
// full it answers an error.
func OpenFiles() ([]Holder, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var holders []Holder
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		fds, err := os.ReadDir("/proc/" + d.Name() + "/fd")
		if err != nil {
			// Gone, or another user's.
			continue
		}
		comm, err := os.ReadFile("/proc/" + d.Name() + "/comm")
		if err != nil {
			continue
		}
		holders = append(holders, Holder{Pid: pid, Comm: strings.TrimSpace(string(comm)), Files: len(fds)})
	}
	return mostFirst(holders), nil
}
