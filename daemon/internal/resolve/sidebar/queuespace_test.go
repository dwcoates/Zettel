package sidebar_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/shimapi"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/ladder"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/state/workspacestate/workspacestatetest"
	"zettel/logging/clock/clocktest"

	"google.golang.org/protobuf/proto"
)

// The merge queue's space (queuespace.go): a queue's members drawn as
// standard rows under its lead's header, each carrying its standing.

// queueFixture is a repository whose parent workspace has five children
// standing on its merge queue in every band, beside a workspace of the lead's own.
type queueFixture struct {
	reg    sidebar.Registry
	parent workspacestate.Workspace
	lead   ids.WorkspaceID
}

// newQueueFixture registers the parent, its five children and the merge
// queue lead's own fix.
func newQueueFixture() queueFixture {
	parent := placed(workspace("w-parent", "parent"), 1)
	lead := workspacestatetest.MergeQueueLeadID(repo.ID)
	fix := placed(workspace("w-fix", "fix"), 2)
	fix.Parent, fix.ParentFollows = &lead, true
	member := func(id string, place int64) workspacestate.Workspace {
		return childOf(placed(workspace(id, id), place), parent)
	}
	return queueFixture{
		reg:    registry(parent, fix, member("w-testing", 3), member("w-wait-2", 4), member("w-wait-1", 5), member("w-evicted", 6), member("w-rebasing", 7)),
		parent: parent,
		lead:   lead,
	}
}

// queueAll tells R the fixture's queue: two merges at work, two waiting, one
// evicted, the lead's own fix waiting first in line.
func queueAll(r sidebar.Resolver, pause *mergestate.MergeQueuePause) {
	queueAllHeld(r, pause, nil)
}

// queueAllHeld is queueAll with the queue held for its deploy check by CHECK.
func queueAllHeld(r sidebar.Resolver, pause *mergestate.MergeQueuePause, check *sidebar.DeployCheckHold) {
	r.SetMerge("w-testing", mergefacts.MergeFacts{State: "merging", Step: mergefacts.StepTesting})
	r.SetMerge("w-rebasing", mergefacts.MergeFacts{State: "merging", Step: mergefacts.StepRebasing})
	line := []sidebar.QueueEntry{
		{Workspace: "w-testing", Admitted: true, Stages: []*frontendv1.RosterRowDetailMergeStage{
			{Label: &frontendv1.RosterRowDetailMergeStageLabel{Text: "tests", Round: 1}, State: &frontendv1.RosterRowDetailMergeStage_Live{Live: &frontendv1.RosterRowDetailMergeStageLive{StartedAtMs: 5}}}}},
		{Workspace: "w-fix"},
		{Workspace: "w-wait-1"},
		{Workspace: "w-wait-2"},
	}
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Pause: pause, DeployCheck: check, Line: line,
		Remediating: []sidebar.QueueEntry{{Workspace: "w-rebasing", Repair: sidebar.QueueRepairResolvingConflicts}}})
	r.SetOffQueue([]sidebar.OffQueueEntry{{Workspace: "w-evicted"}})
}

// queueSpaceOf is the merge queue space's header row in ROSTER.
func queueSpaceOf(t *testing.T, roster *frontendv1.WorkspaceRoster) *frontendv1.RosterOpenRow {
	t.Helper()
	return openRowOf(t, roster, workspacestatetest.MergeQueueLeadID(repo.ID))
}

func TestAQueuesMembersAreDrawnInItsSpaceInTheQueuesOrder(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	f := newQueueFixture()
	r.SetRegistry(f.reg)

	// Act
	queueAll(r, nil)

	// Assert: the merges at work (the one further along first), then the waiting
	// ones by place, the lead's own fix among them, and none of them under its
	// parent, which draws the evicted one again.
	space := latest(t, r).GetRepository().GetSpaces()[0]
	if got := entryShape(space); !equal(got, []string{"parent", "[Merge queue: w-testing w-rebasing fix w-wait-1 w-wait-2]"}) {
		t.Fatalf("the repository's members = %v, want the parent alone and the queue's members in its space", got)
	}
	if children := childrenOf(t, r, f.parent.ID); !equal(children, []string{"w-evicted"}) {
		t.Fatalf("the parent draws %v, want the evicted merge alone: a queued workspace is drawn in the queue alone", children)
	}
}

