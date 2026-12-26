package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/heldretry"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/children"
	"zettel/daemon/internal/landingreports"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/merge"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/turnpath"
	"zettel/daemon/internal/workspace"
	"zettel/daemon/internal/wsm"
	"zettel/daemon/internal/wsm/wsmtest"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// recordingRelay is a workspace.HostRelay that records feed tail returns and
// commit log opens.
type recordingRelay struct {
	tailReturns    []ids.WorkspaceID
	commitLogOpens []*zettelv1.OpenInEditorCommitLog
	terminalRuns   []*zettelv1.OpenInEditorTerminalCommand
}

func (r *recordingRelay) OpenInEditor(ids.WorkspaceID, string, *uint32) {}
func (r *recordingRelay) OpenCommitLog(_ ids.WorkspaceID, target *zettelv1.OpenInEditorCommitLog) {
	r.commitLogOpens = append(r.commitLogOpens, target)
}
func (r *recordingRelay) RunInTerminal(_ ids.WorkspaceID, target *zettelv1.OpenInEditorTerminalCommand) {
	r.terminalRuns = append(r.terminalRuns, target)
}
func (r *recordingRelay) ReloadWebapp(ids.WorkspaceID)         {}
func (r *recordingRelay) PublishHostWorkspace(ids.WorkspaceID) {}
func (r *recordingRelay) ReturnFeedToTail(ws ids.WorkspaceID) {
	r.tailReturns = append(r.tailReturns, ws)
}

func TestRelayForwarderCarriesReturnFeedToTailToTheBoundRelay(t *testing.T) {
	// Arrange.
	target := &recordingRelay{}
	var f relayForwarder
	f.Bind(target)

	// Act.
	f.ReturnFeedToTail("w1")

	// Assert.
	if !slices.Equal(target.tailReturns, []ids.WorkspaceID{"w1"}) {
		t.Fatalf("tail returns = %v, want [w1]", target.tailReturns)
	}
}

func TestRelayForwarderCarriesOpenCommitLogToTheBoundRelay(t *testing.T) {
	// Arrange.
	target := &recordingRelay{}
	var f relayForwarder
	f.Bind(target)
	log := &zettelv1.OpenInEditorCommitLog{RepositoryDir: "/repo", Branch: "master", Commit: "abc123"}

	// Act.
	f.OpenCommitLog("w1", log)

	// Assert.
	if len(target.commitLogOpens) != 1 || target.commitLogOpens[0] != log {
		t.Fatalf("commit log opens = %v, want the one forwarded", target.commitLogOpens)
	}
}

func TestRelayForwarderCarriesRunInTerminalToTheBoundRelay(t *testing.T) {
	// Arrange.
	target := &recordingRelay{}
	var f relayForwarder
	f.Bind(target)
	command := &zettelv1.OpenInEditorTerminalCommand{Command: "ls -la"}

	// Act.
	f.RunInTerminal("w1", command)

	// Assert.
	if len(target.terminalRuns) != 1 || target.terminalRuns[0] != command {
		t.Fatalf("terminal runs = %v, want the one forwarded", target.terminalRuns)
	}
}

func TestAnUnboundMergeMoverRefusesTheMove(t *testing.T) {
	// Arrange.
	f := &mergeForwarder{}

	// Act.
	err := f.SuspendForTransfer(context.Background(), "ws-1")

	// Assert.
	if !errors.Is(err, errMergeMoverUnbound) {
		t.Fatalf("SuspendForTransfer = %v, want errMergeMoverUnbound", err)
	}
}

// recordingMover records the moves a bound forwarder carries.
type recordingMover struct {
	calls []string
	// reviewHanded is the predicate the last ReviewQueues carried.
	reviewHanded func(ids.WorkspaceID) bool
}

func (m *recordingMover) SuspendForTransfer(_ context.Context, ws ids.WorkspaceID) error {
	m.calls = append(m.calls, "suspend "+string(ws))
	return nil
}

func (m *recordingMover) AdoptWorkspace(_ context.Context, ws ids.WorkspaceID) error {
	m.calls = append(m.calls, "adopt "+string(ws))
	return nil
}

func (m *recordingMover) ReviewQueues(_ context.Context, handedLater func(ids.WorkspaceID) bool) error {
	m.calls = append(m.calls, "review")
	m.reviewHanded = handedLater
	return nil
}

func (m *recordingMover) RecoverDisplaced(_ context.Context, last lastdaemon.Last) {
	m.calls = append(m.calls, fmt.Sprintf("displaced proven=%v", last.Proven()))
}

func (m *recordingMover) ServingWidened(context.Context) {
	m.calls = append(m.calls, "serving_widened")
}

func (m *recordingMover) DeployTakenOver() {
	m.calls = append(m.calls, "deploy_taken_over")
}

func (m *recordingMover) ReturnPausedMerges(_ context.Context, ws ids.WorkspaceID) error {
	m.calls = append(m.calls, "return_paused "+string(ws))
	return nil
}

func (m *recordingMover) Drain(context.Context) {
	m.calls = append(m.calls, "drain")
}

func (m *recordingMover) LeaseChanged(ws ids.WorkspaceID) {
	m.calls = append(m.calls, "lease "+string(ws))
}

func (m *recordingMover) TakeTestRunsOff(context.Context) (func(error), error) {
	m.calls = append(m.calls, "take_test_runs_off")
	return func(answered error) { m.calls = append(m.calls, fmt.Sprintf("release %v", answered)) }, nil
}

func TestTheMergeForwarderCarriesTheTestServicesHold(t *testing.T) {
	cases := []struct {
		name  string
		bound bool
		want  []string
	}{
		{name: "bound, to the orchestrator", bound: true, want: []string{"take_test_runs_off", "release <nil>"}},
		{name: "unbound, to nobody: no merge exists yet, so no gate holds a run", bound: false, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &mergeForwarder{}
			target := &recordingMover{}
			if tc.bound {
				f.Bind(target)
			}

			// Act.
			release, err := f.TakeTestRunsOff(context.Background())
			if err == nil {
				release(nil)
			}

			// Assert.
			if err != nil || !reflect.DeepEqual(target.calls, tc.want) {
				t.Fatalf("TakeTestRunsOff = %v, calls = %v, want %v", err, target.calls, tc.want)
			}
		})
	}
}

