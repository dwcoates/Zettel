//go:build darwin

package procmetrics

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The kernel reader is proven against this test process itself: the kernel
// is the one dependency it has, and reading our own record needs no fixture.

func TestKernelReadsThisProcessIdentity(t *testing.T) {
	// Act
	id, err := Kernel{}.Identity(os.Getpid())

	// Assert
	if err != nil {
		t.Fatalf("Identity(self): %v", err)
	}
	if id.PID != os.Getpid() || id.PPID != os.Getppid() || id.Name == "" || id.StartUnixMicros == 0 || id.Responsible == 0 {
		t.Fatalf("Identity(self) = %+v, want our pid, parent, a name, a start and a responsible process", id)
	}
}

func TestKernelReadsThisProcessUsage(t *testing.T) {
	// Act
	u, err := Kernel{}.Usage(os.Getpid())

	// Assert
	if err != nil {
		t.Fatalf("Usage(self): %v", err)
	}
	if u.CPUSeconds <= 0 || u.CPUSeconds > 3600 || u.ResidentBytes == 0 || u.FootprintBytes == 0 || u.Threads == 0 {
		t.Fatalf("Usage(self) = %+v, want plausible CPU, memory and threads", u)
	}
}

func TestKernelCountsTheDescriptorsThisProcessHolds(t *testing.T) {
	// Arrange
	before, err := Kernel{}.OpenFDs(os.Getpid())
	if err != nil {
		t.Fatalf("OpenFDs(self) before: %v", err)
	}
	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatalf("open a pipe: %v", err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])

	// Act
	after, err := Kernel{}.OpenFDs(os.Getpid())

	// Assert
	if err != nil {
		t.Fatalf("OpenFDs(self) after: %v", err)
	}
	if after != before+2 {
		t.Fatalf("OpenFDs = %d with a pipe opened, want %d and its two ends", after, before)
	}
}

func TestCountFDs(t *testing.T) {
	refused := errors.New("refused")
	for name, tc := range map[string]struct {
		// held is how many descriptors the process holds; err fails the list.
		held      int
		err       error
		want      int
		wantErr   error
		wantRooms []int
	}{
		"fewer than the room":              {held: 3, want: 3, wantRooms: []int{4}},
		"none":                             {held: 0, want: 0, wantRooms: []int{4}},
		"exactly the room is listed again": {held: 4, want: 4, wantRooms: []int{4, 8}},
		"more than the room":               {held: 9, want: 9, wantRooms: []int{4, 8, 16}},
		"a process that exited":            {err: syscall.ESRCH, wantErr: ErrGone, wantRooms: []int{4}},
		"a refused list":                   {err: refused, wantErr: refused, wantRooms: []int{4}},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			var rooms []int
			list := func(room int) (int, error) {
				rooms = append(rooms, room)
				return min(tc.held, room), tc.err
			}

			// Act
			got, err := countFDs(42, 4, list)

			// Assert
			if got != tc.want || !errors.Is(err, tc.wantErr) || !slices.Equal(rooms, tc.wantRooms) {
				t.Fatalf("countFDs = (%d, %v) over rooms %v, want (%d, %v) over %v", got, err, rooms, tc.want, tc.wantErr, tc.wantRooms)
			}
			if errors.Is(tc.wantErr, refused) && !strings.Contains(err.Error(), "pid 42") {
				t.Fatalf("countFDs = %v, want the error to name the pid", err)
			}
		})
	}
}

