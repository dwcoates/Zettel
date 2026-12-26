package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/turnlatch"
)

// fakeForkPeers is the daemons serving forks' parents: served answers
// ServedBy in order, its last answer standing, and every other call records
// the address and parent asked.
type fakeForkPeers struct {
	served    []string
	servedErr error
	probeErrs []error
	holdErrs  []error
	cut       *conversationv1.ForkCut
	awaitErrs []error
	probed    []string
	held      []string
	awaited   []string
}

func (p *fakeForkPeers) ServedBy(context.Context, ids.WorkspaceID) (string, error) {
	if p.servedErr != nil {
		return "", p.servedErr
	}
	if len(p.served) == 0 {
		return "", nil
	}
	address := p.served[0]
	if len(p.served) > 1 {
		p.served = p.served[1:]
	}
	return address, nil
}

func (p *fakeForkPeers) Probe(_ context.Context, address string, parent ids.WorkspaceID) error {
	p.probed = append(p.probed, address+" "+string(parent))
	return next(&p.probeErrs)
}

// next takes the next of ERRS, nil once none is left.
func next(errs *[]error) error {
	if len(*errs) == 0 {
		return nil
	}
	err := (*errs)[0]
	*errs = (*errs)[1:]
	return err
}

func (p *fakeForkPeers) Hold(ctx context.Context, address string, parent ids.WorkspaceID, use ForkUse) error {
	p.held = append(p.held, address+" "+string(parent))
	if err := next(&p.holdErrs); err != nil {
		return err
	}
	return use(ctx, p.cut)
}

func (p *fakeForkPeers) Await(_ context.Context, address string, parent ids.WorkspaceID) error {
	p.awaited = append(p.awaited, address+" "+string(parent))
	return next(&p.awaitErrs)
}

// remoteCut is another daemon's fork point through rec-remote at 555 with one
// turn open.
func remoteCut() *conversationv1.ForkCut {
	return forkPointResponse("rec-remote", 555, "turn-remote").GetSuccess()
}

func closed(latch <-chan struct{}) bool {
	select {
	case <-latch:
		return true
	default:
		return false
	}
}

// fakeDeliveries is the fleet's delivery exclusion: it records each hold and
// whether the work ran inside it, and runs the work.
type fakeDeliveries struct {
	held   []ids.WorkspaceID
	calls  []string
	inside bool
	err    error
}

func (d *fakeDeliveries) Exclusively(ctx context.Context, ws ids.WorkspaceID, what string, perform func(context.Context) error) error {
	d.held = append(d.held, ws)
	d.calls = append(d.calls, what)
	if d.err != nil {
		return d.err
	}
	d.inside = true
	defer func() { d.inside = false }()
	return perform(ctx)
}

// parentAccountRoot is the account root pendingFork's parent session was
// spawned under.
const parentAccountRoot = "/accounts/parent"

// pendingFork arranges a parent with a conversation and a child owing a fork
// of it, with a session row and no vendor id yet.
func pendingFork(f *fleetFixture) (parent, child workspacestate.Workspace) {
	parent, child = f.workspace("parent"), f.workspace("child")
	f.db.sessions[parent.ID] = sessionstate.Session{Workspace: parent.ID, VendorSessionID: "vendor-parent", ConfigDir: parentAccountRoot}
	f.db.sessions[child.ID] = sessionstate.Session{Workspace: child.ID, HostSessionID: "host-child"}
	if f.db.pendingForks == nil {
		f.db.pendingForks = map[ids.WorkspaceID]sessionstate.PendingFork{}
	}
	f.db.pendingForks[child.ID] = sessionstate.PendingFork{Workspace: child.ID, Parent: parent.ID}
	return parent, child
}

// forkPointResponse is a parent shim's fork point through RECORD at THROUGHMS
// with UNINHERITED open.
func forkPointResponse(record string, throughMs int64, uninherited ...string) *shimv1.GetForkPointResponse {
	turns := make([]*conversationv1.TurnId, 0, len(uninherited))
	for _, turn := range uninherited {
		turns = append(turns, &conversationv1.TurnId{Value: turn})
	}
	return &shimv1.GetForkPointResponse{Result: &shimv1.GetForkPointResponse_Success{Success: &conversationv1.ForkCut{
		Point: &conversationv1.ForkPoint{Extent: &conversationv1.ForkPoint_ThroughRecord{ThroughRecord: &conversationv1.ForkPointThroughRecord{
			Record: &conversationv1.ForkRecordToken{Value: record},
		}}},
		Through:          &conversationv1.ConversationThrough{AtMs: throughMs},
		UninheritedTurns: turns,
	}}}
}

func TestAForksFirstBringUpMakesTheForkThenResumesIt(t *testing.T) {
	// Arrange: no shim runs the parent.
	f := newFleetFixture(t)
	parent, child := pendingFork(f)
	f.client.response = startedResponse("forked-1")

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.client.forkSessionAsked) != 1 {
		t.Fatalf("ForkSession asked %d times, want once", len(f.client.forkSessionAsked))
	}
	asked := f.client.forkSessionAsked[0]
	if asked.GetParentVendorSessionId() != "vendor-parent" || asked.GetParentWorkspaceDir() != parent.Dir || asked.GetPoint().GetWhole() == nil {
		t.Fatalf("ForkSession asked %v, want the parent's whole transcript", asked)
	}
	if asked.GetParentAccountRoot() != parentAccountRoot {
		t.Fatalf("ForkSession parent_account_root = %q, want the root the parent was spawned under %q", asked.GetParentAccountRoot(), parentAccountRoot)
	}
	if !slices.Equal(f.deliveries.held, []ids.WorkspaceID{parent.ID}) {
		t.Fatalf("held = %v, want the parent's deliveries held once", f.deliveries.held)
	}
	resume := f.client.requests[len(f.client.requests)-1].GetResume()
	if resume.GetVendorSessionId() != "forked-1" {
		t.Fatalf("StartSession = %v, want a resume of the fork", f.client.requests[len(f.client.requests)-1])
	}
	if len(f.db.resolvedForks) != 1 {
		t.Fatalf("resolved forks = %+v, want the fork recorded once", f.db.resolvedForks)
	}
	lineage := f.db.resolvedForks[0].lineage
	if lineage.Parent != parent.ID || lineage.ParentBook != "book-parent" || lineage.ThroughMs != fixedNow.UnixMilli() || len(lineage.Uninherited) != 0 {
		t.Fatalf("lineage = %+v, want the parent's book bounded at now", lineage)
	}
	if got := f.feed.lineages[child.ID]; len(got) == 0 || len(got[len(got)-1]) != 1 || got[len(got)-1][0].Book.GetValue() != "book-parent" {
		t.Fatalf("lineages stated = %+v, want the parent's book", got)
	}
	if !slices.Contains(f.feed.freshBooks, child.ID) {
		t.Fatalf("fresh books = %v, want the fork's own book known empty", f.feed.freshBooks)
	}
}

func TestAForkNamesTheRootTheParentWasSpawnedUnderNotItsSelection(t *testing.T) {
	// Arrange: the reader selected another account for the parent, which the
	// parent has not been restarted into, so its transcript is still filed
	// under the root it was spawned under.
	f := newFleetFixture(t)
	parent, child := pendingFork(f)
	session := f.db.sessions[parent.ID]
	session.SelectedConfigDir = "/accounts/selected"
	f.db.sessions[parent.ID] = session
	f.client.response = startedResponse("forked-1")

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := f.client.forkSessionAsked[0].GetParentAccountRoot(); got != parentAccountRoot {
		t.Fatalf("ForkSession parent_account_root = %q, want the spawned-under root %q", got, parentAccountRoot)
	}
}

