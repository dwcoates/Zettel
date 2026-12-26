package sidebar_test

import (
	"fmt"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/shimapi"
	"zettel/daemon/internal/state/rowvalues"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	"zettel/logging/clock/clocktest"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/repodivergence"
	"zettel/daemon/internal/resolve/sidebar"
)

// The registry of the handover that wedged (2026-11-23): 1,529 workspaces,
// of which about 1,500 were closed.
const (
	realisticOpen   = 29
	realisticClosed = 1500
)

// realisticRegistry builds the realistic registry's workspaces: the open ones
// first, then the closed ones.
func realisticRegistry() []workspacestate.Workspace {
	out := make([]workspacestate.Workspace, 0, realisticOpen+realisticClosed)
	for i := range realisticOpen + realisticClosed {
		ws := workspace(fmt.Sprintf("ws%04d", i), fmt.Sprintf("name%04d", i))
		ws.Finished = i >= realisticOpen
		out = append(out, ws)
	}
	return out
}

// countedSurfaces are test surfaces that count every log sink resolved, and
// refuse a sink for the directories in refused, as the real surfaces refuse a
// directory that is gone.
type countedSurfaces struct {
	*dlog.TestSurfaces

	mu       sync.Mutex
	resolved int
	refused  map[string]bool
}

func newCountedSurfaces() *countedSurfaces {
	return &countedSurfaces{TestSurfaces: dlog.NewTestSurfaces(), refused: map[string]bool{}}
}

// Workspace counts the resolve and refuses a refused directory.
func (s *countedSurfaces) Workspace(dir string) (dlog.Logger, error) {
	s.mu.Lock()
	s.resolved++
	refused := s.refused[dir]
	s.mu.Unlock()
	if refused {
		return nil, fmt.Errorf("resolve workspace %q for its log sink: %w", dir, dlog.ErrWorkspaceDirGone)
	}
	return s.TestSurfaces.Workspace(dir)
}

// WorkspaceOrCentral counts the resolve and falls back for a refused
// directory.
func (s *countedSurfaces) WorkspaceOrCentral(dir string) dlog.Logger {
	if log, err := s.Workspace(dir); err == nil {
		return log
	}
	return s.TestSurfaces.Global()
}

// resolves answers how many sinks have been resolved so far.
func (s *countedSurfaces) resolves() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resolved
}

// refuse makes DIR a directory no sink resolves for.
func (s *countedSurfaces) refuse(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused[dir] = true
}

// restore makes DIR a directory whose own sink resolves again.
func (s *countedSurfaces) restore(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.refused, dir)
}

// renderCost is what the renders since a mark derived and built, summed.
type renderCost struct {
	renders, armsDerived, rowsBuilt, treesBuilt int
}

// rendersSince is costSince for a change that renders, failing when nothing
// rendered since the mark.
func rendersSince(t *testing.T, records []dlog.Record, mark int) renderCost {
	t.Helper()
	out := costSince(t, records, mark)
	if out.renders == 0 {
		t.Fatal("no render was recorded since the mark")
	}
	return out
}

// costSince sums the `daemon.sidebar.rendered` records after the first MARK
// records, zero for none.
func costSince(t *testing.T, records []dlog.Record, mark int) renderCost {
	t.Helper()
	var out renderCost
	for _, rec := range records[mark:] {
		if rec.Operation != "daemon.sidebar.rendered" {
			continue
		}
		out.renders++
		out.armsDerived += intField(t, rec, "arms_derived")
		out.rowsBuilt += intField(t, rec, "rows_built")
		out.treesBuilt += intField(t, rec, "trees_built")
	}
	return out
}

// intField reads REC's integer context field KEY.
func intField(t *testing.T, rec dlog.Record, key string) int {
	t.Helper()
	v, ok := rec.Context[key].(int)
	if !ok {
		t.Fatalf("record %s carries %s = %#v, want an int", rec.Operation, key, rec.Context[key])
	}
	return v
}