func TestAQueueMembersRowCarriesItsStanding(t *testing.T) {
	tests := []struct {
		name  string
		ws    ids.WorkspaceID
		pause *mergestate.MergeQueuePause
		check *sidebar.DeployCheckHold
		want  string
	}{
		{name: "a merge suspended at its step by a deploy check waits", ws: "w-testing", check: &sidebar.DeployCheckHold{}, want: "awaiting repair:waiting"},
		{name: "a pause is drawn over the deploy check's hold", ws: "w-testing", pause: &mergestate.MergeQueuePause{}, check: &sidebar.DeployCheckHold{}, want: "active:paused"},
		{name: "a merge at work draws its step's word", ws: "w-testing", want: "active:testing"},
		{name: "a merge resolving its conflicts says so", ws: "w-rebasing", want: "active:resolving conflicts"},
		{name: "a merge at work in a paused queue draws paused", ws: "w-testing", pause: &mergestate.MergeQueuePause{}, want: "active:paused"},
		{name: "a repairing member behind the head keeps its word in a paused queue", ws: "w-rebasing", pause: &mergestate.MergeQueuePause{}, want: "active:resolving conflicts"},
		{name: "a repairing member keeps its word in a queue held for its deploy check", ws: "w-rebasing", check: &sidebar.DeployCheckHold{}, want: "active:resolving conflicts"},
		{name: "a waiting merge draws its place among the waiting", ws: "w-wait-2", want: "waiting:3"},
		{name: "an evicted merge draws evicted and its controls", ws: "w-evicted", want: "evicted:evicted:w-evicted"},
		{name: "a workspace of the lead's own waits in line as any other", ws: "w-fix", want: "waiting:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(newQueueFixture().reg)

			// Act
			queueAllHeld(r, tt.pause, tt.check)

			// Assert
			if got := standingName(openRowOf(t, latest(t, r), tt.ws).GetRow().GetQueue()); got != tt.want {
				t.Fatalf("standing = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestAMergeInABatchDrawsTheBatchsStep(t *testing.T) {
	tests := []struct {
		name string
		step sidebar.BatchStep
		// at is the step of the batch's merge that runs, unset between two of them.
		at    mergefacts.MergeStep
		pause *mergestate.MergeQueuePause
		check *sidebar.DeployCheckHold
		want  string
	}{
		{name: "in no batch it waits", step: sidebar.BatchNone, want: "waiting:1"},
		{name: "being rebased", step: sidebar.BatchRunning, at: mergefacts.StepRebasing, want: "active:rebasing"},
		{name: "between two of its merges", step: sidebar.BatchRunning, want: "active:rebasing"},
		{name: "being tested", step: sidebar.BatchRunning, at: mergefacts.StepTesting, want: "active:testing"},
		{name: "being tested in a paused queue", step: sidebar.BatchRunning, at: mergefacts.StepTesting, pause: &mergestate.MergeQueuePause{}, want: "awaiting repair:paused"},
		{name: "held for the last deploy", step: sidebar.BatchRunning, at: mergefacts.StepTesting, check: &sidebar.DeployCheckHold{}, want: "awaiting repair:waiting"},
		{name: "with the lead for a conflict", step: sidebar.BatchRunning, at: mergefacts.StepConflictResolution, want: "awaiting repair:resolving conflicts"},
		{name: "with the lead for its tests at the head", step: sidebar.BatchRunning, at: mergefacts.StepFixing, want: "awaiting repair:fixing tests"},
		{name: "with the lead for its tests while another runs", step: sidebar.BatchFixingTests, want: "awaiting repair:fixing tests"},
		{name: "waiting", step: sidebar.BatchWaiting, want: "awaiting repair:waiting"},
		{name: "rebased behind the head", step: sidebar.BatchRebasing, want: "awaiting repair:rebasing"},
		{name: "its conflict resolved behind the head", step: sidebar.BatchResolvingConflicts, want: "awaiting repair:resolving conflicts"},
		{name: "landed, waiting its turn to conclude", step: sidebar.BatchLanded, want: "waiting:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(newQueueFixture().reg)

			running := sidebar.QueueEntry{Workspace: "w-testing", Batch: tt.step, Admitted: tt.at != ""}
			if running.Admitted {
				r.SetMerge("w-testing", mergefacts.MergeFacts{State: "merging", Step: tt.at})
			}

			// Act: the merge drawn is another of the batch than the one that runs.
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{Pause: tt.pause, DeployCheck: tt.check, Line: []sidebar.QueueEntry{{Workspace: "w-wait-1", Batch: tt.step}, running}})

			// Assert
			if got := standingName(openRowOf(t, latest(t, r), "w-wait-1").GetRow().GetQueue()); got != tt.want {
				t.Fatalf("standing = %s, want %s", got, tt.want)
			}
		})
	}
}

// childrenOf are the rows drawn directly beneath WS's.
func childrenOf(t *testing.T, r sidebar.Resolver, ws ids.WorkspaceID) []string {
	t.Helper()
	var out []string
	for _, child := range openRowOf(t, latest(t, r), ws).GetChildren() {
		out = append(out, child.GetRow().GetWorkspace().GetWorkspace().GetId())
	}
	return out
}

// mediatedFixture is newQueueFixture with a batch's mediator, the queue lead's
// child it does not follow.
func mediatedFixture() queueFixture {
	f := newQueueFixture()
	mediator := placed(workspace("w-mediator", "mediator"), 8)
	mediator.Parent = &f.lead
	f.reg.Workspaces = append(f.reg.Workspaces, mediator)
	return f
}

// mediated is WS's entry in the batch w-mediator repairs, at STEP.
func mediated(ws ids.WorkspaceID, step sidebar.BatchStep) sidebar.QueueEntry {
	return sidebar.QueueEntry{Workspace: ws, Batch: step, Mediator: "w-mediator"}
}

func TestABatchIsItsMediatorsRowOverItsMerges(t *testing.T) {
	running := mediated("w-testing", sidebar.BatchRunning)
	running.Admitted = true
	tests := []struct {
		name         string
		at           mergefacts.MergeStep
		queue        sidebar.MergeQueue
		wantMediator string
		wantMember   string
	}{
		{name: "at work", at: mergefacts.StepTesting, queue: sidebar.MergeQueue{Line: []sidebar.QueueEntry{mediated("w-wait-1", sidebar.BatchRunning), running}},
			wantMediator: "active:testing", wantMember: "awaiting repair:testing"},
		{name: "with a conflict to resolve", at: mergefacts.StepConflictResolution, queue: sidebar.MergeQueue{Line: []sidebar.QueueEntry{mediated("w-wait-1", sidebar.BatchRunning), running}},
			wantMediator: "awaiting repair:resolving conflicts", wantMember: "awaiting repair:resolving conflicts"},
		{name: "out of line", queue: sidebar.MergeQueue{Remediating: []sidebar.QueueEntry{mediated("w-wait-1", sidebar.BatchFixingTests), mediated("w-testing", sidebar.BatchFixingTests)}},
			wantMediator: "awaiting repair:fixing tests", wantMember: "awaiting repair:fixing tests"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(mediatedFixture().reg)
			r.SetMerge("w-testing", mergefacts.MergeFacts{State: "merging", Step: tt.at})
			tt.queue.Line = append(tt.queue.Line, sidebar.QueueEntry{Workspace: "w-wait-2"})

			// Act
			r.SetMergeQueue(theRepo, tt.queue)

			// Assert
			if got := childrenOf(t, r, "w-mediator"); !equal(got, []string{"w-wait-1", "w-testing"}) {
				t.Errorf("beneath the mediator = %v, want its batch's two merges", got)
			}
			if got := childrenOf(t, r, workspacestatetest.MergeQueueLeadID(repo.ID)); !equal(got, []string{"w-mediator", "w-wait-2"}) {
				t.Errorf("the queue draws %v, want the batch and the merge waiting in none", got)
			}
			for ws, want := range map[ids.WorkspaceID]string{"w-mediator": tt.wantMediator, "w-wait-1": tt.wantMember, "w-testing": tt.wantMember, "w-wait-2": "waiting:1"} {
				if got := standingName(openRowOf(t, latest(t, r), ws).GetRow().GetQueue()); got != want {
					t.Errorf("%s stands %s, want %s", ws, got, want)
				}
			}
		})
	}
}

func TestABatchOfOneIsAnOrdinaryRowUntilAnotherMergeJoinsIt(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)

	// Act
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{{Workspace: "w-wait-1", Batch: sidebar.BatchWaiting}, {Workspace: "w-wait-2"}}})

	// Assert
	if got := childrenOf(t, r, workspacestatetest.MergeQueueLeadID(repo.ID)); !equal(got, []string{"w-wait-1", "w-wait-2"}) {
		t.Errorf("the queue draws %v, want the batch as its merge's own row", got)
	}
	if got := childrenOf(t, r, "w-wait-1"); len(got) != 0 {
		t.Errorf("beneath the batch of one = %v, want nothing", got)
	}
	if got := standingName(openRowOf(t, latest(t, r), "w-wait-1").GetRow().GetQueue()); got != "awaiting repair:waiting" {
		t.Errorf("the batch of one stands %s, want the batch's word", got)
	}

	// Act: its mediator is made as the second joins.
	r.SetRegistry(mediatedFixture().reg)
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{mediated("w-wait-1", sidebar.BatchRebasing), mediated("w-wait-2", sidebar.BatchRebasing)}})

	// Assert
	if got := childrenOf(t, r, "w-mediator"); !equal(got, []string{"w-wait-1", "w-wait-2"}) {
		t.Errorf("beneath the mediator = %v, want both merges", got)
	}
}

func TestABatchWhoseMediatorIsNotOpenDrawsItsMergesInTheQueue(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)

	// Act
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{mediated("w-wait-1", sidebar.BatchRunning)}})

	// Assert
	if got := childrenOf(t, r, workspacestatetest.MergeQueueLeadID(repo.ID)); !equal(got, []string{"w-wait-1"}) {
		t.Fatalf("the queue draws %v, want the merge drawn though its mediator is not", got)
	}
}

