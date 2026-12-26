package sidebar_test

import (
	"fmt"
	"maps"
	"testing"
	"time"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/repodivergence"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/state/workspacestate/workspacestatetest"

	"google.golang.org/protobuf/proto"
)

func TestRepoSectionCarriesTheRepositoryJoinKey(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry(workspace("w1", "one")))

	// Assert.
	key := latest(t, r).GetRepository().GetSpaces()[0].GetSpace().GetRepository().GetKey().GetRepository()
	if key.GetId() != string(repo.ID) || key.GetDir() != repo.Dir {
		t.Fatalf("repo key = %v, want the registry's identity and dir", key)
	}
}

func TestRepoSectionDrawsEvenWithNoRows(t *testing.T) {
	// Arrange: a registered repository whose only workspace merged.
	r, _ := newResolver(t)
	merged := workspace("w-merged", "merged")
	merged.MergedAt = at(0)
	merged.Finished = true

	// Act.
	r.SetRegistry(registry(merged))

	// Assert: a section that vanished would make the grouping flicker.
	sections := latest(t, r).GetRepository().GetSpaces()
	if len(sections) != 1 || len(innerRows(rosterwalk.MemberRows(sections[0]))) != 0 {
		t.Fatal("a repository section with no rows did not draw")
	}
}

// TestRepoSectionDrawsForARepositoryWithNoWorkspaceAtAll is the
// just-registered repository: RegisterRepository mints a repository row on its
// own, with nothing under it, and the section is the ONLY thing that says the
// registration worked. It is a different case from the section whose workspaces
// merged -- that one had rows once -- so it gets its own test.
func TestRepoSectionDrawsForARepositoryWithNoWorkspaceAtAll(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry())

	// Assert.
	sections := latest(t, r).GetRepository().GetSpaces()
	if len(sections) != 1 {
		t.Fatalf("the repository view carried %d sections, want the registered repository's own", len(sections))
	}
	if got := sections[0].GetSpace().GetRepository().GetKey().GetRepository().GetId(); got != string(repo.ID) {
		t.Fatalf("section key = %q, want the registered repository %q", got, repo.ID)
	}
	if rows := innerRows(rosterwalk.MemberRows(sections[0])); len(rows) != 0 {
		t.Fatalf("the section drew %d rows, want none", len(rows))
	}
}

func TestTheSplitSectionsComposeTheirHeadings(t *testing.T) {
	tests := []struct {
		name    string
		section func(*frontendv1.RosterPush) *frontendv1.RosterSectionHeader
		want    string
		// wantCount is the header's count, nil for none.
		wantCount *uint32
	}{
		{"the Recently Merged section counts its merges, none here", func(r *frontendv1.RosterPush) *frontendv1.RosterSectionHeader {
			return r.GetRecentlyMerged().GetHeader()
		}, "Recently Merged", ptr(uint32(0))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)

			// Act.
			r.SetRegistry(registry())

			// Assert: the section's one label, and its count.
			header := tt.section(latestPush(t, r))
			if got := header.GetLabel().GetText(); got != tt.want {
				t.Fatalf("heading = %q, want %q", got, tt.want)
			}
			if (header.GetCount() == nil) != (tt.wantCount == nil) || (tt.wantCount != nil && header.GetCount().GetWorkspaces() != *tt.wantCount) {
				t.Fatalf("count = %v, want %v", header.GetCount(), tt.wantCount)
			}
		})
	}
}

// dirsInRoster walks the roster's streams exactly as the sidecar's log
// forwarder does -- the repository sections, the backlog and the
// closed rows, each row and its children -- and then the merged pages, and
// answers every workspace directory it can resolve a ref for.
func dirsInRoster(t *testing.T, r sidebar.Resolver) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, row := range append(rosterwalk.AllRows(latestPush(t, r)), mergedRows(t, r)...) {
		if ref := row.GetWorkspace().GetWorkspace(); ref.GetId() != "" && ref.GetDir() != "" {
			out[ref.GetDir()] = true
		}
	}
	return out
}

// TestEveryRegisteredWorkspaceIsResolvableFromTheRoster pins the guarantee the
// LOG PLANE rests on. The sidecar resolves a record's workspace by walking the
// delivered roster, and a registered workspace the roster does not name is one
// whose file-scoped records fall back to the global sink with
// `forward_undelivered`. So the roster's completeness is not a rendering
// nicety: every registry row must be findable there, whatever state it is in.
func TestEveryRegisteredWorkspaceIsResolvableFromTheRoster(t *testing.T) {
	task := workspacestate.Task{ID: ids.TaskID("task-1"), Title: "the task", CreatedAt: epoch}
	assign := func(ws workspacestate.Workspace) workspacestate.Workspace {
		id := task.ID
		ws.Task = &id
		return ws
	}
	close := func(ws workspacestate.Workspace) workspacestate.Workspace {
		ws.Finished = true
		return ws
	}
	merge := func(ws workspacestate.Workspace) workspacestate.Workspace {
		at := epoch
		ws.MergedAt = &at
		ws.Finished = true
		return ws
	}

	tests := []struct {
		name string
		ws   workspacestate.Workspace
	}{
		{name: "an ordinary open workspace", ws: workspace("w-open", "open")},
		{name: "a workspace assigned to no task", ws: workspace("w-unassigned", "unassigned")},
		{name: "a workspace assigned to a task", ws: assign(workspace("w-assigned", "assigned"))},
		{name: "a closed workspace", ws: close(workspace("w-closed", "closed"))},
		{name: "a merged workspace", ws: merge(workspace("w-merged", "merged"))},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)
			reg := registry(tt.ws)
			reg.Tasks = []workspacestate.Task{task}

			// Act.
			r.SetRegistry(reg)

			// Assert.
			if !dirsInRoster(t, r)[tt.ws.Dir] {
				t.Fatalf("the roster names no ref for %q; its records cannot be forwarded file-scoped", tt.ws.Dir)
			}
		})
	}
}

