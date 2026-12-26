//go:build darwin

package procmetrics

/*
#include <errno.h>
#include <libproc.h>
#include <mach/mach.h>
#include <mach/mach_host.h>
#include <mach/mach_time.h>
#include <sys/proc.h>
#include <sys/resource.h>
#include <sys/sysctl.h>

// Not in a public header, but exported by libSystem: the process macOS holds
// responsible for pid (the app that launched it, for an XPC service the app
// that asked for it).
extern int responsibility_get_pid_responsible_for_pid(pid_t);

static int pm_responsible(pid_t pid) { return responsibility_get_pid_responsible_for_pid(pid); }

static int pm_rusage(pid_t pid, struct rusage_info_v6 *out) {
	return proc_pid_rusage(pid, RUSAGE_INFO_V6, (rusage_info_t *)out);
}

// The argument 1 asks for an exited, unreaped process too, which 0 answers
// ESRCH for.
static int pm_bsdinfo(pid_t pid, struct proc_bsdinfo *out) {
	return proc_pidinfo(pid, PROC_PIDTBSDINFO, 1, out, sizeof(*out));
}

static int pm_taskinfo(pid_t pid, struct proc_taskinfo *out) {
	return proc_pidinfo(pid, PROC_PIDTASKINFO, 0, out, sizeof(*out));
}

static int pm_fds(pid_t pid, struct proc_fdinfo *out, int bytes) {
	return proc_pidinfo(pid, PROC_PIDLISTFDS, 0, out, bytes);
}

static int pm_vm(vm_statistics64_data_t *out, vm_size_t *page) {
	mach_msg_type_number_t count = HOST_VM_INFO64_COUNT;
	mach_port_t host = mach_host_self();
	kern_return_t kr = host_page_size(host, page);
	if (kr == KERN_SUCCESS) {
		kr = host_statistics64(host, HOST_VM_INFO64, (host_info64_t)out, &count);
	}
	mach_port_deallocate(mach_task_self(), host);
	return kr;
}
*/
import "C"

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"zettel/daemon/internal/diskspace"
)

// Kernel is the real Reader.
type Kernel struct{}

var (
	timebaseOnce sync.Once
	timebaseNum  float64
	timebaseDen  float64
)

// machToSeconds converts rusage's mach absolute time units to seconds.
func machToSeconds(t C.uint64_t) float64 {
	timebaseOnce.Do(func() {
		var tb C.mach_timebase_info_data_t
		C.mach_timebase_info(&tb)
		timebaseNum, timebaseDen = float64(tb.numer), float64(tb.denom)
	})
	return float64(t) * timebaseNum / timebaseDen / 1e9
}

// Platform implements Reader.
func (Kernel) Platform() Platform { return Darwin }

// PIDs implements Reader.
func (Kernel) PIDs() ([]int, error) {
	n, err := C.proc_listallpids(nil, 0)
	if n <= 0 {
		return nil, fmt.Errorf("procmetrics: count the processes: %v", err)
	}
	buf := make([]C.int, int(n)+64)
	n, err = C.proc_listallpids(unsafe.Pointer(&buf[0]), C.int(len(buf))*C.int(unsafe.Sizeof(buf[0])))
	if n <= 0 {
		return nil, fmt.Errorf("procmetrics: list the processes: %v", err)
	}
	pids := make([]int, 0, n)
	for _, p := range buf[:n] {
		if p > 0 {
			pids = append(pids, int(p))
		}
	}
	return pids, nil
}

// gone answers whether errno says the process no longer exists.
func gone(err error) bool {
	return errors.Is(err, syscall.ESRCH)
}