func TestKernelReadsHowLongTheHostWasAwakeSinceThisProcessStarted(t *testing.T) {
	// Arrange
	id, err := Kernel{}.Identity(os.Getpid())
	if err != nil {
		t.Fatalf("Identity(self): %v", err)
	}
	start := time.UnixMicro(id.StartUnixMicros)
	before := time.Now()

	// Act
	awake, readAt, err := Kernel{}.AwakeAge(os.Getpid())

	// Assert: this process is no younger than it was before the read, and no
	// older than after it, but for the moment between the kernel's two stamps of
	// its start.
	after := time.Now()
	const stamps = 5 * time.Millisecond
	if err != nil || awake < before.Sub(start)-stamps || awake > after.Sub(start)+stamps {
		t.Fatalf("AwakeAge(self) = (%v, %v), want between %v and %v", awake, err, before.Sub(start), after.Sub(start))
	}
	if readAt.Before(before) || readAt.After(after) {
		t.Fatalf("read at %v, want an instant of the call", readAt)
	}
}

func TestKernelListsThisProcess(t *testing.T) {
	// Act
	pids, err := Kernel{}.PIDs()

	// Assert
	if err != nil || !slices.Contains(pids, os.Getpid()) {
		t.Fatalf("PIDs = (%d pids, %v), want this process among them", len(pids), err)
	}
}

func TestKernelReadsThisProcessArgv(t *testing.T) {
	// Act
	args, err := Kernel{}.Args(os.Getpid())

	// Assert
	if err != nil || !slices.Equal(args, os.Args) {
		t.Fatalf("Args(self) = (%q, %v), want %q", args, err, os.Args)
	}
}

func TestKernelReadsTheCPUOfTheChildrenThisProcessReaped(t *testing.T) {
	// Arrange: a child this process runs to its end and reaps.
	before, err := Kernel{}.Usage(os.Getpid())
	if err != nil {
		t.Fatalf("Usage(self) before: %v", err)
	}
	if err := exec.Command("/usr/bin/true").Run(); err != nil {
		t.Fatalf("run /usr/bin/true: %v", err)
	}

	// Act
	after, err := Kernel{}.Usage(os.Getpid())

	// Assert
	if err != nil {
		t.Fatalf("Usage(self) after: %v", err)
	}
	if after.ChildCPUSeconds <= before.ChildCPUSeconds {
		t.Fatalf("ChildCPUSeconds = %v after reaping a child, want more than %v", after.ChildCPUSeconds, before.ChildCPUSeconds)
	}
}

func TestKernelReadsAnExitedChildUntilItIsReaped(t *testing.T) {
	// Arrange: a child that ends when its input does, watched for its exit.
	cmd := exec.Command("/bin/cat")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start /bin/cat: %v", err)
	}
	pid := cmd.Process.Pid
	running, err := Kernel{}.Identity(pid)
	if err != nil {
		t.Fatalf("Identity of the running child: %v", err)
	}
	exits, err := unix.Kqueue()
	if err != nil {
		t.Fatalf("kqueue: %v", err)
	}
	defer unix.Close(exits)
	watch := []unix.Kevent_t{{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD, Fflags: unix.NOTE_EXIT}}
	if _, err := unix.Kevent(exits, watch, nil, nil); err != nil {
		t.Fatalf("watch the child: %v", err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatalf("close the child's input: %v", err)
	}
	// cat ends within milliseconds of its input's end; the bound is only for
	// a child that never does.
	bound := unix.NsecToTimespec(int64(5 * time.Second))
	if n, err := unix.Kevent(exits, nil, make([]unix.Kevent_t, 1), &bound); err != nil || n != 1 {
		t.Fatalf("await the child's exit: %d events, %v", n, err)
	}

	// Act
	exited, idErr := Kernel{}.Identity(pid)
	usage, usageErr := Kernel{}.Usage(pid)
	waitErr := cmd.Wait()
	_, reapedErr := Kernel{}.Identity(pid)

	// Assert
	if running.Exited || idErr != nil || !exited.Exited || exited.PPID != os.Getpid() || exited.StartUnixMicros != running.StartUnixMicros {
		t.Fatalf("Identity = %+v running, (%+v, %v) exited; want the same process, exited, under this one", running, exited, idErr)
	}
	if usageErr != nil || usage.CPUSeconds <= 0 {
		t.Fatalf("Usage of the exited child = (%+v, %v), want its CPU", usage, usageErr)
	}
	if waitErr != nil || !errors.Is(reapedErr, ErrGone) {
		t.Fatalf("Wait = %v, Identity once reaped = %v, want ErrGone", waitErr, reapedErr)
	}
}