// The remediation the roster's assertion names is the one the state store's
// own boot check names. A person who meets the violation in either log is told
// the same thing to do about it.
func TestTheRosterAssertionNamesTheSameRemedyAsTheStore(t *testing.T) {
	// Arrange.
	r, surfaces := newResolver(t)
	stray := workspace("w-stray", "stray")
	stray.Repo = ids.RepoID("repo-missing")

	// Act.
	r.SetRegistry(registry(stray))

	// Assert.
	const want = "re-register the workspace's directory, which mints its repository row, or forget the workspace"
	for _, rec := range surfaces.Records() {
		if rec.Operation != "daemon.sidebar.repository_view" || rec.Level != "error" {
			continue
		}
		if rec.Context["remediation"] != want {
			t.Fatalf("remediation = %v, want %q", rec.Context["remediation"], want)
		}
		return
	}
	t.Fatal("the roster recorded no repository-invariant assertion")
}

// With the invariant held, the repo grouping DRAWS EVERY WORKSPACE and records
// nothing. It is the positive half of the assertion above: the drop the
// assertion reports is a defect, so a good registry must never take one.
func TestTheRepoGroupingDrawsEveryWorkspaceOfAGoodRegistry(t *testing.T) {
	// Arrange.
	r, surfaces := newResolver(t)
	one, two, three := workspace("w-1", "one"), workspace("w-2", "two"), workspace("w-3", "three")

	// Act.
	r.SetRegistry(registry(one, two, three))

	// Assert.
	got := rowNames(repoRows(t, latest(t, r)))
	// The order is the roster's own; the subject is that nothing is MISSING.
	if !equal(got, []string{"one", "two", "three"}) {
		t.Fatalf("repo grouping rows = %v, want every workspace", got)
	}
	if hasError(surfaces.Records(), "daemon.sidebar.repository_view") {
		t.Fatal("a good registry recorded a repository-invariant assertion")
	}
}

func TestMergedSectionStatesItsFold(t *testing.T) {
	tests := []struct {
		name          string
		folded        bool
		wantCollapsed bool
	}{
		{"an expanded band", false, false},
		{"a collapsed band", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)
			reg := registry(workspace("w1", "one"))
			reg.View.MergedFolded = tt.folded

			// Act.
			r.SetRegistry(reg)

			// Assert: the arm is always set, and it is the recorded fold.
			section := latestPush(t, r).GetRecentlyMerged()
			if (section.GetCollapsed() != nil) != tt.wantCollapsed || (section.GetExpanded() != nil) == tt.wantCollapsed {
				t.Fatalf("fold = %v, want collapsed=%v", section.GetFold(), tt.wantCollapsed)
			}
		})
	}
}

func TestTheRecentlyMergedHeaderCountsEveryMerge(t *testing.T) {
	// Arrange: two merges, whose rows the section draws, and no queue.
	r, _ := newResolver(t)
	first := workspace("w-a", "a")
	first.MergedAt = at(0)
	first.Finished = true
	second := workspace("w-b", "b")
	second.MergedAt = at(1)
	second.Finished = true

	// Act.
	r.SetRegistry(registry(first, second, workspace("w-live", "live")))

	// Assert: both merges are paged, and the header counts both.
	roster := latestPush(t, r)
	if got := rowNames(mergedRows(t, r)); len(got) != 2 {
		t.Fatalf("merged rows = %v, want both merges", got)
	}
	if got := roster.GetRecentlyMerged().GetHeader(); got.GetCount().GetWorkspaces() != 2 || got.GetLabel().GetText() != sidebar.MergedSectionLabel {
		t.Fatalf("header = %v, want the label and a count of 2", got)
	}
}

// backloggedWorkspace is a registered workspace the user hid at the epoch.
func backloggedWorkspace(id, name string) workspacestate.Workspace {
	return backloggedAt(workspace(id, name), 0)
}

// backloggedAt is WS backlogged D after the epoch: backlogged and its instant, together,
// as wsm records them.
func backloggedAt(ws workspacestate.Workspace, d time.Duration) workspacestate.Workspace {
	ws.Backlogged = true
	ws.BackloggedAt = at(d)
	return ws
}

func TestEveryBacklogRowIsTopLevel(t *testing.T) {
	// Arrange: two backlogged rows, one still naming the other as its
	// parent, as a row the store backlogged before a hide cleared its parent.
	r, _ := newResolver(t)
	parent := backloggedAt(placed(workspace("w-parent", "parent"), 0), 0)
	child := backloggedAt(placed(workspace("w-child", "child"), 1), time.Minute)
	parentID := ids.WorkspaceID("w-parent")
	child.Parent = &parentID

	// Act.
	r.SetRegistry(registry(parent, child))

	// Assert: both rows are listed, the latest hide first; the backlog's
	// rows cannot nest (frontend.v1.RosterBacklogRow is a row alone).
	if got := rowNames(topBacklog(latest(t, r))); !equal(got, []string{"child", "parent"}) {
		t.Fatalf("backlog rows = %v, want child then parent, both top-level", got)
	}
	if got := latest(t, r).GetBacklog().GetHeader().GetCount().GetWorkspaces(); got != 2 {
		t.Fatalf("backlog count = %d, want 2", got)
	}
}

func TestTheBacklogIsOnTheWireWithNothingBacklogged(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry(workspace("w-live", "live")))

	// Assert.
	section := latest(t, r).GetBacklog()
	if section == nil || section.GetHeader() == nil || section.GetFold() == nil {
		t.Fatalf("backlog = %v, want it whole with no rows", section)
	}
	if len(section.GetBacklogRows().GetRows()) != 0 || section.GetHeader().GetCount().GetWorkspaces() != 0 {
		t.Fatalf("backlog = %v, want no rows and a zero count", section)
	}
}

