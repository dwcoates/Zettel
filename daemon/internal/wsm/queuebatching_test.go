package wsm

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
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
		LeftOut:    map[WorkspaceID][]string{"b": {"join x"}},
		Ending:     []WorkspaceID{"c"},
		Bases: map[WorkspaceID]BatchBase{"a": {
			Base: "m", Next: "n", LeftOut: []LeftOut{{Of: "o", From: "p"}},
			Plan: &RebasePlan{Head: "q", Commits: []string{"r"}, LeftOut: []LeftOut{{Of: "s", From: "t"}}},
		}},
		Rebased: []RebasedMerge{{Workspace: "g", Heads: []string{"o"}, Now: "u"}},
		Ended:   &BatchEnded{Names: []string{"d"}, Why: "its tests failed", At: at},
		Request: &BatchRequest{Turn: "t", AskedAt: at, Reminded: true, Offered: map[WorkspaceID][]string{"b": {"new beside x"}}},
		Batch: &QueueBatch{
			Members: []BatchMember{{Workspace: "a", Name: "one", Branch: "one", Base: "m", Head: "h", MergeCommit: "l"}},
			Why:     "small", ChosenAt: at, Target: "/elsewhere", Mediator: "med", Name: "small-fixes",
			Passed: &BatchPass{Base: "m", Head: "h", Tree: "t"},
		},
		Mediators: []WorkspaceID{"med", "older"},
		Making:    &MediatorMaking{Name: "next", At: at},
		Landed:    []QueueBatch{{Members: []BatchMember{{Workspace: "f", Name: "three", Branch: "three"}}, Why: "first", ChosenAt: at, LandedHead: "l", LandedAt: at}},
		Repairing: []QueueBatch{{Members: []BatchMember{{Workspace: "e", Name: "two", Branch: "two"}}, Why: "alike", ChosenAt: at}},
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
		"the change leaves a batch of no merge being repaired": {func(m *QueueBatching) error {
			m.Enabled, m.Repairing = false, []QueueBatch{{}}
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
	mode := QueueBatching{Ending: []WorkspaceID{"in", "gone"}, PassedOver: map[WorkspaceID]int{"in": 1, "gone": 2}, LeftOut: map[WorkspaceID][]string{"in": {"p"}, "gone": {"q"}}}

	// Act
	mode.Prune(func(ws WorkspaceID) bool { return ws == "in" })

	// Assert
	want := QueueBatching{Ending: []WorkspaceID{"in"}, PassedOver: map[WorkspaceID]int{"in": 1}, LeftOut: map[WorkspaceID][]string{"in": {"p"}}}
	if !reflect.DeepEqual(mode, want) {
		t.Fatalf("pruned = %+v, want %+v", mode, want)
	}
}

func TestBatchOfFindsTheBatchHoldingAMerge(t *testing.T) {
	head := &QueueBatch{Why: "head", Members: []BatchMember{{Workspace: "a"}}}
	repairing := []QueueBatch{{Why: "first", Members: []BatchMember{{Workspace: "b"}}}, {Why: "second", Members: []BatchMember{{Workspace: "c"}}}}
	for _, tc := range []struct {
		name string
		mode QueueBatching
		ws   WorkspaceID
		want string
	}{
		{name: "the batch at the head", mode: QueueBatching{Batch: head, Repairing: repairing}, ws: "a", want: "head"},
		{name: "a batch being repaired", mode: QueueBatching{Batch: head, Repairing: repairing}, ws: "c", want: "second"},
		{name: "a batch being repaired with none at the head", mode: QueueBatching{Repairing: repairing}, ws: "b", want: "first"},
		{name: "no batch holds it", mode: QueueBatching{Batch: head, Repairing: repairing}, ws: "d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := tc.mode.BatchOf(tc.ws)

			// Assert
			if (got == nil) != (tc.want == "") || got != nil && got.Why != tc.want {
				t.Fatalf("BatchOf(%s) = %+v, want the batch %q", tc.ws, got, tc.want)
			}
		})
	}
}

