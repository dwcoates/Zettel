package hostfiles

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/testrun/internal/proctable"
)

type recordedLog struct{ lines []string }

func (l *recordedLog) Errorf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

var full = &fs.PathError{Op: "open", Path: "/dev/null", Err: syscall.ENFILE}

// watch answers a watch whose probes meet errs in turn, then succeed.
func watch(log *recordedLog, errs ...error) *Watch {
	return &Watch{
		Open: func() error {
			if len(errs) == 0 {
				return nil
			}
			err := errs[0]
			errs = errs[1:]
			return err
		},
		Holders: func() ([]proctable.Holder, error) {
			return []proctable.Holder{{Pid: 7, Comm: "node", Files: 24000}, {Pid: 8, Comm: "node", Files: 21000}, {Pid: 9, Comm: "zettel", Files: 900}, {Pid: 10, Comm: "bash", Files: 3}}, nil
		},
		Now: func() time.Time { return time.Date(2026, 12, 23, 21, 35, 31, 0, time.UTC) },
		Log: log,
	}
}

func TestVerdict(t *testing.T) {
	for _, tt := range []struct {
		name      string
		probes    []error
		code      int
		want      int
		wantLines int
	}{
		{"a failed run on a healthy host stays failed", nil, 1, 1, 0},
		{"a failed run that saw the table full is the host's fault", []error{full}, 1, ExitHostFault, 2},
		{"a shortage already over is remembered", []error{full, nil}, 1, ExitHostFault, 2},
		{"a run that passed through a shortage stands", []error{full}, 0, 0, 1},
		{"one process's own limit is not the host's", []error{syscall.EMFILE}, 1, 1, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := &recordedLog{}
			w := watch(log, tt.probes...)
			w.Probe()

			// Act
			got := w.Verdict(tt.code)

			// Assert
			if got != tt.want || len(log.lines) != tt.wantLines {
				t.Fatalf("Verdict(%d) = %d with records %q, want %d with %d", tt.code, got, log.lines, tt.want, tt.wantLines)
			}
		})
	}
}

func TestTheFaultNamesTheProcessesHoldingTheMost(t *testing.T) {
	// Arrange
	w := watch(&recordedLog{}, full)

	// Act
	cause, ok := w.Fault()

	// Assert
	const want = "HOST FAULT: the host's file table was full at 21:35:31 (too many open files in system), so this run's failures are the host's, not the tree's; most files open: node (pid 7) 24000, node (pid 8) 21000, zettel (pid 9) 900"
	if !ok || cause != want {
		t.Fatalf("Fault() = %q, %v; want %q", cause, ok, want)
	}
}

func TestAFaultWhoseHoldersCannotBeReadSaysWhy(t *testing.T) {
	// Arrange
	w := watch(&recordedLog{}, full)
	w.Holders = func() ([]proctable.Holder, error) { return nil, errors.New("proc_info: gone") }

	// Act
	cause, _ := w.Fault()

	// Assert
	if !strings.HasSuffix(cause, "the processes holding it could not be read: proc_info: gone") {
		t.Fatalf("Fault() = %q", cause)
	}
}

func TestStartProbesAtEveryTickUntilStopped(t *testing.T) {
	// Arrange
	log := &recordedLog{}
	w := watch(log, full)
	ticks := make(chan time.Time)
	stop := w.Start(ticks)

	// Act: the second send is taken only once the first probe has returned.
	ticks <- time.Time{}
	ticks <- time.Time{}
	stop()

	// Assert
	if len(log.lines) != 1 {
		t.Fatalf("records = %q, want the one shortage", log.lines)
	}
}

func TestTheHostsOwnProbeOpensAFile(t *testing.T) {
	// Act
	err := openNull()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
}