func TestAClosedBackloggedWorkspaceIsInNoSection(t *testing.T) {
	// Arrange: a closed workspace is listed nowhere but recently merged.
	r, _ := newResolver(t)
	closed := backloggedWorkspace("w-closed", "closed")
	closed.Finished = true

	// Act.
	r.SetRegistry(registry(closed, backloggedWorkspace("w-open", "open")))

	// Assert.
	section := latest(t, r).GetBacklog()
	if got := rowNames(topBacklog(latest(t, r))); !equal(got, []string{"open"}) {
		t.Fatalf("backlogged rows = %v, want only the open one", got)
	}
	if got := section.GetHeader().GetCount().GetWorkspaces(); got != 1 {
		t.Fatalf("backlogged count = %d, want 1", got)
	}
}

func TestBacklogStatesItsFold(t *testing.T) {
	tests := []struct {
		name          string
		folded        bool
		wantCollapsed bool
	}{
		{"an expanded section", false, false},
		{"a collapsed section", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)
			reg := registry(backloggedWorkspace("w1", "one"))
			reg.View.BacklogFolded = tt.folded

			// Act.
			r.SetRegistry(reg)

			// Assert: the arm is always set, and it is the recorded fold.
			section := latest(t, r).GetBacklog()
			if (section.GetCollapsed() != nil) != tt.wantCollapsed || (section.GetExpanded() != nil) == tt.wantCollapsed {
				t.Fatalf("fold = %v, want collapsed=%v", section.GetFold(), tt.wantCollapsed)
			}
		})
	}
}

// mergedIn is a workspace of REPOSITORY merged at offset D.
func mergedIn(id string, repository workspacestate.Repository, d time.Duration) workspacestate.Workspace {
	ws := workspace(id, id)
	ws.Repo = repository.ID
	ws.MergedAt = at(d)
	ws.Finished = true
	return ws
}

func TestRecentlyMergedGroupsByRepositoryInTheRepositoryGroupingsOrder(t *testing.T) {
	// Arrange: beta is listed first, alpha's place is first.
	r, _ := newResolver(t)
	reg := twoRepoRegistry(mergedIn("b1", otherRepo, 0), mergedIn("a1", repo, 0))
	reg.Repositories = []workspacestate.Repository{otherRepo, repo}

	// Act.
	r.SetRegistry(reg)

	// Assert.
	groups := latestPush(t, r).GetRecentlyMerged().GetGroups()
	var got []string
	for _, g := range groups {
		got = append(got, g.GetHeader().GetLabel().GetText()+"="+g.GetKey().GetRepository().GetId())
	}
	want := []string{"alpha=" + string(repo.ID), "beta=" + string(otherRepo.ID)}
	if !equal(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
}

func TestRecentlyMergedGroupKeepsTheRepositoryDir(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry(mergedIn("a1", repo, 0)))

	// Assert: the key is the repository section's own join key.
	group := latestPush(t, r).GetRecentlyMerged().GetGroups()[0]
	section := latest(t, r).GetRepository().GetSpaces()[0]
	if !proto.Equal(group.GetKey(), section.GetSpace().GetRepository().GetKey()) {
		t.Fatalf("group key = %v, want the repository section's %v", group.GetKey(), section.GetSpace().GetRepository().GetKey())
	}
}

func TestRecentlyMergedGroupOrdersItsRowsByMergeTime(t *testing.T) {
	// Arrange: the later merge holds the later place.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry(placed(mergedIn("older", repo, 0), 1), placed(mergedIn("newer", repo, time.Minute), 2)))

	// Assert: the latest merge first (owner request, 2026-10-13).
	got := rowNames(mergedRows(t, r))
	if !equal(got, []string{"newer", "older"}) {
		t.Fatalf("group rows = %v, want the latest merge first", got)
	}
}

func TestRecentlyMergedLeavesARepositoryWithNoMergeWithoutAGroup(t *testing.T) {
	// Arrange: beta has only a live workspace.
	r, _ := newResolver(t)
	live := workspace("b-live", "b-live")
	live.Repo = otherRepo.ID
	reg := twoRepoRegistry(live, mergedIn("a1", repo, 0))

	// Act.
	r.SetRegistry(reg)

	// Assert.
	groups := latestPush(t, r).GetRecentlyMerged().GetGroups()
	if len(groups) != 1 || groups[0].GetKey().GetRepository().GetId() != string(repo.ID) {
		t.Fatalf("groups = %v, want only alpha's", groups)
	}
}

func TestRecentlyMergedKeepsACollapsedRepositorysRowsOnTheWire(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)
	reg := registry(mergedIn("a1", repo, 0))
	reg.Repositories[0].Folded = true

	// Act.
	r.SetRegistry(reg)

	// Assert.
	if got := rowNames(mergedRows(t, r)); !equal(got, []string{"a1"}) {
		t.Fatalf("merged rows = %v, want the collapsed repository's merge still carried", got)
	}
}

func TestRecentlyMergedRecordsAMergeNamingAnUnregisteredRepository(t *testing.T) {
	// Arrange.
	r, surfaces := newResolver(t)
	stray := mergedIn("stray", workspacestate.Repository{ID: ids.RepoID("repo-missing")}, 0)

	// Act.
	r.SetRegistry(registry(stray, mergedIn("a1", repo, 0)))

	// Assert: recorded once with its diagnosis, and the band keeps the rest.
	var found []dlog.Record
	for _, rec := range surfaces.Records() {
		if rec.Level == "error" && rec.Operation == "daemon.sidebar.merged_section" {
			found = append(found, rec)
		}
	}
	if len(found) != 1 || found[0].Context["repo_id"] != "repo-missing" || found[0].Context["workspaces"] != 1 {
		t.Fatalf("records = %v, want one naming repo-missing and its 1 workspace", found)
	}
	if got := rowNames(mergedRows(t, r)); !equal(got, []string{"a1"}) {
		t.Fatalf("merged rows = %v, want the registered repository's merge", got)
	}
}

