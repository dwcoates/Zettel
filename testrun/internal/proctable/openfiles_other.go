//go:build !darwin && !linux

package proctable

import "errors"

// OpenFiles is not read on this platform.
func OpenFiles() ([]Holder, error) { return nil, errors.ErrUnsupported }