// rolledBackPoint is RESP naming TURNS as rolled back in the parent.
func rolledBackPoint(resp *shimv1.GetForkPointResponse, turns ...ids.TurnID) *shimv1.GetForkPointResponse {
	resp.GetSuccess().RolledBack = &conversationv1.ForkCutRolledBack{Turns: turnIDs(turns)}
	return resp
}

func TestAForkLeavesOutTheTurnsItsParentRolledBack(t *testing.T) {
	cases := []struct {
		name string
		// point is what the parent's running shim names; nil when no shim runs it.
		point *shimv1.GetForkPointResponse
		// recorded is the daemon's record; turn-7 and turn-8 when nil.
		recorded []ids.TurnID
		// asked is what the child's shim is told; the record when nil.
		asked []string
		want  []ids.TurnID
	}{
		{name: "no shim runs the parent", want: []ids.TurnID{"turn-7", "turn-8"}},
		{name: "a shim that says nothing of them", point: forkPointResponse("rec-9", 777, "turn-open"), want: []ids.TurnID{"turn-open", "turn-7", "turn-8"}},
		{name: "a rollback its shim knows and no record holds yet", recorded: []ids.TurnID{"turn-7"}, asked: []string{"turn-7", "turn-8"},
			point: rolledBackPoint(forkPointResponse("rec-9", 777, "turn-open"), "turn-7", "turn-8"), want: []ids.TurnID{"turn-open", "turn-7", "turn-8"}},
		{name: "a rollback recorded whose cut the vendor refused", asked: []string{},
			point: rolledBackPoint(forkPointResponse("rec-9", 777)), want: []ids.TurnID{"turn-7", "turn-8"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, child := pendingFork(f)
			if tc.recorded == nil {
				tc.recorded = []ids.TurnID{"turn-7", "turn-8"}
			}
			if tc.asked == nil {
				tc.asked = []string{"turn-7", "turn-8"}
			}
			f.db.rolledBack = map[ids.WorkspaceID][]ids.TurnID{parent.ID: tc.recorded, child.ID: {"turn-child"}}
			if tc.point != nil {
				f.client.forkPoint = tc.point
				f.fleet.remember(parent.ID, &live{client: f.client})
			}
			f.client.response = startedResponse("forked-1")

			// Act
			err := f.fleet.Start(context.Background(), child.ID)

			// Assert
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			asked := []string{}
			for _, turn := range f.client.forkSessionAsked[0].GetRolledBackTurns() {
				asked = append(asked, turn.GetValue())
			}
			if !slices.Equal(asked, tc.asked) {
				t.Fatalf("ForkSession rolled_back_turns = %v, want %v", asked, tc.asked)
			}
			if got := f.db.resolvedForks[0].lineage.Uninherited; !slices.Equal(got, tc.want) {
				t.Fatalf("uninherited = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAForkOfARunningParentCutsWhereTheParentsShimSays(t *testing.T) {
	// Arrange: the parent's shim runs and names a cut with a turn in flight.
	f := newFleetFixture(t)
	parent, child := pendingFork(f)
	if err := f.fleet.Start(context.Background(), parent.ID); err != nil {
		t.Fatalf("Start parent: %v", err)
	}
	f.client.forkPoint = forkPointResponse("rec-9", 777, "turn-open")
	f.client.response = startedResponse("forked-1")
	var inside []bool
	f.client.onFork = func(string) { inside = append(inside, f.deliveries.inside) }

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start child: %v", err)
	}
	asked := f.client.forkSessionAsked[0]
	if asked.GetPoint().GetThroughRecord().GetRecord().GetValue() != "rec-9" {
		t.Fatalf("ForkSession point = %v, want the parent shim's cut", asked.GetPoint())
	}
	lineage := f.db.resolvedForks[0].lineage
	if lineage.ThroughMs != 777 || !slices.Equal(lineage.Uninherited, []ids.TurnID{"turn-open"}) {
		t.Fatalf("lineage = %+v, want the parent shim's bound and open turn", lineage)
	}
	if !slices.Equal(inside, []bool{true, true}) {
		t.Fatalf("calls inside the parent's hold = %v, want both shim calls held", inside)
	}
}

func TestAForkThatCannotBeMadeLeavesItOwedAndSaysWhy(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(f *fleetFixture, parent workspacestate.Workspace)
		message string
	}{
		{
			name: "the parent's shim names no point",
			arrange: func(f *fleetFixture, parent workspacestate.Workspace) {
				if err := f.fleet.Start(context.Background(), parent.ID); err != nil {
					t.Fatalf("Start parent: %v", err)
				}
				f.client.forkPoint = &shimv1.GetForkPointResponse{Result: &shimv1.GetForkPointResponse_Failure{Failure: &shimv1.GetForkPointFailure{
					Cause:  &shimv1.GetForkPointFailure_Unresolved{Unresolved: &shimv1.GetForkPointUnresolved{}},
					Detail: "a turn is in flight",
				}}}
			},
			message: "the fork's parent shim could name no fork point",
		},
		{
			name: "the parent's shim cannot be asked",
			arrange: func(f *fleetFixture, parent workspacestate.Workspace) {
				if err := f.fleet.Start(context.Background(), parent.ID); err != nil {
					t.Fatalf("Start parent: %v", err)
				}
				f.client.forkPointErr = errors.New("socket closed")
			},
			message: "the fork's parent shim could not be asked for the fork point",
		},
		{
			name: "the parent's rolled-back turns cannot be read",
			arrange: func(f *fleetFixture, _ workspacestate.Workspace) {
				f.db.rolledBackErr = errors.New("database is locked")
			},
			message: "the rolled-back turns of the conversation being forked could not be read",
		},
		{
			name: "the child's shim refuses the fork",
			arrange: func(f *fleetFixture, _ workspacestate.Workspace) {
				f.client.forkSession = &shimv1.ForkSessionResponse{Result: &shimv1.ForkSessionResponse_Failure{Failure: &shimv1.ForkSessionFailure{
					Cause:  &shimv1.ForkSessionFailure_UnknownSession{UnknownSession: &shimv1.ForkSessionUnknownSession{}},
					Detail: "no transcript",
				}}}
			},
			message: "the child's shim refused the fork",
		},
		{
			name: "the child's shim cannot be asked",
			arrange: func(f *fleetFixture, _ workspacestate.Workspace) {
				f.client.forkSessionErr = errors.New("socket closed")
			},
			message: "the child's shim could not be asked for the fork",
		},
		{
			name: "the parent's conversation records no account root",
			arrange: func(f *fleetFixture, parent workspacestate.Workspace) {
				f.db.sessions[parent.ID] = sessionstate.Session{Workspace: parent.ID, VendorSessionID: "vendor-parent"}
			},
			message: "the fork's parent conversation records no account root",
		},
		{
			name: "the parent has no conversation",
			arrange: func(f *fleetFixture, parent workspacestate.Workspace) {
				f.db.sessions[parent.ID] = sessionstate.Session{Workspace: parent.ID}
			},
			message: "the fork's parent has no conversation to fork",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, child := pendingFork(f)
			tc.arrange(f, parent)

			// Act
			err := f.fleet.Start(context.Background(), child.ID)

			// Assert
			if !errors.Is(err, ErrForkRefused) {
				t.Fatalf("Start = %v, want ErrForkRefused", err)
			}
			if _, owed := f.db.pendingForks[child.ID]; !owed || len(f.db.resolvedForks) != 0 {
				t.Fatalf("pending %v resolved %+v, want the fork still owed and nothing recorded", owed, f.db.resolvedForks)
			}
			if !fleetLogged(f, "error", opBringUp, tc.message) {
				t.Fatalf("records = %+v, want %q at error", f.log.logger.Records(), tc.message)
			}
		})
	}
}

func TestAForkMadeButNotRecordedFailsTheBringUp(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	_, child := pendingFork(f)
	f.db.resolveForkErr = errors.New("disk full")

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err == nil {
		t.Fatal("Start succeeded with the fork unrecorded")
	}
	if !fleetLogged(f, "error", opBringUp, "the fork was made but could not be recorded; the next bring-up forks again") {
		t.Fatalf("records = %+v, want the unrecorded fork logged", f.log.logger.Records())
	}
	if len(f.client.requests) != 0 {
		t.Fatalf("StartSession asked %d times, want none for an unrecorded fork", len(f.client.requests))
	}
}

func TestAForkIsNotMadeWhenTheParentsDeliveriesCannotBeHeld(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	_, child := pendingFork(f)
	f.deliveries.err = errors.New("queue down")

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err == nil || len(f.client.forkSessionAsked) != 0 {
		t.Fatalf("Start = %v with %d forks asked, want a failure and no fork", err, len(f.client.forkSessionAsked))
	}
}

func TestAForksLaterBringUpStatesItsRecordedLineage(t *testing.T) {
	// Arrange: a fork already made.
	f := newFleetFixture(t)
	parent, child := f.workspace("parent"), f.workspace("child")
	f.db.sessions[child.ID] = sessionstate.Session{Workspace: child.ID, VendorSessionID: "vendor-1"}
	f.db.lineage = map[ids.WorkspaceID][]sessionstate.ForkLineage{child.ID: {{
		Workspace: child.ID, Parent: parent.ID, ParentBook: "book-parent", ThroughMs: 5, Uninherited: []ids.TurnID{"t"},
	}}}

	// Act
	if err := f.fleet.Start(context.Background(), child.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Assert
	got := f.feed.lineages[child.ID]
	if len(got) != 1 || len(got[0]) != 1 {
		t.Fatalf("lineages stated = %+v, want the recorded generation once", got)
	}
	segment := got[0][0]
	if segment.Workspace != parent.ID || segment.Book.GetValue() != "book-parent" || segment.ThroughMs != 5 || !segment.Uninherited["t"] {
		t.Fatalf("segment = %+v, want the recorded lineage", segment)
	}
	if len(f.client.forkSessionAsked) != 0 {
		t.Fatal("a made fork was forked again")
	}
}

func TestABringUpFailsWhenTheLineageCannotBeRead(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := resumable(f)
	f.db.lineageErr = errors.New("db locked")

	// Act
	err := f.fleet.Start(context.Background(), ws)

	// Assert
	if err == nil || !fleetLogged(f, "error", opBringUp, "the workspace's fork lineage could not be read") {
		t.Fatalf("Start = %v, records %+v; want the failure logged", err, f.log.logger.Records())
	}
}

func TestABringUpFailsWhenThePendingForkCannotBeRead(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	_, child := pendingFork(f)
	f.db.pendingForkErr = errors.New("db locked")

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err == nil || !fleetLogged(f, "error", opBringUp, "whether the workspace owes a fork could not be read") {
		t.Fatalf("Start = %v, records %+v; want the failure logged", err, f.log.logger.Records())
	}
}

func TestFleetReadInheritedReadsTheBookFromTheStoreAndTellsNoView(t *testing.T) {
	cases := []struct {
		name    string
		after   *conversationv1.HistoryPointer
		through int64
		want    string
	}{
		{name: "the first page of a generation reads through its bound", through: 42, want: "through book-parent 42"},
		{name: "a later page reads after the served pointer", after: &conversationv1.HistoryPointer{Value: "p-3"}, want: "before book-parent p-3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			ws := parkAtColdGate(t, f)
			f.store.page = &conversationv1.HistoryPage{Boundary: &conversationv1.HistoryPage_Floor{Floor: &conversationv1.HistoryFloor{}}}

			// Act
			_, err := f.fleet.ReadInherited(context.Background(), ws, &conversationv1.AgentId{Value: "book-parent"}, tc.after, tc.through)

			// Assert
			if err != nil {
				t.Fatalf("ReadInherited: %v", err)
			}
			if len(f.store.asked) != 1 || f.store.asked[0] != tc.want {
				t.Fatalf("store asked %v, want %q", f.store.asked, tc.want)
			}
			if len(f.feed.mainAgents) != 0 {
				t.Fatalf("feed main agents = %v, want an inherited page to name none", f.feed.mainAgents)
			}
		})
	}
}

// fleetLogged reports whether the fleet fixture's log holds MESSAGE at LEVEL
// under OPERATION.
func fleetLogged(f *fleetFixture, level, operation, message string) bool {
	for _, r := range f.log.logger.Records() {
		if r.Level == level && r.Operation == operation && r.Message == message {
			return true
		}
	}
	return false
}

// nothingFinishedResponse is a parent shim answering that its turn in flight
// is its conversation's first.
func nothingFinishedResponse() *shimv1.GetForkPointResponse {
	return &shimv1.GetForkPointResponse{Result: &shimv1.GetForkPointResponse_Failure{Failure: &shimv1.GetForkPointFailure{
		Cause:  &shimv1.GetForkPointFailure_NothingFinished{NothingFinished: &shimv1.GetForkPointNothingFinished{}},
		Detail: "the turn-opening record r1 is the parent's first; no finished turn precedes it",
	}}}
}

func TestAForkOfAParentInItsFirstTurnIsRefusedAsNothingFinished(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	parent, child := pendingFork(f)
	if err := f.fleet.Start(context.Background(), parent.ID); err != nil {
		t.Fatalf("Start parent: %v", err)
	}
	f.client.forkPoint = nothingFinishedResponse()

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if !errors.Is(err, ErrForkRefused) || !errors.Is(err, ErrForkNothingFinished) {
		t.Fatalf("Start = %v, want ErrForkRefused wrapping ErrForkNothingFinished", err)
	}
	if len(f.client.forkSessionAsked) != 0 {
		t.Fatalf("ForkSession asked %d times, want the child's shim never asked", len(f.client.forkSessionAsked))
	}
	if !fleetLogged(f, "info", opBringUp, "the fork's parent's conversation holds no finished turn to fork") {
		t.Fatalf("records = %+v, want the first turn recorded at info", f.log.logger.Records())
	}
}

func TestProbeForkPointAnswersWhetherAForkCouldBeMade(t *testing.T) {
	cases := []struct {
		name      string
		running   bool
		forkPoint *shimv1.GetForkPointResponse
		pointErr  error
		want      error
	}{
		{name: "a parent with no running shim forks whole", running: false, want: nil},
		{name: "a parent that concluded a turn has a point", running: true, forkPoint: forkPointResponse("rec-1", 1), want: nil},
		{name: "a parent in its first turn has nothing finished", running: true, forkPoint: nothingFinishedResponse(), want: ErrForkNothingFinished},
		{name: "a parent whose shim cannot be asked fails", running: true, pointErr: errors.New("socket closed"), want: ErrForkRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			if tc.running {
				if err := f.fleet.Start(context.Background(), parent.ID); err != nil {
					t.Fatalf("Start parent: %v", err)
				}
			}
			f.client.forkPoint, f.client.forkPointErr = tc.forkPoint, tc.pointErr

			// Act
			err := f.fleet.ProbeForkPoint(context.Background(), f.log.logger, parent.ID)

			// Assert: the answer, and no delivery held while a connected shim is asked.
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("ProbeForkPoint = %v, want %v", err, tc.want)
			}
			if held := len(f.deliveries.held) != 0; held == tc.running {
				t.Fatalf("deliveries held = %v, want a hold only with no shim connected", f.deliveries.held)
			}
		})
	}
}