// Identity implements Reader.
func (Kernel) Identity(pid int) (Identity, error) {
	var bsd C.struct_proc_bsdinfo
	if n, err := C.pm_bsdinfo(C.pid_t(pid), &bsd); n <= 0 {
		if gone(err) || n == 0 {
			return Identity{}, ErrGone
		}
		return Identity{}, fmt.Errorf("procmetrics: read pid %d: %v", pid, err)
	}
	name := C.GoString(&bsd.pbi_name[0])
	if name == "" {
		name = C.GoString(&bsd.pbi_comm[0])
	}
	return Identity{
		PID:             pid,
		PPID:            int(bsd.pbi_ppid),
		Name:            name,
		Responsible:     int(C.pm_responsible(C.pid_t(pid))),
		StartUnixMicros: int64(bsd.pbi_start_tvsec)*1e6 + int64(bsd.pbi_start_tvusec),
		Exited:          bsd.pbi_status == C.SZOMB,
	}, nil
}

// Usage implements Reader.
func (Kernel) Usage(pid int) (Usage, error) {
	var ru C.struct_rusage_info_v6
	if rc, err := C.pm_rusage(C.pid_t(pid), &ru); rc != 0 {
		if gone(err) {
			return Usage{}, ErrGone
		}
		return Usage{}, fmt.Errorf("procmetrics: read the usage of pid %d: %v", pid, err)
	}
	var task C.struct_proc_taskinfo
	threads := 0
	if n, _ := C.pm_taskinfo(C.pid_t(pid), &task); n > 0 {
		threads = int(task.pti_threadnum)
	}
	return Usage{
		CPUSeconds:      machToSeconds(ru.ri_user_time) + machToSeconds(ru.ri_system_time),
		ChildCPUSeconds: machToSeconds(ru.ri_child_user_time) + machToSeconds(ru.ri_child_system_time),
		ResidentBytes:   uint64(ru.ri_resident_size),
		FootprintBytes:  uint64(ru.ri_phys_footprint),
		DiskReadBytes:   uint64(ru.ri_diskio_bytesread),
		DiskWriteBytes:  uint64(ru.ri_diskio_byteswritten),
		EnergyJoules:    float64(ru.ri_energy_nj) / 1e9,
		Threads:         threads,
	}, nil
}

// fdRoom is how many descriptors OpenFDs first makes room for, so that one
// list answers nearly every process: a daemon held 997 (2026-12-23).
const fdRoom = 2048

// OpenFDs implements Reader.
//
// THE DESCRIPTORS ARE LISTED, NEVER ASKED FOR BY SIZE. Asked with no buffer,
// the kernel answers how much room to allocate, which is the process's
// descriptor table and some to spare: 70 for a process holding 22
// (2026-12-23), and never less once a burst of descriptors closed.
func (Kernel) OpenFDs(pid int) (int, error) {
	return countFDs(pid, fdRoom, func(room int) (int, error) {
		buf := make([]C.struct_proc_fdinfo, room)
		n, err := C.pm_fds(C.pid_t(pid), &buf[0], C.int(len(buf)*C.sizeof_struct_proc_fdinfo))
		return int(n) / C.sizeof_struct_proc_fdinfo, err
	})
}

// countFDs counts what LIST answers when given room for ROOM descriptors. A
// list that fills its room may have been cut, so it is taken again with twice
// the room. LIST's zero with an error is a refusal; zero without one is a
// process holding none.
func countFDs(pid, room int, list func(room int) (int, error)) (int, error) {
	for {
		n, err := list(room)
		switch {
		case n == 0 && gone(err):
			return 0, ErrGone
		case n == 0 && err != nil:
			return 0, fmt.Errorf("procmetrics: list the descriptors of pid %d: %w", pid, err)
		case n < room:
			return n, nil
		}
		room *= 2
	}
}

