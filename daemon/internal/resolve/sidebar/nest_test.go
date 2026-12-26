package sidebar_test

import (
	"slices"
	"strings"
	"testing"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/sidebar"
)

func TestRosterDoesNotNestAWorkspaceUnderTheBranchItWasCutFrom(t *testing.T) {
	// Arrange: cut from another workspace's branch, with no recorded parent,
	// so it merges into the primary branch, not into that workspace.
	r, _ := newResolver(t)
	feature := workspace("w-feature", "feature")
	cut := workspace("w-cut", "cut")
	cut.ParentBranch = feature.Branch

	// Act.
	r.SetRegistry(registry(feature, cut))

	// Assert: a row nests only under the workspace it merges into.
	rows := repoOpen(t, latest(t, r))
	if got := rowNames(innerRows(rows)); !equal(got, []string{"feature", "cut"}) || len(rows[0].GetChildren()) != 0 {
		t.Fatalf("rows = %v, want both at the top level", got)
	}
}

func TestRosterDrawsAWorkspaceWhoseRecordedParentIsNotInTheSectionAtTheTopLevel(t *testing.T) {
	// Arrange: a row can only nest under a row drawn beside it.
	r, _ := newResolver(t)
	absent := ids.WorkspaceID("w-elsewhere")
	child := workspace("w-child", "child")
	child.Parent = &absent

	// Act.
	r.SetRegistry(registry(child))

	// Assert.
	if got := len(repoRows(t, latest(t, r))); got != 1 {
		t.Fatalf("the section drew %d rows, want the child at the top level", got)
	}
}

func TestRosterNestsAGrandchild(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)
	parent := workspace("w-parent", "parent")
	child := workspace("w-child", "child")
	child.Parent = &parent.ID
	grandchild := workspace("w-grandchild", "grandchild")
	grandchild.Parent = &child.ID

	// Act.
	r.SetRegistry(registry(parent, child, grandchild))

	// Assert.
	rows := repoOpen(t, latest(t, r))
	got := rowNames(innerRows(rows[0].GetChildren()[0].GetChildren()))
	if !equal(got, []string{"grandchild"}) {
		t.Fatalf("grandchildren = %v, want the family nested two deep", got)
	}
}

func TestRosterNeverNestsAWorkspaceUnderItself(t *testing.T) {
	// Arrange: a workspace recorded as its own parent is degenerate.
	r, _ := newResolver(t)
	ws := workspace("w-self", "self")
	ws.Parent = &ws.ID

	// Act.
	r.SetRegistry(registry(ws))

	// Assert.
	rows := repoOpen(t, latest(t, r))
	if len(rows) != 1 || len(rows[0].GetChildren()) != 0 {
		t.Fatal("a workspace nested under itself")
	}
}

func TestRosterRecordsACyclingParentChain(t *testing.T) {
	// Arrange: two workspaces each recorded as the other's parent.
	r, surfaces := newResolver(t)
	a := workspace("w-a", "a")
	b := workspace("w-b", "b")
	a.Parent = &b.ID
	b.Parent = &a.ID

	// Act.
	r.SetRegistry(registry(a, b))

	// Assert.
	var warned bool
	for _, rec := range surfaces.Records() {
		if rec.Level == "warn" && rec.Operation == "daemon.sidebar.nest" {
			warned = true
			// The row is named under its own key, never the reserved one.
			if rec.Context["row_workspace"] == nil {
				t.Fatalf("record context = %v, want the row named as row_workspace", rec.Context)
			}
		}
	}
	if !warned {
		t.Fatal("a cycling parent chain was not recorded")
	}
}

func TestRosterStillDrawsACyclingParentChainsRows(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)
	a := workspace("w-a", "a")
	b := workspace("w-b", "b")
	a.Parent = &b.ID
	b.Parent = &a.ID

	// Act.
	r.SetRegistry(registry(a, b))

	// Assert: an ill-formed chain recedes a row to the top level, never
	// drops it.
	rows := repoRows(t, latest(t, r))
	if rowFor(rows, "w-a") == nil || rowFor(rows, "w-b") == nil {
		t.Fatal("a cycling parent chain lost a row")
	}
}