// ownAccountRoot is the account root ownPendingFork's session records.
const ownAccountRoot = "/accounts/own"

// ownPendingFork arranges a workspace bound to a fork of its own queue
// conversation, as the first switch into the queue bypass mode leaves it.
func ownPendingFork(f *fleetFixture) workspacestate.Workspace {
	ws := f.workspace("own")
	f.db.sessions[ws.ID] = sessionstate.Session{Workspace: ws.ID, HostSessionID: "host-own", ConfigDir: ownAccountRoot}
	if f.db.pendingForks == nil {
		f.db.pendingForks = map[ids.WorkspaceID]sessionstate.PendingFork{}
	}
	f.db.pendingForks[ws.ID] = sessionstate.PendingFork{Workspace: ws.ID, Parent: ws.ID, ParentVendorSessionID: "vendor-queue"}
	return ws
}

func TestAnOwnForksBringUpForksTheWholeConversationUnderNoHold(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := ownPendingFork(f)
	f.client.response = startedResponse("forked-1")

	// Act
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.client.forkSessionAsked) != 1 {
		t.Fatalf("ForkSession asked %d times, want once", len(f.client.forkSessionAsked))
	}
	asked := f.client.forkSessionAsked[0]
	if asked.GetParentVendorSessionId() != "vendor-queue" || asked.GetParentWorkspaceDir() != ws.Dir || asked.GetParentAccountRoot() != ownAccountRoot || asked.GetPoint().GetWhole() == nil {
		t.Fatalf("ForkSession asked %v, want the whole queue conversation under the workspace's own root", asked)
	}
	if len(f.deliveries.held) != 0 {
		t.Fatalf("held = %v, want no deliveries held for a conversation nothing drives", f.deliveries.held)
	}
	if got := f.client.requests[len(f.client.requests)-1].GetResume().GetVendorSessionId(); got != "forked-1" {
		t.Fatalf("StartSession resumed %q, want the fork", got)
	}
}