// rowOf finds WS's row in PUSH.
func rowOf(t *testing.T, push *frontendv1.RosterPush, ws ids.WorkspaceID) *frontendv1.RosterRow {
	t.Helper()
	for _, row := range rosterwalk.AllRows(push) {
		if row.GetWorkspace().GetWorkspace().GetId() == string(ws) {
			return row
		}
	}
	t.Fatalf("the push carries no row for %s", ws)
	return nil
}

func TestAnEdgeAboutOneWorkspaceRendersOnlyThatWorkspace(t *testing.T) {
	cases := []struct {
		name string
		// act delivers the edge about ws0000.
		act func(r sidebar.Resolver)
	}{
		{name: "a link edge", act: func(r sidebar.Resolver) { r.OnLink("ws0000", shimapi.LinkConnected) }},
		{name: "a live-work edge", act: func(r sidebar.Resolver) {
			r.OnLiveWorkChanged("ws0000", sidebar.LiveWorkSet{Agents: []*conversationv1.AgentId{{Value: "agent-1"}}})
		}},
		{name: "the footer's status edge", act: func(r sidebar.Resolver) {
			f := r.(*fanned)
			f.footer.SetTurn("ws0000", &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			surfaces := newCountedSurfaces()
			r := newResolverOn(t, surfaces)
			r.SetRegistry(registry(realisticRegistry()...))
			r.Settle()
			mark, resolvesBefore := len(surfaces.Records()), surfaces.resolves()

			// Act
			tc.act(r)
			r.Settle()

			// Assert
			cost := rendersSince(t, surfaces.Records(), mark)
			if cost.armsDerived > cost.renders || cost.rowsBuilt > cost.renders {
				t.Fatalf("%d renders derived %d arms and built %d rows, want at most one of each per render", cost.renders, cost.armsDerived, cost.rowsBuilt)
			}
			if cost.treesBuilt != 0 {
				t.Fatalf("the edge built the Open tree %d times, want the kept one drawn: it moves no row's place", cost.treesBuilt)
			}
			if got := surfaces.resolves() - resolvesBefore; got != 0 {
				t.Fatalf("the edge resolved %d log sinks, want none: every sink was resolved at the first render", got)
			}
		})
	}
}

func TestARegistryInstallRendersWhatItChanged(t *testing.T) {
	parent := workspace("parent", "parent")
	kid := workspace("kid", "kid")
	kid.Parent = &parent.ID
	others := realisticRegistry()
	base := append([]workspacestate.Workspace{parent, kid}, others...)
	cases := []struct {
		name string
		// change edits a copy of the base registry.
		change func(reg *sidebar.Registry)
		// wantArms is the number of arms the install derives.
		wantArms int
		// check reads the push the install published.
		check func(t *testing.T, push *frontendv1.RosterPush)
	}{
		{name: "a renamed workspace derives its own arm alone", change: func(reg *sidebar.Registry) {
			reg.Workspaces[2].Name = "renamed"
		}, wantArms: 1, check: func(t *testing.T, push *frontendv1.RosterPush) {
			if got := rowOf(t, push, others[0].ID).GetName().GetText(); got != "renamed" {
				t.Fatalf("the renamed row reads %q, want renamed", got)
			}
		}},
		{name: "a closed child derives its parent too", change: func(reg *sidebar.Registry) {
			reg.Workspaces[1].Finished = true
		}, wantArms: 2, check: func(t *testing.T, push *frontendv1.RosterPush) {
			children := rowOf(t, push, parent.ID).GetDetail().GetChildren()
			if len(children) != 1 || children[0].GetReceded() == nil {
				t.Fatalf("the parent's detail lists %v, want its one child receded", children)
			}
		}},
		{name: "a session record derives its workspace and its parent", change: func(reg *sidebar.Registry) {
			reg.Sessions = append(reg.Sessions, sessionstate.Session{Workspace: kid.ID})
		}, wantArms: 2},
		{name: "a repository change derives every arm", change: func(reg *sidebar.Registry) {
			reg.Repositories[0].Name = "renamed-repository"
		}, wantArms: len(base) + 2}, // the repository lead's and the merge queue lead's arms among them
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, surfaces := newResolver(t)
			r.SetRegistry(registry(base...))
			next := registry(append([]workspacestate.Workspace(nil), base...)...)
			next.Repositories = append([]workspacestate.Repository(nil), next.Repositories...)
			tc.change(&next)
			mark := len(surfaces.Records())

			// Act
			r.SetRegistry(next)
			r.Settle()

			// Assert
			if got := rendersSince(t, surfaces.Records(), mark).armsDerived; got != tc.wantArms {
				t.Fatalf("the install derived %d arms, want %d", got, tc.wantArms)
			}
			if tc.check != nil {
				tc.check(t, latestPush(t, r))
			}
		})
	}
}

