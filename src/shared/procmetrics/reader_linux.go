//go:build linux

package procmetrics

import (
	"fmt"
	"time"

	"zettel/daemon/internal/diskspace"
)

// Kernel is the real Reader: /proc, read through procfs.
type Kernel struct{}

// proc is the host's /proc.
var proc = newProcfs("/proc")

// Platform implements Reader.
func (Kernel) Platform() Platform { return Linux }

// PIDs implements Reader.
func (Kernel) PIDs() ([]int, error) { return proc.PIDs() }

// Identity implements Reader.
func (Kernel) Identity(pid int) (Identity, error) { return proc.Identity(pid) }

// Usage implements Reader.
func (Kernel) Usage(pid int) (Usage, error) { return proc.Usage(pid) }

// OpenFDs implements Reader.
func (Kernel) OpenFDs(pid int) (int, error) { return proc.OpenFDs(pid) }

// AwakeAge answers how long ago the process started (procfs.AwakeAge).
func (Kernel) AwakeAge(pid int) (time.Duration, time.Time, error) { return proc.AwakeAge(pid) }

// Args implements Reader.
func (Kernel) Args(pid int) ([]string, error) { return proc.Args(pid) }

// Host implements Reader.
func (Kernel) Host(path string) (Host, error) {
	cpu, err := hostCPUSeconds()
	if err != nil {
		return Host{}, err
	}
	memory, total, err := proc.Memory()
	if err != nil {
		return Host{}, err
	}
	openFiles, openFilesLimit, err := proc.OpenFiles()
	if err != nil {
		return Host{}, err
	}
	volume, err := diskspace.Of(path)
	if err != nil {
		return Host{}, fmt.Errorf("procmetrics: read the volume: %w", err)
	}
	return Host{
		CPUSeconds:       cpu,
		MemoryBytes:      memory,
		MemoryTotalBytes: total,
		OpenFiles:        openFiles,
		OpenFilesLimit:   openFilesLimit,
		DiskFreeBytes:    volume.FreeBytes,
		DiskTotalBytes:   volume.TotalBytes,
	}, nil
}

// MemoryPressure answers normal: this kernel keeps no level
// (Platform.MeasuresMemoryPressure).
func (Kernel) MemoryPressure() (int, error) { return MemoryPressureNormal, nil }