func TestTheMergeForwarderCarriesALeaseChange(t *testing.T) {
	cases := []struct {
		name  string
		bound bool
		want  []string
	}{
		{name: "bound, to the orchestrator", bound: true, want: []string{"lease ws-1"}},
		{name: "unbound, to nobody: no merge exists yet to wait on a lease", bound: false, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &mergeForwarder{}
			target := &recordingMover{}
			if tc.bound {
				f.Bind(target)
			}

			// Act.
			f.LeaseChanged("ws-1")

			// Assert.
			if !reflect.DeepEqual(target.calls, tc.want) {
				t.Fatalf("calls = %v, want %v", target.calls, tc.want)
			}
		})
	}
}

func (m *recordingMover) TakeRequestingTurn(ws ids.WorkspaceID, turn ids.TurnID) bool {
	m.calls = append(m.calls, "take "+string(ws)+" "+string(turn))
	return true
}

func TestTheMergeForwarderCarriesARequestingTurnQuestion(t *testing.T) {
	cases := []struct {
		name  string
		bound bool
		want  bool
	}{
		{name: "bound, to the orchestrator", bound: true, want: true},
		{name: "unbound: no merge was asked for yet", bound: false, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &mergeForwarder{}
			if tc.bound {
				f.Bind(&recordingMover{})
			}

			// Act.
			got := f.TakeRequestingTurn("ws-1", "turn-1")

			// Assert.
			if got != tc.want {
				t.Fatalf("TakeRequestingTurn = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestABoundMergeMoverCarriesBothMoves(t *testing.T) {
	// Arrange.
	f := &mergeForwarder{}
	target := &recordingMover{}
	f.Bind(target)

	// Act.
	errs := errors.Join(f.SuspendForTransfer(context.Background(), "ws-1"), f.AdoptWorkspace(context.Background(), "ws-1"))

	// Assert.
	if errs != nil || len(target.calls) != 2 || target.calls[0] != "suspend ws-1" || target.calls[1] != "adopt ws-1" {
		t.Fatalf("calls = %v (%v), want both moves carried", target.calls, errs)
	}
}

func TestABoundMergeForwarderCarriesTheDrain(t *testing.T) {
	// Arrange.
	f := &mergeForwarder{}
	target := &recordingMover{}
	f.Bind(target)

	// Act.
	f.Drain(context.Background())

	// Assert.
	if len(target.calls) != 1 || target.calls[0] != "drain" {
		t.Fatalf("calls = %v, want the drain carried", target.calls)
	}
}

func TestTheMergeForwarderCarriesTheDisplacedTurnsRecovery(t *testing.T) {
	cases := []struct {
		name      string
		bound     bool
		want      []string
		wantPanic error
	}{
		{name: "bound, to the orchestrator, with its proof", bound: true, want: []string{"displaced proven=true"}},
		{name: "unbound, a wiring defect that panics", wantPanic: errMergeMoverUnbound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &mergeForwarder{}
			target := &recordingMover{}
			if tc.bound {
				f.Bind(target)
			}

			// Act.
			var panicked error
			func() {
				defer func() { panicked, _ = recover().(error) }()
				f.RecoverDisplaced(context.Background(), provenLast(t))
			}()

			// Assert.
			if !errors.Is(panicked, tc.wantPanic) || !reflect.DeepEqual(target.calls, tc.want) {
				t.Fatalf("panicked %v, calls = %v; want %v, %v", panicked, target.calls, tc.wantPanic, tc.want)
			}
		})
	}
}

// leftSettler is a rollout.MoveApplier whose only live method is the settle of
// the directories left alone.
type leftSettler struct {
	rollout.MoveApplier
	settled int
}

func (s *leftSettler) SettleLeftDirectories(context.Context) { s.settled++ }

func TestTheMoveForwarderCarriesTheLeftDirectoriesSettle(t *testing.T) {
	cases := []struct {
		name        string
		bound       bool
		wantSettled int
		wantPanic   error
	}{
		{name: "bound, to the verbs", bound: true, wantSettled: 1},
		{name: "unbound, a wiring defect that panics", wantPanic: errMoveApplierUnbound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &moveForwarder{}
			target := &leftSettler{}
			if tc.bound {
				f.Bind(target)
			}

			// Act.
			var panicked error
			func() {
				defer func() { panicked, _ = recover().(error) }()
				f.SettleLeftDirectories(context.Background())
			}()

			// Assert.
			if !errors.Is(panicked, tc.wantPanic) || target.settled != tc.wantSettled {
				t.Fatalf("panicked %v, settled %d; want %v, %d", panicked, target.settled, tc.wantPanic, tc.wantSettled)
			}
		})
	}
}

func TestAnUnboundMergeForwarderPanicsOnTheDrain(t *testing.T) {
	// Arrange.
	f := &mergeForwarder{}
	defer func() {
		// Assert.
		got := recover()
		err, ok := got.(error)
		if !ok || !errors.Is(err, errMergeMoverUnbound) {
			t.Fatalf("recovered %v, want a panic carrying errMergeMoverUnbound", got)
		}
	}()

	// Act.
	f.Drain(context.Background())
}

func TestTheMergeForwarderCarriesATakeoversEdges(t *testing.T) {
	widened := func(f *mergeForwarder) { f.ServingWidened(context.Background()) }
	cases := []struct {
		name      string
		edge      func(f *mergeForwarder)
		bound     bool
		want      []string
		wantPanic bool
	}{
		{name: "serving widened, bound to the orchestrator", edge: widened, bound: true, want: []string{"serving_widened"}},
		{name: "serving widened, unbound, a wiring defect that panics", edge: widened, wantPanic: true},
		{name: "a deploy taken over, bound to the orchestrator", edge: (*mergeForwarder).DeployTakenOver, bound: true, want: []string{"deploy_taken_over"}},
		{name: "a deploy taken over, unbound, a wiring defect that panics", edge: (*mergeForwarder).DeployTakenOver, wantPanic: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &mergeForwarder{}
			target := &recordingMover{}
			if tc.bound {
				f.Bind(target)
			}
			defer func() {
				// Assert.
				got := recover()
				if tc.wantPanic {
					err, ok := got.(error)
					if !ok || !errors.Is(err, errMergeMoverUnbound) {
						t.Fatalf("recovered %v, want a panic carrying errMergeMoverUnbound", got)
					}
					return
				}
				if got != nil || !reflect.DeepEqual(target.calls, tc.want) {
					t.Fatalf("recovered %v, calls = %v, want %v", got, target.calls, tc.want)
				}
			}()

			// Act.
			tc.edge(f)
		})
	}
}

// publishingVerbs is a workspace.Verbs whose only live method is the roster
// republish.
type publishingVerbs struct {
	workspace.Verbs
	calls int
	err   error
}

func (v *publishingVerbs) PublishRegistry(context.Context) error {
	v.calls++
	return v.err
}

func TestVerbsForwarderAnswersTheAttentionOnlyOnceTheVerbsExist(t *testing.T) {
	// Arrange.
	f, target := &verbsForwarder{}, &publishingVerbs{}

	// Act.
	early, before := f.attention()
	f.Bind(target)
	late, after := f.attention()

	// Assert.
	if before || early != nil || !after || late != turnpath.Attention(target) {
		t.Fatalf("the attention = (%v, %v) before the verbs and (%v, %v) after, want none, then the verbs", early, before, late, after)
	}
}

func TestVerbsForwarderPublishRegistryReachesTheBoundVerbs(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "a republish that succeeds", err: nil},
		{name: "a republish that fails", err: errors.New("roster unreadable")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			target := &publishingVerbs{err: tc.err}
			f := &verbsForwarder{}
			publish := f.publishRegistry("a test ran")
			f.Bind(target)

			// Act.
			err := publish(context.Background())

			// Assert.
			if target.calls != 1 || !errors.Is(err, tc.err) {
				t.Fatalf("calls = %d, err = %v; want one call answering %v", target.calls, err, tc.err)
			}
		})
	}
}

