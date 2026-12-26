package sidebar_test

import (
	"testing"
	"time"

	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/sidebar"
)

func TestRosterOrderIgnoresPriority(t *testing.T) {
	// Arrange: a P0.5 workspace placed after an unprioritized one.
	r, _ := newResolver(t)
	reg := registry(
		placed(prioritized(workspace("w-high", "high"), workspacestate.PriorityP05), 2),
		placed(workspace("w-none", "none"), 1),
	)

	// Act.
	r.SetRegistry(reg)

	// Assert: priority only picks a landing place; the place orders.
	want := []string{"none", "high"}
	if got := rowNames(repoRows(t, latest(t, r))); !equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestRosterOrderDoesNotMoveWhenAWorkspaceIsSelected(t *testing.T) {
	// Arrange: three workspaces alike in priority, none selected yet.
	r, _ := newResolver(t)
	reg := registry(workspace("w-a", "alpha"), workspace("w-b", "bravo"),
		workspace("w-c", "charlie"))
	r.SetRegistry(reg)
	before := rowNames(repoRows(t, latest(t, r)))

	// Act: the user selects the middle tab, which stamps its selection instant
	// and re-pushes the registry exactly as WSM does.
	r.SetRegistry(selectIn(reg, "w-b", at(time.Hour)))
	r.SetSelected("w-b")

	// Assert: selection changes what is underlined, never what is where.
	if got := rowNames(repoRows(t, latest(t, r))); !equal(got, before) {
		t.Fatalf("order after selecting = %v, want the order before it, %v", got, before)
	}
}

// selectIn answers a copy of reg with one workspace selected: its selection
// instant stamped and the registry pointed at it, which is what WSM's
// SetCurrent re-pushes.
func selectIn(reg sidebar.Registry, id ids.WorkspaceID, when *time.Time) sidebar.Registry {
	out := reg
	out.Workspaces = make([]workspacestate.Workspace, len(reg.Workspaces))
	copy(out.Workspaces, reg.Workspaces)
	for i := range out.Workspaces {
		if out.Workspaces[i].ID == id {
			out.Workspaces[i].LastSelectedAt = when
		}
	}
	out.Current = &id
	return out
}

func TestRosterOrdersChildrenTheSameWayWithinTheirParent(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)
	parent := workspace("w-parent", "parent")
	parent = placed(parent, 1)
	childLate := placed(workspace("w-late", "aaa-child"), 3)
	childLate.Parent = &parent.ID
	childEarly := placed(workspace("w-early", "zzz-child"), 2)
	childEarly.Parent = &parent.ID

	// Act.
	r.SetRegistry(registry(parent, childLate, childEarly))

	// Assert: the same rule applies inside the family as outside it.
	rows := repoOpen(t, latest(t, r))
	want := []string{"zzz-child", "aaa-child"}
	if got := rowNames(innerRows(rows[0].GetChildren())); !equal(got, want) {
		t.Fatalf("children order = %v, want %v", got, want)
	}
}

// Every sort answers a copy: the slice belongs to the registry's caller.
func TestTheSortsNeverReorderTheirCallersSlice(t *testing.T) {
	// Arrange: the given order contradicts every sort.
	early, late := placed(workspace("w-early", "early"), 2), placed(workspace("w-late", "late"), 1)
	early.MergedAt, early.BackloggedAt = at(0), at(0)
	late.MergedAt, late.BackloggedAt = at(time.Hour), at(time.Hour)
	workspaces := []workspacestate.Workspace{early, late}
	workspaceName := func(ws workspacestate.Workspace) string { return ws.Name }

	// Act and assert, in sortsACopy.
	t.Run("roster order", func(t *testing.T) {
		sortsACopy(t, sidebar.SortWorkspaces, workspaces, workspaceName)
	})
	t.Run("newest merge first", func(t *testing.T) {
		sortsACopy(t, sidebar.SortMergedNewestFirst, workspaces, workspaceName)
	})
	t.Run("newest hide first", func(t *testing.T) {
		sortsACopy(t, sidebar.SortBackloggedNewestFirst, workspaces, workspaceName)
	})
	t.Run("repositories by place", func(t *testing.T) {
		sortsACopy(t, sidebar.SortRepositories,
			[]workspacestate.Repository{{Name: "early", Place: 2}, {Name: "late", Place: 1}},
			func(repo workspacestate.Repository) string { return repo.Name })
	})
	t.Run("subsections by place", func(t *testing.T) {
		sortsACopy(t, sidebar.SortSubsections,
			[]workspacestate.Subsection{{Name: "early", Place: 2}, {Name: "late", Place: 1}},
			func(sub workspacestate.Subsection) string { return sub.Name })
	})
}

// sortsACopy fails unless SORT puts the second of the two GIVEN first in its
// answer and leaves GIVEN as it stood.
func sortsACopy[T any](t *testing.T, sort func([]T) []T, given []T, name func(T) string) {
	t.Helper()
	first, second := name(given[0]), name(given[1])

	if got := name(sort(given)[0]); got != second {
		t.Fatalf("first = %q, want %q: the sort moved nothing, so this proves nothing", got, second)
	}
	if got := name(given[0]); got != first {
		t.Fatalf("the caller's slice starts with %q, want %q: the sort reordered it", got, first)
	}
}

