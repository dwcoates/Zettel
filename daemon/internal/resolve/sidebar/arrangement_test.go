package sidebar_test

import (
	"strings"
	"testing"

	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/sidebar"
)

// subsection builds one of repo's subsections at PLACE.
func subsection(id, name string, place int64) workspacestate.Subsection {
	return workspacestate.Subsection{ID: ids.SubsectionID(id), Repo: repo.ID, Name: name, Place: place}
}

// in puts WS into subsection SUB.
func in(ws workspacestate.Workspace, sub workspacestate.Subsection) workspacestate.Workspace {
	id := sub.ID
	ws.Subsection = &id
	return ws
}

// arrangedRegistry is the owner's example: three workspaces of one
// repository, the FIRST of them moved into a subsection at the bottom, and a
// second, empty subsection placed BEFORE it.
func arrangedRegistry() sidebar.Registry {
	later := subsection("sub-later", "later", 2)
	empty := subsection("sub-empty", "empty", 1)
	reg := registry(
		in(placed(workspace("w1", "first"), 1), later),
		placed(workspace("w2", "second"), 2),
		placed(workspace("w3", "third"), 3),
	)
	reg.Subsections = []workspacestate.Subsection{later, empty}
	return reg
}

// subsectionNamesOf is SECTION's subsections' labels and row names.
func subsectionNamesOf(section *frontendv1.RosterOpenRow) []string {
	var out []string
	for _, sub := range rosterwalk.MemberSubsections(section) {
		out = append(out, sub.GetSpace().GetName().GetText()+"="+joinNames(rowNames(innerRows(sub.GetChildren()))))
	}
	return out
}

func joinNames(names []string) string {
	out := ""
	for i, name := range names {
		if i > 0 {
			out += ","
		}
		out += name
	}
	return out
}

func TestTheRepositorySectionDrawsSubsectionsWithNoSlotBelowItsRows(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)

	// Act
	r.SetRegistry(arrangedRegistry())

	// Assert
	section := latest(t, r).GetRepository().GetSpaces()[0]
	if got := rowNames(innerRows(rosterwalk.MemberRows(section))); !equal(got, []string{"second", "third"}) {
		t.Fatalf("unsectioned rows = %v, want [second third]", got)
	}
	if got := subsectionNamesOf(section); !equal(got, []string{"empty=", "later=first"}) {
		t.Fatalf("subsections = %v, want the empty one, then later holding first", got)
	}
}

func TestTheTabBarPutsASubsectionWithNoSlotsWorkspacesAfterTheUnsectionedOnes(t *testing.T) {
	// Arrange -- the owner's example: the first workspace, dragged into a
	// subsection at the bottom of its repository, becomes the last tab.
	reg := arrangedRegistry()

	// Act
	got := sidebar.Tabs(withSpaceLeads(reg), dlog.NewTestLogger())

	// Assert
	var ids []string
	for _, tab := range got {
		ids = append(ids, string(tab.Workspace.ID))
	}
	if !equal(ids, []string{"w2", "w3", "w1"}) {
		t.Fatalf("tabs = %v, want [w2 w3 w1]", ids)
	}
}

func TestASubsectionNestsAChildUnderItsParent(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	later := subsection("sub-later", "later", 1)
	parent := in(placed(workspace("w-p", "parent"), 1), later)
	child := in(placed(workspace("w-k", "child"), 2), later)
	child.Parent = &parent.ID
	reg := registry(parent, child)
	reg.Subsections = []workspacestate.Subsection{later}

	// Act
	r.SetRegistry(reg)

	// Assert
	rows := rosterwalk.MemberSpaces(latest(t, r).GetRepository().GetSpaces()[0])[0].GetChildren()
	if len(rows) != 1 || rowNames(innerRows(rows[0].GetChildren())) == nil || rowNames(innerRows(rows[0].GetChildren()))[0] != "child" {
		t.Fatalf("subsection rows = %v, want parent with child nested", rowNames(innerRows(rows)))
	}
}