func TestVerbsForwarderPublishRegistryBeforeTheVerbsIsAnError(t *testing.T) {
	// Arrange.
	f := &verbsForwarder{}

	// Act.
	err := f.publishRegistry("a merge landed")(context.Background())

	// Assert.
	if err == nil || err.Error() != "zettel: a merge landed before the workspace verbs existed" {
		t.Fatalf("err = %v, want the wiring defect named", err)
	}
}

// rosterVerbs is a workspace.Verbs whose only live method is the light
// roster republish.
type rosterVerbs struct {
	workspace.Verbs
	causes []string
	err    error
}

func (v *rosterVerbs) RepublishRoster(_ context.Context, cause string) error {
	v.causes = append(v.causes, cause)
	return v.err
}

func TestVerbsForwarderRepublishRosterReachesTheBoundVerbsNamingItsCause(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "a republish that succeeds", err: nil},
		{name: "a republish that fails", err: errors.New("roster unreadable")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			target := &rosterVerbs{err: tc.err}
			f := &verbsForwarder{}
			republish := f.republishRoster("a branch was recounted")
			f.Bind(target)

			// Act.
			err := republish(context.Background())

			// Assert.
			if len(target.causes) != 1 || target.causes[0] != "a branch was recounted" || !errors.Is(err, tc.err) {
				t.Fatalf("causes = %v, err = %v; want one call naming the cause, answering %v", target.causes, err, tc.err)
			}
		})
	}
}

func TestVerbsForwarderRepublishRosterBeforeTheVerbsIsAnError(t *testing.T) {
	// Arrange.
	f := &verbsForwarder{}

	// Act.
	err := f.republishRoster("a session was parked")(context.Background())

	// Assert.
	if err == nil || err.Error() != "zettel: a session was parked before the workspace verbs existed" {
		t.Fatalf("err = %v, want the wiring defect named", err)
	}
}

// mergeVerbs is a workspace.Verbs whose live method is the merge
// orchestrator's reach into the verbs: the interrupt.
type mergeVerbs struct {
	workspace.Verbs
	interrupted []ids.WorkspaceID
}

func (v *mergeVerbs) Interrupt(_ context.Context, ws ids.WorkspaceID, _ workspace.InterruptTarget, _ bool) (workspace.InterruptOutcome, error) {
	v.interrupted = append(v.interrupted, ws)
	return workspace.InterruptOutcome{Turn: true}, nil
}

func TestVerbsForwarderBound(t *testing.T) {
	tests := []struct {
		name    string
		bind    bool
		wantErr string
	}{
		{name: "verbs bound", bind: true},
		{name: "verbs not yet bound", wantErr: "zettel: a test ran before the workspace verbs existed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &verbsForwarder{}
			target := &mergeVerbs{}
			if tc.bind {
				f.Bind(target)
			}

			// Act.
			verbs, err := f.bound("a test ran")

			// Assert.
			if tc.wantErr == "" && (err != nil || verbs != workspace.Verbs(target)) {
				t.Fatalf("bound = %v, %v; want the bound verbs", verbs, err)
			}
			if tc.wantErr != "" && (err == nil || err.Error() != tc.wantErr || verbs != nil) {
				t.Fatalf("bound = %v, %v; want %q", verbs, err, tc.wantErr)
			}
		})
	}
}

