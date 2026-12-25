package wsm

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestARepositoryThatNeverTurnedBatchingOnReadsOffAndEmpty(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	mode, err := s.QueueBatchingOf(context.Background(), RepoKey(t.TempDir()))

	// Assert
	if err != nil || !reflect.DeepEqual(mode, QueueBatching{}) {
		t.Fatalf("QueueBatchingOf = %+v, %v; want the zero value", mode, err)
	}
}

func TestUpdateQueueBatchingIsReadBackForItsRepositoryAlone(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo, other := RepoKey(t.TempDir()), RepoKey(t.TempDir())
	at := time.Unix(1700000000, 0).UTC()
	want := QueueBatching{
		Enabled:    true,
		Told:       []BatchTold{{Workspace: "a", Name: "one"}},
		PassedOver: map[WorkspaceID]int{"b": 2},
		Alone:      []WorkspaceID{"c"},
		Request:    &BatchRequest{Turn: "t", AskedAt: at, Reminded: true},
		Batch: &QueueBatch{
			Members: []BatchMember{{Workspace: "a", Name: "one", Branch: "one", Head: "h"}},
			Why:     "small", ByLead: true, ChosenAt: at, Base: "m", Resolving: "a", ConflictRounds: 1, LandedHead: "l",
		},
	}

	// Act
	changed, err := s.UpdateQueueBatching(context.Background(), repo, at, func(mode *QueueBatching) error {
		*mode = want
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if got, err := s.QueueBatchingOf(context.Background(), repo); err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(changed, want) {
		t.Fatalf("read back %+v, changed %+v, %v; want %+v", got, changed, err, want)
	}
	if got, err := s.QueueBatchingOf(context.Background(), other); err != nil || got.Enabled {
		t.Fatalf("the other repository's = %+v, %v; want it off", got, err)
	}
}

func TestUpdateQueueBatchingWritesNothingWhenTheChangeIsRefused(t *testing.T) {
	refused := errors.New("refused")
	for name, tc := range map[string]struct {
		change func(*QueueBatching) error
		want   error
	}{
		"the change answers an error": {func(m *QueueBatching) error { m.Enabled = false; return refused }, refused},
		"the change leaves a batch of no merge": {func(m *QueueBatching) error {
			m.Enabled, m.Batch = false, &QueueBatch{}
			return nil
		}, errEmptyBatch},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo, at := RepoKey(t.TempDir()), time.Unix(100, 0)
			if _, err := s.UpdateQueueBatching(context.Background(), repo, at, func(m *QueueBatching) error { m.Enabled = true; return nil }); err != nil {
				t.Fatal(err)
			}

			// Act
			_, err := s.UpdateQueueBatching(context.Background(), repo, at, tc.change)

			// Assert
			if got, readErr := s.QueueBatchingOf(context.Background(), repo); !errors.Is(err, tc.want) || readErr != nil || !got.Enabled {
				t.Fatalf("err %v, mode %+v (%v); want %v and the mode kept on", err, got, readErr, tc.want)
			}
		})
	}
}

func TestABatchKnowsItsMembersAndWhetherItLanded(t *testing.T) {
	// Arrange
	batch := &QueueBatch{Members: []BatchMember{{Workspace: "a"}}}
	var none *QueueBatch

	// Act, Assert
	if !batch.Has("a") || batch.Has("b") || none.Has("a") {
		t.Fatal("a batch has its members alone, and no batch has none")
	}
	if batch.Landed() || none.Landed() || !(&QueueBatch{LandedHead: "h"}).Landed() {
		t.Fatal("a batch landed exactly when it names its landing")
	}
}

func TestPruneForgetsTheMergesThatLeft(t *testing.T) {
	// Arrange
	mode := QueueBatching{Alone: []WorkspaceID{"in", "gone"}, Direct: []WorkspaceID{"gone", "in"}, PassedOver: map[WorkspaceID]int{"in": 1, "gone": 2}}

	// Act
	mode.Prune(func(ws WorkspaceID) bool { return ws == "in" })

	// Assert
	want := QueueBatching{Alone: []WorkspaceID{"in"}, Direct: []WorkspaceID{"in"}, PassedOver: map[WorkspaceID]int{"in": 1}}
	if !reflect.DeepEqual(mode, want) {
		t.Fatalf("pruned = %+v, want %+v", mode, want)
	}
}

func TestABatchIsUnderWayFromItsStartToItsLanding(t *testing.T) {
	members := []BatchMember{{Workspace: "a"}}
	tests := []struct {
		name             string
		batch            *QueueBatch
		underWay, landed bool
	}{
		{name: "none"},
		{name: "chosen", batch: &QueueBatch{Members: members}},
		{name: "started", batch: &QueueBatch{Members: members, Started: true}, underWay: true},
		{name: "landed", batch: &QueueBatch{Members: members, Started: true, LandedHead: "h"}, landed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			underWay, landed := tt.batch.UnderWay(), tt.batch.Landed()

			// Assert
			if underWay != tt.underWay || landed != tt.landed || tt.batch.Has("a") != (tt.batch != nil) || tt.batch.Has("b") {
				t.Fatalf("under way %v, landed %v; want %v, %v and its member alone held", underWay, landed, tt.underWay, tt.landed)
			}
		})
	}
}
