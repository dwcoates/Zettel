// Package procmetrics is the Resource Manager's PROCESS COLLECTOR
// (docs/archive/PLAN-runtime-metrics.md; docs/design/protobuf-design/resource-manager.md):
// CPU, memory, disk, energy, threads and descriptors for every process
// Zettel runs, and the host's own CPU, memory, disk, open files and power, read from
// the kernel at scrape time.
//
// It runs in the Resource Manager service (daemon/cmd/zettel-resources),
// never in the daemon, and reads the kernel and, once per sample, the two pids
// only the daemon knows (Host). A slow kernel read therefore never stalls a
// prompt or a switch, and a daemon deploy never cuts its counters.
//
// WHAT IS ZETTEL'S is decided from the kernel's own records, so a shim
// adopted from a previous daemon or a process a successor inherited is
// counted exactly like one this daemon spawned:
//   - the Resource Manager is this process, and the daemon the pid the daemon
//     states (DaemonPeer);
//   - Emacs is the process whose WatchDaemon stream stands, which the daemon
//     states too;
//   - the WebKit processes are the ones macOS holds Emacs responsible for,
//     or on Linux WebKitGTK's processes descending from Emacs (Platform);
//   - a service (the store, the sidecar, the metrics store and the rest,
//     serviceNames) is a process named for its binary that the platform's
//     service manager runs;
//   - a daemon a successor took over from is one measured as the daemon
//     before, until it exits;
//   - a process that exited keeps the group it had until its parent reaps it;
//   - a shim is a node process whose argv listens on
//     a shim socket, and the socket's name is its workspace;
//   - a vendor-holder listening on a socket in the holders' directory holds
//     one workspace's vendor CLI, and the socket's name is that workspace. It
//     is counted by its own argv because it outlives the shim that spawned it
//     and is then no shim's descendant;
//   - every other descendant of one of these is a tool of its nearest one
//     (restarttiming.ToolsOf): a shim's and a vendor-holder's are its
//     workspace's (the vendor CLI, shim-lock, every command the agent runs),
//     the daemon's its own, split by what they are (Tool).
//
// A process and what it runs are never one group, so a group's CPU is its
// processes' own (Collector).
package procmetrics

import (
	"errors"
	"fmt"

	"zettel/logging/hostcpu"
)

// ErrGone is a process that left between the listing and the read: an
// ordinary schedule, never an error worth recording.
var ErrGone = errors.New("procmetrics: the process is gone")

// Identity is what classifying a process needs, read for every process on
// the host.
type Identity struct {
	PID  int
	PPID int
	Name string
	// Responsible is the process macOS holds responsible for this one; Linux
	// has no such record and leaves it zero (Platform.WebKitRole).
	Responsible int
	// StartUnixMicros tells a reused pid from the process that held it.
	StartUnixMicros int64
	// Exited is a process that exited and awaits its parent's reap. Its
	// usage is still read, and final; its argv, its memory and its
	// descriptors are gone.
	Exited bool
}

// Usage is what is measured, read only for Zettel's processes.
type Usage struct {
	CPUSeconds float64
	// ChildCPUSeconds is the CPU (user and system) of every child the
	// process has reaped, each with its own reaped children: a tool that
	// starts and exits between two samples is counted only through it.
	ChildCPUSeconds float64
	ResidentBytes   uint64
	FootprintBytes  uint64
	DiskReadBytes   uint64
	DiskWriteBytes  uint64
	// EnergyJoules is zero where the kernel attributes no energy
	// (Platform.MeasuresEnergy).
	EnergyJoules float64
	Threads      int
}

// MemoryPressureNormal is the kernel's pressure level while memory is not
// short; every level above it is.
const MemoryPressureNormal = 1

// Host is the host's own record.
type Host struct {
	// CPUSeconds is the time every processor spent in each mode since boot.
	CPUSeconds map[string]float64
	// MemoryBytes is physical memory by state, and MemoryTotalBytes all of it.
	MemoryBytes      map[string]uint64
	MemoryTotalBytes uint64
	// MemoryPressure is the kernel's pressure level: 1 normal, 2 warning, 4
	// critical; zero where the kernel has no level
	// (Platform.MeasuresMemoryPressure).
	MemoryPressure int
	// OpenFiles is how many files every process on the host holds open
	// together, and OpenFilesLimit how many the kernel allows: at the limit
	// every open and accept on the host fails (ENFILE).
	OpenFiles      uint64
	OpenFilesLimit uint64
	// DiskFreeBytes and DiskTotalBytes are the volume holding the state root.
	DiskFreeBytes  uint64
	DiskTotalBytes uint64
}

// Reader reads the kernel. The real ones are reader_darwin.go's and
// reader_linux.go's; tests fake it.
type Reader interface {
	// Platform answers the rules of the kernel this reader reads.
	Platform() Platform
	// PIDs lists every process on the host.
	PIDs() ([]int, error)
	// Identity reads one process's identity; ErrGone when it was reaped.
	Identity(pid int) (Identity, error)
	// Usage reads one process's usage; ErrGone when it was reaped. An exited
	// one its parent has not reaped answers its final CPU.
	Usage(pid int) (Usage, error)
	// OpenFDs counts the descriptors one process holds open; ErrGone when it
	// already exited. It is apart from Usage so that a list the kernel
	// refuses costs the count alone.
	OpenFDs(pid int) (int, error)
	// Args reads one process's argv; ErrGone when it already exited.
	Args(pid int) ([]string, error)
	// Host reads the host, its disk figures for the volume holding path.
	Host(path string) (Host, error)
}

// hostCPUSeconds reads the host's CPU time in each mode through hostcpu, the
// one reader testrun's CPU governor shares, so the two never disagree on the
// host's load. Every platform's Host reads it here.
func hostCPUSeconds() (map[string]float64, error) {
	load, err := hostcpu.Read()
	if err != nil {
		return nil, fmt.Errorf("procmetrics: %w", err)
	}
	return map[string]float64{"user": load.User, "system": load.System, "idle": load.Idle, "nice": load.Nice}, nil
}