func TestVerbsForwarderMergeReachesBeforeTheVerbsAreErrors(t *testing.T) {
	tests := []struct {
		name string
		call func(f *verbsForwarder) error
		want string
	}{
		{name: "a merge tab interrupt", call: func(f *verbsForwarder) error {
			_, err := f.interruptTurn(context.Background(), "ws-1")
			return err
		}, want: "zettel: a merge tab's agent was interrupted before the workspace verbs existed"},
		{name: "a hold of a workspace's directory", call: func(f *verbsForwarder) error {
			_, err := f.holdDirectory(context.Background(), "op", "ws-1")
			return err
		}, want: "zettel: a landing held a workspace's directory before the workspace verbs existed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			err := tc.call(&verbsForwarder{})

			// Assert.
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestVerbsForwarderMergeReachesTheBoundVerbs(t *testing.T) {
	// Arrange.
	f := &verbsForwarder{}
	target := &mergeVerbs{}
	f.Bind(target)

	// Act.
	running, interruptErr := f.interruptTurn(context.Background(), "ws-1")

	// Assert.
	if interruptErr != nil || !running || len(target.interrupted) != 1 {
		t.Fatalf("interrupt = %v, %v (%v); want it carried to the verbs", running, interruptErr, target.interrupted)
	}
}

// directoryVerbs is a workspace.Verbs whose only live method is the directory
// hold: it records what it was asked and answers release and err.
type directoryVerbs struct {
	workspace.Verbs
	asked   []string
	release func()
	err     error
}

func (v *directoryVerbs) HoldDirectory(_ context.Context, op string, ws ids.WorkspaceID) (func(), error) {
	v.asked = append(v.asked, op+" "+string(ws))
	return v.release, v.err
}

func TestVerbsForwarderHoldsADirectoryThroughTheBoundVerbs(t *testing.T) {
	// Arrange.
	refused := errors.New("the gate is held")
	released := false
	f := &verbsForwarder{}
	target := &directoryVerbs{release: func() { released = true }, err: refused}
	f.Bind(target)

	// Act.
	release, err := f.holdDirectory(context.Background(), "daemon.merge.teardown", "ws-1")
	release()

	// Assert.
	if !errors.Is(err, refused) || !released || !slices.Equal(target.asked, []string{"daemon.merge.teardown ws-1"}) {
		t.Fatalf("holdDirectory = %v, released %v, asked %v; want it carried to the verbs and back", err, released, target.asked)
	}
}

// statusVerbs is a workspace.Verbs whose only live method is the status
// read: it answers status or err, and records the workspace it was asked.
type statusVerbs struct {
	workspace.Verbs
	asked  []ids.WorkspaceID
	status *zettelv1.WorkspaceStatus
	err    error
}

func (v *statusVerbs) Status(_ context.Context, ws ids.WorkspaceID) (*zettelv1.WorkspaceStatus, error) {
	v.asked = append(v.asked, ws)
	return v.status, v.err
}

func TestVerbsForwarderStatus(t *testing.T) {
	answered := &zettelv1.WorkspaceStatus{Standing: &zettelv1.WorkspaceStatusStanding{}}
	tests := []struct {
		name       string
		bind       bool
		err        error
		want       *zettelv1.WorkspaceStatus
		wantAsked  int
		wantErrMsg string
	}{
		{name: "a read the bound verbs answer", bind: true, want: answered, wantAsked: 1},
		{name: "a read the bound verbs refuse", bind: true, err: errors.New("registry unreadable"), wantAsked: 1, wantErrMsg: "registry unreadable"},
		{name: "a read before the verbs are bound", wantErrMsg: "zettel: a followed workspace's status was read before the workspace verbs existed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &verbsForwarder{}
			target := &statusVerbs{status: tc.want, err: tc.err}
			if tc.bind {
				f.Bind(target)
			}

			// Act.
			got, err := f.status(context.Background(), "ws-1")

			// Assert.
			if len(target.asked) != tc.wantAsked || (tc.wantAsked == 1 && target.asked[0] != "ws-1") {
				t.Fatalf("asked = %v, want %d read(s) of ws-1", target.asked, tc.wantAsked)
			}
			if tc.wantErrMsg == "" && (err != nil || got != tc.want) {
				t.Fatalf("status = %v, %v; want the bound verbs' answer", got, err)
			}
			if tc.wantErrMsg != "" && (err == nil || err.Error() != tc.wantErrMsg || got != nil) {
				t.Fatalf("status = %v, %v; want %q", got, err, tc.wantErrMsg)
			}
		})
	}
}

// finishingVerbs is a workspace.Verbs whose only live methods are the standing
// finishes' judgments: each records what it was asked and answers err.
type finishingVerbs struct {
	workspace.Verbs
	judged []string
	err    error
}

func (v *finishingVerbs) ReconsiderFinishRequest(_ context.Context, ws ids.WorkspaceID) error {
	v.judged = append(v.judged, string(ws))
	return v.err
}

func (v *finishingVerbs) ReconsiderFinishRequests(context.Context) error {
	v.judged = append(v.judged, "every")
	return v.err
}

func TestVerbsForwarderJudgesStandingFinishes(t *testing.T) {
	one := func(f *verbsForwarder) error { return f.reconsiderFinishRequest(context.Background(), "ws-1") }
	every := func(f *verbsForwarder) error { return f.reconsiderFinishRequests(context.Background()) }
	tests := []struct {
		name       string
		judge      func(f *verbsForwarder) error
		bind       bool
		err        error
		wantJudged []string
		wantErrMsg string
	}{
		{name: "one request the bound verbs judge", judge: one, bind: true, wantJudged: []string{"ws-1"}},
		{name: "one request whose judgment fails", judge: one, bind: true, err: errors.New("registry unreadable"), wantJudged: []string{"ws-1"}, wantErrMsg: "registry unreadable"},
		{name: "one request before the verbs are bound", judge: one, wantErrMsg: "zettel: a standing finish request was judged before the workspace verbs existed"},
		{name: "every request the bound verbs judge", judge: every, bind: true, wantJudged: []string{"every"}},
		{name: "every request whose judgment fails", judge: every, bind: true, err: errors.New("registry unreadable"), wantJudged: []string{"every"}, wantErrMsg: "registry unreadable"},
		{name: "every request before the verbs are bound", judge: every, wantErrMsg: "zettel: every standing finish request was judged before the workspace verbs existed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &verbsForwarder{}
			target := &finishingVerbs{err: tc.err}
			if tc.bind {
				f.Bind(target)
			}

			// Act.
			err := tc.judge(f)

			// Assert.
			if !slices.Equal(target.judged, tc.wantJudged) {
				t.Fatalf("judged %v, want %v", target.judged, tc.wantJudged)
			}
			if (err == nil) != (tc.wantErrMsg == "") || (err != nil && err.Error() != tc.wantErrMsg) {
				t.Fatalf("judgment = %v, want %q", err, tc.wantErrMsg)
			}
		})
	}
}

// boundReports answers a reports forwarder bound to the landing reports over
// a fresh in-memory state client.
func boundReports(t *testing.T) (*reportsForwarder, wsm.DB, *dlog.TestSurfaces) {
	t.Helper()
	db := wsmtest.OpenMemory(t)
	logs := dlog.NewTestSurfaces()
	f := &reportsForwarder{}
	f.Bind(landingreports.New(landingreports.Deps{DB: db, Log: logs}))
	return f, db, logs
}

func TestReportsForwarderCoversTheLandingsThroughTheBoundService(t *testing.T) {
	// Arrange
	f, _, logs := boundReports(t)

	// Act
	err := f.CoverLandings(context.Background())

	// Assert
	if err != nil || !slices.ContainsFunc(logs.Records(), func(r dlog.Record) bool {
		return r.Level == "info" && r.Message == "the deploy covers the landings before it"
	}) {
		t.Fatalf("CoverLandings = %v; records %+v; want the service's own record of the cover", err, logs.Records())
	}
}

func TestReportsForwarderReachesNothingBeforeTheService(t *testing.T) {
	tests := []struct {
		name string
		call func(f *reportsForwarder) error
	}{
		{name: "a cover", call: func(f *reportsForwarder) error { return f.CoverLandings(context.Background()) }},
		{name: "a handback", call: func(f *reportsForwarder) error {
			return f.HandBack(context.Background(), "ws-1", workspacestate.Workspace{ID: "ws-1"}, merge.Ending{Kind: merge.EndingFailed})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := tt.call(&reportsForwarder{})

			// Assert
			if err == nil || err.Error() != "zettel: a landing report was asked for before the landing reports existed" {
				t.Fatalf("%s before the service = %v, want the error", tt.name, err)
			}
		})
	}
}

func TestReportsForwarderEndsADeployThroughTheBoundService(t *testing.T) {
	// Arrange: a service whose state read fails, so the deploy's end is
	// visible in its own record without a prompt path behind it.
	f, db, logs := boundReports(t)
	db.Close()

	// Act
	f.DeployEnded(context.Background(), false, nil)

	// Assert
	if !slices.ContainsFunc(logs.Records(), func(r dlog.Record) bool {
		return r.Level == "error" && r.Message == "could not take the landings the deploy carries; they stay waiting for the next deploy"
	}) {
		t.Fatalf("records = %+v, want the service's own record of the deploy's end", logs.Records())
	}
}

func TestReportsForwarderHandsBackThroughTheBoundService(t *testing.T) {
	// Arrange: a released merge, which the service reports nowhere.
	f, _, logs := boundReports(t)

	// Act
	err := f.HandBack(context.Background(), "ws-1", workspacestate.Workspace{ID: "ws-1"},
		merge.Ending{Kind: merge.EndingAbandoned, Cause: merge.CauseUserDrop})

	// Assert
	if err != nil || !slices.ContainsFunc(logs.Records(), func(r dlog.Record) bool {
		return r.Level == "info" && r.Message == "a released merge hands no report back: whoever released it already knows"
	}) {
		t.Fatalf("HandBack = %v; records %+v; want the service's own record of the skip", err, logs.Records())
	}
}

func TestReportsForwarderEndingADeployBeforeTheServicePanics(t *testing.T) {
	// Arrange
	f := &reportsForwarder{}
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("DeployEnded before the service returned, want a panic: the graph's order is broken")
		}
	}()

	// Act
	f.DeployEnded(context.Background(), true, nil)
}

