// Package shortage is the one reading of a kernel briefly out of open files or
// socket memory.
//
// A SHORTAGE IS THE HOST'S MOMENT, NEVER THE CALLER'S FAULT. The kernel refuses
// whatever descriptor is asked for next, and grants the same request a moment
// later, so what it refused is tried again and is no reason to end a loop.
package shortage

import (
	"errors"
	"syscall"
)

// Is reports whether ERR is the kernel out of something it will have again:
//
//   - EMFILE, ENFILE: this process, or the host, is out of descriptors.
//   - ENOBUFS, ENOMEM: the kernel could not allocate for the request.
//
// The errnos are named one by one rather than read off net.Error.Temporary,
// which is deprecated and true of conditions that do not pass.
func Is(err error) bool {
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}