// TestTheQueuesSpaceDrawsOnlyWhatIsInTheQueue covers the 2026-12-26 leftover: a
// mediator whose batch was done stayed open under the queue's lead, and read as a
// merge that never moved.
func TestTheQueuesSpaceDrawsOnlyWhatIsInTheQueue(t *testing.T) {
	elsewhere := workspacestate.Repository{ID: "repo-elsewhere", Name: "elsewhere", Dir: "/elsewhere", Place: 9}
	tests := []struct {
		name    string
		arrange func(reg *sidebar.Registry)
		queue   sidebar.MergeQueue
		want    []string
	}{
		{name: "a landed batch's mediator stands there until it is closed, above the line",
			queue: sidebar.MergeQueue{Mediators: []ids.WorkspaceID{"w-mediator"}, Line: []sidebar.QueueEntry{{Workspace: "w-wait-1"}}},
			want:  []string{"parent", "fix", "[Merge queue: mediator w-wait-1]"}},
		{name: "a landed batch's mediator alone keeps it drawn", queue: sidebar.MergeQueue{Mediators: []ids.WorkspaceID{"w-mediator"}},
			want: []string{"parent", "fix", "[Merge queue: mediator]"}},
		{name: "a mediator the queue holds no more is a row of its repository", queue: sidebar.MergeQueue{Line: []sidebar.QueueEntry{{Workspace: "w-wait-1"}}},
			want: []string{"parent", "fix", "mediator", "[Merge queue: w-wait-1]"}},
		{name: "a queue with nothing in it is not drawn over what its lead holds", want: []string{"parent", "fix", "mediator"}},
		{name: "a mediator the registry does not carry is no row", queue: sidebar.MergeQueue{Mediators: []ids.WorkspaceID{"w-purged"}},
			want: []string{"parent", "fix", "mediator"}},
		{name: "a row stands above the repository's subsections", arrange: func(reg *sidebar.Registry) {
			later := subsection("sub-later", "later", 20)
			reg.Subsections = []workspacestate.Subsection{later}
			reg.Workspaces = append(reg.Workspaces, in(placed(workspace("w-later", "in-later"), 21), later))
		}, want: []string{"parent", "fix", "mediator", "[later: in-later]"}},
		{name: "a workspace of another repository is drawn too", arrange: func(reg *sidebar.Registry) {
			lead, other := workspacestatetest.MergeQueueLeadID(repo.ID), placed(workspace("w-other", "other"), 22)
			other.Repo, other.Parent = elsewhere.ID, &lead
			reg.Repositories = append(reg.Repositories, elsewhere)
			reg.Workspaces = append(reg.Workspaces, other)
		}, want: []string{"parent", "fix", "mediator"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := mediatedFixture()
			if tt.arrange != nil {
				tt.arrange(&f.reg)
			}
			r.SetRegistry(f.reg)

			// Act
			r.SetMergeQueue(theRepo, tt.queue)

			// Assert
			roster := latest(t, r)
			if got := entryShape(roster.GetRepository().GetSpaces()[0]); !equal(got, tt.want) {
				t.Fatalf("the repository's members = %v, want %v", got, tt.want)
			}
			drawn := map[string]bool{}
			for _, row := range rosterwalk.OpenRows(roster) {
				drawn[row.GetRow().GetWorkspace().GetWorkspace().GetId()] = true
			}
			for _, ws := range f.reg.Workspaces {
				if ws.Leads == workspacestate.LeadsNothing && !drawn[string(ws.ID)] {
					t.Errorf("%s is drawn nowhere", ws.ID)
				}
			}
		})
	}
}

func TestALandedBatchsMediatorCarriesNoStanding(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(mediatedFixture().reg)

	// Act
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Mediators: []ids.WorkspaceID{"w-mediator"}})

	// Assert
	if got := standingName(openRowOf(t, latest(t, r), "w-mediator").GetRow().GetQueue()); got != "none" {
		t.Fatalf("the mediator stands %s, want none: its batch has landed", got)
	}
}

func TestAMediatorsRowCarriesTheStagesOfItsBatch(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(mediatedFixture().reg)
	running := mediated("w-testing", sidebar.BatchRunning)
	running.Admitted = true
	running.Stages = []*frontendv1.RosterRowDetailMergeStage{{Label: &frontendv1.RosterRowDetailMergeStageLabel{Text: "tests", Round: 1},
		State: &frontendv1.RosterRowDetailMergeStage_Live{Live: &frontendv1.RosterRowDetailMergeStageLive{StartedAtMs: 5}}}}

	// Act
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{mediated("w-wait-1", sidebar.BatchRunning), running}})

	// Assert
	stages := openRowOf(t, latest(t, r), "w-mediator").GetRow().GetDetail().GetMergeStages()
	if len(stages) != 1 || stages[0].GetLabel().GetText() != "tests" {
		t.Fatalf("the mediator's stages = %v, want the running merge's tests", stages)
	}
}

func TestAMediatorAtWorkCarriesItsOwnSessionsStatus(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(mediatedFixture().reg)
	own := statusName(openRowOf(t, latest(t, r), "w-mediator").GetRow())

	// Act
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{mediated("w-wait-1", sidebar.BatchRunning)}})

	// Assert
	if got := openRowOf(t, latest(t, r), "w-mediator").GetRow().GetQueue().GetActive().GetSession().GetArm(); got != own {
		t.Fatalf("the mediator's session status = %q, want its own %q", got, own)
	}
}

func TestTheTabBarOfAStoredRegistryDrawsAnEvictedMergeWithItsFamily(t *testing.T) {
	for _, pending := range []bool{true, false} {
		t.Run(fmt.Sprintf("in line %v", pending), func(t *testing.T) {
			// Arrange: the store keeps an evicted merge in the queue's space.
			parent := placed(workspace("w-parent", "parent"), 1)
			queued := childOf(placed(workspace("w-queued", "queued"), 2), parent)
			queued.QueueJoined, queued.MergePending = true, pending
			last := placed(workspace("w-last", "last"), 3)

			// Act
			tabs := sidebar.Tabs(registry(parent, queued, last), dlog.NewTestLogger())

			// Assert: in line it follows every other tab, in the queue's space.
			var got []string
			for _, tab := range tabs {
				got = append(got, string(tab.Workspace.ID))
			}
			want := []string{"w-parent", "w-queued", "w-last"}
			if pending {
				want = []string{"w-parent", "w-last", "w-queued"}
			}
			if !equal(got, want) {
				t.Fatalf("the tabs = %v, want %v", got, want)
			}
		})
	}
}

