package harness

import "golang.org/x/sys/unix"

// swapNames makes each of two paths name what the other did, at once: neither
// is ever missing.
func swapNames(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }
