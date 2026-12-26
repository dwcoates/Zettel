package backward

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// readerOf reads content, and records each read as its offset and length.
func readerOf(content string, reads *[][2]int64) func([]byte, int64) error {
	return func(buf []byte, off int64) error {
		*reads = append(*reads, [2]int64{off, int64(len(buf))})
		copy(buf, content[off:])
		return nil
	}
}

func TestEveryWholeLineIsVisitedOnceLastFirst(t *testing.T) {
	tests := []struct {
		name, content string
		start         int64
		want          []string
	}{
		{name: "from the file's start", content: "a\nbb\n\nccc\n", want: []string{"6:ccc\n", "5:\n", "2:bb\n", "0:a\n"}},
		{name: "a last line with no newline", content: "a\nbb", want: []string{"2:bb", "0:a\n"}},
		{name: "one line with no newline", content: "abc", want: []string{"0:abc"}},
		{name: "a window that begins inside a line", content: "aaa\nbb\n", start: 2, want: []string{"4:bb\n"}},
		{name: "a window that begins at a line drops it too", content: "a\nbb\nc\n", start: 2, want: []string{"5:c\n"}},
		{name: "a window inside one line", content: "aaaa\n", start: 1, want: nil},
		{name: "an empty file", content: "", want: nil},
	}
	for _, tc := range tests {
		for piece := int64(1); piece <= 12; piece++ {
			t.Run(fmt.Sprintf("%s, pieces from %d", tc.name, piece), func(t *testing.T) {
				// Arrange.
				var reads [][2]int64
				var got []string

				// Act.
				err := Lines(readerOf(tc.content, &reads), tc.start, int64(len(tc.content)), piece, func(at int64, line []byte) (bool, error) {
					got = append(got, fmt.Sprintf("%d:%s", at, line))
					return false, nil
				})

				// Assert.
				if err != nil || !slices.Equal(got, tc.want) {
					t.Fatalf("visited %q (err %v), want %q", got, err, tc.want)
				}
				at := int64(len(tc.content))
				for _, read := range reads {
					if read[0]+read[1] != at {
						t.Fatalf("reads = %v, want each to end where the last began", reads)
					}
					at = read[0]
				}
			})
		}
	}
}

func TestNothingIsReadPastTheLineThatEndsTheVisit(t *testing.T) {
	// Arrange.
	content := strings.Repeat("0123456\n", 100)
	var reads [][2]int64

	// Act.
	err := Lines(readerOf(content, &reads), 0, int64(len(content)), 16, func(int64, []byte) (bool, error) { return true, nil })

	// Assert.
	if err != nil || len(reads) != 1 || reads[0][1] != 16 {
		t.Fatalf("reads = %v (err %v), want the first piece alone", reads, err)
	}
}

func TestAFailureEndsTheReadAndIsAnswered(t *testing.T) {
	failure := errors.New("it failed")
	tests := []struct {
		name  string
		read  error
		visit error
	}{
		{name: "of a read", read: failure},
		{name: "of a visit", visit: failure},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			visits := 0

			// Act.
			err := Lines(func(buf []byte, _ int64) error {
				copy(buf, "a\nb\nc\n")
				return tc.read
			}, 0, 6, 6, func(int64, []byte) (bool, error) {
				visits++
				return false, tc.visit
			})

			// Assert.
			if !errors.Is(err, failure) {
				t.Fatalf("err = %v, want the failure", err)
			}
			if visits > 1 {
				t.Fatalf("%d lines visited after the failure", visits-1)
			}
		})
	}
}

func TestAFirstPieceOfNothingIsRefused(t *testing.T) {
	// Arrange.
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a scan that could never advance was accepted")
		}
	}()

	// Act.
	_ = Lines(func([]byte, int64) error { return nil }, 0, 1, 0, func(int64, []byte) (bool, error) { return false, nil })
}