func TestASubsectionNestsAChildOfAnotherRepositoryUnderItsParent(t *testing.T) {
	// Arrange: the child reads its subsection from its root (wsm's
	// rootSubsectionColumn), a subsection of its parent's repository.
	r, _ := newResolver(t)
	later := subsection("sub-later", "later", 1)
	parent := in(placed(workspace("w-p", "parent"), 1), later)
	child := in(placed(workspace("w-k", "child"), 2), later)
	child.Repo, child.Dir = otherRepo.ID, "/repos/two/w-k"
	child.Parent = &parent.ID
	reg := registry(parent, child)
	reg.Repositories = append(reg.Repositories, otherRepo)
	reg.Subsections = []workspacestate.Subsection{later}

	// Act
	r.SetRegistry(reg)

	// Assert
	rows := rosterwalk.MemberSpaces(latest(t, r).GetRepository().GetSpaces()[0])[0].GetChildren()
	if len(rows) != 1 || !equal(rowNames(innerRows(rosterwalk.OpenFamily(rows[0]))), []string{"child"}) {
		t.Fatalf("subsection rows = %v, want parent with the other repository's child nested", rowNames(innerRows(rows)))
	}
}

func TestSetRegistryRefusesAnArrangementItCannotDraw(t *testing.T) {
	foreign := workspacestate.Subsection{ID: "sub-foreign", Repo: otherRepo.ID, Name: "foreign", Place: 1}
	tests := []struct {
		name    string
		reg     func() sidebar.Registry
		message string
	}{
		{
			name: "a workspace naming a subsection the registry does not carry",
			reg: func() sidebar.Registry {
				return registry(in(placed(workspace("w1", "one"), 1), subsection("sub-gone", "gone", 1)))
			},
			message: "a workspace names a subsection the registry does not carry",
		},
		{
			name: "a child of another repository in its own repository's subsection, not its family's",
			reg: func() sidebar.Registry {
				parent := placed(workspace("w-p", "parent"), 1)
				child := in(placed(workspace("w-k", "child"), 2), foreign)
				child.Repo, child.Dir = otherRepo.ID, "/repos/two/w-k"
				child.Parent = &parent.ID
				reg := registry(parent, child)
				reg.Repositories = append(reg.Repositories, otherRepo)
				reg.Subsections = []workspacestate.Subsection{foreign}
				return reg
			},
			message: "a workspace sits in another repository's subsection",
		},
		{
			name: "a subsection of an unregistered repository",
			reg: func() sidebar.Registry {
				reg := registry()
				reg.Subsections = []workspacestate.Subsection{foreign}
				return reg
			},
			message: "a subsection names a repository the registry does not carry",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, surfaces := newResolver(t)
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("the registry was installed, not refused")
				}
				if _, ok := dlog.FindRecord(surfaces.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.sidebar.set_registry", Message: tt.message}); !ok {
					t.Fatalf("no %q error record: %v", tt.message, surfaces.Records())
				}
			}()

			// Act
			r.SetRegistry(tt.reg())
		})
	}
}

func TestTheTabBarKeepsAFamilyContiguous(t *testing.T) {
	// Arrange: the parent's sibling sits between its children in the registry.
	parent := placed(workspace("w-p", "parent"), 1)
	sibling := placed(workspace("w-s", "sibling"), 2)
	first := placed(workspace("w-k1", "first"), 3)
	first.Parent = &parent.ID
	grandchild := placed(workspace("w-g", "grand"), 4)
	grandchild.Parent = &first.ID
	second := placed(workspace("w-k2", "second"), 5)
	second.Parent = &parent.ID

	// Act
	got := sidebar.Tabs(withSpaceLeads(registry(second, sibling, grandchild, first, parent)), dlog.NewTestLogger())

	// Assert
	var tabs []string
	for _, tab := range got {
		tabs = append(tabs, string(tab.Workspace.ID))
	}
	if !equal(tabs, []string{"w-p", "w-k1", "w-g", "w-k2", "w-s"}) {
		t.Fatalf("tabs = %v, want the family depth-first, then the sibling", tabs)
	}
}

