package bringup

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/state/workspacestate/workspacestatetest"
)

// fakeRegistry answers the arrangement, merge queues and workspace records.
// Its arrangement holds arranged and every record in workspaces.
type fakeRegistry struct {
	repos      []workspacestate.Repository
	arranged   []workspacestate.Workspace
	reposErr   error
	queues     map[mergestate.RepoKey][]mergestate.MergeQueueEntry
	queuesErr  error
	workspaces map[ids.WorkspaceID]workspacestate.Workspace
}

func (f *fakeRegistry) ReadArrangement(context.Context) (viewstate.Arrangement, error) {
	all := slices.Clone(f.arranged)
	for _, ws := range f.workspaces {
		all = append(all, ws)
	}
	// THE STORE ALWAYS HOLDS EVERY SPACE'S LEAD (wsm's spaces.go).
	return viewstate.Arrangement{Workspaces: all, Repositories: f.repos,
		SpaceLeads: workspacestatetest.SpaceLeads(all, f.repos, nil)}, f.reposErr
}

func (f *fakeRegistry) AllMergeQueues(context.Context) (map[mergestate.RepoKey][]mergestate.MergeQueueEntry, error) {
	return f.queues, f.queuesErr
}

func (f *fakeRegistry) Workspace(_ context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	ws, ok := f.workspaces[id]
	if !ok {
		return workspacestate.Workspace{}, state.ErrNotFound
	}
	return ws, nil
}

// foldRule is a tab bar that folds FOLDED and nothing else. What the bar itself
// folds is the sidebar's to prove (sidebar.ArrangementFolds).
func foldRule(folded ...ids.WorkspaceID) FoldRule {
	return func(viewstate.Arrangement, dlog.Logger) map[ids.WorkspaceID]sidebarapi.Fold {
		out := map[ids.WorkspaceID]sidebarapi.Fold{}
		for _, id := range folded {
			out[id] = sidebarapi.Fold{By: sidebarapi.FoldedByRepository, Repository: "folded"}
		}
		return out
	}
}

func TestFoldsHandsTheRuleTheStoredArrangement(t *testing.T) {
	// Arrange
	reg := &fakeRegistry{repos: []workspacestate.Repository{{ID: "r", Place: 1}}, arranged: []workspacestate.Workspace{{ID: "a", Repo: "r"}}}
	stored, err := reg.ReadArrangement(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var read viewstate.Arrangement
	want := map[ids.WorkspaceID]sidebarapi.Fold{"a": {By: sidebarapi.FoldedByRepository, Repository: "r"}}

	// Act
	got, err := Folds(context.Background(), reg, func(arrangement viewstate.Arrangement, _ dlog.Logger) map[ids.WorkspaceID]sidebarapi.Fold {
		read = arrangement
		return want
	}, dlog.NewTestLogger())

	// Assert
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(read, stored) {
		t.Fatalf("Folds = %v, %v over %+v; want %v over %+v", got, err, read, want, stored)
	}
}

func TestOnlyVisibleSplitsPending(t *testing.T) {
	cases := []struct {
		name         string
		ws           workspacestate.Workspace
		folded       []ids.WorkspaceID
		wantRun      bool
		wantWithheld bool
	}{
		{name: "a visible workspace runs", ws: workspacestate.Workspace{ID: "a", Visibility: visibilitystate.UnselectedVisible}, wantRun: true},
		{name: "the selection runs", ws: workspacestate.Workspace{ID: "a", Backlogged: true, Visibility: visibilitystate.Selected}, wantRun: true},
		{name: "a workspace persisted not visible is withheld", ws: workspacestate.Workspace{ID: "a", Visibility: visibilitystate.NotVisible}, wantWithheld: true},
		{name: "a backlogged workspace is withheld", ws: workspacestate.Workspace{ID: "a", Backlogged: true}, wantWithheld: true},
		{name: "a folded workspace is withheld", ws: workspacestate.Workspace{ID: "a"}, folded: []ids.WorkspaceID{"a"}, wantWithheld: true},
		{name: "a folded one-shot runs", ws: workspacestate.Workspace{ID: "a", OneShot: true}, folded: []ids.WorkspaceID{"a"}, wantRun: true},
		{name: "a workspace beside a folded one runs", ws: workspacestate.Workspace{ID: "a", Visibility: visibilitystate.UnselectedVisible}, folded: []ids.WorkspaceID{"b"}, wantRun: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			reg := &fakeRegistry{arranged: []workspacestate.Workspace{tc.ws},
				queues: map[mergestate.RepoKey][]mergestate.MergeQueueEntry{"/repo/.git": {{Workspace: "queued"}}}}

			// Act
			run, withheld, err := OnlyVisible(context.Background(), reg, foldRule(tc.folded...), dlog.NewTestLogger(), []workspacestate.Workspace{tc.ws})

			// Assert
			if err != nil {
				t.Fatalf("OnlyVisible: %v", err)
			}
			if (len(run) == 1) != tc.wantRun || (len(withheld) == 1) != tc.wantWithheld {
				t.Fatalf("run = %v, withheld = %v", run, withheld)
			}
		})
	}
}