func TestFreshBootSettle(t *testing.T) {
	tests := []struct {
		name    string
		joining bool
		want    bool
	}{
		{name: "a fresh boot settles through the rollout", joining: false, want: true},
		{name: "a joining successor settles at its takeover instead", joining: true, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			settle := freshBootSettle(tt.joining, settlingController{})

			// Assert
			if (settle != nil) != tt.want {
				t.Fatalf("freshBootSettle(joining=%v) present = %v, want %v", tt.joining, settle != nil, tt.want)
			}
		})
	}
}

// settlingController is a rollout controller whose only method in use is
// SettleBoot.
type settlingController struct{ rollout.Controller }

func (settlingController) SettleBoot(context.Context) {}

// supersedingQueue is a prompt queue whose only verb is Supersede, answering
// retired and recording what it was asked.
type supersedingQueue struct {
	promptqueue.Service
	retired bool
	asked   []ids.TurnID
}

func (q *supersedingQueue) Supersede(_ context.Context, _ ids.WorkspaceID, turn ids.TurnID) (bool, error) {
	q.asked = append(q.asked, turn)
	return q.retired, nil
}

func TestHoldsForwarderSupersedesThroughTheBoundQueue(t *testing.T) {
	// Arrange
	f := &holdsForwarder{}
	q := &supersedingQueue{retired: true}
	f.Bind(q)

	// Act
	retired, err := f.Supersede(context.Background(), "ws-a", "turn-1")

	// Assert
	if err != nil || !retired || len(q.asked) != 1 || q.asked[0] != "turn-1" {
		t.Fatalf("Supersede = (%v, %v) asking %v, want the bound queue's answer for turn-1", retired, err, q.asked)
	}
}

func TestHoldsForwarderRefusesASupersessionBeforeTheQueue(t *testing.T) {
	// Arrange
	f := &holdsForwarder{}

	// Act
	retired, err := f.Supersede(context.Background(), "ws-a", "turn-1")

	// Assert
	if err == nil || retired {
		t.Fatalf("Supersede = (%v, %v), want a refusal before the queue is bound", retired, err)
	}
}

// judgingOrchestrator answers every landing's wait as awaits.
type judgingOrchestrator struct {
	merge.Orchestrator
	awaits bool
}

func (o judgingOrchestrator) LandingAwaitsJudgment(context.Context, ids.WorkspaceID) (bool, error) {
	return o.awaits, nil
}

func (o judgingOrchestrator) LandingStillToTell(context.Context, ids.WorkspaceID) (bool, error) {
	return o.awaits, nil
}

func TestJudgingForwarderSaysWhetherALandingIsStillToTell(t *testing.T) {
	// Arrange
	f := &judgingForwarder{}
	_, unbound := f.LandingStillToTell(context.Background(), "ws-a")
	f.Bind(judgingOrchestrator{awaits: true})

	// Act
	still, err := f.LandingStillToTell(context.Background(), "ws-a")

	// Assert
	if unbound == nil || err != nil || !still {
		t.Fatalf("unbound: %v; bound = (%v, %v); want a refusal, then the orchestrator's answer", unbound, still, err)
	}
}

func TestStandingForwarderAnswersThroughTheReporterOnceBound(t *testing.T) {
	// Arrange
	db := wsmtest.OpenMemory(t)
	ws := registerLinked(t, db)
	_, reporting, err := reportEdges(db, edgesTo(&toldWrites{}), dlog.NewTestLogger())
	if err != nil {
		t.Fatalf("reportEdges: %v", err)
	}
	f := &standingForwarder{}
	_, unbound := f.ToldStanding(context.Background(), ws)
	f.Bind(reporting.Reporter)

	// Act
	record, err := f.ToldStanding(context.Background(), ws)

	// Assert
	if unbound == nil || err != nil || record.ID != ws {
		t.Fatalf("unbound: %v; bound = %+v, %v; want a refusal, then the workspace", unbound, record, err)
	}
}