func TestARunOfManyFamiliesIsDrawnInStoredOrder(t *testing.T) {
	// Arrange: a child stored before its parent, and families whose places
	// interleave, in two runs a subsection's header parts from its members.
	sub := workspacestate.Subsection{ID: "sub", Repo: repo.ID, Name: "sub", Place: 9}
	one, two, three := placed(workspace("w-1", "one"), 2), placed(workspace("w-2", "two"), 4), placed(workspace("w-3", "three"), 6)
	oneKid, twoKid := placed(workspace("w-1k", "one's"), 5), placed(workspace("w-2k", "two's"), 1)
	oneKid.Parent, twoKid.Parent = &one.ID, &two.ID
	filedLate, filedEarly := placed(workspace("w-s2", "late"), 8), placed(workspace("w-s1", "early"), 3)
	filedLate.Subsection, filedEarly.Subsection = &sub.ID, &sub.ID
	reg := registry(filedLate, three, twoKid, two, oneKid, one, filedEarly)
	reg.Subsections = []workspacestate.Subsection{sub}

	// Act
	got := sidebar.Tabs(withSpaceLeads(reg), dlog.NewTestLogger())

	// Assert
	var tabs []string
	for _, tab := range got {
		tabs = append(tabs, string(tab.Workspace.ID))
	}
	if want := []string{"w-1", "w-1k", "w-2", "w-2k", "w-3", "w-s1", "w-s2"}; !equal(tabs, want) {
		t.Fatalf("tabs = %v, want %v", tabs, want)
	}
}

// arrangedShape spells an arranged repository's entries: a family as
// root(child child), a subsection as [id: family family].
func arrangedShape(repo sidebar.ArrangedRepository) []string {
	var family func(ws sidebar.ArrangedWorkspace) string
	family = func(ws sidebar.ArrangedWorkspace) string {
		out := string(ws.Workspace.ID)
		if len(ws.Children) == 0 {
			return out
		}
		var kids []string
		for _, child := range ws.Children {
			kids = append(kids, family(child))
		}
		return out + "(" + strings.Join(kids, " ") + ")"
	}
	var out []string
	for _, entry := range repo.Entries {
		if entry.Subsection == nil {
			out = append(out, family(entry.Workspace))
			continue
		}
		parts := []string{string(entry.Subsection.Subsection.ID) + ":"}
		for _, ws := range entry.Subsection.Workspaces {
			parts = append(parts, family(ws))
		}
		out = append(out, "["+strings.Join(parts, " ")+"]")
	}
	return out
}

func TestArrangedListsAnEmptySubsection(t *testing.T) {
	// Arrange
	reg := registry()
	reg.Subsections = []workspacestate.Subsection{subsection("sub-empty", "empty", 1)}

	// Act
	got := sidebar.Arranged(reg, dlog.NewTestLogger())

	// Assert
	if len(got) != 1 || !equal(arrangedShape(got[0]), []string{"lead-repo-1", "[sub-empty:]"}) {
		t.Fatalf("got %+v, want one empty subsection", got)
	}
}

func TestArrangedLeavesOutClosedAndMergedWorkspacesAndHoistsAClosedParentsChildren(t *testing.T) {
	// Arrange
	parent := placed(workspace("w-p", "parent"), 1)
	parent.Finished = true
	child := placed(workspace("w-k", "child"), 2)
	child.Parent = &parent.ID
	merged := placed(workspace("w-m", "merged"), 3)
	merged.MergedAt = at(0)
	merged.Finished = true
	backlogged := placed(backloggedWorkspace("w-h", "hidden"), 4)

	// Act
	got := sidebar.Arranged(registry(parent, child, merged, backlogged), dlog.NewTestLogger())

	// Assert
	if ids := arrangedShape(got[0]); !equal(ids, []string{"lead-repo-1", "w-k", "w-h"}) {
		t.Fatalf("listed = %v, want the hoisted child and the backlogged one", ids)
	}
}

