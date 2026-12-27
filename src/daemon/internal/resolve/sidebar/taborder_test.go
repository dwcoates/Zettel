package sidebar_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/onscreenstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/shimapi"

	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/state/workspacestate/workspacestatetest"
	"zettel/logging/clock/clocktest"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// foldOf answers the fold the tab bar names on workspace ID's tab.
func foldOf(t *testing.T, reg sidebar.Registry, id ids.WorkspaceID) *sidebar.Fold {
	t.Helper()
	for _, tab := range sidebar.Tabs(withSpaceLeads(reg), dlog.NewTestLogger()) {
		if tab.Workspace.ID == id {
			if (tab.Fold != nil) != (tab.Withheld == onscreenstate.WithheldCollapsed) {
				t.Fatalf("%s's tab: withheld %v with fold %+v, want a fold exactly when collapsed", id, tab.Withheld, tab.Fold)
			}
			return tab.Fold
		}
	}
	t.Fatalf("workspace %s has no tab", id)
	return nil
}

func TestEveryFoldedTabNamesItsFold(t *testing.T) {
	tests := []struct {
		name string
		reg  func() sidebar.Registry
		id   ids.WorkspaceID
		want *sidebar.Fold
	}{
		{name: "a drawn tab names none", reg: numberingRegistry, id: "a1", want: nil},
		{name: "a collapsed repository's tab names the repository", reg: numberingRegistry, id: "c1",
			want: &sidebar.Fold{By: sidebar.FoldedByRepository, Repository: "gamma"}},
		{name: "a collapsed subsection's tab names the subsection", id: "a2", reg: func() sidebar.Registry {
			reg := numberingRegistry()
			for i := range reg.Subsections {
				reg.Subsections[i].Folded = true
			}
			return reg
		}, want: &sidebar.Fold{By: sidebar.FoldedBySubsection, Repository: repo.Name, Subsection: "later"}},
		{name: "an unfolded subsection's tab in a collapsed repository names none", id: "a2", reg: func() sidebar.Registry {
			reg := numberingRegistry()
			reg.Repositories[0].Folded = true
			return reg
		}, want: nil},
		{name: "a collapsed subsection's tab in a collapsed repository names the subsection", id: "a2", reg: func() sidebar.Registry {
			reg := numberingRegistry()
			reg.Repositories[0].Folded = true
			for i := range reg.Subsections {
				reg.Subsections[i].Folded = true
			}
			return reg
		}, want: &sidebar.Fold{By: sidebar.FoldedBySubsection, Repository: repo.Name, Subsection: "later"}},
		{name: "a collapsed repository's tab in no subsection names the repository", id: "a1", reg: func() sidebar.Registry {
			reg := numberingRegistry()
			reg.Repositories[0].Folded = true
			return reg
		}, want: &sidebar.Fold{By: sidebar.FoldedByRepository, Repository: repo.Name}},
		{name: "a folded parent's child in an unfolded subsection of a collapsed repository names the parent", id: "k2", reg: func() sidebar.Registry {
			reg := numberingRegistry()
			reg.Repositories[0].Folded = true
			sub := reg.Subsections[0]
			parent := in(placed(workspace("p2", "parent2"), 10), sub)
			parent.ChildrenFolded = true
			kid := in(placed(workspace("k2", "kid2"), 1), sub)
			kid.Parent = &parent.ID
			reg.Workspaces = append(reg.Workspaces, parent, kid)
			return reg
		}, want: &sidebar.Fold{By: sidebar.FoldedByParent, Parent: "p2", ParentName: "parent2"}},
		{name: "a folded parent's child names the parent", reg: childrenFoldedRegistry, id: "k",
			want: &sidebar.Fold{By: sidebar.FoldedByParent, Parent: "p", ParentName: "parent"}},
		{name: "a folded parent's own tab names none", reg: childrenFoldedRegistry, id: "p", want: nil},
		{name: "a grandchild names the folded ancestor", id: "g", reg: func() sidebar.Registry {
			reg := childrenFoldedRegistry()
			grand := placed(workspace("g", "grand"), 2)
			kid := ids.WorkspaceID("k")
			grand.Parent = &kid
			reg.Workspaces = append(reg.Workspaces, grand)
			return reg
		}, want: &sidebar.Fold{By: sidebar.FoldedByParent, Parent: "p", ParentName: "parent"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := foldOf(t, tt.reg(), tt.id)

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("fold = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestAFoldsFieldsNameItsCollapse(t *testing.T) {
	tests := []struct {
		name string
		fold sidebar.Fold
		want dlog.Context
	}{
		{name: "a repository", fold: sidebar.Fold{By: sidebar.FoldedByRepository, Repository: "alpha"},
			want: dlog.Context{"fold": "repository", "fold_repository": "alpha"}},
		{name: "a subsection", fold: sidebar.Fold{By: sidebar.FoldedBySubsection, Repository: "alpha", Subsection: "later"},
			want: dlog.Context{"fold": "subsection", "fold_repository": "alpha", "fold_subsection": "later"}},
		{name: "a parent", fold: sidebar.Fold{By: sidebar.FoldedByParent, Parent: "p", ParentName: "parent"},
			want: dlog.Context{"fold": "parent", "fold_parent": "p", "fold_parent_name": "parent"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.fold.Fields()

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Fields = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAFoldNamingNoCollapseRefusesItsFields(t *testing.T) {
	// Arrange
	fold := sidebar.Fold{}

	// Act
	defer func() {
		// Assert
		if recovered := recover(); recovered == nil || !strings.Contains(recovered.(string), "names no collapse") {
			t.Fatalf("recovered = %v, want the fold with no collapse refused", recovered)
		}
	}()
	fold.Fields()
}

func TestCollapsedFoldsNamesEveryCollapsedTabAndNoOther(t *testing.T) {
	// Arrange
	repositoryFold := sidebar.Fold{By: sidebar.FoldedByRepository, Repository: "gamma"}
	tabs := []sidebar.Tab{
		{Workspace: workspacestate.Workspace{ID: "drawn"}, Withheld: onscreenstate.Drawn},
		{Workspace: workspacestate.Workspace{ID: "drawn-under-a-fold"}, Withheld: onscreenstate.Drawn, Fold: &repositoryFold},
		{Workspace: workspacestate.Workspace{ID: "collapsed"}, Withheld: onscreenstate.WithheldCollapsed, Fold: &repositoryFold},
	}

	// Act
	got := sidebar.CollapsedFolds(tabs)

	// Assert
	want := map[ids.WorkspaceID]sidebar.Fold{"collapsed": repositoryFold}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CollapsedFolds = %+v, want %+v", got, want)
	}
}

// TestArrangementFoldsReadsEveryFoldOfTheStoredArrangement covers what a boot
// and the tabs an editor opens are withheld by (bringup.FoldRule): each kind of
// fold, read from the arrangement as the store answers it.
func TestArrangementFoldsReadsEveryFoldOfTheStoredArrangement(t *testing.T) {
	folded, open := ids.SubsectionID("folded-sub"), ids.SubsectionID("open-sub")
	parent := ids.WorkspaceID("parent")
	subsections := []workspacestate.Subsection{{ID: folded, Repo: "r", Name: "folded", Place: 1, Folded: true}, {ID: open, Repo: "r", Name: "open", Place: 2}}
	repos := []workspacestate.Repository{{ID: "r", Name: "open", Place: 1, Dir: "/repo"}, {ID: "collapsed", Name: "collapsed", Folded: true, Place: 2}}
	// Every workspace of repository r is a worktree apart from its main one: a
	// one-shot mark on the main worktree's family files nothing.
	cases := []struct {
		name       string
		workspaces []workspacestate.Workspace
		want       map[ids.WorkspaceID]sidebar.Fold
	}{
		{name: "a workspace of an open repository is folded by nothing",
			workspaces: []workspacestate.Workspace{{ID: "a", Repo: "r", Place: 1, Dir: "/worktrees/a"}}, want: map[ids.WorkspaceID]sidebar.Fold{}},
		{name: "a workspace in a collapsed section names the repository",
			workspaces: []workspacestate.Workspace{{ID: "a", Repo: "collapsed"}},
			want:       map[ids.WorkspaceID]sidebar.Fold{"a": {By: sidebar.FoldedByRepository, Repository: "collapsed"}}},
		{name: "a workspace in a collapsed subsection names the subsection",
			workspaces: []workspacestate.Workspace{{ID: "a", Repo: "r", Place: 1, Dir: "/worktrees/a", Subsection: &folded}},
			want:       map[ids.WorkspaceID]sidebar.Fold{"a": {By: sidebar.FoldedBySubsection, Repository: "open", Subsection: "folded"}}},
		{name: "a workspace in an expanded subsection is folded by nothing",
			workspaces: []workspacestate.Workspace{{ID: "a", Repo: "r", Place: 1, Dir: "/worktrees/a", Subsection: &open}}, want: map[ids.WorkspaceID]sidebar.Fold{}},
		{name: "a one-shot filed in a collapsed subsection names the subsection",
			workspaces: []workspacestate.Workspace{{ID: "a", Repo: "r", Place: 1, Dir: "/worktrees/a", Subsection: &folded, OneShot: true}},
			want:       map[ids.WorkspaceID]sidebar.Fold{"a": {By: sidebar.FoldedBySubsection, Repository: "open", Subsection: "folded"}}},
		{name: "a child of folded children names its parent",
			workspaces: []workspacestate.Workspace{{ID: parent, Name: "parent", Repo: "r", Place: 1, Dir: "/worktrees/p", ChildrenFolded: true},
				{ID: "a", Repo: "r", Place: 1, Dir: "/worktrees/a", Parent: &parent}},
			want: map[ids.WorkspaceID]sidebar.Fold{"a": {By: sidebar.FoldedByParent, Parent: parent, ParentName: "parent"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			arrangement := viewstate.Arrangement{Workspaces: tc.workspaces, Repositories: repos, Subsections: subsections,
				SpaceLeads: workspacestatetest.SpaceLeads(tc.workspaces, repos, subsections)}

			// Act
			got := sidebar.ArrangementFolds(arrangement, dlog.NewTestLogger())

			// Assert
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ArrangementFolds = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestArrangementFoldsFoldsAMediatorWithItsQueueAlone(t *testing.T) {
	for _, tt := range []struct {
		name      string
		mediators []ids.WorkspaceID
	}{
		{name: "one a batch still holds", mediators: []ids.WorkspaceID{"w-mediator"}},
		{name: "one no batch holds"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			lead := leadOf(placed(workspace("w-mq", "deploy-mediator"), 5), workspacestate.SpaceMergeQueue)
			lead.ChildrenFolded = true
			mediator := placed(workspace("w-mediator", "mediator"), 6)
			mediator.Parent = &lead.ID
			reg := registry(placed(workspace("w-row", "row"), 1), lead, mediator)
			arrangement := viewstate.Arrangement{Workspaces: reg.Workspaces, Repositories: reg.Repositories, QueueMediators: tt.mediators}

			// Act
			_, folded := sidebar.ArrangementFolds(arrangement, dlog.NewTestLogger())["w-mediator"]

			// Assert
			if want := len(tt.mediators) > 0; folded != want {
				t.Fatalf("folded = %v, want %v", folded, want)
			}
		})
	}
}

func TestCollapsedFoldsRefusesACollapsedTabNamingNoFold(t *testing.T) {
	// Arrange
	tabs := []sidebar.Tab{{Workspace: workspacestate.Workspace{ID: "collapsed"}, Withheld: onscreenstate.WithheldCollapsed}}
	defer func() {
		// Assert
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "collapsed") {
			t.Fatalf("recover = %v, want a panic naming the collapsed workspace", r)
		}
	}()

	// Act
	sidebar.CollapsedFolds(tabs)
}

// TestTheKeptTreeIsTheTreeAFreshBuildDraws makes one change of each kind that
// may move where a workspace is drawn, and of the kinds that move only a row,
// and holds the tree the roster keeps to one built from scratch: a change that
// moves a place builds it again, and any other keeps it.
func TestTheKeptTreeIsTheTreeAFreshBuildDraws(t *testing.T) {
	line := func(edit func(q *sidebar.MergeQueue)) func(sidebarResolver, queueFixture) {
		return func(r sidebarResolver, _ queueFixture) {
			q := sidebar.MergeQueue{
				Line:        []sidebar.QueueEntry{{Workspace: "w-testing", Admitted: true}, {Workspace: "w-fix"}, {Workspace: "w-wait-1"}, {Workspace: "w-wait-2"}},
				Remediating: []sidebar.QueueEntry{{Workspace: "w-rebasing", Repair: sidebar.QueueRepairFixingTests}},
			}
			edit(&q)
			r.SetMergeQueue(theRepo, q)
		}
	}
	install := func(edit func(ws *workspacestate.Workspace)) func(sidebarResolver, queueFixture) {
		return func(r sidebarResolver, f queueFixture) {
			next := f.reg
			next.Workspaces = append([]workspacestate.Workspace(nil), f.reg.Workspaces...)
			for i := range next.Workspaces {
				if next.Workspaces[i].ID == "w-plain" {
					edit(&next.Workspaces[i])
				}
			}
			r.SetRegistry(next)
		}
	}
	tests := []struct {
		name string
		// arrange runs before the trees are counted.
		arrange func(r sidebarResolver, f queueFixture)
		act     func(r sidebarResolver, f queueFixture)
		// built is whether the change builds the tree again.
		built bool
	}{
		{name: "a workspace is renamed", act: install(func(ws *workspacestate.Workspace) { ws.Name = "renamed" }), built: true},
		{name: "a workspace is filed under a parent", act: install(func(ws *workspacestate.Workspace) {
			parent := ids.WorkspaceID("w-parent")
			ws.Parent, ws.ParentFollows = &parent, true
		}), built: true},
		{name: "a workspace finishes", act: install(func(ws *workspacestate.Workspace) { ws.Finished = true }), built: true},
		{name: "the selection moves", act: func(r sidebarResolver, _ queueFixture) { r.SetSelected("w-plain") }, built: true},
		{name: "a cold gate is raised over a family", act: func(r sidebarResolver, _ queueFixture) {
			r.SetColdGate("w-parent", &frontendv1.FeedId{Value: "cold-gate:w-parent"}, gateCard(1))
		}, built: true},
		{name: "a cold gate is lifted", arrange: func(r sidebarResolver, _ queueFixture) {
			r.SetColdGate("w-parent", &frontendv1.FeedId{Value: "cold-gate:w-parent"}, gateCard(1))
		}, act: func(r sidebarResolver, _ queueFixture) { r.SetColdGate("w-parent", nil, nil) }, built: true},
		{name: "a merge joins the queue", act: line(func(q *sidebar.MergeQueue) {
			q.Line = append(q.Line, sidebar.QueueEntry{Workspace: "w-plain"})
		}), built: true},
		{name: "a merge leaves the queue", act: line(func(q *sidebar.MergeQueue) { q.Line = q.Line[:3] }), built: true},
		{name: "a landed batch's mediator joins the queue", act: line(func(q *sidebar.MergeQueue) { q.Mediators = []ids.WorkspaceID{"w-plain"} }), built: true},
		{name: "two waiting merges change places", act: line(func(q *sidebar.MergeQueue) { q.Line[2], q.Line[3] = q.Line[3], q.Line[2] }), built: true},
		{name: "the queue is paused", act: line(func(q *sidebar.MergeQueue) { q.Pause = pausedBy() }), built: true},
		{name: "the queue's deploy check is escalated", act: line(func(q *sidebar.MergeQueue) {
			q.Repository = repo.ID
			q.Mediation = &sidebar.QueueDeployCheck{Repo: repo.ID, Stage: sidebar.MediationEscalated, Lead: workspacestatetest.MergeQueueLeadID(repo.ID)}
		}), built: true},
		// An evicted merge is drawn where its family files it, never in the
		// queue's space, so its standing going moves its row alone.
		{name: "a merge is taken off the queue's evicted ones", act: func(r sidebarResolver, _ queueFixture) { r.SetOffQueue(nil) }, built: false},
		{name: "a merge at work starts over behind another", act: func(r sidebarResolver, _ queueFixture) {
			r.SetMerge("w-testing", recordedFacts(mergefacts.StepRebasing))
		}, built: true},
		{name: "a merge at work moves on where it stands", act: func(r sidebarResolver, _ queueFixture) {
			r.SetMerge("w-testing", recordedFacts(mergefacts.StepCommitting))
		}, built: false},
		{name: "a workspace joins a GitHub merge queue", act: func(r sidebarResolver, _ queueFixture) {
			r.SetGithubQueue([]sidebar.GithubQueueEntry{{Workspace: "w-plain", Place: 1, Total: 2}})
		}, built: false},
		{name: "a workspace's session links", act: func(r sidebarResolver, _ queueFixture) { r.OnLink("w-plain", shimapi.LinkConnected) }, built: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newQueueFixture()
			f.reg.Workspaces = append(f.reg.Workspaces, placed(workspace("w-plain", "plain"), 8))
			r, _ := scriptedRoster(t, clocktest.NewFake(t, epoch), f.reg)
			line(func(*sidebar.MergeQueue) {})(r, f)
			r.SetOffQueue([]sidebar.OffQueueEntry{{Workspace: "w-evicted"}})
			r.SetMerge("w-testing", recordedFacts(mergefacts.StepTesting))
			// The merge out of line fixes its tests, which its record says.
			r.SetMerge("w-rebasing", recordedFacts(mergefacts.StepFixing))
			if tt.arrange != nil {
				tt.arrange(r, f)
			}
			r.Settle()
			mark := len(r.surfaces.Records())

			// Act
			tt.act(r, f)
			r.Settle()

			// Assert
			if got := rendersSince(t, r.surfaces.Records(), mark).treesBuilt; (got > 0) != tt.built {
				t.Fatalf("the change built %d trees, want it built again = %v", got, tt.built)
			}
			if !sidebar.KeptTreeIsFresh(r.Resolver) {
				t.Fatal("the tree the roster keeps is not the one a fresh build draws")
			}
		})
	}
}