// TestARegistryInstallThatMovesNothingDrawnRendersNothing: the follower installs
// the registry on every commit of another daemon's, and one that wrote only what
// no roster holds renders nothing. What a render is owed for though no record
// moved still renders.
func TestARegistryInstallThatMovesNothingDrawnRendersNothing(t *testing.T) {
	kid := workspace("w2", "two")
	kid.Parent = ptr(theWS)
	base := func() []workspacestate.Workspace {
		return []workspacestate.Workspace{workspace(string(theWS), "one"), kid, workspace("w3", "three")}
	}
	unchanged := func(*sidebar.Registry) {}
	tests := []struct {
		name string
		// before is what the roster was told ahead of the install, nil for
		// nothing; change edits a copy of the registry it holds.
		before  func(r sidebarResolver, clock *clocktest.Fake)
		change  func(reg *sidebar.Registry)
		renders int
	}{
		{name: "the same registry again", change: unchanged, renders: 0},
		{name: "another revision alone", change: func(reg *sidebar.Registry) { reg.Revision++ }, renders: 0},
		{name: "a record that moved", change: func(reg *sidebar.Registry) { reg.Workspaces[2].Name = "renamed" }, renders: 1},
		{name: "a workspace with no parent that left", change: func(reg *sidebar.Registry) {
			reg.Workspaces = slices.Delete(reg.Workspaces, 2, 3)
		}, renders: 1},
		{name: "a record whose place moved", change: func(reg *sidebar.Registry) {
			reg.Workspaces[1], reg.Workspaces[2] = reg.Workspaces[2], reg.Workspaces[1]
		}, renders: 1},
		{name: "a selection that moved", change: func(reg *sidebar.Registry) { reg.Current = ptr(ids.WorkspaceID("w3")) }, renders: 1},
		{name: "a selection made here that the registry's older one moves back", before: func(r sidebarResolver, _ *clocktest.Fake) {
			reg := registry(base()...)
			reg.Current = ptr(theWS)
			r.SetRegistry(reg)
			r.SetSelected("w3")
		}, change: func(reg *sidebar.Registry) { reg.Current = ptr(theWS) }, renders: 1},
		{name: "a row given up since the last install", before: func(r sidebarResolver, _ *clocktest.Fake) {
			r.ReleaseFacts(theWS)
		}, change: unchanged, renders: 1},
		{name: "a render the clock owes", before: func(r sidebarResolver, clock *clocktest.Fake) {
			// An idle shim's hold runs out, which no timer publishes.
			liveRegistry(r, registry(base()...))
			r.SetInteracted("w3", epoch)
			clock.Advance(sessionstate.ShimIdleHold)
		}, change: unchanged, renders: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clock := clocktest.NewFake(t, epoch)
			r, _ := scriptedRoster(t, clock, sidebar.Registry{
				Workspaces: base(), Repositories: []workspacestate.Repository{repo}, View: viewstate.DefaultSidebarView,
			})
			if tt.before != nil {
				tt.before(r, clock)
			}
			r.Settle()
			next := registry(base()...)
			tt.change(&next)
			mark := len(r.surfaces.Records())

			// Act
			r.SetRegistry(next)
			r.Settle()

			// Assert
			if got := costSince(t, r.surfaces.Records(), mark).renders; got != tt.renders {
				t.Fatalf("the install rendered %d rosters, want %d", got, tt.renders)
			}
		})
	}
}