func TestAnOwnForkLeavesOutTheTurnsTheWorkspaceRolledBack(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := ownPendingFork(f)
	f.db.rolledBack = map[ids.WorkspaceID][]ids.TurnID{ws.ID: {"turn-7"}}
	f.client.response = startedResponse("forked-1")

	// Act
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if asked := f.client.forkSessionAsked[0].GetRolledBackTurns(); len(asked) != 1 || asked[0].GetValue() != "turn-7" {
		t.Fatalf("ForkSession rolled_back_turns = %v, want the workspace's", asked)
	}
	if got := f.db.resolvedForks[0].lineage.Uninherited; !slices.Equal(got, []ids.TurnID{"turn-7"}) {
		t.Fatalf("uninherited = %v, want the rolled-back turn", got)
	}
}

func TestAnOwnForkWhoseRolledBackTurnsCannotBeReadIsRefused(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := ownPendingFork(f)
	f.db.rolledBackErr = errors.New("database is locked")

	// Act
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert
	if !errors.Is(err, ErrForkRefused) {
		t.Fatalf("Start = %v, want ErrForkRefused", err)
	}
	if _, owed := f.db.pendingForks[ws.ID]; !owed || len(f.client.forkSessionAsked) != 0 {
		t.Fatalf("pending %v asked %d, want the fork still owed and nothing made", owed, len(f.client.forkSessionAsked))
	}
	if !fleetLogged(f, "error", opBringUp, "the rolled-back turns of the conversation being forked could not be read") {
		t.Fatalf("records = %+v, want the failed read at error", f.log.logger.Records())
	}
}

func TestAnOwnForkRecordsTheWorkspaceAsItsOwnParent(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := ownPendingFork(f)
	f.client.response = startedResponse("forked-1")

	// Act
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.db.resolvedForks) != 1 {
		t.Fatalf("resolved forks = %+v, want the fork recorded once", f.db.resolvedForks)
	}
	got := f.db.resolvedForks[0]
	if got.vendorSessionID != "forked-1" || got.lineage.Workspace != ws.ID || got.lineage.Parent != ws.ID || got.lineage.ThroughMs != fixedNow.UnixMilli() {
		t.Fatalf("resolved = %+v, want the fork of the workspace's own conversation bounded at now", got)
	}
	if _, owed := f.db.pendingForks[ws.ID]; owed {
		t.Fatal("the own fork is still owed after it was made")
	}
}

func TestAnOwnForkOfASessionRecordingNoAccountRootIsRefused(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := ownPendingFork(f)
	f.db.sessions[ws.ID] = sessionstate.Session{Workspace: ws.ID, HostSessionID: "host-own"}

	// Act
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert
	if !errors.Is(err, ErrForkRefused) {
		t.Fatalf("Start = %v, want ErrForkRefused", err)
	}
	if _, owed := f.db.pendingForks[ws.ID]; !owed || len(f.db.resolvedForks) != 0 || len(f.client.forkSessionAsked) != 0 {
		t.Fatalf("pending %v resolved %+v asked %d, want the fork still owed and nothing made", owed, f.db.resolvedForks, len(f.client.forkSessionAsked))
	}
	if !fleetLogged(f, "error", opBringUp, "the workspace whose own conversation is forked records no account root") {
		t.Fatalf("records = %+v, want the missing root at error", f.log.logger.Records())
	}
}

func TestAnOwnForkOfATranscriptForksItWhereTheTranscriptIsFiled(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := ownPendingFork(f)
	transcript := sessionstate.ForkTranscript{Dir: "/work/forgotten", AccountRoot: "/accounts/personal"}
	f.db.pendingForks[ws.ID] = sessionstate.PendingFork{Workspace: ws.ID, Parent: ws.ID, ParentVendorSessionID: "vendor-old", Transcript: transcript}
	f.client.response = startedResponse("forked-1")

	// Act
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.client.forkSessionAsked) != 1 {
		t.Fatalf("ForkSession asked %d times, want once", len(f.client.forkSessionAsked))
	}
	asked := f.client.forkSessionAsked[0]
	if asked.GetParentVendorSessionId() != "vendor-old" || asked.GetParentWorkspaceDir() != transcript.Dir ||
		asked.GetParentAccountRoot() != transcript.AccountRoot || asked.GetPoint().GetWhole() == nil {
		t.Fatalf("ForkSession asked %v, want the whole transcript where it is filed", asked)
	}
	if len(f.deliveries.held) != 0 {
		t.Fatalf("held = %v, want no deliveries held for a conversation nothing drives", f.deliveries.held)
	}
	if len(f.db.resolvedForks) != 1 || f.db.resolvedForks[0].lineage.Parent != ws.ID {
		t.Fatalf("resolved forks = %+v, want the fork recorded once as the workspace's own", f.db.resolvedForks)
	}
	if !fleetLogged(f, "info", opBringUp, "the own fork copies a transcript file's conversation") {
		t.Fatalf("records = %+v, want the transcript's location at info", f.log.logger.Records())
	}
}

