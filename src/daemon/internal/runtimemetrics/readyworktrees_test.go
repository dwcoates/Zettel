package runtimemetrics

import (
	"testing"

	"zettel/daemon/internal/readyworktrees"
)

func TestReadyWorktreeEventsAreCountedFromZero(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	s.CountReadyWorktree(readyworktrees.EventTaken)
	body := scrape(t, s)

	// Assert
	want := []string{`zettel_ready_worktrees_total{event="taken"} 1`}
	for _, event := range readyworktrees.Events[1:] {
		want = append(want, `zettel_ready_worktrees_total{event="`+string(event)+`"} 0`)
	}
	mustContain(t, body, want...)
}

func TestTheOffSurfaceCountsNoReadyWorktree(t *testing.T) {
	var off *Surface
	off.CountReadyWorktree(readyworktrees.EventTaken)
}

func TestAnUndeclaredReadyWorktreeEventPanics(t *testing.T) {
	s, _ := openSurface(t)
	defer func() {
		if recover() == nil {
			t.Fatal("an event outside the vocabulary did not panic")
		}
	}()
	s.CountReadyWorktree("vanished")
}