// drawnPanels records the subscriptions panel last drawn, and is every other
// surface of the children tracker, drawing nothing.
type drawnPanels struct {
	children.Feed
	names []string
}

func (d *drawnPanels) SetSubscriptions(_ ids.WorkspaceID, followed []viewapi.OpenChild) {
	d.names = nil
	for _, row := range followed {
		d.names = append(d.names, row.Name)
	}
}

func (*drawnPanels) SetOpenChildren(ids.WorkspaceID, []viewapi.OpenChild) {}

func (*drawnPanels) SetClosedChildren(ids.WorkspaceID, []viewapi.ClosedChild) {}

// failedEnds is a state client whose EndFollowings fails.
type failedEnds struct{ wsm.DB }

func (failedEnds) EndFollowings(context.Context, ids.WorkspaceID) ([]ids.WorkspaceID, error) {
	return nil, errors.New("disk full")
}

func TestThePanelListsAFollowedWorkspaceExactlyWhileTheSubscriptionIsStored(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		end   func(db followingsDB, subscriber, followed ids.WorkspaceID) error
		fails bool
	}{
		{name: "it ends with its workspace", end: func(db followingsDB, _, followed ids.WorkspaceID) error {
			_, err := db.EndFollowings(ctx, followed)
			return err
		}},
		{name: "its subscriber ends it", end: func(db followingsDB, subscriber, followed ids.WorkspaceID) error {
			_, err := db.UnsubscribeWorkspace(ctx, subscriber, followed)
			return err
		}},
		{name: "an end that failed leaves both", fails: true, end: func(db followingsDB, _, followed ids.WorkspaceID) error {
			db.DB = failedEnds{db.DB}
			_, err := db.EndFollowings(ctx, followed)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a subscriber following one finished workspace, drawn in its
			// footer.
			store := wsmtest.OpenMemory(t)
			followed := registerLinked(t, store)
			subscriber, _, err := store.RegisterWorkspace(ctx, "/repo-subscriber", workspacestate.RegisterFacts{Name: "subscriber", Branch: "subscriber", ParentBranch: "master", RepoDir: "/repo", DefaultBranch: "master"})
			if err != nil {
				t.Fatalf("RegisterWorkspace: %v", err)
			}
			if err := store.MarkFinished(ctx, followed, workspacestate.Finish{At: time.UnixMilli(1), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeDelivered}); err != nil {
				t.Fatalf("MarkFinished: %v", err)
			}
			records, err := store.ListWorkspaces(ctx)
			if err != nil {
				t.Fatalf("ListWorkspaces: %v", err)
			}
			drawn := &drawnPanels{}
			tracker := children.New(children.Deps{Feed: drawn, Footer: drawn, Topbar: drawn, Now: time.Now, Log: dlog.NewTestLogger()})
			tracker.SetRegistry(sidebarapi.Registry{Workspaces: records})
			panels := &followingPanels{}
			panels.Bind(tracker)
			db := followingsDB{DB: store, panels: panels}
			if _, err := db.SubscribeWorkspace(ctx, noticestate.WorkspaceSubscription{Subscriber: subscriber.ID, Followed: followed, Events: noticestate.LifecycleWorkspaceEvents(), SubscribedAt: time.UnixMilli(2)}); err != nil {
				t.Fatalf("SubscribeWorkspace: %v", err)
			}
			if !slices.Equal(drawn.names, []string{"feature"}) {
				t.Fatalf("drawn %v, want the followed workspace listed", drawn.names)
			}

			// Act
			err = tt.end(db, subscriber.ID, followed)

			// Assert
			stored, readErr := store.WorkspaceSubscriptions(ctx)
			if (err != nil) != tt.fails || readErr != nil {
				t.Fatalf("end = %v (read %v), want a failure %v", err, readErr, tt.fails)
			}
			want := 0
			if tt.fails {
				want = 1
			}
			if len(stored) != want || len(drawn.names) != want {
				t.Fatalf("stored %v, drawn %v; want %d of each", stored, drawn.names, want)
			}
		})
	}
}

func TestNoSubscriptionChangesBeforeThePanelsExist(t *testing.T) {
	// Arrange
	db := followingsDB{DB: wsmtest.OpenMemory(t), panels: &followingPanels{}}

	// Act
	_, err := db.EndFollowings(context.Background(), "ws-a")

	// Assert
	if err == nil {
		t.Fatal("EndFollowings = nil, want a refusal before the children tracker is bound")
	}
}

func TestJudgingForwarderAnswersThroughTheBoundOrchestrator(t *testing.T) {
	// Arrange
	f := &judgingForwarder{}
	f.Bind(judgingOrchestrator{awaits: true})

	// Act
	awaits, err := f.LandingAwaitsJudgment(context.Background(), "ws-a")

	// Assert
	if err != nil || !awaits {
		t.Fatalf("LandingAwaitsJudgment = (%v, %v), want the bound orchestrator's answer", awaits, err)
	}
}

func TestJudgingForwarderRefusesAQuestionBeforeTheOrchestrator(t *testing.T) {
	// Arrange
	f := &judgingForwarder{}

	// Act
	awaits, err := f.LandingAwaitsJudgment(context.Background(), "ws-a")

	// Assert
	if err == nil || awaits {
		t.Fatalf("LandingAwaitsJudgment = (%v, %v), want a refusal before the orchestrator is bound", awaits, err)
	}
}

func TestABoundMergeForwarderCarriesAQueueReview(t *testing.T) {
	// Arrange.
	f := &mergeForwarder{}
	target := &recordingMover{}
	f.Bind(target)

	// Act.
	err := f.ReviewQueues(context.Background(), func(ws ids.WorkspaceID) bool { return ws == "handed" })

	// Assert.
	if err != nil || !reflect.DeepEqual(target.calls, []string{"review"}) {
		t.Fatalf("ReviewQueues = %v, calls %v; want the review carried", err, target.calls)
	}
	if target.reviewHanded == nil || !target.reviewHanded("handed") || target.reviewHanded("other") {
		t.Fatal("the review reached the mover without the predicate it was given")
	}
}

func TestAnUnboundMergeForwarderRefusesAQueueReview(t *testing.T) {
	// Act.
	err := (&mergeForwarder{}).ReviewQueues(context.Background(), func(ids.WorkspaceID) bool { return false })

	// Assert.
	if err == nil {
		t.Fatal("an unbound forwarder carried a review to nobody")
	}
}