func TestAForkOfAParentServedElsewhereCutsWhereItsDaemonSays(t *testing.T) {
	// Arrange: another daemon serves the parent; this one holds no client.
	f := newFleetFixture(t)
	parent, child := pendingFork(f)
	f.forkPeers.served, f.forkPeers.cut = []string{"elder:1"}, remoteCut()
	f.client.response = startedResponse("forked-1")

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !slices.Equal(f.forkPeers.held, []string{"elder:1 " + string(parent.ID)}) {
		t.Fatalf("peer holds = %v, want the parent held on its daemon once", f.forkPeers.held)
	}
	if len(f.deliveries.held) != 0 {
		t.Fatalf("local holds = %v, want none", f.deliveries.held)
	}
	if got := f.client.forkSessionAsked[0].GetPoint().GetThroughRecord().GetRecord().GetValue(); got != "rec-remote" {
		t.Fatalf("ForkSession point record = %q, want the serving daemon's", got)
	}
	lineage := f.db.resolvedForks[0].lineage
	if lineage.ThroughMs != 555 || !slices.Equal(lineage.Uninherited, []ids.TurnID{"turn-remote"}) {
		t.Fatalf("lineage = %+v, want the serving daemon's bound and open turn", lineage)
	}
}

func TestAForkFollowsAParentThatMoves(t *testing.T) {
	moved := fmt.Errorf("%w: not here", ErrForkParentMoved)
	cases := []struct {
		name      string
		served    []string
		holdErrs  []error
		wantErr   []error
		wantHeld  int
		wantLocal int
	}{
		{name: "a peer that no longer serves it leads to this daemon", served: []string{"elder:1", ""}, holdErrs: []error{moved}, wantHeld: 1, wantLocal: 1},
		{name: "served elsewhere once held here leads to that daemon", served: []string{"", "", "successor:1", "successor:1"}, wantHeld: 1, wantLocal: 1},
		{name: "served elsewhere before the hold leads there with nothing held here", served: []string{"", "successor:1", "successor:1"}, wantHeld: 1},
		{name: "a workspace moved away during the hold is followed", served: []string{"elder:1", "successor:1"}, holdErrs: []error{bounce.ErrMovedAway}, wantHeld: 2},
		{name: "a daemon asked twice ends the attempt", served: []string{"elder:1"}, holdErrs: []error{moved}, wantErr: []error{ErrForkRefused, ErrForkParentMoved}, wantHeld: 1},
		{name: "a peer's refusal is the fork's", served: []string{"elder:1"}, holdErrs: []error{ErrForkRefused}, wantErr: []error{ErrForkRefused}, wantHeld: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			_, child := pendingFork(f)
			f.forkPeers.served, f.forkPeers.holdErrs, f.forkPeers.cut = tc.served, tc.holdErrs, remoteCut()
			f.client.response = startedResponse("forked-1")

			// Act
			err := f.fleet.Start(context.Background(), child.ID)

			// Assert
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Fatalf("Start = %v, want %v", err, want)
				}
			}
			if len(tc.wantErr) == 0 && err != nil {
				t.Fatalf("Start: %v", err)
			}
			wantForks := 1
			if len(tc.wantErr) != 0 {
				wantForks = 0
			}
			if len(f.client.forkSessionAsked) != wantForks {
				t.Fatalf("ForkSession asked %d times, want %d", len(f.client.forkSessionAsked), wantForks)
			}
			if len(f.forkPeers.held) != tc.wantHeld || len(f.deliveries.held) != tc.wantLocal {
				t.Fatalf("peer holds = %v, local holds = %v, want %d and %d", f.forkPeers.held, f.deliveries.held, tc.wantHeld, tc.wantLocal)
			}
		})
	}
}

func TestAForkWhoseParentsDaemonCannotBeToldIsRefused(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(f *fleetFixture)
		want    error
		message string
	}{
		{
			name:    "the serving daemon cannot be read",
			arrange: func(f *fleetFixture) { f.forkPeers.servedErr = errors.New("database locked") },
			want:    ErrForkRefused,
			message: "could not tell which daemon serves the fork's parent",
		},
		{
			name:    "the fleet was built without fork peers",
			arrange: func(f *fleetFixture) { f.fleet.deps.ForkPeers = nil },
			message: "the fleet was built without fork peers; no fork can be made",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			_, child := pendingFork(f)
			tc.arrange(f)

			// Act
			err := f.fleet.Start(context.Background(), child.ID)

			// Assert
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Start = %v, want a refusal wrapping %v", err, tc.want)
			}
			if len(f.client.forkSessionAsked) != 0 || len(f.db.resolvedForks) != 0 {
				t.Fatalf("a fork was made: asked %d, resolved %+v", len(f.client.forkSessionAsked), f.db.resolvedForks)
			}
			if !fleetLogged(f, "error", opBringUp, tc.message) {
				t.Fatalf("records = %+v, want %q", f.log.logger.Records(), tc.message)
			}
		})
	}
}

func TestAParentWithNoClientIsForkedWholeOnlyWhenItsLockIsFree(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(f *fleetFixture)
		refused bool
		message string
		level   string
	}{
		{name: "a free lock", arrange: func(*fleetFixture) {}, level: "info", message: "no shim holds the fork's parent's lock; the whole transcript is forked"},
		{name: "a held lock", arrange: func(f *fleetFixture) { f.probeState = sessionlock.StateHeld }, refused: true, level: "error", message: "this daemon did not connect to the shim running the fork's parent within the bound; no fork is made"},
		{name: "an unknown lock", arrange: func(f *fleetFixture) { f.probeState = sessionlock.StateUnknown }, refused: true, level: "error", message: "could not tell whether a shim runs the fork's parent; no fork is made"},
		{name: "a failed probe", arrange: func(f *fleetFixture) { f.probeErr = errors.New("permission denied") }, refused: true, level: "error", message: "could not tell whether a shim runs the fork's parent; no fork is made"},
		{name: "an unreadable parent", arrange: func(f *fleetFixture) { f.db.workspaceErr = errors.New("database locked") }, refused: true, level: "error", message: "the fork's parent workspace could not be read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			f.fleet.forkConnectBound = time.Millisecond
			tc.arrange(f)
			var cut *conversationv1.ForkCut

			// Act
			err := f.fleet.HoldForkPoint(context.Background(), f.log.logger, parent.ID, func(_ context.Context, c *conversationv1.ForkCut) error {
				cut = c
				return nil
			})

			// Assert
			if tc.refused != errors.Is(err, ErrForkRefused) || tc.refused == (cut != nil) {
				t.Fatalf("HoldForkPoint = %v with cut %v, want refused = %t", err, cut, tc.refused)
			}
			if !tc.refused && (cut.GetPoint().GetWhole() == nil || cut.GetThrough().GetAtMs() != fixedNow.UnixMilli()) {
				t.Fatalf("cut = %v, want the whole transcript bounded at now", cut)
			}
			if !fleetLogged(f, tc.level, opBringUp, tc.message) {
				t.Fatalf("records = %+v, want %q", f.log.logger.Records(), tc.message)
			}
		})
	}
}

