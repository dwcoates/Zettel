//go:build darwin || linux

package proctable

import (
	"os"
	"slices"
	"testing"
)

func TestOpenFilesCountsWhatAProcessActuallyHoldsOpen(t *testing.T) {
	// Arrange
	mine := func() int {
		t.Helper()
		holders, err := OpenFiles()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(holders, func(h Holder) bool { return h.Pid == os.Getpid() })
		if i < 0 {
			t.Fatal("this process is not among the holders")
		}
		return holders[i].Files
	}
	before := mine()
	const opened = 100
	for range opened {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
	}

	// Act
	got := mine() - before

	// Assert: a few descriptors of the runtime's own may come and go.
	if got < opened-5 || got > opened+5 {
		t.Fatalf("opening %d files raised the count by %d", opened, got)
	}
}

func TestOpenFilesListsTheMostFirst(t *testing.T) {
	// Arrange
	in := []Holder{{Pid: 3, Files: 1}, {Pid: 2, Files: 9}, {Pid: 1, Files: 1}}

	// Act
	got := mostFirst(in)

	// Assert
	want := []Holder{{Pid: 2, Files: 9}, {Pid: 1, Files: 1}, {Pid: 3, Files: 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("mostFirst = %+v, want %+v", got, want)
	}
}