func TestAMergeOutOfLineDrawsTheRepairItStandsAt(t *testing.T) {
	tests := []struct {
		name   string
		repair sidebar.QueueRepair
		want   string
	}{
		{name: "the merge fixing its tests", repair: sidebar.QueueRepairFixingTests, want: "active:fixing tests"},
		{name: "a merge resolving conflicts", repair: sidebar.QueueRepairResolvingConflicts, want: "active:resolving conflicts"},
		{name: "a merge waiting to fix its tests", repair: sidebar.QueueRepairWaiting, want: "awaiting repair:waiting"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(newQueueFixture().reg)

			// Act
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{Remediating: []sidebar.QueueEntry{{Workspace: "w-rebasing", Repair: tt.repair}}})

			// Assert
			if got := standingName(openRowOf(t, latest(t, r), "w-rebasing").GetRow().GetQueue()); got != tt.want {
				t.Fatalf("standing = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestAMergeAwaitingItsRepairIsDrawnBelowTheActiveAndAboveTheLine(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)

	// Act: the waiting repair stepped aside first.
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{{Workspace: "w-wait-1"}},
		Remediating: []sidebar.QueueEntry{{Workspace: "w-wait-2", Repair: sidebar.QueueRepairWaiting}, {Workspace: "w-rebasing", Repair: sidebar.QueueRepairResolvingConflicts}}})

	// Assert
	const want = "[Merge queue: w-rebasing w-wait-2 w-wait-1]"
	if got := entryShape(latest(t, r).GetRepository().GetSpaces()[0]); !slices.Contains(got, want) {
		t.Fatalf("the repository's members = %v, want %s", got, want)
	}
}

func TestAnActiveMembersRowCarriesItsSessionsOwnStatus(t *testing.T) {
	tests := []struct {
		name string
		ws   ids.WorkspaceID
		turn bool
		want string
	}{
		{name: "a merge at work over a session at rest carries the session's own arm", ws: "w-testing", want: "beneath"},
		{name: "a repair running a turn carries the turn's arm", ws: "w-rebasing", turn: true, want: "thinking"},
		{name: "a waiting merge carries none", ws: "w-wait-1", want: ""},
		{name: "an evicted merge carries none", ws: "w-evicted", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(newQueueFixture().reg)
			beneath := statusName(openRowOf(t, latest(t, r), tt.ws).GetRow())
			if tt.turn {
				r.OnLink(tt.ws, shimapi.LinkConnected)
				r.OnSessionStarted(tt.ws, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
				r.SetTurn(tt.ws, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
				r.AckTurn(tt.ws)
			}

			// Act
			queueAll(r, nil)

			// Assert
			want := tt.want
			if want == "beneath" {
				want = beneath
			}
			row := openRowOf(t, latest(t, r), tt.ws).GetRow()
			if got := row.GetQueue().GetActive().GetSession().GetArm(); got != want {
				t.Fatalf("session arm = %q under the row's %q, want %q", got, statusName(row), want)
			}
		})
	}
}

func TestAnActiveMembersSessionArmIsNeverAMerge(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)

	// Act
	queueAll(r, nil)

	// Assert
	row := openRowOf(t, latest(t, r), "w-testing").GetRow()
	if status, session := statusName(row), row.GetQueue().GetActive().GetSession().GetArm(); status != "merging" || session == "merging" || session == "merge_queued" || session == "" {
		t.Fatalf("status = %q, session = %q; want the row merging and its session on an arm of its own", status, session)
	}
}

// A handover's row keeps the incumbent's arms until its facts are settled,
// while this daemon's footer holds no merge for it, so the merge's own arm
// must never be named as the session's (the 2026-12-23 19:27:28 handover).
func TestAHeldActiveMembersSessionArmIsTheIncumbents(t *testing.T) {
	tests := []struct {
		name string
		held ladder.RowArms
		// letGo drops the mirror, so the row draws the carried arms.
		letGo bool
		want  string
	}{
		{name: "a mirrored row names the incumbent's session arm", held: ladder.RowArms{Status: "merging", Session: "done"}, want: "done"},
		{name: "a carried row names the incumbent's session arm", held: ladder.RowArms{Status: "merging", Session: "done"}, letGo: true, want: "done"},
		{name: "a mirrored row whose incumbent named none names none", held: ladder.RowArms{Status: "merging"}, want: ""},
		{name: "a carried row whose incumbent named none names none", held: ladder.RowArms{Status: "merge_queued"}, letGo: true, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(newQueueFixture().reg)
			r.SetIncumbentArms(map[ids.WorkspaceID]ladder.RowArms{"w-testing": tt.held})
			if tt.letGo {
				r.SetIncumbentArms(nil)
			}

			// Act: the queue's line arrives before the row's merge is taken back.
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{{Workspace: "w-testing", Admitted: true}}})

			// Assert
			row := openRowOf(t, latest(t, r), "w-testing").GetRow()
			active := row.GetQueue().GetActive()
			if active == nil || statusName(row) != tt.held.Status {
				t.Fatalf("status = %q over standing %v, want %q over an active one", statusName(row), row.GetQueue(), tt.held.Status)
			}
			if got := active.GetSession().GetArm(); got != tt.want {
				t.Fatalf("session arm = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestARepairingHeadKeepsFixingInAPausedQueue(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)
	queueAll(r, &mergestate.MergeQueuePause{})

	// Act
	r.SetMerge("w-testing", mergefacts.MergeFacts{State: "merging", Step: mergefacts.StepFixing})

	// Assert: a repair is a running turn the pause does not stop, so the
	// header alone says the queue is paused.
	roster := latest(t, r)
	if got := standingName(openRowOf(t, roster, "w-testing").GetRow().GetQueue()); got != "active:fixing tests" {
		t.Fatalf("the repairing head's standing = %s, want active:fixing tests", got)
	}
	if queueSpaceOf(t, roster).GetSpace().GetMergeQueue().GetPaused() == nil {
		t.Fatalf("the queue's header draws no pause, want the header to say the queue is paused")
	}
}

func TestAnEmptyMergeQueueIsDrawnOnlyWhileItIsHeld(t *testing.T) {
	tests := []struct {
		name     string
		queue    sidebar.MergeQueue
		wantRows []string
	}{
		{name: "running and empty is not drawn", wantRows: []string{"parent"}},
		{name: "paused and empty is drawn", queue: sidebar.MergeQueue{Pause: &mergestate.MergeQueuePause{}}, wantRows: []string{"parent", "[Merge queue:]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(registry(newQueueFixture().parent))

			// Act
			tt.queue.Repository = repo.ID
			r.SetMergeQueue(theRepo, tt.queue)

			// Assert
			if got := entryShape(latest(t, r).GetRepository().GetSpaces()[0]); !equal(got, tt.wantRows) {
				t.Fatalf("the repository's members = %v, want %v", got, tt.wantRows)
			}
		})
	}
}

// standingName spells a row's queue standing for a comparison.
func standingName(q *frontendv1.RosterRowQueue) string {
	switch s := q.GetStanding().(type) {
	case nil:
		return "none"
	case *frontendv1.RosterRowQueue_Active:
		return "active:" + s.Active.GetWord().GetText()
	case *frontendv1.RosterRowQueue_AwaitingRepair:
		return "awaiting repair:" + s.AwaitingRepair.GetWord().GetText()
	case *frontendv1.RosterRowQueue_Waiting:
		return "waiting:" + itoa(s.Waiting.GetPlace().GetNumber())
	case *frontendv1.RosterRowQueue_Evicted:
		if s.Evicted.GetRequeue().GetMerge().GetId() != s.Evicted.GetDiscard().GetMerge().GetId() {
			return "evicted with mismatched controls"
		}
		return "evicted:" + s.Evicted.GetWord().GetText() + ":" + s.Evicted.GetRequeue().GetMerge().GetId()
	case *frontendv1.RosterRowQueue_Github:
		return "github:" + itoa(s.Github.GetPlace().GetPlace()) + "/" + itoa(s.Github.GetPlace().GetTotal())
	}
	return "unknown"
}

func itoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

func TestAWorkspaceInAGithubMergeQueueStaysWhereItIsFiled(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(registry(placed(workspace("w-pr", "pr"), 1)))

	// Act
	r.SetGithubQueue([]sidebar.GithubQueueEntry{{Workspace: "w-pr", Place: 3, Total: 5}})

	// Assert
	space := latest(t, r).GetRepository().GetSpaces()[0]
	if got := entryShape(space); !equal(got, []string{"pr"}) {
		t.Fatalf("the repository's members = %v, want [pr] where it is filed", got)
	}
	if got := standingName(openRowOf(t, latest(t, r), "w-pr").GetRow().GetQueue()); got != "github:3/5" {
		t.Fatalf("standing = %s, want github:3/5", got)
	}
}

func TestALandedMergeStillDeployingIsNoMemberOfItsQueue(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)
	queueAll(r, nil)

	// Act
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: inLine("w-testing", "w-wait-1"),
		Deploying: &sidebar.QueueEntry{Workspace: "w-wait-2", Admitted: true},
		Mediation: &sidebar.QueueDeployCheck{Repo: repo.ID, Stage: sidebar.MediationChecking}})

	// Assert
	if got := queueSpaceOf(t, latest(t, r)); strings.Contains(fmt.Sprint(got), "w-wait-2") {
		t.Fatalf("the queue's space = %v, want the landed merge no member of it", got)
	}
	if got := standingName(openRowOf(t, latest(t, r), "w-wait-2").GetRow().GetQueue()); got != "none" {
		t.Fatalf("the landed merge's standing = %s, want none", got)
	}
}