func TestKernelAnswersGoneForAProcessThatDoesNotExist(t *testing.T) {
	// Arrange: pids are below 100000 on macOS (kern.maxproc bounds them).
	const absent = 99999

	// Act
	_, identityErr := Kernel{}.Identity(absent)
	_, usageErr := Kernel{}.Usage(absent)
	_, fdsErr := Kernel{}.OpenFDs(absent)
	_, argsErr := Kernel{}.Args(absent)
	_, _, ageErr := Kernel{}.AwakeAge(absent)

	// Assert
	if !errors.Is(identityErr, ErrGone) || !errors.Is(usageErr, ErrGone) || !errors.Is(fdsErr, ErrGone) || !errors.Is(argsErr, ErrGone) || !errors.Is(ageErr, ErrGone) {
		t.Fatalf("Identity = %v, Usage = %v, OpenFDs = %v, Args = %v, AwakeAge = %v, want ErrGone from all five", identityErr, usageErr, fdsErr, argsErr, ageErr)
	}
}

func TestKernelReadsTheHost(t *testing.T) {
	// Act
	h, err := Kernel{}.Host(t.TempDir())

	// Assert
	if err != nil {
		t.Fatalf("Host: %v", err)
	}
	if h.CPUSeconds["idle"] <= 0 || h.MemoryTotalBytes == 0 || h.MemoryBytes["wired"] == 0 {
		t.Fatalf("Host = %+v, want idle CPU, total and wired memory", h)
	}
	if h.DiskTotalBytes == 0 || h.DiskFreeBytes > h.DiskTotalBytes {
		t.Fatalf("Host disk = free %d of %d", h.DiskFreeBytes, h.DiskTotalBytes)
	}
	if h.OpenFiles == 0 || h.OpenFiles > h.OpenFilesLimit {
		t.Fatalf("Host open files = %d of %d", h.OpenFiles, h.OpenFilesLimit)
	}
	if h.MemoryPressure != 1 && h.MemoryPressure != 2 && h.MemoryPressure != 4 {
		t.Fatalf("pressure = %d, want 1, 2 or 4", h.MemoryPressure)
	}
}

func TestKernelAnswersTheMemoryPressureLevel(t *testing.T) {
	level, err := Kernel{}.MemoryPressure()
	if err != nil || level != MemoryPressureNormal && level != 2 && level != 4 {
		t.Fatalf("MemoryPressure = %d, %v; want 1, 2 or 4", level, err)
	}
}

func TestKernelHostAnswersEveryCPUMode(t *testing.T) {
	// Act
	host, err := Kernel{}.Host(t.TempDir())

	// Assert
	if err != nil {
		t.Fatalf("Host: %v", err)
	}
	for _, mode := range []string{"user", "system", "idle", "nice"} {
		if _, ok := host.CPUSeconds[mode]; !ok {
			t.Fatalf("CPUSeconds = %v; want the %s mode", host.CPUSeconds, mode)
		}
	}
}

// The count is of what is open, not of the descriptor table's capacity.
func TestKernelCountsTheDescriptorsActuallyOpen(t *testing.T) {
	// Arrange
	open := func() int {
		t.Helper()
		n, err := Kernel{}.OpenFDs(os.Getpid())
		if err != nil {
			t.Fatalf("OpenFDs(self): %v", err)
		}
		return n
	}
	before := open()
	const opened = 100
	for range opened {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
	}

	// Act
	got := open() - before

	// Assert: a few descriptors of the runtime's own may come and go.
	if got < opened-5 || got > opened+5 {
		t.Fatalf("opening %d files raised the count by %d", opened, got)
	}
}