func TestRepoSectionNeverMeasuredIsPending(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry())

	// Assert.
	divergence := latest(t, r).GetRepository().GetSpaces()[0].GetSpace().GetRepository().GetDivergence()
	if divergence.GetPending() == nil {
		t.Fatalf("divergence = %v, want the pending arm", divergence)
	}
}

func TestRepoSectionDrawsItsDivergenceMeasure(t *testing.T) {
	tests := []struct {
		name    string
		measure repodivergence.Measure
		want    *frontendv1.RosterRepoDivergence
	}{
		{
			name:    "counted",
			measure: repodivergence.Counted{Branch: "master", Upstream: "origin/master", Ahead: 3, Behind: 9},
			want: &frontendv1.RosterRepoDivergence{State: &frontendv1.RosterRepoDivergence_Counted{
				Counted: &frontendv1.RosterRepoDivergenceCounted{Branch: "master", Upstream: "origin/master", Ahead: 3, Behind: 9}}},
		},
		{
			name:    "no upstream",
			measure: repodivergence.NoUpstream{Branch: "main"},
			want: &frontendv1.RosterRepoDivergence{State: &frontendv1.RosterRepoDivergence_NoUpstream{
				NoUpstream: &frontendv1.RosterRepoDivergenceNoUpstream{Branch: "main"}}},
		},
		{
			name:    "failed",
			measure: repodivergence.Failed{Reason: "fetching origin failed: offline"},
			want: &frontendv1.RosterRepoDivergence{State: &frontendv1.RosterRepoDivergence_Failed{
				Failed: &frontendv1.RosterRepoDivergenceFailed{Reason: "fetching origin failed: offline"}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)
			r.SetRegistry(registry())

			// Act.
			r.SetRepoDivergence(repo.ID, tc.measure)

			// Assert: the measure is pushed on its own, not on the next registry.
			got := latest(t, r).GetRepository().GetSpaces()[0].GetSpace().GetRepository().GetDivergence()
			if !proto.Equal(got, tc.want) {
				t.Fatalf("divergence = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRepoDivergenceMeasuredBeforeTheRegistryIsDrawnOnceItArrives(t *testing.T) {
	// Arrange: the startup sweep can finish before the first registry.
	r, _ := newResolver(t)
	r.SetRepoDivergence(repo.ID, repodivergence.NoUpstream{Branch: "main"})

	// Act.
	r.SetRegistry(registry())

	// Assert.
	if got := latest(t, r).GetRepository().GetSpaces()[0].GetSpace().GetRepository().GetDivergence().GetNoUpstream().GetBranch(); got != "main" {
		t.Fatalf("no-upstream branch = %q, want the measure taken before the registry", got)
	}
}

func TestRepoDivergenceRefusesAMissingMeasure(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)
	r.SetRegistry(registry())
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a nil measure was accepted; it is a caller's broken invariant")
		}
	}()

	// Act.
	r.SetRepoDivergence(repo.ID, nil)
}

func TestTheBacklogIsLabelledBacklog(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry(backloggedWorkspace("w-hidden", "hidden")))

	// Assert.
	if got := latest(t, r).GetBacklog().GetHeader().GetLabel().GetText(); got != "Backlog" {
		t.Fatalf("backlogged label = %q, want %q", got, "Backlog")
	}
}

func TestABackloggedRowCountsFromItsLastTurnEndAsAnOpenRowDoes(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)
	ws := backloggedAt(workspace("w1", "one"), time.Hour)
	ended := at(time.Minute)
	ws.LastTurnEndedAt = ended

	// Act.
	r.SetRegistry(registry(ws))

	// Assert: the standard row's column (A17), never the hide.
	got := topBacklog(latest(t, r))[0].GetWhen().GetNoTurnRunning()
	if got == nil || got.GetLastTurnEndedAtMs() != ended.UnixMilli() {
		t.Fatalf("when = %v, want the last turn's end", topBacklog(latest(t, r))[0].GetWhen())
	}
}

func TestAMergedBackloggedRowCountsFromItsMerge(t *testing.T) {
	// Arrange: merged wins over backlogged, as it files under Recently Merged.
	r, _ := newResolver(t)
	ws := backloggedAt(workspace("w1", "one"), time.Hour)
	ws.MergedAt = at(2 * time.Hour)
	ws.Finished = true

	// Act.
	r.SetRegistry(registry(ws))

	// Assert.
	rows := mergedRows(t, r)
	if len(rows) != 1 || rows[0].GetWhen().GetMerged() == nil {
		t.Fatalf("merged rows = %v, want one counting from its merge", rows)
	}
}

func TestTheOpenSectionIsLabelledOpen(t *testing.T) {
	// Arrange.
	r, _ := newResolver(t)

	// Act.
	r.SetRegistry(registry(workspace("w1", "one")))

	// Assert.
	if got := latest(t, r).GetOpen().GetLabel().GetText(); got != "Open" {
		t.Fatalf("open label = %q, want %q", got, "Open")
	}
}

func TestOpenSectionStatesItsFold(t *testing.T) {
	tests := []struct {
		name          string
		folded        bool
		wantCollapsed bool
	}{
		{"an expanded section", false, false},
		{"a collapsed section", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)
			reg := registry(workspace("w1", "one"))
			reg.View.OpenFolded = tt.folded

			// Act.
			r.SetRegistry(reg)

			// Assert: the arm is always set, and it is the recorded fold.
			section := latest(t, r).GetOpen()
			if (section.GetCollapsed() != nil) != tt.wantCollapsed || (section.GetExpanded() != nil) == tt.wantCollapsed {
				t.Fatalf("fold = %v, want collapsed=%v", section.GetFold(), tt.wantCollapsed)
			}
		})
	}
}