func TestTheQueuesHeaderSaysWhatItsLastDeployIsAt(t *testing.T) {
	check := func(stage sidebar.MediationStage) sidebar.MergeQueue {
		return sidebar.MergeQueue{Repository: repo.ID, Mediation: &sidebar.QueueDeployCheck{Repo: repo.ID, Stage: stage, Lead: "w-lead"}}
	}
	tests := []struct {
		name  string
		queue sidebar.MergeQueue
		want  string
	}{
		{name: "nothing deploying", queue: sidebar.MergeQueue{Repository: repo.ID}},
		{name: "landed, its deploy not begun", queue: sidebar.MergeQueue{Repository: repo.ID, Deploying: &sidebar.QueueEntry{Workspace: "w-wait-1", Admitted: true}}, want: "deploying"},
		{name: "rolling out", queue: check(sidebar.MediationWaiting), want: "deploying"},
		{name: "checked by the lead", queue: check(sidebar.MediationChecking), want: "checking deploy"},
		{name: "fixed by the lead", queue: check(sidebar.MediationFixing), want: "fixing deploy"},
		{name: "its fix tested", queue: check(sidebar.MediationTesting), want: "testing deploy fix"},
		{name: "escalated, said by its release control", queue: check(sidebar.MediationEscalated)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(newQueueFixture().reg)
			tt.queue.Line = inLine("w-wait-2")

			// Act
			r.SetMergeQueue(theRepo, tt.queue)

			// Assert
			got := queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue().GetDeploy()
			if got.GetText() != tt.want || (got != nil) != (tt.want != "") {
				t.Fatalf("the header's deploy = %v, want %q", got, tt.want)
			}
		})
	}
}

func TestTheHeadsStagesAreInItsDetailPanel(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)

	// Act
	queueAll(r, nil)

	// Assert
	stages := openRowOf(t, latest(t, r), "w-testing").GetRow().GetDetail().GetMergeStages()
	if len(stages) != 1 || stages[0].GetLabel().GetText() != "tests" || stages[0].GetLive().GetStartedAtMs() != 5 {
		t.Fatalf("the head's stages = %v, want its live tests stage", stages)
	}
	if got := openRowOf(t, latest(t, r), "w-wait-1").GetRow().GetDetail().GetMergeStages(); len(got) != 0 {
		t.Fatalf("a waiting merge's stages = %v, want none", got)
	}
}

func TestTheMergeQueueHeader(t *testing.T) {
	tests := []struct {
		name      string
		pause     *mergestate.MergeQueuePause
		folded    bool
		wantRun   string
		wantCount uint32
	}{
		{name: "a running unfolded queue counts none hidden", wantRun: "running", wantCount: 0},
		{name: "a folded queue counts only the members it hides, never the ones it still draws", folded: true, wantRun: "running", wantCount: 3},
		{name: "a paused queue says so", pause: &mergestate.MergeQueuePause{Hard: true}, wantRun: "paused hard", wantCount: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := newQueueFixture()
			for i, ws := range f.reg.Workspaces {
				if ws.ID == f.lead {
					f.reg.Workspaces[i].ChildrenFolded = tt.folded
				}
			}
			r.SetRegistry(f.reg)
			liveRegistry(r, f.reg)
			queueAll(r, tt.pause)

			// Act
			header := queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue()

			// Assert
			run := "running"
			if p := header.GetPaused(); p != nil {
				run = "paused"
				if p.GetHard() {
					run += " hard"
				}
			}
			if run != tt.wantRun || header.GetKey().GetRepository().GetId() != string(repo.ID) || header.GetCount().GetHidden() != tt.wantCount {
				t.Fatalf("header = %v, want %s with %d hidden keyed by its repository", header, tt.wantRun, tt.wantCount)
			}
		})
	}
}

func TestTheMergeQueueHeaderCarriesWhenTheLastMergeLanded(t *testing.T) {
	older, newer := epoch.Add(-time.Hour), epoch.Add(-time.Minute)
	tests := []struct {
		name   string
		merges map[ids.WorkspaceID]*time.Time
		want   *int64
		wantWS ids.WorkspaceID
	}{
		{name: "no merge ever landed", merges: nil, want: nil},
		{name: "the newest merge of the repository", merges: map[ids.WorkspaceID]*time.Time{"w-testing": &older, "w-evicted": &newer}, want: ptr(newer.UnixMilli()), wantWS: "w-evicted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := newQueueFixture()
			for i, ws := range f.reg.Workspaces {
				f.reg.Workspaces[i].MergedAt = tt.merges[ws.ID]
			}
			r.SetRegistry(f.reg)
			queueAll(r, nil)

			// Act
			header := queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue()

			// Assert
			if tt.want == nil && header.GetLastMerge() != nil {
				t.Fatalf("last merge = %v, want unset", header.GetLastMerge())
			}
			if tt.want != nil && header.GetLastMerge().GetMergedAtMs() != *tt.want {
				t.Fatalf("last merge = %v, want %d", header.GetLastMerge(), *tt.want)
			}
			if tt.want != nil && header.GetLastMerge().GetWorkspace().GetId() != string(tt.wantWS) {
				t.Fatalf("last merge workspace = %v, want %s", header.GetLastMerge().GetWorkspace(), tt.wantWS)
			}
		})
	}
}