// answeringVerbs is a workspace.Verbs whose only live method is the cold
// gate's answer.
type answeringVerbs struct {
	workspace.Verbs
	answered []*zettelv1.AnswerColdGateRequest
	err      error
}

func (v *answeringVerbs) AnswerColdGate(_ context.Context, _ ids.WorkspaceID, answer *zettelv1.AnswerColdGateRequest) error {
	v.answered = append(v.answered, answer)
	return v.err
}

func TestVerbsForwarderAnswerColdGateReachesTheBoundVerbs(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "an answer the verb takes", err: nil},
		{name: "an answer the verb refuses", err: errors.New("no cold gate stands")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			target := &answeringVerbs{err: tc.err}
			f := &verbsForwarder{}
			f.Bind(target)
			pay := &zettelv1.AnswerColdGateRequest{Choice: &zettelv1.AnswerColdGateRequest_Pay{Pay: &zettelv1.AnswerColdGatePay{}}}

			// Act.
			err := f.answerColdGate(context.Background(), "w1", pay)

			// Assert.
			if len(target.answered) != 1 || target.answered[0] != pay || !errors.Is(err, tc.err) {
				t.Fatalf("answered %v, err = %v; want the pay answer once, answering %v", target.answered, err, tc.err)
			}
		})
	}
}

func TestVerbsForwarderSignInBeforeTheVerbsIsAnError(t *testing.T) {
	// Arrange.
	f := &verbsForwarder{}

	// Act.
	err := f.OnSignedIn("w1")

	// Assert.
	if err == nil || err.Error() != "zettel: a sign-in completed before the workspace verbs existed" {
		t.Fatalf("err = %v, want the wiring defect named", err)
	}
}

// signingVerbs is a workspace.Verbs whose only live method is the sign-in.
type signingVerbs struct {
	workspace.Verbs
	told []ids.WorkspaceID
}

func (v *signingVerbs) OnSignedIn(ws ids.WorkspaceID) { v.told = append(v.told, ws) }

func TestVerbsForwarderPassesASignInToTheVerbs(t *testing.T) {
	// Arrange.
	verbs := &signingVerbs{}
	f := &verbsForwarder{}
	f.Bind(verbs)

	// Act.
	err := f.OnSignedIn("w1")

	// Assert.
	if err != nil || len(verbs.told) != 1 || verbs.told[0] != "w1" {
		t.Fatalf("err = %v, told %v, want w1 told", err, verbs.told)
	}
}

func TestVerbsForwarderAnswerColdGateBeforeTheVerbsIsAnError(t *testing.T) {
	// Arrange.
	f := &verbsForwarder{}

	// Act.
	err := f.answerColdGate(context.Background(), "w1", &zettelv1.AnswerColdGateRequest{})

	// Assert.
	if err == nil || err.Error() != "zettel: a cold gate was answered for a prompt typed on claude.ai before the workspace verbs existed" {
		t.Fatalf("err = %v, want the wiring defect named", err)
	}
}

func TestTheMergeForwarderCarriesAPausedMergesReturn(t *testing.T) {
	cases := []struct {
		name    string
		bound   bool
		want    []string
		wantErr error
	}{
		{name: "a bound forwarder carries the return", bound: true, want: []string{"return_paused ws-1"}},
		{name: "an unbound forwarder refuses it", wantErr: errMergeMoverUnbound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &mergeForwarder{}
			target := &recordingMover{}
			if tc.bound {
				f.Bind(target)
			}

			// Act.
			err := f.ReturnPausedMerges(context.Background(), "ws-1")

			// Assert.
			if !errors.Is(err, tc.wantErr) || !reflect.DeepEqual(target.calls, tc.want) {
				t.Fatalf("ReturnPausedMerges = %v, calls %v; want %v and %v", err, target.calls, tc.wantErr, tc.want)
			}
		})
	}
}

// recordingSweeper is a deploy.FoldSweeper that counts its sweeps and answers err.
type recordingSweeper struct {
	sweeps int
	err    error
}

func (r *recordingSweeper) Sweep(context.Context) error {
	r.sweeps++
	return r.err
}

func TestFoldSweepForwarderCarriesTheSweepToTheBoundSweeper(t *testing.T) {
	// Arrange
	failed := errors.New("fold subsection: holds_current")
	target := &recordingSweeper{err: failed}
	f := &foldSweepForwarder{log: dlog.NewTestLogger()}
	f.Bind(target)

	// Act
	err := f.Sweep(context.Background())

	// Assert
	if target.sweeps != 1 || !errors.Is(err, failed) {
		t.Fatalf("sweeps = %d, err = %v, want the one sweep and its failure carried back", target.sweeps, err)
	}
}

func TestFoldSweepForwarderSweepingBeforeItIsBoundIsAnError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	f := &foldSweepForwarder{log: log}

	// Act
	err := f.Sweep(context.Background())

	// Assert
	if err == nil {
		t.Fatal("a sweep before the sweeper was bound was answered as success")
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.foldsweep.sweep"}); !ok {
		t.Fatal("the unbound sweep was not recorded at error")
	}
}

// heldSubmitter records the held prompts it is given.
type heldSubmitter struct{ keys []string }

func (s *heldSubmitter) SubmitHeld(_ context.Context, p heldretry.Prompt) (promptapi.HeldAnswer, error) {
	s.keys = append(s.keys, p.Key)
	return promptapi.HeldAnswer{Revised: true}, nil
}

func TestHeldPromptsForwarderSubmitsThroughTheBoundServer(t *testing.T) {
	// Arrange
	submitter := &heldSubmitter{}
	f := &heldPromptsForwarder{}
	f.Bind(submitter)

	// Act
	answer, err := f.SubmitHeld(context.Background(), heldretry.Prompt{Key: "k-1"})

	// Assert
	if err != nil || !answer.Revised || !slices.Equal(submitter.keys, []string{"k-1"}) {
		t.Fatalf("SubmitHeld = (%+v, %v) of %v, want the server's answer for k-1", answer, err, submitter.keys)
	}
}

func TestHeldPromptsForwarderBeforeTheServerIsAnError(t *testing.T) {
	// Act
	_, err := (&heldPromptsForwarder{}).SubmitHeld(context.Background(), heldretry.Prompt{Key: "k-1"})

	// Assert
	if err == nil || err.Error() != "zettel: a held prompt was submitted before the server existed" {
		t.Fatalf("SubmitHeld before the server = %v, want the error", err)
	}
}

