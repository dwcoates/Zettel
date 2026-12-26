package dlog

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/rolltest"

	"golang.org/x/sys/unix"
)

var stdioNow = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

// stdioFixture is a logs directory holding a stdio log, a descriptor on it
// standing in for the daemon's stderr, and one test-owned descriptor standing
// in for fds 1 and 2.
type stdioFixture struct {
	logsDir string
	path    string
	std     *os.File
	target  *os.File
	// stranger is a file of the logs directory that is not the stdio log, for
	// the cases that arrange one.
	stranger *os.File
}

func newStdioFixture(t *testing.T) stdioFixture {
	t.Helper()
	return newStdioFixtureIn(t, t.TempDir())
}

// newStdioFixtureIn is the fixture over a logs directory of the caller's.
func newStdioFixtureIn(t *testing.T, logsDir string) stdioFixture {
	t.Helper()
	path := filepath.Join(logsDir, StdioLogName)
	std, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open the stand-in stderr: %v", err)
	}
	t.Cleanup(func() { _ = std.Close() })
	target, err := os.CreateTemp(t.TempDir(), "fd-*")
	if err != nil {
		t.Fatalf("create the stand-in fd: %v", err)
	}
	t.Cleanup(func() { _ = target.Close() })
	return stdioFixture{logsDir: logsDir, path: path, std: std, target: target}
}

func (f stdioFixture) adopt(t *testing.T) *stdioLog {
	t.Helper()
	l, _, err := adoptStdio(f.logsDir, f.std, []int{int(f.target.Fd())}, unix.Dup2)
	if err != nil || l == nil {
		t.Fatalf("adoptStdio = (%v, %v), want the stdio log taken over", l, err)
	}
	t.Cleanup(func() { _ = l.close() })
	return l
}

// createIn creates the file name under dir and answers it open for writing.
func createIn(t *testing.T, dir, name string) *os.File {
	t.Helper()
	file, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

// holdShared takes the shared lock a daemon, or a child that inherited its
// descriptor, holds on file for as long as it is open.
func holdShared(t *testing.T, file *os.File) {
	t.Helper()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_SH); err != nil {
		t.Fatalf("hold %s: %v", file.Name(), err)
	}
}

// moveTo renames the stdio log to its generation-th generation, as a
// predecessor's rolls do.
func (f stdioFixture) moveTo(t *testing.T, generation int) {
	t.Helper()
	if err := os.Rename(f.path, fmt.Sprintf("%s.%d", f.path, generation)); err != nil {
		t.Fatalf("roll the stdio log away: %v", err)
	}
}

// lockDirectory holds the maintenance lock on dir as another daemon would.
func lockDirectory(t *testing.T, dir string) {
	t.Helper()
	held, err := os.Open(dir)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = held.Close() })
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("lock %s: %v", dir, err)
	}
}

// writeThroughFd writes s through the stand-in fd, as the daemon's stderr would.
func (f stdioFixture) writeThroughFd(t *testing.T, s string) {
	t.Helper()
	if _, err := f.target.WriteString(s); err != nil {
		t.Fatalf("write through the stand-in fd: %v", err)
	}
}