func TestRecentlyMergedIsFlat(t *testing.T) {
	// Arrange: a merged parent and a merged child.
	r, _ := newResolver(t)
	parent := workspace("w-parent", "parent")
	parent.MergedAt = at(0)
	parent.Finished = true
	child := workspace("w-child", "child")
	child.Parent = &parent.ID
	child.MergedAt = at(0)
	child.Finished = true

	// Act.
	r.SetRegistry(registry(parent, child))

	// Assert: a settled merge has no family left to draw.
	rows := mergedRows(t, r)
	if len(rows) != 2 {
		t.Fatalf("the merged section drew %d rows, want both flat", len(rows))
	}
}

// crossRepositoryFamily is a parent of repo with, in order, two children of
// otherRepo and then one of its own repository, all in one registry carrying
// both repositories.
func crossRepositoryFamily() sidebar.Registry {
	parent := placed(workspace("w-p", "parent"), 1)
	first := placed(workspace("w-b1", "beta-one"), 2)
	second := placed(workspace("w-b2", "beta-two"), 3)
	own := placed(workspace("w-a1", "alpha-one"), 4)
	for _, ws := range []*workspacestate.Workspace{&first, &second} {
		ws.Repo, ws.Dir = otherRepo.ID, "/repos/two/"+string(ws.ID)
	}
	for _, ws := range []*workspacestate.Workspace{&first, &second, &own} {
		ws.Parent = &parent.ID
	}
	reg := registry(parent, first, second, own)
	reg.Repositories = append(reg.Repositories, otherRepo)
	return reg
}

func TestRosterNestsAChildOfAnotherRepositoryUnderItsParent(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(crossRepositoryFamily())

	// Assert: the family stays whole in its root's section, and the other
	// repository's section draws none of it.
	sections := latest(t, r).GetRepository().GetSpaces()
	if len(sections) != 2 {
		t.Fatalf("sections = %d, want both repositories", len(sections))
	}
	alpha := rosterwalk.MemberRows(sections[0])
	if len(alpha) != 1 || rowNames(innerRows(alpha))[0] != "parent" {
		t.Fatalf("alpha's rows = %v, want the parent alone at the top level", rowNames(innerRows(alpha)))
	}
	if got := rowNames(innerRows(rosterwalk.OpenFamily(alpha[0]))); !equal(got, []string{"alpha-one", "beta-one", "beta-two"}) {
		t.Fatalf("family = %v, want all three under the parent", got)
	}
	if beta := rosterwalk.MemberRows(sections[1]); len(beta) != 0 {
		t.Fatalf("beta's rows = %v, want none", rowNames(innerRows(beta)))
	}
}

// gammaRepo is a third repository, so a parent can carry two blocks.
var gammaRepo = workspacestate.Repository{ID: "repo-3", Dir: "/repos/three", Name: "gamma", DefaultBranch: "main", Place: 3}

// blockFamily is a parent of repo with, in roster order, a child of
// gammaRepo, a child of otherRepo, a child of its own repository, and a
// second child of gammaRepo, with the arranged block order STORED.
func blockFamily(stored ...viewstate.RepositoryBlock) sidebar.Registry {
	parent := placed(workspace("w-p", "parent"), 1)
	g1 := placed(workspace("w-g1", "gamma-one"), 2)
	b1 := placed(workspace("w-b1", "beta-one"), 3)
	own := placed(workspace("w-a1", "alpha-one"), 4)
	g2 := placed(workspace("w-g2", "gamma-two"), 5)
	for _, ws := range []*workspacestate.Workspace{&g1, &g2} {
		ws.Repo, ws.Dir = gammaRepo.ID, "/repos/three/"+string(ws.ID)
	}
	b1.Repo, b1.Dir = otherRepo.ID, "/repos/two/w-b1"
	for _, ws := range []*workspacestate.Workspace{&g1, &b1, &own, &g2} {
		ws.Parent = &parent.ID
	}
	reg := registry(parent, g1, b1, own, g2)
	reg.Repositories = append(reg.Repositories, otherRepo, gammaRepo)
	reg.RepositoryBlocks = stored
	return reg
}