func TestOnlyVisibleRefusesWhenTheFoldsCannotBeRead(t *testing.T) {
	// Arrange
	reg := &fakeRegistry{reposErr: errors.New("arranged: the store is gone")}

	// Act
	run, withheld, err := OnlyVisible(context.Background(), reg, foldRule(), dlog.NewTestLogger(), []workspacestate.Workspace{{ID: "a"}})

	// Assert
	if err == nil || run != nil || withheld != nil {
		t.Fatalf("run = %v, withheld = %v, err = %v; want an error and no split", run, withheld, err)
	}
}

func TestOnlyVisibleRefusesWhenTheQueuesCannotBeRead(t *testing.T) {
	// Arrange
	reg := &fakeRegistry{queuesErr: errors.New("arranged: the store is gone")}

	// Act
	run, withheld, err := OnlyVisible(context.Background(), reg, foldRule(), dlog.NewTestLogger(), []workspacestate.Workspace{{ID: "a"}})

	// Assert: every workspace's verdict reads the queues, merge workspace or not.
	if err == nil || run != nil || withheld != nil {
		t.Fatalf("run = %v, withheld = %v, err = %v; want an error and no split", run, withheld, err)
	}
}

func TestOnlyVisibleRunsABackloggedWorkspaceWithAMergeQueued(t *testing.T) {
	// Arrange: a workspace the user hid has a one-shot merge waiting.
	reg := &fakeRegistry{queues: map[mergestate.RepoKey][]mergestate.MergeQueueEntry{"/repo/.git": {{Workspace: "a"}}}}

	// Act
	run, withheld, err := OnlyVisible(context.Background(), reg, foldRule(), dlog.NewTestLogger(), []workspacestate.Workspace{{ID: "a", Backlogged: true}})

	// Assert
	if err != nil || len(run) != 1 || len(withheld) != 0 {
		t.Fatalf("run = %v, withheld = %v, err = %v; want the queued workspace run", run, withheld, err)
	}
}

func TestOnlyVisibleReadsNothingForNothingPending(t *testing.T) {
	// Arrange: a lister that would fail if read.
	reg := &fakeRegistry{reposErr: errors.New("arranged: must not be read")}

	// Act
	_, _, err := OnlyVisible(context.Background(), reg, foldRule(), dlog.NewTestLogger(), nil)

	// Assert
	if err != nil {
		t.Fatalf("OnlyVisible(nil) = %v, want nothing read", err)
	}
}

func TestWithLiveVisibilityStampsEachRecordAndLeavesTheRestAlone(t *testing.T) {
	// Arrange
	records := []workspacestate.Workspace{{ID: "a", Name: "one", Visibility: visibilitystate.NotVisible}, {ID: "b", Name: "two", Visibility: visibilitystate.Selected}}
	live := map[ids.WorkspaceID]visibilitystate.Visibility{"a": visibilitystate.UnselectedVisible, "b": visibilitystate.NotVisible}

	// Act
	got := WithLiveVisibility(records, func(ws ids.WorkspaceID) visibilitystate.Visibility { return live[ws] })

	// Assert
	want := []workspacestate.Workspace{{ID: "a", Name: "one", Visibility: visibilitystate.UnselectedVisible}, {ID: "b", Name: "two", Visibility: visibilitystate.NotVisible}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("WithLiveVisibility = %+v, want %+v", got, want)
	}
	if records[0].Visibility != visibilitystate.NotVisible {
		t.Fatalf("the records handed in were changed: %+v", records)
	}
}

func TestIDsNamesEachWorkspaceInOrder(t *testing.T) {
	// Act
	got := IDs([]workspacestate.Workspace{{ID: "b"}, {ID: "a"}})

	// Assert
	if !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("IDs = %v", got)
	}
}

