package harness

import "golang.org/x/sys/unix"

// swapNames makes each of two paths name what the other did, at once: neither
// is ever missing.
func swapNames(a, b string) error {
	return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
}