func TestTheOpenCountCountsTheRowsTheOpenSectionLists(t *testing.T) {
	// Arrange: a family of two, a workspace in another repository, a closed
	// one, a backlogged one and a merged one.
	r, _ := newResolver(t)
	parent := workspace("w-parent", "parent")
	child := workspace("w-child", "child")
	child.Parent = &parent.ID
	other := workspace("w-other", "other")
	other.Repo = otherRepo.ID
	closed := workspace("w-closed", "closed")
	closed.Finished = true
	merged := workspace("w-merged", "merged")
	merged.MergedAt = at(0)
	merged.Finished = true
	reg := twoRepoRegistry(parent, child, other, closed, backloggedWorkspace("w-hidden", "hidden"), merged)

	// Act.
	r.SetRegistry(reg)

	// Assert: the nested child counts; the closed, backlogged and merged do not.
	if got := latest(t, r).GetRepository().GetOpenCount().GetWorkspaces(); got != 3 {
		t.Fatalf("open count = %d, want 3", got)
	}
}

func TestTheOpenCountsUnfoldedIsTheSumOfTheSectionsUnfolded(t *testing.T) {
	// Arrange: a folded repository section's rows are listed but folded.
	r, _ := newResolver(t)
	reg := twoRepoRegistry(workspace("w1", "one"), func() workspacestate.Workspace {
		ws := workspace("w2", "two")
		ws.Repo = otherRepo.ID
		return ws
	}())
	reg.Repositories[1].Folded = true

	// Act.
	r.SetRegistry(reg)
	liveRegistry(r, reg)

	// Assert.
	view := latest(t, r).GetRepository()
	var sum uint32
	for _, section := range view.GetSpaces() {
		sum += spaceCount(section).GetUnfolded()
	}
	if got := view.GetOpenCount().GetUnfolded(); got != sum || got != 1 {
		t.Fatalf("open unfolded = %d, want the sections' sum %d (1)", got, sum)
	}
}

func TestTheOpenSectionsOwnFoldMovesNoCount(t *testing.T) {
	// Arrange: the Open section folds sidebar rows only, never a tab.
	r, _ := newResolver(t)
	reg := registry(workspace("w1", "one"), workspace("w2", "two"))
	reg.View.OpenFolded = true

	// Act.
	r.SetRegistry(reg)

	// Assert.
	count := latest(t, r).GetRepository().GetOpenCount()
	if count.GetWorkspaces() != 2 || count.GetUnfolded() != 2 {
		t.Fatalf("open count = %v, want 2 unfolded of 2", count)
	}
}

func TestAFoldIndicatorCountsOnlyTheWorkspacesItsFoldHides(t *testing.T) {
	child := func(id, name string, parent ids.WorkspaceID) workspacestate.Workspace {
		ws := workspace(id, name)
		ws.Parent = &parent
		return ws
	}
	foldedParent := func() workspacestate.Workspace {
		parent := workspace("w-p", "parent")
		parent.ChildrenFolded = true
		return parent
	}
	foldedSub := func() workspacestate.Subsection {
		sub := subsection("sub", "sub", 1)
		sub.Folded = true
		return sub
	}
	tests := []struct {
		name    string
		reg     func() sidebar.Registry
		working []ids.WorkspaceID
		// wantRepo, wantSub and wantParent are each box's indicator, 0 for
		// none; wantSub is read only when the section has a subsection, and
		// wantParent only when it holds w-p.
		wantRepo, wantSub, wantParent uint32
	}{
		{
			name: "an empty folded subsection draws none",
			reg: func() sidebar.Registry {
				reg := registry(workspace("w1", "one"))
				reg.Subsections = []workspacestate.Subsection{foldedSub()}
				return reg
			},
		},
		{
			name: "a folded parent whose children are all visible draws none",
			reg: func() sidebar.Registry {
				return registry(foldedParent(), child("w-a", "a", "w-p"), child("w-b", "b", "w-p"))
			},
			working: []ids.WorkspaceID{"w-a", "w-b"},
		},
		{
			name: "a folded parent with two of three children visible hides one",
			reg: func() sidebar.Registry {
				return registry(foldedParent(), child("w-a", "a", "w-p"), child("w-b", "b", "w-p"), child("w-c", "c", "w-p"))
			},
			working:    []ids.WorkspaceID{"w-a", "w-b"},
			wantParent: 1,
		},
		{
			name: "a folded parent counts its hidden grandchild",
			reg: func() sidebar.Registry {
				return registry(foldedParent(), child("w-a", "a", "w-p"), child("w-b", "b", "w-p"), child("w-c", "c", "w-p"),
					child("w-d", "d", "w-c"))
			},
			working:    []ids.WorkspaceID{"w-a", "w-b"},
			wantParent: 2,
		},
		{
			name: "an expanded parent draws none",
			reg: func() sidebar.Registry {
				return registry(workspace("w-p", "parent"), child("w-a", "a", "w-p"))
			},
		},
		{
			name: "a folded subsection counts its hidden members",
			reg: func() sidebar.Registry {
				reg := registry(in(workspace("w1", "one"), foldedSub()), in(workspace("w2", "two"), foldedSub()), workspace("w3", "three"))
				reg.Subsections = []workspacestate.Subsection{foldedSub()}
				return reg
			},
			working: []ids.WorkspaceID{"w1"},
			wantSub: 1,
		},
		{
			name: "a folded subsection whose members are all visible draws none",
			reg: func() sidebar.Registry {
				reg := registry(in(workspace("w1", "one"), foldedSub()))
				reg.Subsections = []workspacestate.Subsection{foldedSub()}
				return reg
			},
			working: []ids.WorkspaceID{"w1"},
		},
		{
			name: "a folded repository counts its hidden workspaces at every depth",
			reg: func() sidebar.Registry {
				reg := registry(workspace("w-p", "parent"), child("w-a", "a", "w-p"), child("w-b", "b", "w-p"), workspace("w1", "one"))
				reg.Repositories[0].Folded = true
				return reg
			},
			working:  []ids.WorkspaceID{"w1"},
			wantRepo: 3,
		},
		{
			name: "a folded repository whose workspaces are all visible draws none",
			reg: func() sidebar.Registry {
				reg := registry(workspace("w1", "one"), workspace("w2", "two"))
				reg.Repositories[0].Folded = true
				return reg
			},
			working: []ids.WorkspaceID{"w1", "w2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r := arrange(t)
			r.SetRegistry(tt.reg())
			liveRegistry(r, tt.reg())

			// Act.
			for _, ws := range tt.working {
				working(r, ws)
			}

			// Assert.
			section := latest(t, r).GetRepository().GetSpaces()[0]
			if got := section.GetFoldHides().GetWorkspaces(); got != tt.wantRepo {
				t.Errorf("repository fold indicator = %d, want %d", got, tt.wantRepo)
			}
			for _, sub := range rosterwalk.MemberSubsections(section) {
				if got := sub.GetFoldHides().GetWorkspaces(); got != tt.wantSub {
					t.Errorf("subsection fold indicator = %d, want %d", got, tt.wantSub)
				}
			}
			for _, row := range rosterwalk.WorkspaceRows(section.GetChildren()) {
				want := uint32(0)
				if row.GetRow().GetWorkspace().GetWorkspace().GetId() == "w-p" {
					want = tt.wantParent
				}
				if got := row.GetFoldHides().GetWorkspaces(); got != want {
					t.Errorf("row %s fold indicator = %d, want %d", row.GetRow().GetWorkspace().GetWorkspace().GetId(), got, want)
				}
			}
		})
	}
}

