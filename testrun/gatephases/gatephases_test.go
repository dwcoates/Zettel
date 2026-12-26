package gatephases

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAccepts(t *testing.T) {
	tests := []struct {
		name string
		body string
		none bool
		want bool
	}{
		{name: "a file listing the flag", body: "--first\n", want: true},
		{name: "a file listing it among others and comments", body: "# what it takes\n\n--other\n  --first  \n", want: true},
		{name: "a file listing others alone", body: "--other\n"},
		{name: "a commented flag", body: "# --first\n"},
		{name: "an empty file"},
		{name: "no file", none: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			script := filepath.Join(t.TempDir(), "test-all.sh")
			if !tt.none {
				if err := os.WriteFile(script+AcceptsSuffix, []byte(tt.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got, err := Accepts(script, Flag)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("Accepts() = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestAcceptsAnswersAFileItCannotRead(t *testing.T) {
	// Arrange: a directory stands where the file should.
	script := filepath.Join(t.TempDir(), "test-all.sh")
	if err := os.Mkdir(script+AcceptsSuffix, 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := Accepts(script, Flag)

	// Assert
	if err == nil || got || !strings.Contains(err.Error(), script+AcceptsSuffix) {
		t.Fatalf("Accepts() = %v, %v; want an error naming the file", got, err)
	}
}

func TestFlagsKeepsTheFilesOrder(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "accepts")
	if err := os.WriteFile(path, []byte("--b\n--a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := Flags(path)

	// Assert
	if err != nil || !slices.Equal(got, []string{"--b", "--a"}) {
		t.Fatalf("Flags() = %v, %v; want the file's own order", got, err)
	}
}

func TestPassedReadsTheLineTheRunnerWrites(t *testing.T) {
	tests := []struct {
		name string
		line string
		want bool
	}{
		{name: "the line as the runner's log prefixes it", line: "[zettel-tests] " + PassedLine([]string{"repo-scans", "shellcheck"}, 12), want: true},
		{name: "the line as the runner's log stamps it", line: "[zettel-tests] 2026-12-26T03:55:39.007-04:00 " + PassedLine([]string{"repo-scans", "shellcheck"}, 12), want: true},
		{name: "a suite's verdict", line: "[zettel-tests] repo-scans: passed in 3.000s"},
		{name: "a unit's output quoting the line", line: "    got: " + PassedLine([]string{"repo-scans"}, 1)},
		{name: "an empty line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Passed(tt.line)

			// Assert
			if got != tt.want {
				t.Fatalf("Passed(%q) = %v, want %v", tt.line, got, tt.want)
			}
		})
	}
}
