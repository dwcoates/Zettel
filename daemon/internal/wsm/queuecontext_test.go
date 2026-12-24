package wsm

import (
	"context"
	"testing"
	"time"
)

func TestARepositoryThatTurnedNothingOffDoesBothHalves(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	does, err := s.QueueContextOptimizationOf(context.Background(), RepoKey(t.TempDir()))

	// Assert
	if want := (QueueContextOptimization{Compaction: true, ModelSwitch: true}); err != nil || does != want {
		t.Fatalf("QueueContextOptimizationOf = %+v, %v; want %+v", does, err, want)
	}
}

func TestSetQueueContextOptimizationIsReadBackForItsRepositoryAlone(t *testing.T) {
	both := QueueContextOptimization{Compaction: true, ModelSwitch: true}
	for _, want := range []QueueContextOptimization{{Compaction: true}, {ModelSwitch: true}, {}, both} {
		// Arrange
		s, _ := testStore(t)
		repo, other := RepoKey(t.TempDir()), RepoKey(t.TempDir())

		// Act
		if err := s.SetQueueContextOptimization(context.Background(), repo, QueueContextOptimization{}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetQueueContextOptimization(context.Background(), repo, want); err != nil {
			t.Fatal(err)
		}

		// Assert
		if got, err := s.QueueContextOptimizationOf(context.Background(), repo); err != nil || got != want {
			t.Fatalf("QueueContextOptimizationOf = %+v, %v; want %+v", got, err, want)
		}
		if got, err := s.QueueContextOptimizationOf(context.Background(), other); err != nil || got != both {
			t.Fatalf("the other repository's = %+v, %v; want %+v", got, err, both)
		}
	}
}

func TestSetQueueContextOptimizationKeepsTheQueuesPause(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	if err := s.SetMergeQueuePaused(context.Background(), repo, &MergeQueuePause{At: time.Unix(100, 0), By: MergeQueuePauser{Kind: MergeQueuePauserUser}}); err != nil {
		t.Fatal(err)
	}

	// Act
	err := s.SetQueueContextOptimization(context.Background(), repo, QueueContextOptimization{})

	// Assert
	if paused, readErr := s.MergeQueuePaused(context.Background(), repo); err != nil || readErr != nil || !paused {
		t.Fatalf("paused = %v (set %v, read %v), want the pause kept", paused, err, readErr)
	}
}