func TestAChangeAboutNoWorkspaceDerivesEveryArm(t *testing.T) {
	// Arrange
	r, surfaces := newResolver(t)
	all := realisticRegistry()
	r.SetRegistry(registry(all...))
	mark := len(surfaces.Records())

	// Act
	r.SetRepoDivergence(repo.ID, repodivergence.NoUpstream{Branch: "main"})
	r.Settle()

	// Assert
	// Every arm, the repository lead's and the merge queue lead's among them.
	if got := rendersSince(t, surfaces.Records(), mark).armsDerived; got != len(all)+2 {
		t.Fatalf("the change derived %d arms, want every one of %d", got, len(all)+2)
	}
}

func TestASelectionRedrawsTheRowsItMoves(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	all := realisticRegistry()
	r.SetRegistry(registry(all...))

	// Act
	r.SetSelected(all[1].ID)
	r.Settle()
	r.SetSelected(all[2].ID)
	r.Settle()

	// Assert
	push := latestPush(t, r)
	if rowOf(t, push, all[1].ID).GetCurrent().GetCurrent() {
		t.Fatal("the row the selection left is still drawn current")
	}
	if !rowOf(t, push, all[2].ID).GetCurrent().GetCurrent() {
		t.Fatal("the selected row is not drawn current")
	}
}

func TestAnArmThatReadsTheClockIsDerivedOnEveryRender(t *testing.T) {
	// Arrange
	r, surfaces := newResolver(t)
	backlogged := workspace("hidden", "hidden")
	backlogged.Backlogged = true
	backlogged.BackloggedAt = at(0)
	gated := uint64(1)
	backlogged.CacheLapse = &rowvalues.CacheLapse{LapsesAt: epoch, GatedTokens: &gated}
	r.SetRegistry(registry(backlogged, workspace("other", "other")))
	mark := len(surfaces.Records())

	// Act
	r.OnLink("other", shimapi.LinkConnected)
	r.Settle()

	// Assert
	cost := rendersSince(t, surfaces.Records(), mark)
	if cost.armsDerived != 2*cost.renders {
		t.Fatalf("%d renders derived %d arms, want the edge's own and the clock-read one on each", cost.renders, cost.armsDerived)
	}
}

func TestARowsLogSinkIsResolvedAgainOnlyForAnOpenWorkspaceThatFellBack(t *testing.T) {
	cases := []struct {
		name   string
		closed bool
		// again is whether the second edge resolves the sink again.
		again bool
	}{
		{name: "an open workspace's fallback is resolved again", closed: false, again: true},
		{name: "a closed workspace's fallback is kept", closed: true, again: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			surfaces := newCountedSurfaces()
			r := newResolverOn(t, surfaces)
			gone := workspace("gone", "gone")
			gone.Finished = tc.closed
			surfaces.refuse(gone.Dir)
			r.SetRegistry(registry(gone))
			r.OnLink(gone.ID, shimapi.LinkConnected)
			r.Settle()
			before := surfaces.resolves()

			// Act
			r.OnLink(gone.ID, shimapi.LinkDead)
			r.Settle()

			// Assert
			if got := surfaces.resolves() - before; (got > 0) != tc.again {
				t.Fatalf("the edge resolved %d sinks, want resolving again %v", got, tc.again)
			}
		})
	}
}

// The roster of a machine that lands work all day, as the daemon's allocation
// profile of 2026-12-24 found it: 1,500 workspaces registered, 180 of them
// open, 71 of those waiting in one merge queue.
const (
	fleetRegistered = 1500
	fleetOpen       = 180
	fleetWaiting    = 71
	fleetClosed     = 120
)