func TestAdoptStdioTakesOverOnlyTheStdioLog(t *testing.T) {
	cases := []struct {
		name string
		std  func(t *testing.T, f stdioFixture) *os.File
		want bool
		// wantName is the name stderr's file is found under.
		wantName string
	}{
		{name: "stderr is the stdio log", std: func(_ *testing.T, f stdioFixture) *os.File { return f.std }, want: true, wantName: StdioLogName},
		{name: "a predecessor rolled it once, and the path names its fresh file", std: func(t *testing.T, f stdioFixture) *os.File {
			f.moveTo(t, 1)
			createIn(t, f.logsDir, StdioLogName)
			return f.std
		}, want: true, wantName: StdioLogName + ".1"},
		{name: "it was rolled to the last generation", std: func(t *testing.T, f stdioFixture) *os.File {
			f.moveTo(t, logging.DefaultBackups)
			createIn(t, f.logsDir, StdioLogName)
			return f.std
		}, want: true, wantName: fmt.Sprintf("%s.%d", StdioLogName, logging.DefaultBackups)},
		{name: "a failed roll left it one slot past the last", std: func(t *testing.T, f stdioFixture) *os.File {
			f.moveTo(t, logging.DefaultBackups+1)
			createIn(t, f.logsDir, StdioLogName)
			return f.std
		}, want: true, wantName: fmt.Sprintf("%s.%d", StdioLogName, logging.DefaultBackups+1)},
		{name: "it was rolled and the path names nothing yet", std: func(t *testing.T, f stdioFixture) *os.File {
			f.moveTo(t, 1)
			return f.std
		}, want: true, wantName: StdioLogName + ".1"},
		{name: "stderr is an unlinked file while the stdio log stands", std: func(t *testing.T, f stdioFixture) *os.File {
			if err := os.Remove(f.path); err != nil {
				t.Fatalf("remove: %v", err)
			}
			createIn(t, f.logsDir, StdioLogName)
			return f.std
		}, want: false},
		{name: "stderr is another file of the logs directory", std: func(t *testing.T, f stdioFixture) *os.File {
			return createIn(t, f.logsDir, "stranger.log")
		}, want: false, wantName: "stranger.log"},
		{name: "stderr is another regular file", std: func(t *testing.T, _ stdioFixture) *os.File {
			other, err := os.CreateTemp(t.TempDir(), "other-*")
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			t.Cleanup(func() { _ = other.Close() })
			return other
		}, want: false},
		{name: "stderr is a pipe", std: func(t *testing.T, _ stdioFixture) *os.File {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("pipe: %v", err)
			}
			t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
			return w
		}, want: false},
		{name: "the stdio log is absent", std: func(t *testing.T, f stdioFixture) *os.File {
			if err := os.Remove(f.path); err != nil {
				t.Fatalf("remove: %v", err)
			}
			return f.std
		}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newStdioFixture(t)
			std := tc.std(t, f)

			// Act.
			l, source, err := adoptStdio(f.logsDir, std, []int{int(f.target.Fd())}, unix.Dup2)
			if l != nil {
				t.Cleanup(func() { _ = l.close() })
			}

			// Assert.
			if err != nil || (l != nil) != tc.want || source != (stdioSource{ours: tc.want, name: tc.wantName}) {
				t.Fatalf("adoptStdio = (%v, %+v, %v), want adopted=%v from %q", l, source, err, tc.want, tc.wantName)
			}
			f.writeThroughFd(t, "after\n")
			if !tc.want {
				// The fd was not touched: it still writes the file it named.
				if got := readText(t, f.target.Name()); got != "after\n" {
					t.Errorf("the fd's own file holds %q, want the write after a refused takeover", got)
				}
				return
			}
			if got := readText(t, f.path); got != "after\n" {
				t.Errorf("the stdio log holds %q, want the write after the takeover", got)
			}
		})
	}
}

func TestAdoptedStdioWritesLandInTheStdioLog(t *testing.T) {
	// Arrange.
	f := newStdioFixture(t)
	f.adopt(t)

	// Act.
	f.writeThroughFd(t, "panic: boom\n")

	// Assert.
	if got := readText(t, f.path); got != "panic: boom\n" {
		t.Fatalf("the stdio log holds %q, want the write through the pointed fd", got)
	}
}

func TestAdoptStdioRefusesWhenTheFdCannotBePointed(t *testing.T) {
	// Arrange.
	f := newStdioFixture(t)
	refused := errors.New("dup2 refused")

	// Act.
	l, _, err := adoptStdio(f.logsDir, f.std, []int{int(f.target.Fd())}, func(int, int) error { return refused })

	// Assert: refused, and the lock released with the file.
	if l != nil || !errors.Is(err, refused) {
		t.Fatalf("adoptStdio = (%v, %v), want the dup2 failure", l, err)
	}
	if held := heldByAnother(t, f.path); held {
		t.Errorf("the stdio log is still locked after a refused adoption")
	}
}