func TestSortMergedNewestFirstRefusesARowWithNoMergeInstant(t *testing.T) {
	// Arrange.
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a merged row with no merge instant was sorted, not refused")
		}
	}()

	// Act.
	sidebar.SortMergedNewestFirst([]workspacestate.Workspace{workspace("w1", "unmerged")})
}

func TestRosterOrdersRepositorySectionsByPlace(t *testing.T) {
	// Arrange: the name and the slice would both put alpha first.
	r, _ := newResolver(t)
	first := workspacestate.Repository{ID: "repo-2", Dir: "/repos/two", Name: "beta", DefaultBranch: "main", Place: 0}
	reg := registry(workspace("w1", "one"))
	reg.Repositories = []workspacestate.Repository{repo, first}

	// Act.
	r.SetRegistry(reg)

	// Assert.
	sections := latest(t, r).GetRepository().GetSpaces()
	if len(sections) != 2 || sections[0].GetSpace().GetName().GetText() != "beta" {
		t.Fatal("repository sections did not order by place")
	}
}

// equal reports whether two name lists match, in order.
func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// tabIDsOf is the published tab bar's workspace ids and their visibility arm.
func tabIDsOf(roster *frontendv1.WorkspaceRoster) []string {
	out := []string{}
	for _, open := range rosterwalk.WorkspaceRows(roster.GetRepository().GetSpaces()) {
		arm := "drawn"
		switch {
		case open.GetTab().GetFolded() != nil:
			arm = "collapsed"
		case open.GetTab().GetNumbered() == nil:
			arm = "unset"
		}
		out = append(out, open.GetRow().GetWorkspace().GetWorkspace().GetId()+":"+arm)
	}
	return out
}

func TestAMergedWorkspaceHasNoTab(t *testing.T) {
	// Arrange: merged and closed, so it is listed under Recently Merged and
	// is never open.
	r, _ := newResolver(t)
	merged := placed(workspace("w-m", "merged"), 1)
	merged.MergedAt = at(0)
	merged.Finished = true

	// Act.
	r.SetRegistry(registry(merged, placed(workspace("w-a", "a"), 2)))

	// Assert.
	if got := tabIDsOf(latest(t, r)); !equal(got, []string{"w-a:drawn"}) {
		t.Fatalf("tab bar = %v, want only the open workspace's tab", got)
	}
}

// tabsRegistry is one registry holding every kind of tab: drawn, backlogged,
// collapsed and closed, placed out of slice order.
func tabsRegistry() sidebar.Registry {
	folded := workspacestate.Repository{ID: "repo-2", Dir: "/repos/two", Name: "beta", DefaultBranch: "main", Folded: true, Place: 2}
	collapsed := placed(workspace("w-c", "collapsed"), 2)
	collapsed.Repo = folded.ID
	closed := placed(workspace("w-x", "closed"), 4)
	closed.Finished = true
	reg := registry(placed(workspace("w-d", "drawn"), 3), collapsed, closed, placed(backloggedWorkspace("w-h", "hidden"), 1))
	reg.Repositories = append(reg.Repositories, folded)
	return reg
}

func TestTabs(t *testing.T) {
	// Arrange
	reg := tabsRegistry()

	// Act
	got := sidebar.Tabs(withSpaceLeads(reg), dlog.NewTestLogger())

	// Assert: repository by repository; a folded repository's tab withheld as
	// collapsed; hidden and closed workspaces have no tab.
	want := []sidebar.Tab{
		{Workspace: reg.Workspaces[0], Withheld: visibilitystate.Drawn},
		{Workspace: reg.Workspaces[1], Withheld: visibilitystate.WithheldCollapsed},
	}
	if len(got) != len(want) {
		t.Fatalf("Tabs = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Workspace.ID != want[i].Workspace.ID || got[i].Withheld != want[i].Withheld {
			t.Fatalf("Tabs[%d] = (%q, %v), want (%q, %v)", i, got[i].Workspace.ID, got[i].Withheld, want[i].Workspace.ID, want[i].Withheld)
		}
	}
}

func TestTheTabBarIsDrawnFromTabs(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	reg := tabsRegistry()
	var want []string
	for _, tab := range sidebar.Tabs(withSpaceLeads(reg), dlog.NewTestLogger()) {
		want = append(want, string(tab.Workspace.ID)+":"+tab.Withheld.String())
	}

	// Act
	r.SetRegistry(reg)
	liveRegistry(r, reg)

	// Assert
	if got := tabIDsOf(latest(t, r)); !equal(got, want) {
		t.Fatalf("tab bar = %v, want Tabs %v", got, want)
	}
}

func TestSortBackloggedNewestFirstRefusesARowWithNoHideInstant(t *testing.T) {
	// Arrange.
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a backlogged row with no hide instant was sorted, not refused")
		}
	}()

	// Act.
	sidebar.SortBackloggedNewestFirst([]workspacestate.Workspace{workspace("w1", "unstamped")})
}
