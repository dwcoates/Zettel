package readmeter_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"zettel/shim-claude-sidecar/internal/readmeter"
	"zettel/shim-claude-sidecar/internal/readmeter/readmetertest"
)

func TestBytesAreCountedByTheFileTheyCameFrom(t *testing.T) {
	broken := errors.New("broken")
	tests := []struct {
		name, path, file string
		read             func(path string)
		want             int
	}{
		{name: "a transcript's added bytes", path: "/p/s.jsonl", file: "transcript", want: 7, read: func(path string) { readmeter.Add(path, 7) }},
		{name: "a spool's added bytes", path: "/t/b1.output", file: "spool", want: 7, read: func(path string) { readmeter.Add(path, 7) }},
		{name: "a transcript read to its end", path: "/p/s.jsonl", file: "transcript", want: 5, read: func(path string) {
			_, _ = io.ReadAll(readmeter.Reader(path, strings.NewReader("hello")))
		}},
		{name: "what was read before a failure", path: "/t/b1.output", file: "spool", want: 5, read: func(path string) {
			_, _ = io.ReadAll(readmeter.Reader(path, io.MultiReader(strings.NewReader("hello"), iotest.ErrReader(broken))))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := readmetertest.Counted(t, tt.file, func() { tt.read(tt.path) })

			// Assert.
			if got != tt.want {
				t.Fatalf("%d byte(s) counted as %s, want %d", got, tt.file, tt.want)
			}
		})
	}
}

func TestAMeteredReaderAnswersWhatItsReaderDoes(t *testing.T) {
	// Arrange.
	broken := errors.New("broken")
	r := readmeter.Reader("/p/s.jsonl", io.MultiReader(strings.NewReader("hello"), iotest.ErrReader(broken)))

	// Act.
	got, err := io.ReadAll(r)

	// Assert.
	if string(got) != "hello" || !errors.Is(err, broken) {
		t.Fatalf("read %q, %v, want hello and the reader's own error", got, err)
	}
}
