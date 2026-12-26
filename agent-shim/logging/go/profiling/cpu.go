package profiling

import (
	"io"
	"runtime/pprof"
)

// CPUProfile is the process's one CPU profile, which a profile starts and
// stops through. The runtime's own spends 200 ms inside every stop (it sleeps
// out its signal's last period), so a test whose subject is what surrounds the
// profile is given one that costs nothing.
type CPUProfile interface {
	// Start begins the profile into w, and fails while one runs.
	Start(w io.Writer) error
	// Stop ends the profile and returns once all of it is written.
	Stop()
}

// runtimeCPU is the Go runtime's CPU profile, the one production has.
type runtimeCPU struct{}

func (runtimeCPU) Start(w io.Writer) error { return pprof.StartCPUProfile(w) }
func (runtimeCPU) Stop()                   { pprof.StopCPUProfile() }
