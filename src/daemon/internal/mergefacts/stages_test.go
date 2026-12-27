package mergefacts

import (
	"testing"

	"zettel/daemon/internal/state/workspacestate"
)

func TestTheStoredEmojiAckSpellingIsTheOriginators(t *testing.T) {
	// Arrange
	want := OriginatorEmojiAck.String()

	// Act
	got := workspacestate.OriginatorEmojiAck

	// Assert
	if got != want {
		t.Fatalf("the stored spelling = %q, want the originator's %q", got, want)
	}
}
