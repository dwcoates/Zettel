//go:build !darwin && !linux

package proccpu

import (
	"errors"
	"time"
)

// Spent is not readable on this platform.
func Spent(int) (time.Duration, error) {
	return 0, errors.New("proccpu: a process's CPU is not readable on this platform")
}