// countText is COUNT as "unfolded/workspaces".
func countText(count *frontendv1.RosterOpenCount) string {
	return fmt.Sprintf("%d/%d", count.GetUnfolded(), count.GetWorkspaces())
}

func TestOpenCountPanicsOnARowWithNoTabArm(t *testing.T) {
	// Arrange: a row the resolver never numbered.
	row := &frontendv1.RosterOpenRow{Tab: &frontendv1.RosterOpenRowTab{}}

	// Act.
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("openCount counted a row with no tab arm, want a panic")
		}
	}()
	sidebar.OpenCount([]*frontendv1.RosterOpenRow{row})
}

func TestOpenCountLeavesOutOfUnfoldedOnlyTheRowsAFoldHides(t *testing.T) {
	folded := &frontendv1.RosterOpenRowTab{Tab: &frontendv1.RosterOpenRowTab_Folded{Folded: &frontendv1.RosterOpenRowTabFolded{}}}
	tests := []struct {
		name  string
		cover *frontendv1.RosterOpenRowFoldCover
		want  string
	}{
		{name: "a folded tab no fold covers is unfolded", want: "1/1",
			cover: &frontendv1.RosterOpenRowFoldCover{Cover: &frontendv1.RosterOpenRowFoldCover_Uncovered{Uncovered: &frontendv1.RosterOpenRowFoldCoverUncovered{}}}},
		{name: "a folded tab a fold hides is not", want: "0/1",
			cover: &frontendv1.RosterOpenRowFoldCover{Cover: &frontendv1.RosterOpenRowFoldCover_Hidden{Hidden: &frontendv1.RosterOpenRowFoldCoverHidden{}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := sidebar.OpenCount([]*frontendv1.RosterOpenRow{{Tab: folded, FoldCover: tt.cover}})

			// Assert
			if countText(got) != tt.want {
				t.Fatalf("open count = %s, want %s", countText(got), tt.want)
			}
		})
	}
}

func TestOpenCountPanicsOnAFoldedRowWithNoFoldCoverArm(t *testing.T) {
	// Arrange: a row the resolver never stated a cover for.
	row := &frontendv1.RosterOpenRow{Tab: &frontendv1.RosterOpenRowTab{Tab: &frontendv1.RosterOpenRowTab_Folded{Folded: &frontendv1.RosterOpenRowTabFolded{}}}}

	// Act.
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("openCount counted a folded row with no fold cover arm, want a panic")
		}
	}()
	sidebar.OpenCount([]*frontendv1.RosterOpenRow{row})
}

func TestAWaitingMergeIsCountedHiddenOnlyUnderAFold(t *testing.T) {
	tests := []struct {
		name   string
		folded bool
		// wantCount is the Open heading's "unfolded/workspaces".
		wantCount  string
		wantHidden uint32
	}{
		{name: "no fold covers it, so its queue hides nothing", wantCount: "1/1", wantHidden: 0},
		{name: "its folded merge queue hides it", folded: true, wantCount: "0/1", wantHidden: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: one workspace, its merge waiting in line.
			reg := registry(workspace(string(theWS), "one"))
			reg = withSpaceLeads(reg)
			for i := range reg.Workspaces {
				if reg.Workspaces[i].ID == workspacestatetest.MergeQueueLeadID(reg.Repositories[0].ID) {
					reg.Workspaces[i].ChildrenFolded = tt.folded
				}
			}
			r := arrange(t)
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{Repository: reg.Repositories[0].ID, Line: []sidebar.QueueEntry{{Workspace: theWS}}})
			r.SetRegistry(reg)
			liveRegistry(r, reg)

			// Act.
			r.SetMerge(theWS, mergefacts.MergeFacts{State: "queued", Step: mergefacts.StepEnqueued, QueuePlace: 1, QueueWaiting: 1})

			// Assert.
			roster := latest(t, r)
			queue := queueSpaceOf(t, roster)
			if got := queue.GetSpace().GetMergeQueue().GetCount().GetHidden(); got != tt.wantHidden {
				t.Errorf("merge queue header hidden = %d, want %d", got, tt.wantHidden)
			}
			if got := queue.GetFoldHides().GetWorkspaces(); got != tt.wantHidden {
				t.Errorf("merge queue fold indicator = %d, want %d", got, tt.wantHidden)
			}
			waiting := openRowOf(t, roster, theWS)
			if waiting.GetTab().GetFolded() == nil {
				t.Errorf("waiting merge's tab = %v, want folded", waiting.GetTab())
			}
			if got := countText(roster.GetRepository().GetOpenCount()); got != tt.wantCount {
				t.Errorf("open count = %s, want %s", got, tt.wantCount)
			}
		})
	}
}