// recordingForkPeers records which of the peers' calls reached it.
type recordingForkPeers struct{ calls []string }

func (p *recordingForkPeers) ServedBy(context.Context, ids.WorkspaceID) (string, error) {
	p.calls = append(p.calls, "served_by")
	return "elder:1", nil
}

func (p *recordingForkPeers) Probe(context.Context, string, ids.WorkspaceID) error {
	p.calls = append(p.calls, "probe")
	return nil
}

func (p *recordingForkPeers) Hold(context.Context, string, ids.WorkspaceID, workspace.ForkUse) error {
	p.calls = append(p.calls, "hold")
	return nil
}

func (p *recordingForkPeers) Await(context.Context, string, ids.WorkspaceID) error {
	p.calls = append(p.calls, "await")
	return nil
}

// forkPeerCalls makes each of the forwarder's calls once, answering each's
// error.
func forkPeerCalls(f *forkPeersForwarder) []error {
	ctx := context.Background()
	_, served := f.ServedBy(ctx, "ws-1")
	return []error{served, f.Probe(ctx, "elder:1", "ws-1"), f.Hold(ctx, "elder:1", "ws-1", nil), f.Await(ctx, "elder:1", "ws-1")}
}

func TestAnUnboundForkPeersForwarderRefusesEveryCall(t *testing.T) {
	// Arrange
	f := &forkPeersForwarder{}

	// Act
	errs := forkPeerCalls(f)

	// Assert
	for i, err := range errs {
		if !errors.Is(err, errForkPeersUnbound) {
			t.Errorf("call %d = %v, want errForkPeersUnbound", i, err)
		}
	}
}

func TestABoundForkPeersForwarderPassesEveryCallOn(t *testing.T) {
	// Arrange
	peers := &recordingForkPeers{}
	f := &forkPeersForwarder{}
	f.Bind(peers)

	// Act
	errs := forkPeerCalls(f)

	// Assert
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("calls = %v", err)
	}
	if want := []string{"served_by", "probe", "hold", "await"}; !slices.Equal(peers.calls, want) {
		t.Fatalf("calls = %v, want %v", peers.calls, want)
	}
}

func TestAMediatorsRefusalsAreTheMergeQueuesOwn(t *testing.T) {
	failed := errors.New("the disk is full")
	tests := []struct {
		name        string
		err         error
		taken, busy bool
	}{
		{name: "nothing refused"},
		{name: "a failure", err: failed},
		{name: "a name that cannot be taken", err: &workspace.Refusal{Arm: workspace.ArmNameHeld, Reason: "taken"}, taken: true, busy: true},
		{name: "a finish that must wait", err: &workspace.Refusal{Arm: "blocked", Reason: "a turn runs"}, busy: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			named, closed := mediatorNameError(tt.err), mediatorBusyError(tt.err)

			// Assert
			var name *merge.MediatorNameError
			var busy *merge.MediatorBusyError
			if errors.As(named, &name) != tt.taken || errors.As(closed, &busy) != tt.busy {
				t.Fatalf("name error %v, busy error %v; want a refused name %v and a wait %v", named, closed, tt.taken, tt.busy)
			}
			if !tt.taken && named != tt.err || !tt.busy && closed != tt.err {
				t.Fatalf("answered %v and %v, want every other error as it is", named, closed)
			}
		})
	}
}

func TestTheMoveForwarderCarriesTheMovesHolds(t *testing.T) {
	cases := []struct {
		name    string
		bound   bool
		wantErr error
	}{
		{name: "bound, to the verbs", bound: true},
		{name: "unbound, refused", wantErr: errMoveApplierUnbound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &moveForwarder{}
			target := &moveHolder{}
			if tc.bound {
				f.Bind(target)
			}

			// Act.
			_, holdErr := f.HoldMove(context.Background(), "w1")
			_, held, tryErr := f.TryHoldMove("w1")

			// Assert.
			if !errors.Is(holdErr, tc.wantErr) || !errors.Is(tryErr, tc.wantErr) || held != tc.bound {
				t.Fatalf("HoldMove = %v, TryHoldMove = (%v, %v); want %v and held %v", holdErr, held, tryErr, tc.wantErr, tc.bound)
			}
			if want := map[bool]int{true: 2}[tc.bound]; target.held != want {
				t.Fatalf("the verbs were asked %d times, want %d", target.held, want)
			}
		})
	}
}

// moveHolder is a rollout.MoveApplier whose only live methods are the holds.
type moveHolder struct {
	rollout.MoveApplier
	held int
}

func (h *moveHolder) HoldMove(context.Context, ids.WorkspaceID) (deployapi.HeldMove, error) {
	h.held++
	return deployapi.HeldMove{}, nil
}

func (h *moveHolder) TryHoldMove(ids.WorkspaceID) (deployapi.HeldMove, bool, error) {
	h.held++
	return deployapi.HeldMove{}, true, nil
}

// madeLeadVerbs is a workspace.Verbs whose live method is the owed worktrees'
// maker's reach into the verbs.
type madeLeadVerbs struct {
	workspace.Verbs
	leads []ids.WorkspaceID
}

func (v *madeLeadVerbs) BringUpMadeLead(_ context.Context, lead ids.WorkspaceID) error {
	v.leads = append(v.leads, lead)
	return nil
}

func TestVerbsForwarderBringsUpAMadeLead(t *testing.T) {
	tests := []struct {
		name    string
		bind    bool
		wantErr string
	}{
		{name: "verbs bound", bind: true},
		{name: "verbs not yet bound", wantErr: "zettel: a lead's owed worktree was made before the workspace verbs existed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &verbsForwarder{}
			target := &madeLeadVerbs{}
			if tc.bind {
				f.Bind(target)
			}

			// Act.
			err := f.bringUpMadeLead(context.Background(), "docs")

			// Assert.
			if tc.wantErr == "" && (err != nil || len(target.leads) != 1 || target.leads[0] != "docs") {
				t.Fatalf("bringUpMadeLead = %v for %v, want the lead brought up", err, target.leads)
			}
			if tc.wantErr != "" && (err == nil || err.Error() != tc.wantErr) {
				t.Fatalf("bringUpMadeLead = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