func TestAdoptStdioRefusals(t *testing.T) {
	cases := []struct {
		name string
		// arrange answers the logs directory and stderr to adopt from.
		arrange func(t *testing.T, f stdioFixture) (string, *os.File)
	}{
		{name: "stderr cannot be read", arrange: func(t *testing.T, f stdioFixture) (string, *os.File) {
			if err := f.std.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			return f.logsDir, f.std
		}},
		{name: "a slot of the stdio log cannot be read", arrange: func(_ *testing.T, f stdioFixture) (string, *os.File) {
			return f.path, f.std
		}},
		{name: "the logs directory cannot be listed", arrange: func(_ *testing.T, f stdioFixture) (string, *os.File) {
			return filepath.Join(f.logsDir, "absent"), f.std
		}},
		{name: "the path cannot be opened as a log", arrange: func(t *testing.T, f stdioFixture) (string, *os.File) {
			f.moveTo(t, 1)
			if err := os.Mkdir(f.path, 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			return f.logsDir, f.std
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newStdioFixture(t)
			logsDir, std := tc.arrange(t, f)

			// Act.
			l, _, err := adoptStdio(logsDir, std, []int{int(f.target.Fd())}, unix.Dup2)

			// Assert.
			if l != nil || err == nil {
				t.Fatalf("adoptStdio = (%v, %v), want %s refused", l, err, tc.name)
			}
		})
	}
}

func TestStdioMaintain(t *testing.T) {
	cases := []struct {
		name string
		// arrange runs after adoption.
		arrange     func(t *testing.T, f stdioFixture)
		wantRolled  bool
		wantRemoved int
	}{
		{name: "a small fresh log is left alone", arrange: func(t *testing.T, f stdioFixture) {
			f.writeThroughFd(t, "x\n")
		}},
		{name: "a log at the cap is rolled", arrange: func(t *testing.T, f stdioFixture) {
			if err := f.target.Truncate(CapBytes); err != nil {
				t.Fatalf("truncate: %v", err)
			}
		}, wantRolled: true},
		{name: "a log past the retention is rolled and removed", arrange: func(t *testing.T, f stdioFixture) {
			f.writeThroughFd(t, "x\n")
			age(t, f.path, stdioNow.Add(-logging.DefaultRetention-time.Hour))
		}, wantRolled: true, wantRemoved: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newStdioFixture(t)
			l := f.adopt(t)
			tc.arrange(t, f)

			// Act.
			result, err := l.maintain(stdioNow)

			// Assert: the outcome, and that the fd now writes the path's file.
			if err != nil || result.rejoined || result.rolled != tc.wantRolled || len(result.removed) != tc.wantRemoved {
				t.Fatalf("maintain = (%+v, %v), want rolled=%v removed=%d", result, err, tc.wantRolled, tc.wantRemoved)
			}
			if !tc.wantRolled {
				return
			}
			f.writeThroughFd(t, "after\n")
			if got := readText(t, f.path); got != "after\n" {
				t.Errorf("the stdio log holds %q, want only the write after the roll", got)
			}
		})
	}
}

func TestStdioMaintainRejoinsALogAnotherDaemonRolled(t *testing.T) {
	cases := []struct {
		name string
		// arrange is what the other daemon left, this one still on its old file.
		arrange func(t *testing.T, f stdioFixture)
		// wantSteps are the steps of the rolls the file reports.
		wantSteps []string
	}{
		{name: "the rolled file is under the cap", arrange: func(t *testing.T, f stdioFixture) {
			f.moveTo(t, 1)
			createIn(t, f.logsDir, StdioLogName)
		}},
		{name: "the rolled file is at the cap, which does not roll the fresh one", arrange: func(t *testing.T, f stdioFixture) {
			if err := f.target.Truncate(CapBytes); err != nil {
				t.Fatalf("truncate: %v", err)
			}
			f.moveTo(t, 1)
			createIn(t, f.logsDir, StdioLogName)
		}},
		{name: "the path names nothing, which is a removed log and no roll", arrange: func(t *testing.T, f stdioFixture) { f.moveTo(t, 1) },
			wantSteps: []string{logging.StepRecreate}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newStdioFixture(t)
			l := f.adopt(t)
			tc.arrange(t, f)

			// Act.
			result, err := l.maintain(stdioNow)

			// Assert.
			if err != nil || !result.rejoined || result.rolled {
				t.Fatalf("maintain = (%+v, %v), want it rejoined and not rolled", result, err)
			}
			var steps []string
			for _, report := range l.file.TakeRollReports() {
				steps = append(steps, report.Step)
			}
			if !slices.Equal(steps, tc.wantSteps) {
				t.Errorf("the file reports the steps %v, want %v", steps, tc.wantSteps)
			}
			f.writeThroughFd(t, "after\n")
			if got := readText(t, f.path); got != "after\n" {
				t.Errorf("the stdio log holds %q, want the write after rejoining", got)
			}
		})
	}
}