// foldArms is SPACE's own fold arm, then each subsection's, as "expanded",
// "collapsed", or "none" for a space with no member.
func foldArms(space *frontendv1.RosterOpenRow) []string {
	arm := func(row *frontendv1.RosterOpenRow) string {
		switch fold := row.GetChildrenFold(); {
		case fold == nil:
			return "none"
		case fold.GetCollapsed() != nil:
			return "collapsed"
		case fold.GetExpanded() != nil:
			return "expanded"
		default:
			return "unset"
		}
	}
	out := []string{arm(space)}
	for _, sub := range rosterwalk.MemberSubsections(space) {
		out = append(out, arm(sub))
	}
	return out
}

func TestEverySpacesFoldIsItsLeadsChildrenFoldWhateverIsCurrent(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(reg *sidebar.Registry)
		// want is the repository's arm, then the empty subsection's when it is
		// drawn, then later's.
		want []string
	}{
		{name: "nothing is current", arrange: func(*sidebar.Registry) {}, want: []string{"expanded", "none", "expanded"}},
		{
			name:    "the current workspace sits in no subsection",
			arrange: func(reg *sidebar.Registry) { current := ids.WorkspaceID("w2"); reg.Current = &current },
			want:    []string{"expanded", "none", "expanded"},
		},
		{
			name:    "a folded repository's own fold is collapsed and its subsections keep theirs",
			arrange: func(reg *sidebar.Registry) { reg.Repositories[0].Folded = true },
			// The empty subsection has no visible member, so a folded
			// repository does not draw it.
			want: []string{"collapsed", "expanded"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			reg := arrangedRegistry()
			tt.arrange(&reg)

			// Act
			r.SetRegistry(reg)

			// Assert
			if got := foldArms(latest(t, r).GetRepository().GetSpaces()[0]); !equal(got, tt.want) {
				t.Fatalf("fold arms = %v, want %v", got, tt.want)
			}
		})
	}
}

// queueView is a registry carrying WS across the fixture repository and
// otherRepo.
func queueView(ws ...workspacestate.Workspace) sidebar.Registry {
	return twoRepoRegistry(ws...)
}

// inLine is a line of sync merges, each running in and credited to its own
// workspace, front first; the front is admitted.
func inLine(ws ...ids.WorkspaceID) []sidebar.QueueEntry {
	out := make([]sidebar.QueueEntry, 0, len(ws))
	for i, w := range ws {
		out = append(out, sidebar.QueueEntry{Workspace: w, Admitted: i == 0})
	}
	return out
}

// pausedBy is a pause record the user wrote at epoch.
func pausedBy() *mergestate.MergeQueuePause {
	return &mergestate.MergeQueuePause{At: epoch, By: mergestate.MergeQueuePauser{Kind: mergestate.MergeQueuePauserUser}}
}

func TestAQueuedMergeLeavesTheOpenCountsAlone(t *testing.T) {
	// Arrange: two merges on the fixture repository's queue, one on
	// otherRepo's.
	r, _ := newResolver(t)
	other := workspace("w-other", "other")
	other.Repo = otherRepo.ID
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Workspaces: []ids.WorkspaceID{"w1", "w2"}, Line: inLine("w1", "w2")})
	r.SetMergeQueue(mergestate.RepoKey("/repos/two/.git"), sidebar.MergeQueue{Workspaces: []ids.WorkspaceID{"w-other"}, Line: inLine("w-other")})

	// Act.
	r.SetRegistry(queueView(workspace("w1", "one"), workspace("w2", "two"), workspace("w3", "three"), other))

	// Assert: Recently Merged counts no merge, and the repository section and
	// the open count still count the open workspaces.
	roster := latestPush(t, r)
	if got := roster.GetRecentlyMerged().GetHeader().GetCount(); got.GetWorkspaces() != 0 || got == nil {
		t.Fatalf("merged header count = %v, want set to 0", got)
	}
	if got := spaceCount(roster.GetWorkspaces().GetRepository().GetSpaces()[0]).GetWorkspaces(); got != 3 {
		t.Fatalf("repository's count = %d, want its 3 open workspaces", got)
	}
	if got := roster.GetWorkspaces().GetRepository().GetOpenCount().GetWorkspaces(); got != 4 {
		t.Fatalf("open count = %d, want the 4 open workspaces", got)
	}
}

func TestAMergeInLineTheRegistryDoesNotCarryIsRecorded(t *testing.T) {
	// Arrange.
	r, logs := newResolver(t)
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: inLine("w-gone", "w1")})

	// Act.
	r.SetRegistry(queueView(workspace("w1", "one")))

	// Assert.
	if !hasError(logs.Records(), "daemon.sidebar.queue_lines") {
		t.Fatal("the unregistered merge in line was not recorded at error")
	}
}

func TestTwoQueuesOfOneRepositoryAreRecorded(t *testing.T) {
	// Arrange.
	r, logs := newResolver(t)
	r.SetMergeQueue(mergestate.RepoKey("/a/.git"), sidebar.MergeQueue{Line: inLine("w1")})
	second := inLine("w2")
	second[0].Admitted = false
	r.SetMergeQueue(mergestate.RepoKey("/b/.git"), sidebar.MergeQueue{Line: second})

	// Act.
	r.SetRegistry(queueView(workspace("w1", "one"), workspace("w2", "two")))

	// Assert.
	if !hasError(logs.Records(), "daemon.sidebar.queue_lines") {
		t.Fatal("two queues of one repository were not recorded at error")
	}
}

