//go:build darwin

package proccpu

/*
#include <errno.h>
#include <libproc.h>
#include <mach/mach_time.h>
#include <sys/resource.h>

static int pc_rusage(pid_t pid, struct rusage_info_v2 *out) {
	return proc_pid_rusage(pid, RUSAGE_INFO_V2, (rusage_info_t *)out);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
)

// timebase converts the kernel's mach time units to nanoseconds.
var timebase = sync.OnceValue(func() float64 {
	var tb C.mach_timebase_info_data_t
	C.mach_timebase_info(&tb)
	return float64(tb.numer) / float64(tb.denom)
})

// Spent is the CPU pid and its reaped children have spent.
func Spent(pid int) (time.Duration, error) {
	var ru C.struct_rusage_info_v2
	if rc, err := C.pc_rusage(C.pid_t(pid), &ru); rc != 0 {
		if errors.Is(err, syscall.ESRCH) {
			return 0, ErrGone
		}
		return 0, fmt.Errorf("proccpu: read the usage of pid %d: %w", pid, err)
	}
	units := ru.ri_user_time + ru.ri_system_time + ru.ri_child_user_time + ru.ri_child_system_time
	return time.Duration(float64(units) * timebase()), nil
}