func TestAClosedRowsHoistedChildrenStandWhereItStood(t *testing.T) {
	// Arrange -- a closed root keeps its point among the rows: its open
	// child is drawn there, above the subsection.
	foo := subsection("sub-foo", "foo", 1)
	parent := placed(workspace("w-p", "parent"), 1)
	parent.Finished = true
	child := placed(workspace("w-k", "child"), 4)
	child.Parent = &parent.ID
	reg := registry(parent, child, in(placed(workspace("w-d", "d"), 2), foo), placed(workspace("w-b", "b"), 3))
	reg.Subsections = []workspacestate.Subsection{foo}
	r, _ := newResolver(t)

	// Act
	r.SetRegistry(reg)

	// Assert
	section := latest(t, r).GetRepository().GetSpaces()[0]
	if got, want := entryShape(section), []string{"child", "b", "[foo: d]"}; !equal(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
}

// marked is WS marked a one-shot.
func marked(ws workspacestate.Workspace) workspacestate.Workspace {
	ws.OneShot = true
	return ws
}

// closedWorkspace is WS closed.
func closedWorkspace(ws workspacestate.Workspace) workspacestate.Workspace {
	ws.Finished = true
	return ws
}

// childOf records PARENT as WS's parent.
func childOf(ws, parent workspacestate.Workspace) workspacestate.Workspace {
	ws.Parent = &parent.ID
	return ws
}

func TestAOneShotIsDrawnWhereItIsArranged(t *testing.T) {
	// A one-shot files itself like any other workspace, so its mark draws it
	// in no subsection of its own (owner request, 2026-11-03).
	later := subsection("sub-later", "later", 1)
	cases := []struct {
		name       string
		workspaces []workspacestate.Workspace
		want       []string
	}{
		{
			name:       "a marked workspace in no subsection stays among the unsectioned rows",
			workspaces: []workspacestate.Workspace{marked(placed(workspace("w1", "one"), 1)), in(placed(workspace("w2", "two"), 2), later)},
			want:       []string{"one", "[later: two]"},
		},
		{
			name:       "a marked workspace stays in its named subsection",
			workspaces: []workspacestate.Workspace{placed(workspace("w1", "one"), 1), marked(in(placed(workspace("w2", "two"), 2), later))},
			want:       []string{"one", "[later: two]"},
		},
		{
			name: "a marked child stays nested under its parent where the parent is arranged",
			workspaces: []workspacestate.Workspace{
				in(placed(workspace("w-p", "parent"), 1), later), childOf(marked(in(placed(workspace("w-k", "child"), 2), later)), workspace("w-p", "parent")), placed(workspace("w-b", "bystander"), 3),
			},
			want: []string{"bystander", "[later: parent]"},
		},
		{
			name: "the main workspace's one-shot child is its space's first member",
			workspaces: []workspacestate.Workspace{
				mainWorkspace(placed(workspace("w-m", "main"), 1)), childOf(marked(placed(workspace("w-k", "child"), 2)), workspace("w-m", "main")), placed(workspace("w-b", "bystander"), 3),
			},
			want: []string{"child", "bystander", "[later:]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			reg := registry(tc.workspaces...)
			reg.Subsections = []workspacestate.Subsection{later}

			// Act
			r.SetRegistry(reg)

			// Assert
			if got := entryShape(latest(t, r).GetRepository().GetSpaces()[0]); !equal(got, tc.want) {
				t.Fatalf("entries = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAOneShotKeepsItsMarkWhereverItIsArranged(t *testing.T) {
	oneShots := subsection("sub-one-shots", workspacestate.OneShotsSubsectionName, 1)
	oneShots.OneShots = true
	cases := []struct {
		name       string
		workspaces []workspacestate.Workspace
		subs       []workspacestate.Subsection
		want       []string
	}{
		{
			name:       "filed in the one-shots subsection",
			workspaces: []workspacestate.Workspace{placed(workspace("w-a", "a"), 1), marked(in(placed(workspace("w-s", "shot"), 2), oneShots))},
			subs:       []workspacestate.Subsection{oneShots},
			want:       []string{"a", "[" + workspacestate.OneShotsSubsectionName + ": shot]"},
		},
		{
			name:       "dragged out to the end of the unsectioned rows",
			workspaces: []workspacestate.Workspace{placed(workspace("w-a", "a"), 1), marked(placed(workspace("w-s", "shot"), 2))},
			want:       []string{"a", "shot"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			reg := registry(tc.workspaces...)
			reg.Subsections = tc.subs

			// Act
			r.SetRegistry(reg)

			// Assert: drawn where it is arranged, still marked a one-shot.
			roster := latest(t, r)
			if got := entryShape(roster.GetRepository().GetSpaces()[0]); !equal(got, tc.want) {
				t.Fatalf("entries = %v, want %v", got, tc.want)
			}
			var shot *frontendv1.RosterRow
			for _, open := range rosterwalk.WorkspaceRows(roster.GetRepository().GetSpaces()) {
				if open.GetRow().GetWorkspace().GetWorkspace().GetId() == "w-s" {
					shot = open.GetRow()
				}
			}
			if shot.GetOneShot() == nil {
				t.Fatalf("the one-shot's row = %v, want its one-shot mark", shot)
			}
		})
	}
}

func TestTheMainWorkspacesOneShotChildIsAMemberOfItsRepositorysSpace(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	reg := registry(
		mainWorkspace(placed(workspace("w-m", "main"), 1)),
		childOf(marked(placed(workspace("w-k", "child"), 2)), workspace("w-m", "main")),
	)

	// Act
	r.SetRegistry(reg)

	// Assert
	space := latest(t, r).GetRepository().GetSpaces()[0]
	if got := space.GetRow().GetWorkspace().GetWorkspace().GetId(); got != "w-m" {
		t.Fatalf("the repository's header is %q's row, want the main workspace's", got)
	}
	if got := entryShape(space); !equal(got, []string{"child"}) {
		t.Fatalf("the repository's members = %v, want [child], the main workspace's own child", got)
	}
}

func TestSettingAndClearingTheMarkLeavesTheRowWhereItIsArranged(t *testing.T) {
	// Arrange -- each registry read redraws, and the mark moves nothing.
	later := subsection("sub-later", "later", 1)
	unmarked := in(placed(workspace("w1", "one"), 1), later)
	at := func(ws workspacestate.Workspace) sidebar.Registry {
		reg := registry(ws, placed(workspace("w2", "two"), 2))
		reg.Subsections = []workspacestate.Subsection{later}
		return reg
	}
	r, _ := newResolver(t)
	r.SetRegistry(at(unmarked))

	steps := []struct {
		name string
		reg  sidebar.Registry
	}{
		{name: "setting the mark leaves the row in its subsection", reg: at(marked(unmarked))},
		{name: "clearing the mark leaves the row in its subsection", reg: at(unmarked)},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			// Act
			r.SetRegistry(step.reg)

			// Assert
			if got, want := entryShape(latest(t, r).GetRepository().GetSpaces()[0]), []string{"two", "[later: one]"}; !equal(got, want) {
				t.Fatalf("entries = %v, want %v", got, want)
			}
		})
	}
}

func TestArrangedListsAOneShotWhereItIsArranged(t *testing.T) {
	// Arrange
	later := subsection("sub-later", "later", 1)
	reg := registry(marked(in(placed(workspace("w1", "one"), 1), later)), placed(workspace("w2", "two"), 2))
	reg.Subsections = []workspacestate.Subsection{later}

	// Act
	got := sidebar.Arranged(reg, dlog.NewTestLogger())

	// Assert
	if shape, want := arrangedShape(got[0]), []string{"lead-repo-1", "w2", "[sub-later: w1]"}; !equal(shape, want) {
		t.Fatalf("entries = %v, want %v", shape, want)
	}
}

// mainWorkspace makes WS its repository's main workspace: the worktree whose
// directory is the repository's, which leads the repository's own space
// (workspacestate.Workspace.LeadsRepository).
func mainWorkspace(ws workspacestate.Workspace) workspacestate.Workspace {
	ws.Dir = repo.Dir
	ws.Leads = workspacestate.SpaceRepository
	return ws
}
