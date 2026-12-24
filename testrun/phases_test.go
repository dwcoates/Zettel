package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"zettel/testrun/internal/run"
)

func TestAPlanOfTwoPhasesIsRefused(t *testing.T) {
	// Arrange
	var errOut bytes.Buffer
	log := &run.Log{Out: io.Discard, Err: &errOut}

	// Act
	code := planCmd(log, []string{"--module", t.TempDir(), "--first", "store"})

	// Assert
	if code != 2 || !strings.Contains(errOut.String(), "testrun plan prints one plan") {
		t.Fatalf("planCmd() = %d, saying %q; want a refusal", code, errOut.String())
	}
}