func TestStdioMaintainKeepsAnExpiredFileAnotherDaemonStillWrites(t *testing.T) {
	// Arrange: a predecessor and its successor hold one quiet, expired log.
	f := newStdioFixture(t)
	predecessor := f.adopt(t)
	fd := createIn(t, t.TempDir(), "successor-fd")
	successor, _, err := adoptStdio(f.logsDir, f.std, []int{int(fd.Fd())}, unix.Dup2)
	if err != nil {
		t.Fatalf("adoptStdio: %v", err)
	}
	t.Cleanup(func() { _ = successor.close() })
	f.writeThroughFd(t, "old\n")
	age(t, f.path, stdioNow.Add(-logging.DefaultRetention-time.Hour))

	// Act: the successor rolls it, and the predecessor writes before its pass.
	result, err := successor.maintain(stdioNow)
	f.writeThroughFd(t, "late\n")

	// Assert: the late write is in a file that still has a name.
	if err != nil || !result.rolled || len(result.removed) != 0 || result.held != 1 {
		t.Fatalf("maintain = (%+v, %v), want it rolled, one generation held and nothing removed", result, err)
	}
	if got := readText(t, f.path+".1"); got != "old\nlate\n" {
		t.Errorf("the generation holds %q, want the predecessor's late write in it", got)
	}
	if pass, err := predecessor.maintain(stdioNow); err != nil || !pass.rejoined {
		t.Errorf("the predecessor's maintain = (%+v, %v), want it rejoined", pass, err)
	}
}

func TestStdioMaintainPointsTheFdsAPassBeforeItCouldNot(t *testing.T) {
	// Arrange: a pass rolled the log and then failed to point the fd.
	f := newStdioFixture(t)
	l := f.adopt(t)
	if err := f.target.Truncate(CapBytes); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	l.dup = func(int, int) error { return errors.New("dup2 refused") }
	if _, err := l.maintain(stdioNow); err == nil {
		t.Fatal("maintain succeeded with dup2 refused")
	}
	l.dup = unix.Dup2

	// Act.
	_, err := l.maintain(stdioNow)

	// Assert.
	if err != nil {
		t.Fatalf("maintain: %v", err)
	}
	f.writeThroughFd(t, "after\n")
	if got := readText(t, f.path); got != "after\n" {
		t.Errorf("the stdio log holds %q, want the write after the second pass", got)
	}
}

// expiredGeneration leaves an expired first generation of the stdio log.
func (f stdioFixture) expiredGeneration(t *testing.T) string {
	t.Helper()
	path := createIn(t, f.logsDir, StdioLogName+".1").Name()
	age(t, path, stdioNow.Add(-logging.DefaultRetention-time.Hour))
	return path
}