// fleetRegistry builds the busy machine's registry: open workspaces in one
// repository's walk and three subsections, a third of them children, then the
// closed ones, then the merged ones, landed twenty minutes apart.
func fleetRegistry() sidebar.Registry {
	subs := make([]workspacestate.Subsection, 0, 3)
	for i := range 3 {
		subs = append(subs, workspacestate.Subsection{ID: ids.SubsectionID(fmt.Sprintf("sub%d", i)), Repo: repo.ID, Name: fmt.Sprintf("sub%d", i), Place: int64(i + 1)})
	}
	all := make([]workspacestate.Workspace, 0, fleetRegistered)
	for i := range fleetRegistered {
		ws := placed(workspace(fmt.Sprintf("ws%04d", i), fmt.Sprintf("name%04d", i)), int64(i+1))
		switch {
		case i < fleetOpen:
			switch i % 6 {
			case 0, 1:
				ws.Subsection = &subs[i%3].ID
			case 3, 5:
				parent := all[i-1].ID
				ws.Parent, ws.ParentFollows, ws.Subsection = &parent, true, all[i-1].Subsection
			}
		case i < fleetOpen+fleetClosed:
			ws.Finished = true
		default:
			ws.Finished = true
			ws.MergedAt = at(-time.Duration(i) * 20 * time.Minute)
		}
		all = append(all, ws)
	}
	return withSpaceLeads(sidebar.Registry{
		Workspaces: all, Repositories: []workspacestate.Repository{repo}, Subsections: subs, View: viewstate.DefaultSidebarView,
	})
}

// fleetQueue is the busy machine's merge queue: ws0000 at active work and
// every waiting merge behind it, the first two swapped when SWAPPED.
func fleetQueue(swapped bool) sidebar.MergeQueue {
	line := []sidebar.QueueEntry{{Workspace: "ws0000", Admitted: true}}
	for i := range fleetWaiting {
		line = append(line, sidebar.QueueEntry{Workspace: ids.WorkspaceID(fmt.Sprintf("ws%04d", i+1))})
	}
	if swapped {
		line[1], line[2] = line[2], line[1]
	}
	q := sidebar.MergeQueue{Repository: repo.ID, Line: line}
	q.Workspaces = q.LineWorkspaces()
	return q
}

// publishFleetQueue states Q as the merge orchestrator does on every change
// of a queue (merge.republishQueue): the queue, the merges off it, and then
// each waiting merge's own facts, which carry its place.
func publishFleetQueue(r sidebar.Resolver, q sidebar.MergeQueue) {
	r.SetMergeQueue("one", q)
	r.SetOffQueue(nil)
	for i, entry := range q.Line[1:] {
		r.SetMerge(entry.Workspace, mergefacts.MergeFacts{
			State: "queued", QueuedAt: epoch, Step: mergefacts.StepEnqueued, QueuePlace: i + 1, QueueWaiting: len(q.Line) - 1,
		})
	}
}

// silentSurfaces record nothing and drop debug records, as the installed
// daemon's level does, so a measurement counts the roster and not its log.
type silentSurfaces struct{ *dlog.TestSurfaces }

func (silentSurfaces) Global() dlog.Logger { return dlog.WithoutDebug(dlog.Nowhere()) }
func (s silentSurfaces) Workspace(string) (dlog.Logger, error) {
	return s.Global(), nil
}
func (s silentSurfaces) WorkspaceOrCentral(string) dlog.Logger { return s.Global() }

