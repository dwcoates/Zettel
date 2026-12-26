package run

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// failingReads refuses every read.
type failingReads struct{}

func (failingReads) ReadAt([]byte, int64) (int, error) { return 0, errors.New("disk gone") }

func TestTail(t *testing.T) {
	cases := []struct {
		name    string
		missing bool
		reader  io.ReaderAt
		want    string
		logged  string
	}{
		{name: "everything written by the stop is handed on", want: "first\nsecond\n"},
		{name: "a file that cannot be watched is logged and left unread", missing: true, logged: "its output cannot be watched"},
		{name: "a read that fails is logged", reader: failingReads{}, logged: "could not be read at byte 0 while it ran"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "out")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString("first\n"); err != nil {
				t.Fatal(err)
			}
			log, errs := newExecLog()
			var got []byte
			watched, reader := path, tt.reader
			if tt.missing {
				watched = path + ".absent"
			}
			if reader == nil {
				reader = f
			}

			// Act
			tl := startTail("u", watched, reader, log, func(p []byte) { got = append(got, p...) })
			if _, err := f.WriteString("second\n"); err != nil {
				t.Fatal(err)
			}
			tl.stop()

			// Assert
			if string(got) != tt.want {
				t.Fatalf("handed on %q, want %q", got, tt.want)
			}
			if (tt.logged == "") != (errs.Len() == 0) || !strings.Contains(errs.String(), tt.logged) {
				t.Fatalf("log = %q, want %q", errs, tt.logged)
			}
		})
	}
}