func TestStdioMaintainKeepsItsFileThroughARollThatFailed(t *testing.T) {
	// Arrange: a log at the cap that cannot roll, over an expired generation.
	f := newStdioFixture(t)
	l := f.adopt(t)
	if err := f.target.Truncate(CapBytes); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	old := f.expiredGeneration(t)
	unblock := rolltest.Block(t, f.path)

	// Act: a pass that cannot roll it, a write, and a pass that can.
	failed, failedErr := l.maintain(stdioNow)
	reports := l.file.TakeRollReports()
	f.writeThroughFd(t, "between\n")
	unblock()
	healed, healedErr := l.maintain(stdioNow)
	f.writeThroughFd(t, "after\n")

	// Assert: the generation was aged all the same, and nothing written was lost.
	if failedErr != nil || failed.rolled || failed.rejoined || len(failed.removed) != 1 || failed.removed[0] != old {
		t.Errorf("maintain = (%+v, %v), want %s removed and no roll claimed", failed, failedErr, old)
	}
	if len(reports) != 1 || reports[0].Step != logging.StepOpen || reports[0].Rolled {
		t.Errorf("reports = %+v, want the one failed roll", reports)
	}
	if healedErr != nil || !healed.rolled {
		t.Errorf("the next maintain = (%+v, %v), want it rolled", healed, healedErr)
	}
	if info, err := os.Stat(f.path + ".1"); err != nil || info.Size() != CapBytes+int64(len("between\n")) {
		t.Errorf("the rolled file is %v (%v), want the write between the passes at its end", info, err)
	}
	if got := readText(t, f.path); got != "after\n" {
		t.Errorf("the stdio log holds %q, want the write after the roll", got)
	}
}

func TestStdioMaintainMovesTheFdsThoughTheRollsLastStepFailed(t *testing.T) {
	// Arrange: something no roll can remove stands one slot past the last.
	f := newStdioFixture(t)
	l := f.adopt(t)
	if err := f.target.Truncate(CapBytes); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	inTheWay := fmt.Sprintf("%s.%d", f.path, logging.LastSlot(logging.DefaultBackups))
	if err := os.MkdirAll(filepath.Join(inTheWay, "full"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Act.
	result, err := l.maintain(stdioNow)
	reports := l.file.TakeRollReports()
	f.writeThroughFd(t, "after\n")

	// Assert.
	if err != nil || !result.rolled {
		t.Errorf("maintain = (%+v, %v), want it rolled", result, err)
	}
	if len(reports) != 1 || reports[0].Step != logging.StepDropOldest || !reports[0].Rolled {
		t.Errorf("reports = %+v, want the one of the last step", reports)
	}
	if got := readText(t, f.path); got != "after\n" {
		t.Errorf("the stdio log holds %q, want the write after the roll", got)
	}
}

func TestStdioMaintainThatJoinsRolledNothing(t *testing.T) {
	// Arrange: another process rolls the log once this pass has compared its file
	// with the path.
	f := newStdioFixture(t)
	l := f.adopt(t)
	if err := f.target.Truncate(CapBytes); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	l.roll = func(file *logging.RotatingFile) (logging.RollOutcome, error) {
		rolltest.RolledByAnother(t, f.path)
		return file.TryRoll()
	}

	// Act.
	result, err := l.maintain(stdioNow)
	f.writeThroughFd(t, "after\n")

	// Assert.
	if err != nil || result.rolled || !result.rejoined {
		t.Errorf("maintain = (%+v, %v), want it rejoined and not rolled", result, err)
	}
	if got := readText(t, f.path); got != "after\n" {
		t.Errorf("the stdio log holds %q, want the write after the join", got)
	}
}

func TestStdioMaintainAgesTheGenerationsThoughTheRollWasRefused(t *testing.T) {
	// Arrange.
	f := newStdioFixture(t)
	l := f.adopt(t)
	if err := f.target.Truncate(CapBytes); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	old := f.expiredGeneration(t)
	refused := errors.New("roll refused")
	l.roll = func(*logging.RotatingFile) (logging.RollOutcome, error) { return logging.RollStayed, refused }

	// Act.
	result, err := l.maintain(stdioNow)

	// Assert.
	if !errors.Is(err, refused) || result.rolled || len(result.removed) != 1 || present(t, old) {
		t.Fatalf("maintain = (%+v, %v), want the refusal and %s removed", result, err, old)
	}
}

func TestStdioMaintainMovesTheFdsThoughTheRetiredFileWouldNotClose(t *testing.T) {
	// Arrange: another daemon rolled the log, so its path names a fresh file.
	f := newStdioFixture(t)
	l := f.adopt(t)
	f.moveTo(t, 1)
	createIn(t, f.logsDir, StdioLogName)
	refused := errors.New("close refused")
	l.release = func(c io.Closer) error {
		err := c.Close()
		if _, ok := c.(*logging.RotatingFile); ok {
			return errors.Join(refused, err)
		}
		return err
	}

	// Act.
	result, err := l.maintain(stdioNow)

	// Assert.
	if !errors.Is(err, refused) || !result.rejoined {
		t.Fatalf("maintain = (%+v, %v), want it rejoined with the failed close", result, err)
	}
	f.writeThroughFd(t, "after\n")
	if got := readText(t, f.path); got != "after\n" {
		t.Errorf("the stdio log holds %q, want the write after rejoining", got)
	}
}

func TestStdioMaintainSurfacesALogsDirectoryItCannotClose(t *testing.T) {
	refused := errors.New("close refused")
	cases := []struct {
		name string
		busy bool
	}{{name: "after a pass"}, {name: "after finding another daemon at it", busy: true}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newStdioFixture(t)
			l := f.adopt(t)
			l.release = func(c io.Closer) error { return errors.Join(refused, c.Close()) }
			if tc.busy {
				lockDirectory(t, f.logsDir)
			}

			// Act.
			_, err := l.maintain(stdioNow)

			// Assert: a failure, which the ordinary busy answer would hide.
			if !errors.Is(err, refused) || errors.Is(err, errStdioBusy) {
				t.Fatalf("maintain = %v, want the failed close and not the busy answer", err)
			}
		})
	}
}

func TestStdioMaintainLeavesABusyLogAlone(t *testing.T) {
	// Arrange.
	f := newStdioFixture(t)
	l := f.adopt(t)
	if err := f.target.Truncate(CapBytes); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	lockDirectory(t, f.logsDir)

	// Act.
	result, err := l.maintain(stdioNow)

	// Assert.
	if !errors.Is(err, errStdioBusy) || result.rolled || present(t, f.path+".1") {
		t.Fatalf("maintain = (%+v, %v), want it left to the other daemon", result, err)
	}
}

func TestStdioMaintainReleasesItsLock(t *testing.T) {
	// Arrange.
	f := newStdioFixture(t)
	l := f.adopt(t)

	// Act.
	_, err := l.maintain(stdioNow)

	// Assert.
	if err != nil {
		t.Fatalf("maintain: %v", err)
	}
	lockDirectory(t, f.logsDir)
}

func TestStdioMaintainRefusals(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, f stdioFixture, l *stdioLog)
	}{
		{name: "the file is closed", arrange: func(t *testing.T, _ stdioFixture, l *stdioLog) {
			if err := l.close(); err != nil {
				t.Fatalf("close: %v", err)
			}
		}},
		{name: "the logs directory cannot be opened", arrange: func(t *testing.T, f stdioFixture, l *stdioLog) {
			l.path = filepath.Join(f.logsDir, "absent", StdioLogName)
		}},
		{name: "the logs directory cannot be locked", arrange: func(_ *testing.T, _ stdioFixture, l *stdioLog) {
			l.flock = func(int, int) error { return errors.New("flock refused") }
		}},
		{name: "the rolled log cannot be rejoined", arrange: func(t *testing.T, f stdioFixture, _ *stdioLog) {
			f.moveTo(t, 1)
			if err := os.Mkdir(f.path, 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
		}},
		{name: "the fd cannot be re-pointed after a roll", arrange: func(t *testing.T, f stdioFixture, l *stdioLog) {
			if err := f.target.Truncate(CapBytes); err != nil {
				t.Fatalf("truncate: %v", err)
			}
			l.dup = func(int, int) error { return errors.New("dup2 refused") }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newStdioFixture(t)
			l := f.adopt(t)
			tc.arrange(t, f, l)

			// Act.
			_, err := l.maintain(stdioNow)

			// Assert.
			if err == nil {
				t.Fatalf("maintain succeeded, want %s refused", tc.name)
			}
		})
	}
}

func age(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("age %s: %v", path, err)
	}
}

// heldByAnother answers whether some other descriptor holds a flock on path.
func heldByAnother(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true
	}
	if err != nil {
		t.Fatalf("flock %s: %v", path, err)
	}
	return false
}