func TestABatchAnEarlierBuildLandedReadsAsLanded(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())

	// Act
	if _, err := s.UpdateQueueBatching(context.Background(), repo, time.Unix(100, 0), func(m *QueueBatching) error {
		m.Batch = &QueueBatch{Members: []BatchMember{{Workspace: "a"}}, LandedHead: "l"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.QueueBatchingOf(context.Background(), repo)

	// Assert
	if err != nil || got.Batch != nil || len(got.Landed) != 1 || got.LandedBatchOf("a") == nil || got.LandedBatchOf("b") != nil {
		t.Fatalf("read %+v, %v; want the batch among the landed ones alone", got, err)
	}
}

func TestPruneKeepsTheNewestLandedBatchAndThoseStillConcluding(t *testing.T) {
	// Arrange
	of := func(ws WorkspaceID) QueueBatch { return QueueBatch{Members: []BatchMember{{Workspace: ws}}} }
	mode := QueueBatching{Landed: []QueueBatch{of("gone"), of("in"), of("newest")}}

	// Act
	mode.Prune(func(ws WorkspaceID) bool { return ws == "in" })

	// Assert
	if want := []QueueBatch{of("in"), of("newest")}; !reflect.DeepEqual(mode.Landed, want) {
		t.Fatalf("landed = %+v, want %+v", mode.Landed, want)
	}
}

func TestNoteRebased(t *testing.T) {
	for name, tc := range map[string]struct {
		standing  []RebasedMerge
		from, now string
		want      []RebasedMerge
	}{
		"a first rebase":                     {nil, "h1", "n1", []RebasedMerge{{Workspace: "a", Heads: []string{"h1"}, Now: "n1"}}},
		"a rebase of what the last one left": {[]RebasedMerge{{Workspace: "a", Heads: []string{"h1"}, Now: "n1"}}, "n1", "n2", []RebasedMerge{{Workspace: "a", Heads: []string{"h1"}, Now: "n2"}}},
		"a rebase of commits made since":     {[]RebasedMerge{{Workspace: "a", Heads: []string{"h1"}, Now: "n1"}}, "h2", "n2", []RebasedMerge{{Workspace: "a", Heads: []string{"h1", "h2"}, Now: "n2"}}},
		"a head noted already":               {[]RebasedMerge{{Workspace: "a", Heads: []string{"h1"}, Now: "n1"}}, "h1", "n2", []RebasedMerge{{Workspace: "a", Heads: []string{"h1"}, Now: "n2"}}},
		"another merge's stays, the newest last": {
			[]RebasedMerge{{Workspace: "a", Heads: []string{"h1"}, Now: "n1"}, {Workspace: "b", Heads: []string{"g"}, Now: "m"}}, "n1", "n2",
			[]RebasedMerge{{Workspace: "b", Heads: []string{"g"}, Now: "m"}, {Workspace: "a", Heads: []string{"h1"}, Now: "n2"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			m := QueueBatching{Rebased: tc.standing}

			// Act
			m.NoteRebased("a", tc.from, tc.now)

			// Assert
			if !reflect.DeepEqual(m.Rebased, tc.want) {
				t.Fatalf("rebased %+v, want %+v", m.Rebased, tc.want)
			}
		})
	}
}

func TestABaseIsSettledByItsPlan(t *testing.T) {
	left := []LeftOut{{Of: "o", From: "p"}}
	for name, tc := range map[string]struct{ base, want BatchBase }{
		"its plan's left out become its own": {BatchBase{Next: "n", Plan: &RebasePlan{Head: "h", LeftOut: left}}, BatchBase{Next: "n", LeftOut: left}},
		"a plain rebase leaves nothing out":  {BatchBase{Next: "n", LeftOut: left}, BatchBase{Next: "n"}},
	} {
		t.Run(name, func(t *testing.T) {
			// Act
			got := tc.base.Settled()

			// Assert
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Settled = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAnArrangementCarriesEveryQueuesMediators(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	base := t.TempDir()
	for name, mediators := range map[string][]WorkspaceID{"a": {"z", "b"}, "c": nil, "d": {"e"}} {
		if _, err := s.UpdateQueueBatching(context.Background(), RepoKey(filepath.Join(base, name)), time.Unix(1700000000, 0), func(mode *QueueBatching) error {
			mode.Mediators = mediators
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	got, err := s.ReadArrangement(context.Background())

	// Assert: by queue, and in the order each queue holds them.
	if want := []WorkspaceID{"z", "b", "e"}; err != nil || !slices.Equal(got.QueueMediators, want) {
		t.Fatalf("mediators = %v, %v; want %v", got.QueueMediators, err, want)
	}
}