func TestHoldForkPointRunsNothingForAParentItCannotHold(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(f *fleetFixture)
		want    error
	}{
		{name: "served by another daemon", arrange: func(f *fleetFixture) { f.forkPeers.served = []string{"elder:1"} }, want: ErrForkParentMoved},
		{name: "the hold is refused", arrange: func(f *fleetFixture) { f.deliveries.err = bounce.ErrMovedAway }, want: bounce.ErrMovedAway},
		{name: "no delivery exclusion", arrange: func(f *fleetFixture) { f.fleet.deps.Deliveries = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			tc.arrange(f)
			ran := false

			// Act
			err := f.fleet.HoldForkPoint(context.Background(), f.log.logger, parent.ID, func(context.Context, *conversationv1.ForkCut) error {
				ran = true
				return nil
			})

			// Assert
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || ran {
				t.Fatalf("HoldForkPoint = %v, ran = %t, want %v and nothing run", err, ran, tc.want)
			}
		})
	}
}

func TestAProbeOfAParentServedElsewhereAsksItsDaemon(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	parent, _ := pendingFork(f)
	f.forkPeers.served, f.forkPeers.probeErrs = []string{"elder:1"}, []error{ErrForkNothingFinished}

	// Act
	err := f.fleet.ProbeForkPoint(context.Background(), f.log.logger, parent.ID)

	// Assert
	if !errors.Is(err, ErrForkNothingFinished) {
		t.Fatalf("ProbeForkPoint = %v, want the serving daemon's answer", err)
	}
	if !slices.Equal(f.forkPeers.probed, []string{"elder:1 " + string(parent.ID)}) {
		t.Fatalf("probed = %v, want the serving daemon asked once", f.forkPeers.probed)
	}
}

func TestLocalProbeForkPointAnswersOnlyForAParentServedHere(t *testing.T) {
	cases := []struct {
		name      string
		served    []string
		connected bool
		want      error
		wantHolds int
	}{
		{name: "served here with its shim connected", connected: true},
		// Only the hold tells a parent no shim runs from one being moved.
		{name: "served here with no shim connected", wantHolds: 1},
		{name: "served elsewhere", served: []string{"elder:1"}, want: ErrForkParentMoved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			f.forkPeers.served = tc.served
			if tc.connected {
				f.fleet.remember(parent.ID, &live{client: f.client})
			}

			// Act
			err := f.fleet.LocalProbeForkPoint(context.Background(), f.log.logger, parent.ID)

			// Assert
			if !errors.Is(err, tc.want) || len(f.forkPeers.probed) != 0 {
				t.Fatalf("LocalProbeForkPoint = %v (peer probes %v), want %v and no peer asked", err, f.forkPeers.probed, tc.want)
			}
			if len(f.deliveries.held) != tc.wantHolds {
				t.Fatalf("holds = %v, want %d", f.deliveries.held, tc.wantHolds)
			}
		})
	}
}

func TestLocalAwaitForkable(t *testing.T) {
	cases := []struct {
		name string
		// ask runs as the parent's shim is asked, which answers that the turn in
		// flight is the conversation's first unless ask changes the answer.
		ask  func(f *fleetFixture, parent ids.WorkspaceID, ends *turnlatch.Latches, leave func())
		want error
		// wantAlready is whether the wait is recorded as over before it began.
		wantAlready bool
	}{
		{name: "a parent with a finished turn waits for nothing", wantAlready: true, ask: func(f *fleetFixture, _ ids.WorkspaceID, _ *turnlatch.Latches, _ func()) {
			f.client.forkPoint = forkPointResponse("rec-9", 777)
		}},
		{name: "a turn that ends just after it was looked at", ask: func(_ *fleetFixture, parent ids.WorkspaceID, ends *turnlatch.Latches, _ func()) {
			ends.TurnEnded(parent)
		}},
		{name: "a parent that moves mid-turn", want: ErrForkParentMoved, ask: func(f *fleetFixture, parent ids.WorkspaceID, _ *turnlatch.Latches, _ func()) {
			f.stopServing(parent)
		}},
		{name: "a caller that leaves", want: context.Canceled, ask: func(_ *fleetFixture, _ ids.WorkspaceID, _ *turnlatch.Latches, leave func()) {
			leave()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			f.fleet.remember(parent.ID, &live{client: f.client})
			f.client.forkPoint = nothingFinishedResponse()
			ends := turnlatch.New()
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			f.client.onFork = func(string) { tc.ask(f, parent.ID, ends, leave) }

			// Act
			err := f.fleet.LocalAwaitForkable(ctx, f.log.logger, parent.ID, ends)

			// Assert
			if !errors.Is(err, tc.want) {
				t.Fatalf("LocalAwaitForkable = %v, want %v", err, tc.want)
			}
			if logged := fleetLogged(f, "info", opBringUp, "the fork's parent had already finished a turn when the wait for it began"); logged != tc.wantAlready {
				t.Fatalf("records = %+v, want the wait recorded as already over = %t", f.log.logger.Records(), tc.wantAlready)
			}
		})
	}
}

// stopServing moves WS off this daemon to the one at successor:1.
func (f *fleetFixture) stopServing(ws ids.WorkspaceID) {
	f.fleet.mu.Lock()
	f.fleet.removeStoodDownLocked(ws)
	f.fleet.mu.Unlock()
	f.forkPeers.served = []string{"successor:1"}
}

func TestForkableLatchWaitsWhereverTheParentIsServed(t *testing.T) {
	const ended = "the wait for the fork's parent to finish a turn ended without one; the create is tried again at once"
	moved := fmt.Errorf("%w: not here", ErrForkParentMoved)
	cases := []struct {
		name        string
		arrange     func(f *fleetFixture, parent ids.WorkspaceID)
		wantAwaited []string
		message     string
	}{
		{name: "served here", arrange: func(*fleetFixture, ids.WorkspaceID) {}},
		{name: "served elsewhere", arrange: func(f *fleetFixture, _ ids.WorkspaceID) { f.forkPeers.served = []string{"elder:1"} }, wantAwaited: []string{"elder:1"}},
		{
			name: "moved off this daemon mid-turn",
			arrange: func(f *fleetFixture, parent ids.WorkspaceID) {
				f.fleet.remember(parent, &live{client: f.client})
				f.client.forkPoint = nothingFinishedResponse()
				f.client.onFork = func(string) { f.stopServing(parent) }
			},
			wantAwaited: []string{"successor:1"},
		},
		{
			name: "moved off another daemon mid-turn",
			arrange: func(f *fleetFixture, _ ids.WorkspaceID) {
				f.forkPeers.served, f.forkPeers.awaitErrs = []string{"elder:1", "successor:1"}, []error{moved}
			},
			wantAwaited: []string{"elder:1", "successor:1"},
		},
		{
			name: "the wait on the other daemon fails",
			arrange: func(f *fleetFixture, _ ids.WorkspaceID) {
				f.forkPeers.served, f.forkPeers.awaitErrs = []string{"elder:1"}, []error{errors.New("connection reset")}
			},
			wantAwaited: []string{"elder:1"},
			message:     ended,
		},
		{
			name:    "the serving daemon cannot be told",
			arrange: func(f *fleetFixture, _ ids.WorkspaceID) { f.forkPeers.servedErr = errors.New("database locked") },
			message: ended,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			tc.arrange(f, parent.ID)

			// Act
			latch := f.fleet.ForkableLatch(context.Background(), f.log.logger, parent.ID, turnlatch.New())
			<-latch

			// Assert: the latch's close orders every read below.
			var want []string
			for _, address := range tc.wantAwaited {
				want = append(want, address+" "+string(parent.ID))
			}
			if !slices.Equal(f.forkPeers.awaited, want) {
				t.Fatalf("awaited = %v, want %v", f.forkPeers.awaited, want)
			}
			if logged := fleetLogged(f, "info", opBringUp, ended); logged != (tc.message != "") {
				t.Fatalf("records = %+v, want the failed wait recorded = %t", f.log.logger.Records(), tc.message != "")
			}
		})
	}
}

