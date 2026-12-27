// Package scripttest lets a test act on a real shell command at a moment of the
// command's own: a script says it runs, and a script waits until it is let go.
// A test of a command killed at its bound moves its clock once the command
// says it runs, so the kill always meets a live process and nobody waits.
package scripttest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// pipe makes a named pipe, held open for both ends so that neither a script's
// open of it nor the test's waits for the other, and answers it with its path
// quoted for sh.
func pipe(t testing.TB) (*os.File, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("make the pipe a script is heard on: %v", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open the pipe a script is heard on: %v", err)
	}
	return f, "'" + path + "'"
}

// What is written into a Reports pipe: the script's word that it got there, or
// the test's that it ended first.
const (
	saidReached = 'r'
	testEnded   = 'x'
)

// Reports answers a shell command that says the script it stands in has
// reached it, and runs reached, on a goroutine of its own, once it has. The
// test's end waits for that goroutine.
func Reports(t testing.TB, reached func()) string {
	t.Helper()
	f, quoted := pipe(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		heard := make([]byte, 1)
		n, err := f.Read(heard)
		switch {
		case err != nil || n != 1 || (heard[0] != saidReached && heard[0] != testEnded):
			t.Errorf("hear whether the script got there: read %q, %v", heard[:n], err)
		case heard[0] == saidReached:
			reached()
		}
	}()
	t.Cleanup(func() {
		// A script that never got there leaves the read waiting.
		if _, err := f.Write([]byte{testEnded}); err != nil {
			t.Errorf("end the wait for the script: %v", err)
		}
		<-done
		f.Close()
	})
	return "printf " + string(saidReached) + " > " + quoted
}

// Hangs answers a shell command that says it runs and then never ends: a
// test's bound, which hanging passes, is what kills it.
func Hangs(t testing.TB, hanging func()) string {
	t.Helper()
	return Reports(t, hanging) + "; exec /bin/sleep 300"
}

// Held answers a shell command that waits until release is called. The test's
// end releases a script still waiting.
func Held(t testing.TB) (wait string, release func()) {
	t.Helper()
	f, quoted := pipe(t)
	release = func() {
		if _, err := f.Write([]byte("\n")); err != nil {
			t.Errorf("release the script: %v", err)
		}
	}
	t.Cleanup(func() {
		release()
		f.Close()
	})
	return "read _ < " + quoted, release
}
