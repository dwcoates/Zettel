package childproc

import (
	"context"
	"testing"
)

func TestNoteEndMeasuresFromTheContextsEnd(t *testing.T) {
	// Arrange.
	ctx, cancel := context.WithCancel(context.Background())
	since, unwatch := NoteEnd(ctx)
	defer unwatch()

	// Act.
	cancel()

	// Assert.
	if got := since(); got < 0 {
		t.Fatalf("since() = %s, want a duration from the context's end", got)
	}
}