// blockShape spells ROW's family: its own children, then each block as
// name[rows].
func blockShape(row *frontendv1.RosterOpenRow) []string {
	got := rowNames(innerRows(row.GetChildren()))
	for _, block := range row.GetRepositoryBlocks() {
		got = append(got, block.GetDivider().GetName()+"["+strings.Join(rowNames(innerRows(block.GetRows())), " ")+"]")
	}
	return got
}

func TestRosterGroupsAParentsChildrenIntoRepositoryBlocks(t *testing.T) {
	tests := []struct {
		name   string
		stored []viewstate.RepositoryBlock
		want   []string
	}{
		{name: "own-repository children come first and each other repository is one block in the repositories' order",
			want: []string{"alpha-one", "beta[beta-one]", "gamma[gamma-one gamma-two]"}},
		{name: "the arranged block order wins over the repositories' order",
			stored: []viewstate.RepositoryBlock{{Parent: "w-p", Repo: gammaRepo.ID, Place: 1}, {Parent: "w-p", Repo: otherRepo.ID, Place: 2}},
			want:   []string{"alpha-one", "gamma[gamma-one gamma-two]", "beta[beta-one]"}},
		{name: "another parent's arrangement does not order this parent's blocks",
			stored: []viewstate.RepositoryBlock{{Parent: "w-elsewhere", Repo: gammaRepo.ID, Place: 1}},
			want:   []string{"alpha-one", "beta[beta-one]", "gamma[gamma-one gamma-two]"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)

			// Act.
			r.SetRegistry(blockFamily(tc.stored...))

			// Assert.
			parent := rosterwalk.MemberRows(latest(t, r).GetRepository().GetSpaces()[0])[0]
			if got := blockShape(parent); !equal(got, tc.want) {
				t.Fatalf("family = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestARepositoryBlockNamesItsRepository(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(blockFamily())

	// Assert.
	parent := rosterwalk.MemberRows(latest(t, r).GetRepository().GetSpaces()[0])[0]
	block := parent.GetRepositoryBlocks()[0]
	if got := block.GetRepository().GetId(); got != string(otherRepo.ID) {
		t.Fatalf("block repository = %q, want %q", got, otherRepo.ID)
	}
	if got := block.GetRepository().GetDir(); got != otherRepo.Dir {
		t.Fatalf("block repository dir = %q, want %q", got, otherRepo.Dir)
	}
}

func TestADescendantStandingInForAClosedChildJoinsItsRepositorysBlock(t *testing.T) {
	// Arrange: a closed own-repository child whose open child is of another
	// repository takes its place under the parent.
	r, _ := newResolver(t)
	parent := placed(workspace("w-p", "parent"), 1)
	closedChild := placed(workspace("w-c", "closed"), 2)
	closedChild.Finished = true
	closedChild.Parent = &parent.ID
	grandchild := placed(workspace("w-g", "grandchild"), 3)
	grandchild.Repo, grandchild.Dir = otherRepo.ID, "/repos/two/w-g"
	grandchild.Parent = &closedChild.ID
	reg := registry(parent, closedChild, grandchild)
	reg.Repositories = append(reg.Repositories, otherRepo)

	// Act.
	r.SetRegistry(reg)

	// Assert.
	row := rosterwalk.MemberRows(latest(t, r).GetRepository().GetSpaces()[0])[0]
	if got := blockShape(row); !equal(got, []string{"beta[grandchild]"}) {
		t.Fatalf("family = %q, want the grandchild in beta's block", got)
	}
}

func TestTheTabBarWalksABlockAfterTheOwnRepositoryChildren(t *testing.T) {
	tests := []struct {
		name   string
		stored []viewstate.RepositoryBlock
		want   []string
	}{
		{name: "blocks in the repositories' order", want: []string{"w-p", "w-a1", "w-b1", "w-g1", "w-g2"}},
		{name: "blocks in their arranged order",
			stored: []viewstate.RepositoryBlock{{Parent: "w-p", Repo: gammaRepo.ID, Place: 1}},
			want:   []string{"w-p", "w-a1", "w-g1", "w-g2", "w-b1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			got := sidebar.Tabs(withSpaceLeads(blockFamily(tc.stored...)), dlog.NewTestLogger())

			// Assert.
			var tabs []string
			for _, tab := range got {
				tabs = append(tabs, string(tab.Workspace.ID))
			}
			if !equal(tabs, tc.want) {
				t.Fatalf("tabs = %v, want %v", tabs, tc.want)
			}
		})
	}
}

func TestABlocksRowsAreNumberedAfterTheOwnRepositoryChildren(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(blockFamily())

	// Assert.
	parent := rosterwalk.MemberRows(latest(t, r).GetRepository().GetSpaces()[0])[0]
	var numbers []uint32
	for _, row := range rosterwalk.FlattenOpen([]*frontendv1.RosterOpenRow{parent}) {
		numbers = append(numbers, row.GetTab().GetNumbered().GetNumber())
	}
	if want := []uint32{1, 2, 3, 4, 5}; !slices.Equal(numbers, want) {
		t.Fatalf("numbers in drawn order = %v, want %v", numbers, want)
	}
}

func TestArrangedListsABlocksChildrenAfterTheOwnRepositoryChildren(t *testing.T) {
	// Act.
	got := sidebar.Arranged(blockFamily(viewstate.RepositoryBlock{Parent: "w-p", Repo: gammaRepo.ID, Place: 1}), dlog.NewTestLogger())

	// Assert.
	if shape, want := arrangedShape(got[0]), []string{"lead-repo-1", "w-p(w-a1 w-g1 w-g2 w-b1)"}; !equal(shape, want) {
		t.Fatalf("entries = %v, want %v", shape, want)
	}
}

// foldedBlockFamily is blockFamily with the parent's children folded.
func foldedBlockFamily() sidebar.Registry {
	reg := blockFamily()
	for i := range reg.Workspaces {
		if reg.Workspaces[i].ID == "w-p" {
			reg.Workspaces[i].ChildrenFolded = true
		}
	}
	return reg
}

func TestAFoldedParentsBlockRowsCarryFoldedTabs(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)

	// Act
	r.SetRegistry(foldedBlockFamily())
	liveRegistry(r, foldedBlockFamily())

	// Assert
	parent := rosterwalk.MemberRows(latest(t, r).GetRepository().GetSpaces()[0])[0]
	for _, block := range parent.GetRepositoryBlocks() {
		for _, row := range block.GetRows() {
			if row.GetTab().GetFolded() == nil {
				t.Fatalf("block row %s's tab = %v, want folded", row.GetRow().GetWorkspace().GetWorkspace().GetId(), row.GetTab())
			}
		}
	}
}

func TestARowWhoseOnlyChildrenAreInBlocksCarriesAChildrenFold(t *testing.T) {
	// Arrange: a parent of repo whose one child is of otherRepo.
	r, _ := newResolver(t)
	parent := placed(workspace("w-p", "parent"), 1)
	child := placed(workspace("w-b1", "beta-one"), 2)
	child.Repo, child.Dir, child.Parent = otherRepo.ID, "/repos/two/w-b1", &parent.ID
	reg := registry(parent, child)
	reg.Repositories = append(reg.Repositories, otherRepo)

	// Act
	r.SetRegistry(reg)

	// Assert
	if got := childrenFoldArm(t, r, "w-p"); got != "expanded" {
		t.Fatalf("children fold = %s, want collapsible", got)
	}
}

func TestABlockDividerNamesItsRepositorysMainWorkspace(t *testing.T) {
	tests := []struct {
		name   string
		main   bool
		closed bool
		want   string
	}{
		{name: "a closed main workspace is named, its header drawn whatever its state", main: true, closed: true, want: "w-beta-main"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			reg := blockFamily()
			if tc.main {
				main := placed(workspace("w-beta-main", "main (beta)"), 9)
				main.Repo, main.Dir, main.Finished = otherRepo.ID, otherRepo.Dir, tc.closed
				main.Leads = workspacestate.SpaceRepository
				reg.Workspaces = append(reg.Workspaces, main)
			}

			// Act
			r.SetRegistry(reg)

			// Assert
			parent := rosterwalk.MemberRows(latest(t, r).GetRepository().GetSpaces()[0])[0]
			divider := parent.GetRepositoryBlocks()[0].GetDivider()
			if got := divider.GetMainWorkspace().GetId(); got != tc.want || (tc.want == "") != (divider.MainWorkspace == nil) {
				t.Fatalf("main workspace = %v, want %q", divider.GetMainWorkspace(), tc.want)
			}
		})
	}
}