func TestAForkIsNotUsedWhenItsParentWasHandedOnMeanwhile(t *testing.T) {
	// Arrange: a handover that waits for no hold takes the parent as the child's
	// shim makes the fork.
	f := newFleetFixture(t)
	_, child := pendingFork(f)
	f.client.onFork = func(verb string) {
		if verb == "ForkSession" {
			f.forkPeers.served = []string{"successor:1"}
		}
	}

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if !errors.Is(err, ErrForkRefused) || errors.Is(err, ErrForkParentMoved) {
		t.Fatalf("Start = %v, want the fork refused and no other daemon asked", err)
	}
	if len(f.client.forkSessionAsked) != 1 || len(f.db.resolvedForks) != 0 {
		t.Fatalf("forks made = %d, recorded = %v, want one made and none recorded", len(f.client.forkSessionAsked), f.db.resolvedForks)
	}
	if !fleetLogged(f, "error", opBringUp, "the fork's point stopped standing while the fork was made; the fork is not used") {
		t.Fatalf("records = %+v, want the refusal recorded", f.log.logger.Records())
	}
}

// wholeForkPointResponse is a parent shim whose transcript held no record when it
// took the conversation up, and in which no turn has concluded since.
func wholeForkPointResponse() *shimv1.GetForkPointResponse {
	return &shimv1.GetForkPointResponse{Result: &shimv1.GetForkPointResponse_Success{Success: wholeForkPoint(1)}}
}

func TestForkPointStands(t *testing.T) {
	record := forkPointResponse("rec-9", 777).GetSuccess()
	cases := []struct {
		name string
		cut  *conversationv1.ForkCut
		// arrange sets what became of the parent since the point was named.
		arrange func(f *fleetFixture, parent ids.WorkspaceID)
		want    error
		saying  string
	}{
		{name: "a record, whatever the parent does since", cut: record, arrange: func(f *fleetFixture, _ ids.WorkspaceID) {
			f.client.forkPoint = nothingFinishedResponse()
		}},
		{name: "a record of a parent handed on", cut: record, want: ErrForkPointPassed, saying: "handed to another daemon", arrange: func(f *fleetFixture, _ ids.WorkspaceID) {
			f.forkPeers.served = []string{"successor:1"}
		}},
		{name: "the whole of a parent still driven by nothing", cut: wholeForkPoint(1), arrange: func(*fleetFixture, ids.WorkspaceID) {}},
		{name: "the whole of a conversation in which no turn ran since", cut: wholeForkPoint(1), arrange: func(f *fleetFixture, parent ids.WorkspaceID) {
			f.fleet.remember(parent, &live{client: f.client})
			f.client.forkPoint = wholeForkPointResponse()
		}},
		{name: "the whole of a parent whose session started", cut: wholeForkPoint(1), want: ErrForkPointPassed, saying: "or a turn of it began", arrange: func(f *fleetFixture, parent ids.WorkspaceID) {
			f.fleet.remember(parent, &live{client: f.client})
			f.client.forkPoint = forkPointResponse("rec-9", 777, "turn-9")
		}},
		{name: "the whole of a parent whose session started and rests", cut: wholeForkPoint(1), want: ErrForkPointPassed, saying: "a session of it started", arrange: func(f *fleetFixture, parent ids.WorkspaceID) {
			f.fleet.remember(parent, &live{client: f.client})
			f.client.forkPoint = forkPointResponse("rec-9", 777)
		}},
		{name: "the whole of a parent in its first turn now", cut: wholeForkPoint(1), want: ErrForkPointPassed, saying: "a session of it started", arrange: func(f *fleetFixture, parent ids.WorkspaceID) {
			f.fleet.remember(parent, &live{client: f.client})
			f.client.forkPoint = nothingFinishedResponse()
		}},
		{name: "the whole of a parent whose shim is coming up", cut: wholeForkPoint(1), want: ErrForkPointPassed, saying: "a session of it started", arrange: func(f *fleetFixture, _ ids.WorkspaceID) {
			f.probeState = sessionlock.StateHeld
		}},
		{name: "the whole of a parent that cannot be looked at", cut: wholeForkPoint(1), want: ErrForkRefused, saying: "permission denied", arrange: func(f *fleetFixture, _ ids.WorkspaceID) {
			f.probeErr = errors.New("permission denied")
		}},
		{name: "a parent whose daemon cannot be told", cut: record, want: ErrForkRefused, saying: "database locked", arrange: func(f *fleetFixture, _ ids.WorkspaceID) {
			f.forkPeers.servedErr = errors.New("database locked")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			tc.arrange(f, parent.ID)

			// Act
			err := f.fleet.ForkPointStands(context.Background(), f.log.logger, parent.ID, tc.cut)

			// Assert
			if !errors.Is(err, tc.want) || err != nil && !strings.Contains(err.Error(), tc.saying) {
				t.Fatalf("ForkPointStands = %v, want %v saying %q", err, tc.want, tc.saying)
			}
			if tc.want == ErrForkRefused && errors.Is(err, ErrForkPointPassed) || errors.Is(err, ErrForkParentMoved) {
				t.Fatalf("ForkPointStands = %v, want neither a lapse it could not see nor a parent to ask for again", err)
			}
		})
	}
}

func TestAStopTellsASessionWaitOnceTheShimIsGone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		killErr error
	}{{name: "killed"}, {name: "a kill that failed", killErr: errors.New("no such process")}} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the session has left the map, and a wait took its latch after.
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			f.client.killErr = tc.killErr
			moved := f.fleet.sessionsMoved.Changed()

			// Act
			err := f.fleet.teardown(context.Background(), parent.ID, &live{client: f.client}, &teardownRun{done: make(chan struct{})}, false, "stopped")

			// Assert
			if !errors.Is(err, tc.killErr) {
				t.Fatalf("teardown = %v, want %v", err, tc.killErr)
			}
			if !closed(moved) {
				t.Fatal("the wait was not told the shim is gone")
			}
		})
	}
}

func TestAProbeFollowsAParentThatMoves(t *testing.T) {
	moved := fmt.Errorf("%w: not here", ErrForkParentMoved)
	cases := []struct {
		name       string
		arrange    func(f *fleetFixture)
		wantErr    []error
		wantProbed []string
	}{
		{
			name: "a daemon that no longer serves it leads to this one",
			arrange: func(f *fleetFixture) {
				f.forkPeers.served, f.forkPeers.probeErrs = []string{"elder:1", ""}, []error{moved}
			},
			wantProbed: []string{"elder:1"},
		},
		{
			name: "a move under way here leads to the daemon it goes to",
			arrange: func(f *fleetFixture) {
				// The move detached the shim, and only the hold tells of it.
				f.forkPeers.served, f.probeState, f.deliveries.err = []string{"", "", "", "successor:1"}, sessionlock.StateHeld, bounce.ErrMovedAway
			},
			wantProbed: []string{"successor:1"},
		},
		{
			name:       "a daemon asked twice ends the attempt",
			arrange:    func(f *fleetFixture) { f.forkPeers.served, f.forkPeers.probeErrs = []string{"elder:1"}, []error{moved} },
			wantErr:    []error{ErrForkRefused, ErrForkParentMoved},
			wantProbed: []string{"elder:1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			tc.arrange(f)

			// Act
			err := f.fleet.ProbeForkPoint(context.Background(), f.log.logger, parent.ID)

			// Assert
			if len(tc.wantErr) == 0 && err != nil {
				t.Fatalf("ProbeForkPoint: %v", err)
			}
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Fatalf("ProbeForkPoint = %v, want %v", err, want)
				}
			}
			var want []string
			for _, address := range tc.wantProbed {
				want = append(want, address+" "+string(parent.ID))
			}
			if !slices.Equal(f.forkPeers.probed, want) {
				t.Fatalf("probed = %v, want %v", f.forkPeers.probed, want)
			}
		})
	}
}

