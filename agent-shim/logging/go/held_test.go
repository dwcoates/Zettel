package logging

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

var errFull = errors.New("no space left on device")

// holding has W's writer hold LINE back until W lets go of its file.
func holding(w HeldSink, line string) {
	w.BeforeRelease(func(file io.Writer) error {
		_, err := io.WriteString(file, line)
		return err
	})
}

func TestWhatIsHeldIsWrittenBeforeARollsRename(t *testing.T) {
	tests := []struct {
		name string
		roll func(t *testing.T, w *RotatingFile)
	}{
		{"a write past the cap", func(t *testing.T, w *RotatingFile) { mustWrite(t, w, "abcdefgh\n") }},
		{"a held write past the cap", func(t *testing.T, w *RotatingFile) {
			if _, err := w.WriteHeld(func() []byte { return []byte("abcdefgh\n") }); err != nil {
				t.Fatal(err)
			}
		}},
		{"an explicit roll", func(t *testing.T, w *RotatingFile) {
			if err := w.Roll(); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, w, "abcdefgh\n")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "svc.log")
			w := openForTest(t, path, 10, 5)
			holding(w, "held\n")
			mustWrite(t, w, "12345678\n")

			// Act
			tt.roll(t, w)

			// Assert
			if got := readFile(t, path+".1"); got != "12345678\nheld\n" {
				t.Errorf("generation .1 holds %q, want what was held after its record", got)
			}
			if got := readFile(t, path); got != "abcdefgh\n" {
				t.Errorf("the current log holds %q, want only the later record", got)
			}
		})
	}
}

func TestAFileThatRefusesWhatIsHeldIsNotRolled(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 10, 5)
	refusing := true
	w.BeforeRelease(func(io.Writer) error {
		if refusing {
			return errFull
		}
		return nil
	})
	mustWrite(t, w, "12345678\n")

	// Act
	_, err := w.Write([]byte("abcdefgh\n"))

	// Assert
	if !errors.Is(err, errFull) || !strings.Contains(err.Error(), path) {
		t.Errorf("err = %v, want the refusal, naming the file", err)
	}
	if got := readFile(t, path); got != "12345678\n" {
		t.Errorf("the current log holds %q, want it as it was", got)
	}
	refusing = false
	mustWrite(t, w, "later\n")
	if got := readFile(t, path); got != "later\n" {
		t.Errorf("the log holds %q once it takes what is held, want it rolled", got)
	}
}

func TestCloseWritesWhatIsHeld(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 1<<20, 5)
	holding(w, "held\n")
	mustWrite(t, w, "said\n")

	// Act
	first, second := w.Close(), w.Close()

	// Assert
	if first != nil || second != nil {
		t.Fatalf("Close = %v then %v", first, second)
	}
	if got := readFile(t, path); got != "said\nheld\n" {
		t.Errorf("the log holds %q, want what was held once, last", got)
	}
}

func TestCloseClosesAFileThatRefusesWhatIsHeld(t *testing.T) {
	// Arrange
	w := openForTest(t, filepath.Join(t.TempDir(), "svc.log"), 1<<20, 5)
	w.BeforeRelease(func(io.Writer) error { return errFull })

	// Act
	err := w.Close()

	// Assert
	if !errors.Is(err, errFull) {
		t.Errorf("Close = %v, want the refusal", err)
	}
	if w.File() != nil {
		t.Error("the descriptor is still open")
	}
}

func TestTwoWritersMayNotHoldBackFromOneFile(t *testing.T) {
	// Arrange
	w := openForTest(t, filepath.Join(t.TempDir(), "svc.log"), 1<<20, 5)
	holding(w, "first\n")
	defer func() {
		// Assert
		if recover() == nil {
			t.Error("a second writer replaced the first's records")
		}
	}()

	// Act
	holding(w, "second\n")
}

func TestAHeldRecordOfAClosedFileIsTakenAndRefused(t *testing.T) {
	// Arrange
	w := openForTest(t, filepath.Join(t.TempDir(), "svc.log"), 1<<20, 5)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	taken := false

	// Act
	err := WriteHeld(w, func() []byte { taken = true; return []byte("late\n") })

	// Assert
	if err == nil || !taken {
		t.Errorf("err = %v, taken = %v; want the record taken and its refusal told", err, taken)
	}
}

// takesPart takes PART bytes of each write, and says nothing of the rest.
type takesPart struct{ part int }

func (w takesPart) Write(p []byte) (int, error) { return min(w.part, len(p)), nil }

type refuses struct{}

func (refuses) Write([]byte) (int, error) { return 0, errFull }

func TestWriteHeldToAPlainWriter(t *testing.T) {
	tests := []struct {
		name   string
		sink   io.Writer
		record string
		want   error
	}{
		{"it takes the record", &bytes.Buffer{}, "held\n", nil},
		{"nothing is held", refuses{}, "", nil},
		{"it refuses the record", refuses{}, "held\n", errFull},
		{"it takes only part", takesPart{2}, "held\n", io.ErrShortWrite},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			BeforeRelease(tt.sink, func(io.Writer) error { t.Error("a plain writer is never let go of"); return nil })

			// Act
			err := WriteHeld(tt.sink, func() []byte {
				if tt.record == "" {
					return nil
				}
				return []byte(tt.record)
			})

			// Assert
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if b, ok := tt.sink.(*bytes.Buffer); ok && b.String() != tt.record {
				t.Errorf("sink = %q, want %q", b, tt.record)
			}
		})
	}
}

func TestWriteHeldWritesNothingWhenNothingIsHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 1<<20, 5)

	if err := WriteHeld(w, func() []byte { return nil }); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, path); got != "" {
		t.Errorf("the log holds %q, want nothing", got)
	}
}

type closer func() error

func (c closer) Close() error { return c() }

func TestCloseReportingSaysAFailedCloseOnTheTerminal(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"a close that fails", errFull, "shim-store: closing the log failed: no space left on device\n"},
		{"a close that does not", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var terminal bytes.Buffer

			// Act
			CloseReporting(&terminal, "shim-store", closer(func() error { return tt.err }))

			// Assert
			if terminal.String() != tt.want {
				t.Errorf("terminal = %q, want %q", terminal.String(), tt.want)
			}
		})
	}
}
