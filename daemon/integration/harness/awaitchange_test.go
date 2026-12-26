package harness

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// awaitChangeBound bounds a wait that must see an exit this test causes at
// once; the exit is the wait's only work, so it never fails a passing run.
const awaitChangeBound = 10 * time.Second

func TestAWaitThatCannotBeFollowedFailsItsTest(t *testing.T) {
	// Arrange
	tb := NewRecordingTB(t, "TestWait")
	missing := filepath.Join(t.TempDir(), "missing")

	// Act
	completed := Within(func() {
		awaitChange(tb, context.Background(), func() bool { return false }, func() []string { return []string{missing} })
	})

	// Assert
	if completed || !strings.Contains(tb.Failures(), "harness: watch ["+missing+"]") {
		t.Fatalf("completed=%v failures=%q, want a fatal naming what could not be watched", completed, tb.Failures())
	}
}

func TestUntilExitEndsAtTheProcesssExitOrItsWaits(t *testing.T) {
	cases := []struct {
		name string
		end  func(cancelWait context.CancelFunc, release func())
		want error
	}{
		{name: "the process exits", end: func(_ context.CancelFunc, release func()) { release() }, want: errExited},
		{name: "the wait ends first", end: func(cancelWait context.CancelFunc, _ func()) { cancelWait() }, want: context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a process that lives until its stdin closes.
			cmd := exec.Command("/bin/cat")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
			wait, cancelWait := context.WithTimeout(context.Background(), awaitChangeBound)
			defer cancelWait()
			alive, release := untilExit(wait, cmd.Process.Pid)
			defer release()

			// Act
			tc.end(cancelWait, func() { _ = stdin.Close() })
			<-alive.Done()

			// Assert
			if why := explainUntilExit(wait, alive); !errors.Is(why, tc.want) {
				t.Fatalf("the wait ended with %v, want %v", why, tc.want)
			}
		})
	}
}

func mkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}
