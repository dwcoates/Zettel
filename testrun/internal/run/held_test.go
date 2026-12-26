package run

import (
	"bytes"
	"testing"
	"time"
)

func TestHeldKeepsItsLinesUntilTheyAreReleased(t *testing.T) {
	// Arrange: both streams of the real log are one buffer, so their order shows.
	var out bytes.Buffer
	log := &Log{Out: &out, Err: &out, Now: time.Now}
	h := NewHeld(stampedAt)

	// Act
	h.Log.Infof("plan: %d units", 2)
	h.Log.Errorf("ert could not be planned")
	h.Log.Block(infoRecord("open"), []byte("a block"), infoRecord("shut"))
	before := out.String()
	h.Release(log)
	first := out.String()
	h.Release(log)

	// Assert
	want := "[zettel-tests] " + stamp + " plan: 2 units\n[zettel-tests] " + stamp + " ERROR: ert could not be planned\n" +
		"[zettel-tests] " + stamp + " open\na block\n[zettel-tests] " + stamp + " shut\n"
	if before != "" || first != want {
		t.Fatalf("held %q and then released %q, want nothing and then %q", before, first, want)
	}
	if out.String() != want {
		t.Fatalf("a second release wrote again: %q", out.String())
	}
}

func TestHeldReleasesEachLineToItsOwnStream(t *testing.T) {
	// Arrange
	var out, errOut bytes.Buffer
	h := NewHeld(stampedAt)
	h.Log.Infof("fine")
	h.Log.Errorf("not fine")

	// Act
	h.Release(&Log{Out: &out, Err: &errOut, Now: time.Now})

	// Assert
	if out.String() != "[zettel-tests] "+stamp+" fine\n" || errOut.String() != "[zettel-tests] "+stamp+" ERROR: not fine\n" {
		t.Fatalf("Out = %q, Err = %q", out.String(), errOut.String())
	}
}