func TestTheMergeQueueHeaderCountsTheMergesThatLandedToday(t *testing.T) {
	dayStart := time.Date(epoch.Year(), epoch.Month(), epoch.Day(), 0, 0, 0, 0, epoch.Location())
	today, earlierToday, yesterday := dayStart.Add(time.Second), dayStart.Add(time.Minute), dayStart.Add(-time.Second)
	tests := []struct {
		name   string
		merges map[ids.WorkspaceID]*time.Time
		want   uint32
	}{
		{name: "one merge today", merges: map[ids.WorkspaceID]*time.Time{"w-testing": &today}, want: 1},
		{name: "every merge of today", merges: map[ids.WorkspaceID]*time.Time{"w-testing": &today, "w-evicted": &earlierToday}, want: 2},
		{name: "a merge of yesterday is not counted", merges: map[ids.WorkspaceID]*time.Time{"w-testing": &earlierToday, "w-evicted": &yesterday}, want: 1},
		{name: "only merges of yesterday", merges: map[ids.WorkspaceID]*time.Time{"w-testing": &yesterday}, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := newQueueFixture()
			for i, ws := range f.reg.Workspaces {
				f.reg.Workspaces[i].MergedAt = tt.merges[ws.ID]
			}
			r.SetRegistry(f.reg)
			queueAll(r, nil)

			// Act
			header := queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue()

			// Assert
			if got := header.GetLastMerge().GetMergesToday(); got != tt.want {
				t.Fatalf("merges today = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestTheMergeQueueHeaderCountsALandedBatchBeforeItsMergesConclude(t *testing.T) {
	landed, earlier := epoch.Add(-time.Minute), epoch.Add(-time.Hour)
	tests := []struct {
		name string
		// concluded is when each concluded merge says it landed.
		concluded map[ids.WorkspaceID]*time.Time
		landed    []sidebar.LandedMerge
		wantAt    time.Time
		wantToday uint32
	}{
		{name: "every merge of the batch counts from its landing", concluded: map[ids.WorkspaceID]*time.Time{"w-evicted": &earlier},
			landed: []sidebar.LandedMerge{{Workspace: "w-wait-1", At: landed}, {Workspace: "w-wait-2", At: landed}}, wantAt: landed, wantToday: 3},
		{name: "a concluded merge of the batch counts once", concluded: map[ids.WorkspaceID]*time.Time{"w-wait-1": &landed},
			landed: []sidebar.LandedMerge{{Workspace: "w-wait-1", At: landed}, {Workspace: "w-wait-2", At: landed}}, wantAt: landed, wantToday: 2},
		{name: "a queue with no landed batch counts the concluded alone", concluded: map[ids.WorkspaceID]*time.Time{"w-evicted": &earlier}, wantAt: earlier, wantToday: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := newQueueFixture()
			for i, ws := range f.reg.Workspaces {
				f.reg.Workspaces[i].MergedAt = tt.concluded[ws.ID]
			}
			r.SetRegistry(f.reg)

			// Act
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{Repository: repo.ID, Landed: tt.landed, Line: []sidebar.QueueEntry{
				{Workspace: "w-wait-1", Batch: sidebar.BatchLanded}, {Workspace: "w-wait-2", Batch: sidebar.BatchLanded}}})

			// Assert
			last := queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue().GetLastMerge()
			if last.GetMergedAtMs() != tt.wantAt.UnixMilli() || last.GetMergesToday() != tt.wantToday {
				t.Fatalf("last merge = %v, want %d merges today, the last at %d", last, tt.wantToday, tt.wantAt.UnixMilli())
			}
		})
	}
}

func TestAFoldedQueueStillShowsAnEvictedMerge(t *testing.T) {
	tests := []struct {
		name   string
		folded bool
		ws     ids.WorkspaceID
		want   string
	}{
		{name: "a folded queue leaves an evicted merge visible", folded: true, ws: "w-evicted", want: "unselected_visible"},
		{name: "an unfolded queue shows an evicted merge", folded: false, ws: "w-evicted", want: "unselected_visible"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := newQueueFixture()
			for i, ws := range f.reg.Workspaces {
				if ws.ID == f.lead {
					f.reg.Workspaces[i].ChildrenFolded = tt.folded
				}
			}
			r.SetRegistry(f.reg)

			// Act
			queueAll(r, nil)

			// Assert
			if got := visibilities(t, r)[string(tt.ws)]; got != tt.want {
				t.Fatalf("visibility of %s = %s, want %s", tt.ws, got, tt.want)
			}
		})
	}
}

func TestAPausedQueuesHeaderCarriesItsRecord(t *testing.T) {
	at := epoch.UnixMilli()
	deployCheck := &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_DeployCheck{DeployCheck: &frontendv1.RosterMergeQueuePauserDeployCheck{}}}
	tests := []struct {
		name  string
		pause *mergestate.MergeQueuePause
		hold  *sidebar.DeployCheckHold
		want  *frontendv1.RosterOpenRowSpaceMergeQueuePaused
	}{
		{name: "the user's pause", pause: pausedBy(), want: &frontendv1.RosterOpenRowSpaceMergeQueuePaused{PausedAtMs: &at,
			By: &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_User{User: &frontendv1.RosterMergeQueuePauserUser{}}}}},
		{name: "the host's pause for its fault", pause: &mergestate.MergeQueuePause{At: epoch, By: mergestate.MergeQueuePauser{Kind: mergestate.MergeQueuePauserHost, Cause: "too many open files in system"}},
			want: &frontendv1.RosterOpenRowSpaceMergeQueuePaused{PausedAtMs: &at,
				By: &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_Host{Host: &frontendv1.RosterMergeQueuePauserHost{Cause: "too many open files in system"}}}}},
		{name: "a workspace's hard stop", pause: &mergestate.MergeQueuePause{At: epoch, Hard: true, By: mergestate.MergeQueuePauser{Kind: mergestate.MergeQueuePauserWorkspace, Name: "doom"}},
			want: &frontendv1.RosterOpenRowSpaceMergeQueuePaused{PausedAtMs: &at, Hard: true,
				By: &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_Workspace{Workspace: &frontendv1.RosterMergeQueuePauserWorkspace{Name: "doom"}}}}},
		{name: "a pause recorded before its record was kept", pause: &mergestate.MergeQueuePause{}, want: &frontendv1.RosterOpenRowSpaceMergeQueuePaused{}},
		{name: "a queue its deploy check holds is paused by the deploy check since the hold began", hold: &sidebar.DeployCheckHold{Since: epoch},
			want: &frontendv1.RosterOpenRowSpaceMergeQueuePaused{PausedAtMs: &at, By: deployCheck}},
		{name: "a deploy check's hold whose start is not known carries no instant", hold: &sidebar.DeployCheckHold{},
			want: &frontendv1.RosterOpenRowSpaceMergeQueuePaused{By: deployCheck}},
		{name: "a real pause is drawn over the deploy check's hold", pause: pausedBy(), hold: &sidebar.DeployCheckHold{Since: epoch.Add(-time.Hour)},
			want: &frontendv1.RosterOpenRowSpaceMergeQueuePaused{PausedAtMs: &at,
				By: &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_User{User: &frontendv1.RosterMergeQueuePauserUser{}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			r.SetRegistry(newQueueFixture().reg)

			// Act
			queueAllHeld(r, tt.pause, tt.hold)

			// Assert
			if got := queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue().GetPaused(); !proto.Equal(got, tt.want) {
				t.Fatalf("paused = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTheMergeQueueHeaderOffersAnEscalationsRelease(t *testing.T) {
	tests := []struct {
		name  string
		stage sidebar.MediationStage
		want  bool
	}{
		{name: "an escalated check offers its release", stage: sidebar.MediationEscalated, want: true},
		{name: "a check the lead is still making offers none", stage: sidebar.MediationChecking},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := newQueueFixture()
			r.SetRegistry(f.reg)

			// Act
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: inLine("w-testing"),
				Mediation: &sidebar.QueueDeployCheck{Repo: repo.ID, Stage: tt.stage, Lead: f.lead}})

			// Assert
			if got := queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue().GetEscalation().GetRelease() != nil; got != tt.want {
				t.Fatalf("the header offers a release: %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAQueuesMembersTakeTabsAsAnyRowDoes(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	r.SetRegistry(newQueueFixture().reg)

	// Act
	queueAll(r, nil)

	// Assert
	for _, row := range rosterwalk.OpenRows(latest(t, r)) {
		if row.GetRow().GetQueue() != nil && row.GetTab().GetNumbered() == nil {
			t.Fatalf("member %s carries tab %v, want a numbered tab (A18)", rosterwalk.RowID(row.GetRow()), row.GetTab())
		}
	}
}

func TestTabsDrawsTheStoresQueueMembersInTheQueuesSpace(t *testing.T) {
	// Arrange
	f := newQueueFixture()
	for i, ws := range f.reg.Workspaces {
		if ws.ID == "w-wait-1" {
			f.reg.Workspaces[i].QueueJoined, f.reg.Workspaces[i].MergePending = true, true
		}
	}
	log := dlog.NewTestSurfaces()

	// Act
	tabs := sidebar.Tabs(f.reg, log.Global())

	// Assert: the joined workspace's tab follows every other row, its
	// space drawn last in its repository.
	if last := tabs[len(tabs)-1].Workspace.ID; last != "w-wait-1" {
		t.Fatalf("the last tab is %s, want w-wait-1, drawn in the merge queue's space", last)
	}
}

func TestTabsDrawsTheStoresMediatorsInTheQueuesSpace(t *testing.T) {
	for _, tt := range []struct {
		name      string
		mediators []ids.WorkspaceID
		want      []string
	}{
		{name: "one a batch still holds is drawn in the queue", mediators: []ids.WorkspaceID{"w-mediator"}, want: []string{"w-parent", "w-last", "w-mediator"}},
		{name: "one no batch holds is a row of its repository", want: []string{"w-parent", "w-last", "w-mediator"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the queue is folded, so a tab in its space is withheld.
			lead := leadOf(placed(workspace("w-mq", "deploy-mediator"), 5), workspacestate.SpaceMergeQueue)
			lead.ChildrenFolded = true
			mediator := placed(workspace("w-mediator", "mediator"), 6)
			mediator.Parent = &lead.ID
			reg := registry(placed(workspace("w-parent", "parent"), 1), placed(workspace("w-last", "last"), 3), lead, mediator)
			reg.QueueMediators = tt.mediators

			// Act
			tabs := sidebar.Tabs(reg, dlog.NewTestLogger())

			// Assert
			var got []string
			for _, tab := range tabs {
				got = append(got, string(tab.Workspace.ID))
			}
			if !equal(got, tt.want) {
				t.Fatalf("the tabs = %v, want %v", got, tt.want)
			}
			if folded := tabs[len(tabs)-1].Fold != nil; folded != (len(tt.mediators) > 0) {
				t.Fatalf("the mediator's tab folded = %v, want the queue's fold over a member alone", folded)
			}
		})
	}
}

func TestAMemberWithNoMergeQueueLeadFailsHard(t *testing.T) {
	// Arrange: a registry the store can never hold: a joined workspace and no
	// merge queue lead.
	f := newQueueFixture()
	reg := f.reg
	reg.Workspaces = nil
	for _, ws := range f.reg.Workspaces {
		if ws.LeadsMergeQueue() || ws.ID == "w-fix" {
			continue
		}
		if ws.ID == "w-wait-1" {
			ws.QueueJoined, ws.MergePending = true, true
		}
		reg.Workspaces = append(reg.Workspaces, ws)
	}
	log := dlog.NewTestSurfaces()
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("Tabs drew a queue member with no merge queue lead, want a panic")
		}
		if !hasError(log.Records(), "daemon.sidebar.tabs") {
			t.Fatal("the broken tree was not recorded at error")
		}
	}()

	// Act
	sidebar.Tabs(reg, log.Global())
}

func TestABackloggedMergeQueueLeadIsStillDrawnAsItsSpace(t *testing.T) {
	// Arrange
	r, _ := newResolver(t)
	f := newQueueFixture()
	for i, ws := range f.reg.Workspaces {
		if ws.ID == f.lead {
			f.reg.Workspaces[i].Backlogged = true
		}
	}
	r.SetRegistry(f.reg)

	// Act
	queueAll(r, nil)

	// Assert
	if got := spaceKindName(queueSpaceOf(t, latest(t, r))); got != "merge_queue" {
		t.Fatalf("the backlogged lead's row kind = %s, want merge_queue", got)
	}
}

func TestAFoldedRepositoryDrawsItsMergeQueueSpaceOnlyWhileTheQueueHoldsRows(t *testing.T) {
	const space = "[Merge queue: w-testing w-rebasing fix w-wait-1 w-wait-2]"
	tests := []struct {
		name       string
		repoFolded bool
		empty      bool
		wantRows   []string
	}{
		{name: "an unfolded repository draws a non-empty queue", wantRows: []string{"parent", space}},
		{name: "an unfolded repository draws no empty queue", empty: true, wantRows: []string{"parent"}},
		{name: "a folded repository draws a non-empty queue", repoFolded: true, wantRows: []string{"parent", space}},
		{name: "a folded repository draws no empty queue", repoFolded: true, empty: true, wantRows: []string{"parent"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := newResolver(t)
			f := newQueueFixture()
			if tt.empty {
				f.reg = registry(f.parent)
			}
			for i := range f.reg.Repositories {
				f.reg.Repositories[i].Folded = tt.repoFolded
			}
			r.SetRegistry(f.reg)

			// Act
			if !tt.empty {
				queueAll(r, nil)
			}

			// Assert
			roster := latest(t, r)
			if got := entryShape(roster.GetRepository().GetSpaces()[0]); !equal(got, tt.wantRows) {
				t.Fatalf("the repository's members = %v, want %v", got, tt.wantRows)
			}
		})
	}
}

// stagesNamed is a merge's one live stage, labeled TEXT.
func stagesNamed(text string) []*frontendv1.RosterRowDetailMergeStage {
	return []*frontendv1.RosterRowDetailMergeStage{{Label: &frontendv1.RosterRowDetailMergeStageLabel{Text: text, Round: 1}}}
}

// TestSameQueue moves one thing a merge queue states at a time: any move is
// another queue, and a restatement in values of its own is the same one.
func TestSameQueue(t *testing.T) {
	state := func() sidebar.MergeQueue {
		return sidebar.MergeQueue{
			Repository:  repo.ID,
			Pause:       pausedBy(),
			DeployCheck: &sidebar.DeployCheckHold{Since: epoch},
			Workspaces:  []ids.WorkspaceID{"a", "b"},
			Line:        []sidebar.QueueEntry{{Workspace: "a", Admitted: true, Stages: stagesNamed("tests")}, {Workspace: "b"}},
			Remediating: []sidebar.QueueEntry{{Workspace: "c"}},
			Mediation:   &sidebar.QueueDeployCheck{Repo: repo.ID, Stage: sidebar.MediationChecking},
			Deploying:   &sidebar.QueueEntry{Workspace: "d", Stages: stagesNamed("deploy")},
			Mediators:   []ids.WorkspaceID{"m"},
		}
	}
	tests := []struct {
		name string
		edit func(q *sidebar.MergeQueue)
		want bool
	}{
		{name: "a restatement", edit: func(*sidebar.MergeQueue) {}, want: true},
		{name: "another repository", edit: func(q *sidebar.MergeQueue) { q.Repository = "repo-2" }},
		{name: "the pause lifted", edit: func(q *sidebar.MergeQueue) { q.Pause = nil }},
		{name: "a pause of another kind", edit: func(q *sidebar.MergeQueue) { q.Pause.Hard = true }},
		{name: "the deploy check's hold lifted", edit: func(q *sidebar.MergeQueue) { q.DeployCheck = nil }},
		{name: "a deploy check held since another instant", edit: func(q *sidebar.MergeQueue) { q.DeployCheck.Since = afterTurnEnd }},
		{name: "a row leaving the queue", edit: func(q *sidebar.MergeQueue) { q.Workspaces = q.Workspaces[:1] }},
		{name: "a merge leaving the line", edit: func(q *sidebar.MergeQueue) { q.Line = q.Line[:1] }},
		{name: "the line in another order", edit: func(q *sidebar.MergeQueue) { q.Line[0], q.Line[1] = q.Line[1], q.Line[0] }},
		{name: "a merge admitted", edit: func(q *sidebar.MergeQueue) { q.Line[1].Admitted = true }},
		{name: "a merge's stage moving", edit: func(q *sidebar.MergeQueue) { q.Line[0].Stages = stagesNamed("deploy") }},
		{name: "a merge's stages gone", edit: func(q *sidebar.MergeQueue) { q.Line[0].Stages = nil }},
		{name: "a remediation ended", edit: func(q *sidebar.MergeQueue) { q.Remediating = nil }},
		{name: "a remediation's stage appearing", edit: func(q *sidebar.MergeQueue) { q.Remediating[0].Stages = stagesNamed("fix") }},
		{name: "the check at another stage", edit: func(q *sidebar.MergeQueue) { q.Mediation.Stage = sidebar.MediationEscalated }},
		{name: "the landed merge's deploy ended", edit: func(q *sidebar.MergeQueue) { q.Deploying = nil }},
		{name: "another landed merge deploying", edit: func(q *sidebar.MergeQueue) { q.Deploying.Workspace = "e" }},
		{name: "a mediator closed", edit: func(q *sidebar.MergeQueue) { q.Mediators = nil }},
		{name: "the landed merge's stage moving", edit: func(q *sidebar.MergeQueue) { q.Deploying.Stages = stagesNamed("health") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			before, after := state(), state()
			tt.edit(&after)

			// Act
			got := sidebar.SameQueue(before, after)

			// Assert
			if got != tt.want {
				t.Fatalf("SameQueue = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSameQueueTakesAnEmptyListAsNone(t *testing.T) {
	// Arrange
	none := sidebar.MergeQueue{Repository: repo.ID}
	empty := sidebar.MergeQueue{Repository: repo.ID, Workspaces: []ids.WorkspaceID{}, Line: []sidebar.QueueEntry{}, Remediating: []sidebar.QueueEntry{}, Mediators: []ids.WorkspaceID{}}

	// Act
	got := sidebar.SameQueue(none, empty)

	// Assert
	if !got {
		t.Fatal("a queue stating empty lists is taken as another than one stating none")
	}
}

// TestAQueuesChangeBuildsOnlyTheRowsItMoved pins which rows a queue's change
// draws again: those it moved, and no other row of the roster.
func TestAQueuesChangeBuildsOnlyTheRowsItMoved(t *testing.T) {
	standing := func(edit func(q *sidebar.MergeQueue)) func(sidebarResolver) {
		return func(r sidebarResolver) {
			q := sidebar.MergeQueue{
				Workspaces: []ids.WorkspaceID{"w-testing", "w-wait-1", "w-wait-2"},
				Line:       []sidebar.QueueEntry{{Workspace: "w-testing", Admitted: true}, {Workspace: "w-wait-1"}, {Workspace: "w-wait-2"}},
			}
			edit(&q)
			r.SetMergeQueue(theRepo, q)
		}
	}
	tests := []struct {
		name string
		act  func(r sidebarResolver)
		// rows is how many rows the change builds.
		rows int
	}{
		{name: "two waiting merges change places", rows: 2, act: standing(func(q *sidebar.MergeQueue) { q.Line[1], q.Line[2] = q.Line[2], q.Line[1] })},
		{name: "a merge's stage moves", rows: 1, act: standing(func(q *sidebar.MergeQueue) { q.Line[0].Stages = stagesNamed("tests") })},
		{name: "the queue is paused", rows: 3, act: standing(func(q *sidebar.MergeQueue) { q.Pause = pausedBy() })},
		{name: "the last merge in line leaves", rows: 1, act: standing(func(q *sidebar.MergeQueue) { q.Line, q.Workspaces = q.Line[:2], q.Workspaces[:2] })},
		{name: "a paused queue holds a workspace the registry does not carry", rows: 0, act: func(r sidebarResolver) {
			r.SetMergeQueue(otherQueue, sidebar.MergeQueue{Pause: pausedBy(), Workspaces: []ids.WorkspaceID{"w-unknown"}})
		}},
		{name: "a workspace joins a GitHub merge queue", rows: 1, act: func(r sidebarResolver) {
			r.SetGithubQueue([]sidebar.GithubQueueEntry{{Workspace: "w-parent", Place: 1, Total: 2}})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := scriptedRoster(t, clocktest.NewFake(t, epoch), newQueueFixture().reg)
			standing(func(*sidebar.MergeQueue) {})(r)
			r.Settle()
			mark := len(r.surfaces.Records())

			// Act
			tt.act(r)
			r.Settle()

			// Assert
			if got := rendersSince(t, r.surfaces.Records(), mark); got.renders != 1 || got.rowsBuilt != tt.rows {
				t.Fatalf("the change rendered %d rosters and built %d rows, want 1 and %d", got.renders, got.rowsBuilt, tt.rows)
			}
		})
	}
}

// TestARowPausedByTwoQueuesNamesTheFirst holds the one queue a row's paused
// marker is drawn from when two paused queues hold it, whichever was told last.
func TestARowPausedByTwoQueuesNamesTheFirst(t *testing.T) {
	for _, order := range [][]mergestate.RepoKey{{theRepo, otherQueue}, {otherQueue, theRepo}} {
		t.Run(string(order[0])+" told first", func(t *testing.T) {
			// Arrange
			r := live(t, arrange(t))
			r.SetMerge(theWS, mergingFacts())

			// Act
			for _, key := range order {
				r.SetMergeQueue(key, sidebar.MergeQueue{Pause: pausedBy(), Workspaces: []ids.WorkspaceID{theWS}})
			}
			onlyRow(t, r)

			// Assert
			got := dlog.FilterRecords(r.surfaces.Records(), dlog.RecordQuery{Operation: "daemon.sidebar.merge_paused_marker"})
			if first := string(min(theRepo, otherQueue)); len(got) == 0 || got[len(got)-1].Context["repo"] != first {
				t.Fatalf("the paused marker records %v, want the last naming %s", got, first)
			}
		})
	}
}
