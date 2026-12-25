// Package fdcap bounds how many files one process of a tree may hold open, so
// no program an agent or a test starts can fill the host's file table by
// itself.
package fdcap

import (
	"fmt"
	"syscall"
)

// PerProcess is the most files one process below a capped one may hold open:
// macOS's stock kern.maxfilesperproc. A host that raises that to its whole
// file table (kern.maxfiles 65536) lets one process take all of it, since node
// and Go raise their soft limit to the hard one: on 2026-12-23 21:35 a
// throwaway test opened /dev/null until refused, in two node processes, and
// every process on the host got "too many open files in system" for 32s, a
// merge gate among them.
const PerProcess = 10240

// Apply lowers this process's open-file limit, soft and hard, to PerProcess,
// for itself and every process it starts from here on. An unprivileged process
// cannot raise a hard limit back, so nothing below it can.
func Apply() error {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return fmt.Errorf("fdcap: read the open-file limit: %w", err)
	}
	// SETTING IT EXPLICITLY is what hands it to children: the Go runtime
	// restores a child's original soft limit unless the program set one.
	lowered := capped(limit)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lowered); err != nil {
		return fmt.Errorf("fdcap: lower the open-file limit to %d: %w", lowered.Max, err)
	}
	return nil
}

// capped is limit with neither bound above PerProcess. A limit already below
// it is left as it stands.
func capped(limit syscall.Rlimit) syscall.Rlimit {
	hard := min(limit.Max, PerProcess)
	return syscall.Rlimit{Cur: hard, Max: hard}
}