func TestIdleHorizon(t *testing.T) {
	engaged := time.Date(2026, time.November, 11, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		queuedAt time.Time
		queued   bool
		want     time.Time
	}{
		{name: "a workspace with no merge queued is idle a cutoff after it engaged", queued: false, want: engaged.Add(24 * time.Hour)},
		{name: "a merge queued after the engagement is kept warm two cutoffs from joining", queuedAt: engaged.Add(time.Hour), queued: true, want: engaged.Add(49 * time.Hour)},
		{name: "a merge queued before the engagement is kept warm two cutoffs from the engagement", queuedAt: engaged.Add(-time.Hour), queued: true, want: engaged.Add(48 * time.Hour)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := IdleHorizon(24*time.Hour, engaged, tt.queuedAt, tt.queued)

			// Assert
			if !got.Equal(tt.want) {
				t.Fatalf("IdleHorizon = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMergeQueuedAtAnswersWhenTheEntryJoined(t *testing.T) {
	// Arrange
	joined := time.Date(2026, time.November, 11, 9, 0, 0, 0, time.UTC)
	reg := &fakeRegistry{queues: map[mergestate.RepoKey][]mergestate.MergeQueueEntry{"/repo/.git": {{Workspace: "a", EnqueuedAt: joined}}}}

	// Act
	at, queued, err := MergeQueuedAt(context.Background(), reg, workspacestate.Workspace{ID: "a"})

	// Assert
	if err != nil || !queued || !at.Equal(joined) {
		t.Fatalf("MergeQueuedAt = %v, %v, %v; want %v, queued", at, queued, err, joined)
	}
}

func TestMergeQueuedAtAnswersAWorkspaceWithNoEntry(t *testing.T) {
	// Arrange
	reg := &fakeRegistry{queues: map[mergestate.RepoKey][]mergestate.MergeQueueEntry{"/repo/.git": {{Workspace: "a"}}}}

	// Act
	_, queued, err := MergeQueuedAt(context.Background(), reg, workspacestate.Workspace{ID: "b"})

	// Assert
	if err != nil || queued {
		t.Fatalf("MergeQueuedAt = %v, %v; want not queued", queued, err)
	}
}

func TestMergeQueuedAtSurfacesAQueueReadFailure(t *testing.T) {
	// Arrange
	reg := &fakeRegistry{queuesErr: errors.New("the store is gone")}

	// Act
	_, _, err := MergeQueuedAt(context.Background(), reg, workspacestate.Workspace{ID: "a"})

	// Assert
	if err == nil {
		t.Fatal("MergeQueuedAt over a failed read answered no error")
	}
}

func TestJudgeDecidesByTheRostersStanding(t *testing.T) {
	subsectionFold := &sidebarapi.Fold{By: sidebarapi.FoldedBySubsection, Repository: "alpha", Subsection: "folded"}
	cases := []struct {
		name     string
		ws       workspacestate.Workspace
		live     visibilitystate.Visibility
		fold     *sidebarapi.Fold
		queued   bool
		wantRuns bool
	}{
		{name: "a workspace the roster shows runs under no fold", ws: workspacestate.Workspace{ID: "a"}, live: visibilitystate.UnselectedVisible, wantRuns: true},
		{name: "the roster's live visibility beats a stale stored one", ws: workspacestate.Workspace{ID: "a", Visibility: visibilitystate.UnselectedVisible}, live: visibilitystate.NotVisible},
		{name: "a workspace shown before its visibility was stored runs", ws: workspacestate.Workspace{ID: "a", Visibility: visibilitystate.NotVisible}, live: visibilitystate.Selected, wantRuns: true},
		{name: "a workspace the roster folds names the fold and does not run", ws: workspacestate.Workspace{ID: "a"}, live: visibilitystate.NotVisible, fold: subsectionFold},
		{name: "a one-shot the roster folds runs and still names the fold", ws: workspacestate.Workspace{ID: "a", OneShot: true}, live: visibilitystate.NotVisible, fold: subsectionFold, wantRuns: true},
		{name: "a backlogged workspace with a merge queued runs", ws: workspacestate.Workspace{ID: "a", Backlogged: true}, live: visibilitystate.NotVisible, queued: true, wantRuns: true},
		{name: "a backlogged workspace with no merge queued does not run", ws: workspacestate.Workspace{ID: "a", Backlogged: true}, live: visibilitystate.NotVisible},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var asked []ids.WorkspaceID
			live := func(ws ids.WorkspaceID) (visibilitystate.Visibility, *sidebarapi.Fold) {
				asked = append(asked, ws)
				return tc.live, tc.fold
			}

			// Act
			got := Judge(tc.ws, tc.queued, live)

			// Assert
			if got.Runs != tc.wantRuns || got.Fold != tc.fold {
				t.Fatalf("Judge = runs %v under %+v; want runs %v under %+v", got.Runs, got.Fold, tc.wantRuns, tc.fold)
			}
			if !slices.Equal(asked, []ids.WorkspaceID{"a"}) {
				t.Fatalf("the roster was asked for %v, want the judged workspace once", asked)
			}
		})
	}
}
