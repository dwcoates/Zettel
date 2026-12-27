//go:build linux

package activate

import (
	"os"

	"zettel/logging/clock"
)

// Sockets answers every socket systemd passed this process, by name, and binds
// each of BINDS that systemd does not keep yet. NAMES is unused on Linux, where
// the passed descriptors name themselves.
func Sockets(names []string, binds []Bind) ([]Socket, error) {
	passed, err := fromSystemdEnv(os.Getenv, os.Getpid(), os.NewFile)
	if err != nil {
		return nil, err
	}
	return bindMissing(passed, binds, func(name string, f *os.File) error {
		return keepInSystemd(clock.System{}, os.Getenv("NOTIFY_SOCKET"), name, f)
	})
}