func TestAForkWaitsForTheParentsShimToConnect(t *testing.T) {
	cases := []struct {
		name string
		ask  func(f *fleetFixture, parent ids.WorkspaceID) error
	}{
		{name: "a hold", ask: func(f *fleetFixture, parent ids.WorkspaceID) error {
			return f.fleet.HoldForkPoint(context.Background(), f.log.logger, parent, func(_ context.Context, cut *conversationv1.ForkCut) error {
				if got := cut.GetPoint().GetThroughRecord().GetRecord().GetValue(); got != "rec-9" {
					return fmt.Errorf("forked at %q, want the connected shim's point", got)
				}
				return nil
			})
		}},
		{name: "a probe", ask: func(f *fleetFixture, parent ids.WorkspaceID) error {
			return f.fleet.ProbeForkPoint(context.Background(), f.log.logger, parent)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the shim holds its lock, and this daemon connects to it
			// just after looking for its client.
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			f.client.forkPoint = forkPointResponse("rec-9", 777)
			f.fleet.probe = func(string, string) (sessionlock.State, error) {
				f.fleet.remember(parent.ID, &live{client: f.client})
				return sessionlock.StateHeld, nil
			}

			// Act
			err := tc.ask(f, parent.ID)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(f.deliveries.held) != 2 {
				t.Fatalf("holds = %v, want one before the connection and one after", f.deliveries.held)
			}
		})
	}
}

func TestAShimLetGoWhileItIsAskedIsWaitedOut(t *testing.T) {
	asks := map[string]func(f *fleetFixture, parent ids.WorkspaceID) error{
		"hold": func(f *fleetFixture, parent ids.WorkspaceID) error {
			return f.fleet.HoldForkPoint(context.Background(), f.log.logger, parent, func(context.Context, *conversationv1.ForkCut) error { return nil })
		},
		"probe": func(f *fleetFixture, parent ids.WorkspaceID) error {
			return f.fleet.LocalProbeForkPoint(context.Background(), f.log.logger, parent)
		},
	}
	cases := []struct {
		name string
		err  error
		// then is what became of the parent, once the shim was let go.
		then func(f *fleetFixture, parent ids.WorkspaceID)
		want error
	}{
		{name: "handed on", err: shimclient.ErrDetached, want: ErrForkParentMoved, then: func(f *fleetFixture, parent ids.WorkspaceID) { f.stopServing(parent) }},
		{name: "stopped", err: shimclient.ErrStandDownOrdered, then: func(f *fleetFixture, parent ids.WorkspaceID) {
			f.fleet.mu.Lock()
			defer f.fleet.mu.Unlock()
			f.fleet.removeStoodDownLocked(parent)
		}},
	}
	for ask, call := range asks {
		for _, tc := range cases {
			t.Run(ask+" "+tc.name, func(t *testing.T) {
				// Arrange
				f := newFleetFixture(t)
				parent, _ := pendingFork(f)
				f.fleet.remember(parent.ID, &live{client: f.client})
				f.client.forkPointErr = fmt.Errorf("%w: connection closed", tc.err)
				f.client.onFork = func(string) { tc.then(f, parent.ID) }

				// Act
				err := call(f, parent.ID)

				// Assert
				if !errors.Is(err, tc.want) {
					t.Fatalf("%s = %v, want %v", ask, err, tc.want)
				}
				for _, record := range f.log.logger.Records() {
					if record.Level == "error" {
						t.Fatalf("records = %+v, want no error", f.log.logger.Records())
					}
				}
			})
		}
	}
}

func TestAForksWaitForAConnectionEndsWithItsCaller(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	late, stop := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer stop()
	cases := []struct {
		name     string
		ctx      context.Context
		handover bool
		level    string
		message  string
	}{
		{name: "a caller that left", ctx: cancelled, handover: true, level: "info", message: "the start was cut short: its caller went away while it waited"},
		{name: "a caller out of time", ctx: late, level: "error", message: "the fork's caller ran out of time while the parent's shim was not connected"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			parent, _ := pendingFork(f)
			f.probeState = sessionlock.StateHeld

			// Act
			err := f.fleet.HoldForkPoint(tc.ctx, f.log.logger, parent.ID, func(context.Context, *conversationv1.ForkCut) error { return nil })

			// Assert
			if !errors.Is(err, ErrForkRefused) || HandedOver(err) != tc.handover {
				t.Fatalf("HoldForkPoint = %v (handover %t), want a refusal with handover = %t", err, HandedOver(err), tc.handover)
			}
			if !fleetLogged(f, tc.level, opBringUp, tc.message) {
				t.Fatalf("records = %+v, want %q", f.log.logger.Records(), tc.message)
			}
		})
	}
}

func TestAForkCopiesTheConversationTheParentHoldsUnderTheHold(t *testing.T) {
	// Arrange: the parent is cleared after its daemon was told and before its
	// deliveries are held.
	f := newFleetFixture(t)
	parent, child := pendingFork(f)
	f.client.response = startedResponse("forked-1")
	f.fleet.probe = func(string, string) (sessionlock.State, error) {
		f.db.sessions[parent.ID] = sessionstate.Session{Workspace: parent.ID, VendorSessionID: "vendor-cleared", ConfigDir: parentAccountRoot}
		return sessionlock.StateFree, nil
	}

	// Act
	err := f.fleet.Start(context.Background(), child.ID)

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := f.client.forkSessionAsked[0].GetParentVendorSessionId(); got != "vendor-cleared" {
		t.Fatalf("forked %q, want the conversation the parent held under the hold", got)
	}
}

func TestAReadOfTheParentsDaemonThatItsCallerCutIsNoFailure(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	parent, _ := pendingFork(f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.forkPeers.servedErr = ctx.Err()

	// Act
	err := f.fleet.ProbeForkPoint(ctx, f.log.logger, parent.ID)

	// Assert
	if !errors.Is(err, ErrForkRefused) || !HandedOver(err) {
		t.Fatalf("ProbeForkPoint = %v, want a refusal that reads as a handover", err)
	}
	if fleetLogged(f, "error", opBringUp, "could not tell which daemon serves the fork's parent") {
		t.Fatalf("records = %+v, want no error for a caller that left", f.log.logger.Records())
	}
}

func TestForkableLatchStaysOpenWhenTheDaemonEnds(t *testing.T) {
	// Arrange: the daemon ends while the parent's first turn runs.
	f := newFleetFixture(t)
	parent, _ := pendingFork(f)
	f.fleet.remember(parent.ID, &live{client: f.client})
	f.client.forkPoint = nothingFinishedResponse()
	lifetime, end := context.WithCancel(context.Background())
	f.client.onFork = func(string) { end() }

	// Act
	latch := make(chan struct{})
	f.fleet.awaitForkable(lifetime, f.log.logger, parent.ID, turnlatch.New(), latch)

	// Assert
	if closed(latch) {
		t.Fatal("the latch closed, so the ending daemon would run the held create")
	}
}
