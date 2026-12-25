package childproc

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRunLines(t *testing.T) {
	long := strings.Repeat("x", 200_000)
	tests := []struct {
		name       string
		script     string
		wantLines  []string
		wantStderr string
		wantRunErr bool
	}{
		{name: "each line is delivered without its newline", script: `printf 'a\n\nb\n'`, wantLines: []string{"a", "", "b"}},
		{name: "a last line with no newline is delivered", script: `printf 'a\nhalf'`, wantLines: []string{"a", "half"}},
		{name: "a child that says nothing delivers nothing", script: `exit 0`},
		{name: "a child that fails answers its output, its errors and its exit", script: `echo out; printf boom >&2; exit 3`, wantLines: []string{"out"}, wantStderr: "boom", wantRunErr: true},
		{name: "a line larger than the pipe is delivered whole", script: `head -c 200000 /dev/zero | tr '\0' x`, wantLines: []string{long}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			cmd := Command(Stable, "/bin/sh", "-c", tt.script)
			var lines []string
			started := 0

			// Act
			stderr, runErr, err := RunLines(cmd, func() { started++ }, func(l string) { lines = append(lines, l) })

			// Assert
			if err != nil || stderr != tt.wantStderr || (runErr != nil) != tt.wantRunErr || started != 1 {
				t.Fatalf("RunLines = %q, %v, %v (started %d); want %q, run error %v, started once", stderr, runErr, err, started, tt.wantStderr, tt.wantRunErr)
			}
			if !slices.Equal(lines, tt.wantLines) {
				t.Fatalf("%d lines, want %d: %.80q", len(lines), len(tt.wantLines), lines)
			}
		})
	}
}

// TestRunLinesDeliversALineBeforeTheChildExits pins what RunLines is for: the
// child exits only once its line has been delivered.
func TestRunLinesDeliversALineBeforeTheChildExits(t *testing.T) {
	// Arrange: the child waits, after its line, for its stdin to end.
	hold, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command(Stable, "/bin/sh", "-c", `echo answer; cat; echo after`)
	cmd.Stdin = hold
	var lines []string

	// Act
	_, runErr, err := RunLines(cmd, func() { _ = hold.Close() }, func(l string) {
		lines = append(lines, l)
		if l == "answer" {
			_ = release.Close()
		}
	})

	// Assert
	if err != nil || runErr != nil || !slices.Equal(lines, []string{"answer", "after"}) {
		t.Fatalf("RunLines = %v, %v with %q; want both lines and a clean exit", runErr, err, lines)
	}
}

// TestRunLinesEndsAtTheChildsExitWhateverHoldsItsOutput pins that a process
// the child left behind, holding its output open, does not hold the run: the
// run returns while that process still waits on the test.
func TestRunLinesEndsAtTheChildsExitWhateverHoldsItsOutput(t *testing.T) {
	// Arrange: a descendant inherits the output and ends only once the test
	// closes its stdin, after the run returned.
	hold, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command(Stable, "/bin/sh", "-c", `exec 3<&0; cat <&3 & echo answer; printf tail`)
	cmd.Stdin = hold
	var lines []string

	// Act
	_, runErr, err := RunLines(cmd, func() { _ = hold.Close() }, func(l string) { lines = append(lines, l) })
	_ = release.Close()

	// Assert
	if err != nil || runErr != nil || !slices.Equal(lines, []string{"answer", "tail"}) {
		t.Fatalf("RunLines = %v, %v with %q; want everything the child wrote and its clean exit", runErr, err, lines)
	}
}

func TestRunLinesOfAChildThatNeverStartsAnswersItsStartError(t *testing.T) {
	// Arrange
	cmd := Command(Stable, filepath.Join(t.TempDir(), "absent"))
	started, lines := 0, 0

	// Act
	stderr, runErr, err := RunLines(cmd, func() { started++ }, func(string) { lines++ })

	// Assert
	if err != nil || runErr == nil || cmd.Process != nil || stderr != "" || started != 0 || lines != 0 {
		t.Fatalf("RunLines = %q, %v, %v (started %d, lines %d); want the start error alone", stderr, runErr, err, started, lines)
	}
}

func TestRunLinesAcceptsNoStartedCallback(t *testing.T) {
	// Arrange
	cmd := Command(Stable, "/bin/sh", "-c", "echo ok")
	var got string

	// Act
	_, runErr, err := RunLines(cmd, nil, func(l string) { got = l })

	// Assert
	if err != nil || runErr != nil || got != "ok" {
		t.Fatalf("RunLines = %v, %v with %q; want %q", runErr, err, got, "ok")
	}
}

func TestRunLinesRefusesAnErrorStreamThatCannotBeCaptured(t *testing.T) {
	// Arrange: no temporary directory exists to hold the error stream's file.
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
	cmd := Command(Stable, "/bin/sh", "-c", "echo ok")

	// Act
	_, runErr, err := RunLines(cmd, nil, func(string) {})

	// Assert
	if err == nil || runErr != nil || cmd.Process != nil {
		t.Fatalf("RunLines = %v, %v (process %v); want the capture refused and nothing started", runErr, err, cmd.Process)
	}
}

// TestRunLinesKillsAChildItCannotRead pins that a run whose reading broke
// ends, though the child would write for ever.
func TestRunLinesKillsAChildItCannotRead(t *testing.T) {
	// Arrange
	broken := errors.New("the read broke")
	cmd := Command(Stable, "/bin/sh", "-c", "while :; do echo more; done")

	// Act
	_, runErr, err := runLines(cmd, nil, func(io.Reader) error { return broken })

	// Assert
	if !errors.Is(err, broken) || runErr == nil {
		t.Fatalf("runLines = %v, %v; want the child killed and the failure to read it", runErr, err)
	}
}

func TestEachLineSurfacesAReadThatFails(t *testing.T) {
	// Arrange
	broken := errors.New("the read broke")
	var lines []string

	// Act
	err := eachLine(io.MultiReader(strings.NewReader("a\nb"), failingReader{broken}), func(l string) { lines = append(lines, l) })

	// Assert
	if !errors.Is(err, broken) || !slices.Equal(lines, []string{"a", "b"}) {
		t.Fatalf("eachLine = %v with %q; want the failure after what was read", err, lines)
	}
}

// failingReader fails every read with its error.
type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }
