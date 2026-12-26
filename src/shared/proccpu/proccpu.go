// Package proccpu reads the CPU one process has spent, its reaped children's
// included. It imports nothing outside this repository, so the git leaf can
// use it from every module that links it (procmetrics reads far more, and
// brings the metrics libraries with it).
package proccpu

import "errors"

// ErrGone is a process that no longer exists.
var ErrGone = errors.New("proccpu: the process is gone")