// fleetRoster is a roster of the busy machine with its queue published and
// every open workspace's session live, writing its records to SURFACES.
func fleetRoster(t *testing.T, surfaces dlog.Surfaces) (sidebar.Resolver, *scriptedFooter) {
	t.Helper()
	foot := newScriptedFooter()
	r, err := sidebar.New(testColors(), surfaces, foot, sidebar.WithClock(clocktest.NewFake(t, epoch)))
	if err != nil {
		t.Fatalf("sidebar.New: %v", err)
	}
	for i := range fleetOpen {
		r.OnLink(ids.WorkspaceID(fmt.Sprintf("ws%04d", i)), shimapi.LinkConnected)
	}
	r.SetRegistry(fleetRegistry())
	publishFleetQueue(r, fleetQueue(false))
	r.Settle()
	return r, foot
}

// TestOneQueueChangeRendersOneRosterHoweverManyMergesWait states a queue's
// change as the merge orchestrator does, every waiting merge's own facts
// included, on the busy machine.
func TestOneQueueChangeRendersOneRosterHoweverManyMergesWait(t *testing.T) {
	tests := []struct {
		name string
		// swapped is whether the two merges first in line changed places.
		swapped bool
		want    renderCost
	}{
		{name: "two waiting merges changed places", swapped: true, want: renderCost{renders: 1, rowsBuilt: 2, treesBuilt: 1}},
		{name: "a restatement of the queue as it stands", swapped: false, want: renderCost{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			surfaces := dlog.NewTestSurfaces()
			r, _ := fleetRoster(t, surfaces)
			mark := len(surfaces.Records())

			// Act
			publishFleetQueue(r, fleetQueue(tt.swapped))
			r.Settle()

			// Assert
			if got := costSince(t, surfaces.Records(), mark); got != tt.want {
				t.Fatalf("the statement cost %+v with %d merges waiting, want %+v", got, fleetWaiting, tt.want)
			}
		})
	}
}

// TestWhatAChangeAllocatesOnABusyMachine bounds the bytes one change of each
// kind allocates. Before a render cost what changed (2026-12-24, this test's
// own reading), one queue change allocated 1.29 GB in 73 renders and one
// status change 17.6 MB; after, a profile of the same changes read 6.2 MB and
// 2.2 MB in one render each. Each bound is under three times that profile's
// reading.
func TestWhatAChangeAllocatesOnABusyMachine(t *testing.T) {
	const changes = 6
	working := &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Working{Working: &frontendv1.FooterStatusWorking{}}}
	cases := []struct {
		name string
		// maxBytes is the most one change may allocate.
		maxBytes uint64
		// act makes the i'th change.
		act func(r sidebar.Resolver, foot *scriptedFooter, i int)
	}{
		{name: "one queue change with 71 merges waiting", maxBytes: 16 << 20, act: func(r sidebar.Resolver, _ *scriptedFooter, i int) {
			publishFleetQueue(r, fleetQueue(i%2 == 0))
		}},
		{name: "one workspace's status change", maxBytes: 7 << 19, act: func(r sidebar.Resolver, foot *scriptedFooter, i int) {
			status := working
			if i%2 == 1 {
				status = foot.idleFooter.Status("ws0100")
			}
			foot.state("ws0100", footerReading{status: status})
			r.FooterStatusChanged("ws0100")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, foot := fleetRoster(t, silentSurfaces{dlog.NewTestSurfaces()})
			before := latestPush(t, r).GetRevision()
			var start, end runtime.MemStats
			runtime.ReadMemStats(&start)

			// Act
			for i := range changes {
				tc.act(r, foot, i)
				r.Settle()
			}

			// Assert
			runtime.ReadMemStats(&end)
			bytes, pushes := (end.TotalAlloc-start.TotalAlloc)/changes, latestPush(t, r).GetRevision()-before
			t.Logf("MEASURED %s: %d bytes, %d allocations each; %d pushes in all", tc.name, bytes, (end.Mallocs-start.Mallocs)/changes, pushes)
			if bytes > tc.maxBytes {
				t.Fatalf("one change allocated %d bytes, want at most %d", bytes, tc.maxBytes)
			}
			if pushes != changes {
				t.Fatalf("%d changes published %d rosters, want one each", changes, pushes)
			}
		})
	}
}