// AwakeAge answers how long the host has been awake since the process started
// and the wall-clock instant it was read at, ErrGone once it exited. The kernel
// stamps a process's start on the clock that stops in sleep and that nothing
// sets (mach_absolute_time), and an exec keeps the stamp, so the age does not
// depend on the wall clock.
func (Kernel) AwakeAge(pid int) (time.Duration, time.Time, error) {
	var ru C.struct_rusage_info_v6
	if rc, err := C.pm_rusage(C.pid_t(pid), &ru); rc != 0 {
		if gone(err) {
			return 0, time.Time{}, ErrGone
		}
		return 0, time.Time{}, fmt.Errorf("procmetrics: read the start of pid %d: %v", pid, err)
	}
	now, readAt := C.mach_absolute_time(), time.Now()
	return time.Duration(machToSeconds(now-ru.ri_proc_start_abstime) * float64(time.Second)), readAt, nil
}

// Args implements Reader: kern.procargs2 is argc, the exec path, then argv.
func (Kernel) Args(pid int) ([]string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EINVAL) {
			return nil, ErrGone
		}
		return nil, fmt.Errorf("procmetrics: read the argv of pid %d: %w", pid, err)
	}
	if len(raw) < 4 {
		return nil, fmt.Errorf("procmetrics: the argv of pid %d is %d bytes", pid, len(raw))
	}
	argc := int(*(*int32)(unsafe.Pointer(&raw[0])))
	rest := raw[4:]
	// Skip the exec path and the NULs that pad it.
	if i := bytes.IndexByte(rest, 0); i >= 0 {
		rest = rest[i:]
	}
	rest = bytes.TrimLeft(rest, "\x00")
	args := make([]string, 0, argc)
	for len(args) < argc && len(rest) > 0 {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			args = append(args, string(rest))
			break
		}
		args = append(args, string(rest[:i]))
		rest = rest[i+1:]
	}
	return args, nil
}

// MemoryPressure answers the kernel's memory pressure level
// (MemoryPressureNormal, 2 warning, 4 critical).
func (Kernel) MemoryPressure() (int, error) {
	level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return 0, fmt.Errorf("procmetrics: read kern.memorystatus_vm_pressure_level: %w", err)
	}
	return int(level), nil
}

// Host implements Reader.
func (Kernel) Host(path string) (Host, error) {
	cpu, err := hostCPUSeconds()
	if err != nil {
		return Host{}, err
	}
	var vm C.vm_statistics64_data_t
	var page C.vm_size_t
	if kr := C.pm_vm(&vm, &page); kr != C.KERN_SUCCESS {
		return Host{}, fmt.Errorf("procmetrics: host_statistics64(HOST_VM_INFO64) answered %d", int(kr))
	}
	p := uint64(page)
	memory := map[string]uint64{
		"free":       uint64(vm.free_count) * p,
		"active":     uint64(vm.active_count) * p,
		"inactive":   uint64(vm.inactive_count) * p,
		"wired":      uint64(vm.wire_count) * p,
		"compressed": uint64(vm.compressor_page_count) * p,
	}
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return Host{}, fmt.Errorf("procmetrics: read hw.memsize: %w", err)
	}
	pressure, err := Kernel{}.MemoryPressure()
	if err != nil {
		return Host{}, err
	}
	openFiles, err := unix.SysctlUint32("kern.num_files")
	if err != nil {
		return Host{}, fmt.Errorf("procmetrics: read kern.num_files: %w", err)
	}
	openFilesLimit, err := unix.SysctlUint32("kern.maxfiles")
	if err != nil {
		return Host{}, fmt.Errorf("procmetrics: read kern.maxfiles: %w", err)
	}
	volume, err := diskspace.Of(path)
	if err != nil {
		return Host{}, fmt.Errorf("procmetrics: read the volume: %w", err)
	}
	return Host{
		CPUSeconds:       cpu,
		MemoryBytes:      memory,
		MemoryTotalBytes: total,
		MemoryPressure:   pressure,
		OpenFiles:        uint64(openFiles),
		OpenFilesLimit:   uint64(openFilesLimit),
		DiskFreeBytes:    volume.FreeBytes,
		DiskTotalBytes:   volume.TotalBytes,
	}, nil
}