func TestAGithubStandingOfAWorkspaceNotInTheRegistryIsRecorded(t *testing.T) {
	// Arrange
	r, log := newResolver(t)
	r.SetGithubQueue([]sidebar.GithubQueueEntry{{Workspace: "gone", Place: 1, Total: 1}})

	// Act
	r.SetRegistry(queueView(workspace("w1", "one")))

	// Assert
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.sidebar.queue_lines",
		Message: "a workspace standing in a GitHub merge queue is not in the registry, so it is not drawn"}); !ok {
		t.Fatalf("no error record of the unregistered standing")
	}
}

func TestEveryBandSectionStatesItsHeight(t *testing.T) {
	tests := []struct {
		name string
		set  func(*viewstate.SidebarView, viewstate.SectionHeight)
		read func(t *testing.T, r sidebar.Resolver) (fitted bool, lines uint32, sized bool)
	}{
		{
			name: "recently merged",
			set:  func(v *viewstate.SidebarView, h viewstate.SectionHeight) { v.MergedHeight = h },
			read: func(t *testing.T, r sidebar.Resolver) (bool, uint32, bool) {
				s := latestPush(t, r).GetRecentlyMerged()
				return s.GetFitted() != nil, s.GetSized().GetLines(), s.GetSized() != nil
			},
		},
		{
			name: "hidden",
			set:  func(v *viewstate.SidebarView, h viewstate.SectionHeight) { v.BacklogHeight = h },
			read: func(t *testing.T, r sidebar.Resolver) (bool, uint32, bool) {
				s := latest(t, r).GetBacklog()
				return s.GetFitted() != nil, s.GetSized().GetLines(), s.GetSized() != nil
			},
		},
	}
	heights := []struct {
		name   string
		height viewstate.SectionHeight
	}{{"fitted", viewstate.FittedHeight()}, {"sized to none", viewstate.SizedHeight(0)}, {"sized to eight", viewstate.SizedHeight(8)}}
	for _, tt := range tests {
		for _, h := range heights {
			t.Run(tt.name+" "+h.name, func(t *testing.T) {
				// Arrange.
				r, _ := newResolver(t)
				reg := registry(workspace("w1", "one"))
				tt.set(&reg.View, h.height)

				// Act.
				r.SetRegistry(reg)

				// Assert: exactly one arm is set, and it is the recorded height.
				fitted, lines, sized := tt.read(t, r)
				wantLines, wantSized := h.height.Lines()
				if fitted == sized || sized != wantSized || lines != wantLines {
					t.Fatalf("height = fitted %v, sized %v (%d lines); want sized %v (%d lines)", fitted, sized, lines, wantSized, wantLines)
				}
			})
		}
	}
}

// A broken hold is a fact of the queue the roster took, recorded once when
// the queue first holds it, never again for each render or republish of the
// same pair.
func TestABrokenHoldIsRecordedOncePerHold(t *testing.T) {
	deploying := &sidebar.QueueEntry{Workspace: "w-landed", Admitted: true}
	broken := func(front ids.WorkspaceID) sidebar.MergeQueue {
		return sidebar.MergeQueue{Deploying: deploying, Workspaces: []ids.WorkspaceID{"w2", "w3"}, Line: inLine(front)}
	}
	cleared := sidebar.MergeQueue{Workspaces: []ids.WorkspaceID{"w2", "w3"}, Line: inLine("w2")}
	held := sidebar.MergeQueue{Deploying: deploying, Workspaces: []ids.WorkspaceID{"w2"}, Line: []sidebar.QueueEntry{{Workspace: "w2"}}}
	tests := []struct {
		name   string
		queues []sidebar.MergeQueue
		want   map[string]int
	}{
		{name: "the same broken hold republished and redrawn is recorded once",
			queues: []sidebar.MergeQueue{broken("w2"), broken("w2"), broken("w2")},
			want:   map[string]int{"w2": 1}},
		{name: "a different admitted front behind the same deploying merge is recorded again",
			queues: []sidebar.MergeQueue{broken("w2"), broken("w3")},
			want:   map[string]int{"w2": 1, "w3": 1}},
		{name: "the same broken hold returning after it cleared is recorded again",
			queues: []sidebar.MergeQueue{broken("w2"), cleared, broken("w2")},
			want:   map[string]int{"w2": 2}},
		{name: "a queue holding its head records nothing",
			queues: []sidebar.MergeQueue{held, held},
			want:   map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, logs := newResolver(t)
			view := queueView(workspace("w-landed", "landed"), workspace("w2", "two"), workspace("w3", "three"))

			// Act
			for _, q := range tt.queues {
				r.SetMergeQueue(theRepo, q)
				r.SetRegistry(view)
				renderAgain(r)
			}

			// Assert
			records := dlog.FilterRecords(logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.sidebar.merge_queue",
				Message: "a merge in line was admitted while a landed merge still deploying held the head; the hold was broken"})
			got := map[string]int{}
			for _, rec := range records {
				if rec.Context["deploying"] != "w-landed" || rec.Context["repo"] != string(theRepo) {
					t.Fatalf("broken hold recorded with context %v, want deploying w-landed in repo %s", rec.Context, theRepo)
				}
				got[fmt.Sprint(rec.Context["admitted"])]++
			}
			if !maps.Equal(got, tt.want) {
				t.Fatalf("broken holds recorded per admitted front = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHiddenOfCountsTheRowsNoFoldSurfaces(t *testing.T) {
	tests := []struct {
		name  string
		count *frontendv1.RosterOpenCount
		want  uint32
	}{
		{name: "every row drawn hides none", count: &frontendv1.RosterOpenCount{Workspaces: 3, Unfolded: 3}, want: 0},
		{name: "some rows drawn hide the rest", count: &frontendv1.RosterOpenCount{Workspaces: 5, Unfolded: 2}, want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := sidebar.HiddenOf(tt.count)

			// Assert
			if got != tt.want {
				t.Fatalf("HiddenOf(%s) = %d, want %d", countText(tt.count), got, tt.want)
			}
		})
	}
}
