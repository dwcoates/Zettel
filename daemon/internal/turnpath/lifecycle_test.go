package turnpath

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/latebound"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/sessionwatcher"
)

// fakeReporter records the fault opens and closes the lifecycle sink makes.
type fakeReporter struct {
	standing []viewstate.Fault
	opened   []viewstate.Fault
	closed   []ids.FaultID
	next     int
	// openErr scripts the state client's refusal of an OpenFault.
	openErr error
	// readErr scripts the state client's refusal of an OpenFaults read.
	readErr error
}

func (r *fakeReporter) Daemon(context.Context) (*zettelv1.DaemonHealthResponse, error) {
	return nil, fmt.Errorf("not used")
}

func (r *fakeReporter) Session(context.Context, ids.WorkspaceID) (*zettelv1.SessionHealthResponse, error) {
	return nil, fmt.Errorf("not used")
}

func (r *fakeReporter) OpenFault(_ context.Context, f viewstate.Fault) (ids.FaultID, error) {
	if r.openErr != nil {
		return "", r.openErr
	}
	r.next++
	id := ids.FaultID(fmt.Sprintf("f%d", r.next))
	f.ID = id
	r.opened = append(r.opened, f)
	return id, nil
}

func (r *fakeReporter) CloseFault(_ context.Context, id ids.FaultID) error {
	r.closed = append(r.closed, id)
	return nil
}

// OpenFaults answers the standing faults in scope, as the state client does.
func (r *fakeReporter) OpenFaults(_ context.Context, scope viewstate.FaultScope) ([]viewstate.Fault, error) {
	if r.readErr != nil {
		return nil, r.readErr
	}
	var out []viewstate.Fault
	for _, f := range r.standing {
		if scope.Kind != "" && f.Kind != scope.Kind {
			continue
		}
		if scope.Workspace != nil && (f.Workspace == nil || *f.Workspace != *scope.Workspace) {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

// newTestLifecycle is a lifecycle sink with nothing outside the module built
// yet, which is how the graph stands before the first session: a test installs
// what its case is about.
func newTestLifecycle(log dlog.Logger) *lifecycleSink {
	return &lifecycleSink{
		attention:   (&latebound.Ref[Attention]{}).Load,
		publishHost: func(ids.WorkspaceID) {},
		health:      (&latebound.Ref[health.Reporter]{}).Load,
		shims:       (&latebound.Ref[ShimReplacer]{}).Load,
		standDowns:  (&latebound.Ref[WithheldRetrier]{}).Load,
		turnEnded:   func(ids.WorkspaceID) {},
		fellFree:    func(ids.WorkspaceID) {},
		log:         log,
	}
}

// built is a component that exists already.
func built[T any](target T) func() (T, bool) {
	ref := &latebound.Ref[T]{}
	ref.Bind(target)
	return ref.Load
}

func newDiagnosticsSink(t *testing.T, reporter health.Reporter) *lifecycleSink {
	t.Helper()
	ref := &latebound.Ref[health.Reporter]{}
	ref.Bind(reporter)
	builds := &latebound.Ref[ShimReplacer]{}
	builds.Bind(&fakeBuildJudge{})
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.health = ref.Load
	sink.shims = builds.Load
	return sink
}

// fakeBuildJudge records the shim builds the lifecycle sink reports.
type fakeBuildJudge struct {
	rollout.Controller
	reported []string
}

func (f *fakeBuildJudge) ShimReported(ws ids.WorkspaceID, build string) {
	f.reported = append(f.reported, string(ws)+"="+build)
}

// fakeFreeQueue records the freeness edges the lifecycle sink hands on.
type fakeFreeQueue struct {
	promptqueue.Queue
	reconnects []ids.WorkspaceID
	frees      []ids.WorkspaceID
	departures []departedAt
	unobserved map[ids.WorkspaceID][]ids.TurnID
	adopted    []string
	held       []string
	restored   []string
}

func (f *fakeFreeQueue) OnJoiningRestored(ws ids.WorkspaceID, turn, into ids.TurnID) {
	f.restored = append(f.restored, string(ws)+"/"+string(turn)+"<-"+string(into))
}

func (f *fakeFreeQueue) OnTurnAdopted(ws ids.WorkspaceID, adopted sessionwatcher.AdoptedTurn) {
	f.adopted = append(f.adopted, string(ws)+"/"+string(adopted.Turn))
}

func (f *fakeFreeQueue) OnTurnHeldAtAttach(ws ids.WorkspaceID, held sessionwatcher.AdoptedTurn) {
	f.held = append(f.held, string(ws)+"/"+string(held.Turn))
}

func (f *fakeFreeQueue) OnTurnsEndedUnobserved(ws ids.WorkspaceID, turns []ids.TurnID) {
	if f.unobserved == nil {
		f.unobserved = map[ids.WorkspaceID][]ids.TurnID{}
	}
	f.unobserved[ws] = append(f.unobserved[ws], turns...)
}

func (f *fakeFreeQueue) OnFree(ws ids.WorkspaceID) { f.frees = append(f.frees, ws) }

func (f *fakeFreeQueue) OnDeparted(ws ids.WorkspaceID, departed promptqueue.Watcher, departure sessionwatcher.Departure) {
	f.departures = append(f.departures, departedAt{ws: ws, departed: departed, departure: departure})
}

// departedAt is one departure edge the queue was handed.
type departedAt struct {
	ws        ids.WorkspaceID
	departed  promptqueue.Watcher
	departure sessionwatcher.Departure
}

// departingWatcher is a stand-in for the watcher a departure names.
type departingWatcher struct{ sessionwatcher.Watcher }

func unhealthyDiagnostics(faults ...*conversationv1.SessionFault) *conversationv1.SessionDiagnostics {
	return &conversationv1.SessionDiagnostics{
		Health: &conversationv1.SessionDiagnostics_Unhealthy{
			Unhealthy: &conversationv1.SessionUnhealthy{Faults: faults},
		},
	}
}

func TestAnUnhealthyDiagnosticsPushOpensAShimReportedFault(t *testing.T) {
	// Arrange
	reporter := &fakeReporter{}
	sink := newDiagnosticsSink(t, reporter)

	// Act
	sink.OnSessionDiagnostics("ws-1", unhealthyDiagnostics(&conversationv1.SessionFault{
		Component: "store client",
		Detail:    "the store socket went away",
		Kind: &conversationv1.SessionFault_StoreUnreachable{
			StoreUnreachable: &conversationv1.SessionFaultStoreUnreachable{},
		},
	}))

	// Assert
	if len(reporter.opened) != 1 {
		t.Fatalf("opened %d faults, want exactly 1", len(reporter.opened))
	}
	got := reporter.opened[0]
	if got.Kind != health.KindShimReported {
		t.Fatalf("the opened fault's kind = %q, want %q", got.Kind, health.KindShimReported)
	}
	if got.Evidence["component"] != "store client" || got.Evidence["kind"] != "store_unreachable" {
		t.Fatalf("the opened fault's evidence = %v, want the shim's component and kind", got.Evidence)
	}
}

func TestAnUnreachableNetworkOnTheDiagnosticsPushOpensANetworkFault(t *testing.T) {
	// Arrange
	reporter := &fakeReporter{}
	sink := newDiagnosticsSink(t, reporter)

	// Act
	sink.OnSessionDiagnostics("ws-1", unhealthyDiagnostics(&conversationv1.SessionFault{
		Component: "vendor",
		Detail:    "cannot reach api.anthropic.com: no route to host",
		Kind: &conversationv1.SessionFault_NetworkUnreachable{
			NetworkUnreachable: &conversationv1.SessionFaultNetworkUnreachable{},
		},
	}))

	// Assert
	if len(reporter.opened) != 1 {
		t.Fatalf("opened %d faults, want exactly 1", len(reporter.opened))
	}
	got := reporter.opened[0]
	if got.Kind != health.KindNetworkUnreachable {
		t.Fatalf("the opened fault's kind = %q, want %q", got.Kind, health.KindNetworkUnreachable)
	}
	if got.Detail != "cannot reach api.anthropic.com: no route to host" || got.Evidence["kind"] != "network_unreachable" {
		t.Fatalf("the opened fault = %+v, want the shim's observation and kind", got)
	}
}

func TestAHealthyDiagnosticsPushRetractsTheStandingNetworkFault(t *testing.T) {
	// Arrange
	ws := ids.WorkspaceID("ws-1")
	reporter := &fakeReporter{standing: []viewstate.Fault{
		{ID: "f-net", Workspace: &ws, Kind: health.KindNetworkUnreachable},
	}}
	sink := newDiagnosticsSink(t, reporter)

	// Act
	sink.OnSessionDiagnostics("ws-1", &conversationv1.SessionDiagnostics{
		Health: &conversationv1.SessionDiagnostics_Healthy{Healthy: &conversationv1.SessionHealthy{}},
	})

	// Assert
	if len(reporter.closed) != 1 || reporter.closed[0] != "f-net" {
		t.Fatalf("closed %v, want exactly the standing network fault", reporter.closed)
	}
}

func TestAHealthyDiagnosticsPushRetractsTheStandingShimReportedFault(t *testing.T) {
	// Arrange
	ws := ids.WorkspaceID("ws-1")
	reporter := &fakeReporter{standing: []viewstate.Fault{
		{ID: "f-old", Workspace: &ws, Kind: health.KindShimReported},
	}}
	sink := newDiagnosticsSink(t, reporter)

	// Act
	sink.OnSessionDiagnostics("ws-1", &conversationv1.SessionDiagnostics{
		Health: &conversationv1.SessionDiagnostics_Healthy{Healthy: &conversationv1.SessionHealthy{}},
	})

	// Assert
	if len(reporter.closed) != 1 || reporter.closed[0] != "f-old" {
		t.Fatalf("closed %v, want exactly the standing shim-reported fault", reporter.closed)
	}
	if len(reporter.opened) != 0 {
		t.Fatalf("opened %v, want nothing on a healthy verdict", reporter.opened)
	}
}

func TestADiagnosticsPushLeavesAFaultOfAnotherKindStanding(t *testing.T) {
	// Arrange
	ws := ids.WorkspaceID("ws-1")
	reporter := &fakeReporter{standing: []viewstate.Fault{
		{ID: "f-link", Workspace: &ws, Kind: health.KindLinkSevered},
	}}
	sink := newDiagnosticsSink(t, reporter)

	// Act
	sink.OnSessionDiagnostics("ws-1", &conversationv1.SessionDiagnostics{
		Health: &conversationv1.SessionDiagnostics_Healthy{Healthy: &conversationv1.SessionHealthy{}},
	})

	// Assert
	if len(reporter.closed) != 0 {
		t.Fatalf("closed %v, want a fault the shim never reported left standing", reporter.closed)
	}
}

func TestADiagnosticsPushThatCannotReadTheStandingFaultsOpensNone(t *testing.T) {
	// Arrange
	reporter := &fakeReporter{readErr: errors.New("state client closed")}
	sink := newDiagnosticsSink(t, reporter)

	// Act
	sink.OnSessionDiagnostics("ws-1", unhealthyDiagnostics(&conversationv1.SessionFault{
		Component: "store client",
		Detail:    "the store socket went away",
		Kind: &conversationv1.SessionFault_StoreUnreachable{
			StoreUnreachable: &conversationv1.SessionFaultStoreUnreachable{},
		},
	}))

	// Assert
	if len(reporter.opened) != 0 {
		t.Fatalf("opened %v, want nothing stacked on a verdict whose predecessor could not be read", reporter.opened)
	}
}

// A RECORDED SHIM DEATH IS THE RECOVERY EDGE OF THE SEVERING it caused, and of
// nothing else (health/lifetime.go).
func TestARecordedShimDeathClosesOnlyTheSeveringItCaused(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		closes bool
	}{
		{"the severed link the death caused", health.KindLinkSevered, true},
		{"a watch open the shim refused", health.KindWatchOpenRefused, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ws := ids.WorkspaceID("ws-1")
			reporter := &fakeReporter{standing: []viewstate.Fault{{ID: "f-standing", Workspace: &ws, Kind: tt.kind}}}
			sink := newDiagnosticsSink(t, reporter)

			// Act
			sink.OnLinkFault("ws-1", sessionwatcher.LinkFault{
				Kind: sessionwatcher.LinkFaultDead, Detail: "the shim process is gone",
			})

			// Assert
			closed := len(reporter.closed) == 1 && reporter.closed[0] == "f-standing"
			if closed != tt.closes {
				t.Fatalf("closed %v, want %s closed = %v", reporter.closed, tt.kind, tt.closes)
			}
		})
	}
}

// A REFUSED WATCH OPENING IS THE RECOVERY EDGE OF ITS REFUSAL, and of nothing
// else (health/lifetime.go).
func TestAnOpenedWatchClosesOnlyItsRefusal(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		closes bool
	}{
		{"a watch open the shim refused", health.KindWatchOpenRefused, true},
		{"a severed link", health.KindLinkSevered, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ws := ids.WorkspaceID("ws-1")
			reporter := &fakeReporter{standing: []viewstate.Fault{{ID: "f-standing", Workspace: &ws, Kind: tt.kind}}}
			sink := newDiagnosticsSink(t, reporter)

			// Act
			sink.OnWatchOpened("ws-1")

			// Assert
			closed := len(reporter.closed) == 1 && reporter.closed[0] == "f-standing"
			if closed != tt.closes {
				t.Fatalf("closed %v, want %s closed = %v", reporter.closed, tt.kind, tt.closes)
			}
		})
	}
}

// A LINK SERVING AGAIN IS THE RECOVERY EDGE OF ITS SEVERING, and of nothing
// else (health/lifetime.go).
func TestARestoredLinkClosesOnlyItsSevering(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		closes bool
	}{
		{"a severed link", health.KindLinkSevered, true},
		{"a shim that died", health.KindShimDied, false},
		{"a watch open the shim refused", health.KindWatchOpenRefused, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ws := ids.WorkspaceID("ws-1")
			reporter := &fakeReporter{standing: []viewstate.Fault{{ID: "f-standing", Workspace: &ws, Kind: tt.kind}}}
			sink := newDiagnosticsSink(t, reporter)

			// Act
			sink.OnLinkRestored("ws-1")

			// Assert
			closed := len(reporter.closed) == 1 && reporter.closed[0] == "f-standing"
			if closed != tt.closes {
				t.Fatalf("closed %v, want %s closed = %v", reporter.closed, tt.kind, tt.closes)
			}
		})
	}
}

func TestARestoredLinkWithNoBoundReporterIsRecordedAtError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.OnLinkRestored("ws-1")

	// Assert
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.cmd.lifecycle",
		Message: "a link was restored before the health reporter existed; its severing fault was not closed"}); !ok {
		t.Fatalf("records = %v, want the unbound reporter at ERROR", log.Records())
	}
}

func TestCloseOnEdgeClosesTheWorkspacesFaultsTheEdgeEnds(t *testing.T) {
	tests := []struct {
		name   string
		ws     ids.WorkspaceID
		closes bool
	}{
		{"the workspace's fault the edge ends", "ws-1", true},
		{"another workspace's fault", "ws-2", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ws := tt.ws
			reporter := &fakeReporter{standing: []viewstate.Fault{{ID: "f-standing", Workspace: &ws, Kind: health.KindLinkSevered}}}
			sink := newDiagnosticsSink(t, reporter)

			// Act
			sink.closeOnEdge("ws-1", health.EdgeLinkRestored, logsite.Msg("unbound"))

			// Assert
			closed := len(reporter.closed) == 1 && reporter.closed[0] == "f-standing"
			if closed != tt.closes {
				t.Fatalf("closed %v, want closed = %v", reporter.closed, tt.closes)
			}
		})
	}
}

func TestADiagnosticsPushWithNoBoundReporterIsRecordedNotDropped(t *testing.T) {
	// Arrange
	builds := &latebound.Ref[ShimReplacer]{}
	builds.Bind(&fakeBuildJudge{})
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.shims = builds.Load

	// Act / Assert: an unbound forwarder must not panic; the boot-order defect
	// is surfaced through the error record instead.
	sink.OnSessionDiagnostics("ws-1", unhealthyDiagnostics())
}

// TestEveryDiagnosticsPushRecordNamesItsWorkspace pins that every record a
// diagnostics push writes carries the workspace as its own (workspace_id), so
// a reader scoped to the workspace finds it among a shared daemon's records.
func TestEveryDiagnosticsPushRecordNamesItsWorkspace(t *testing.T) {
	tests := []struct {
		name     string
		bound    bool
		wantText string
	}{
		{name: "the verdict is folded", bound: true, wantText: "the shim's health verdict was folded into the session faults"},
		{name: "no reporter is bound", bound: false, wantText: "a diagnostics push arrived before the health reporter existed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			forwarder := &latebound.Ref[health.Reporter]{}
			if tc.bound {
				forwarder.Bind(&fakeReporter{})
			}
			builds := &latebound.Ref[ShimReplacer]{}
			builds.Bind(&fakeBuildJudge{})
			sink := newTestLifecycle(log)
			sink.health = forwarder.Load
			sink.shims = builds.Load

			// Act
			sink.OnSessionDiagnostics("ws-1", unhealthyDiagnostics())

			// Assert
			records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: "daemon.cmd.lifecycle"})
			if len(records) == 0 {
				t.Fatalf("the push wrote no daemon.cmd.lifecycle record")
			}
			found := false
			for _, r := range records {
				if r.Context[dlog.KeyWorkspaceID] != "ws-1" {
					t.Errorf("record %q names workspace_id %v, want ws-1", r.Message, r.Context[dlog.KeyWorkspaceID])
				}
				found = found || r.Message == tc.wantText
			}
			if !found {
				t.Fatalf("records = %v, want one reading %q", records, tc.wantText)
			}
		})
	}
}

// TestALinkFaultRecordsTheShimsExitCode pins the evidence the SessionHealth
// answer reads its exit code from: a death carries the code the watcher
// decoded, and a severing carries none.
func TestALinkFaultRecordsTheShimsExitCode(t *testing.T) {
	code := int32(1)
	tests := []struct {
		name     string
		fault    sessionwatcher.LinkFault
		wantKind string
		want     map[string]string
	}{
		{name: "a death", fault: sessionwatcher.LinkFault{Kind: sessionwatcher.LinkFaultDead, Detail: "the shim exited", ExitCode: &code},
			wantKind: health.KindShimDied, want: map[string]string{"exit_code": "1"}},
		{name: "a severing", fault: sessionwatcher.LinkFault{Kind: sessionwatcher.LinkFaultSevered, Detail: "the link broke"},
			wantKind: health.KindLinkSevered, want: map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			reporter := &fakeReporter{}
			sink := newDiagnosticsSink(t, reporter)

			// Act.
			sink.OnLinkFault("w1", tt.fault)

			// Assert.
			if len(reporter.opened) != 1 {
				t.Fatalf("opened %d faults, want 1", len(reporter.opened))
			}
			got := reporter.opened[0]
			if got.Kind != tt.wantKind || got.Detail != tt.fault.Detail || *got.Workspace != "w1" || !maps.Equal(got.Evidence, tt.want) {
				t.Fatalf("fault = %+v, want %s on w1 with evidence %v", got, tt.wantKind, tt.want)
			}
		})
	}
}

// TestOnLinkFaultLevelsAForgottenWorkspaceAtDebug is the outermost layer of the
// shim-death cascade. This sink outlives the registry row, so a shim dying
// after its workspace was forgotten reaches it about a workspace nothing can
// carry a fault for -- three ERRORs deep, once per death, for a condition with
// nothing to remediate.
func TestOnLinkFaultLevelsAForgottenWorkspaceAtDebug(t *testing.T) {
	tests := []struct {
		name      string
		openErr   error
		wantLevel string
	}{
		{
			name:      "the workspace was forgotten",
			openErr:   fmt.Errorf("health: open fault %q: %w", "shim_died", state.ErrNotFound),
			wantLevel: "debug",
		},
		{
			name:      "the state client failed",
			openErr:   errors.New("disk is gone"),
			wantLevel: "error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			sink := newDiagnosticsSink(t, &fakeReporter{openErr: tt.openErr})
			log, ok := sink.log.(*dlog.TestLogger)
			if !ok {
				t.Fatalf("sink logger is %T, want *dlog.TestLogger", sink.log)
			}

			// Act.
			sink.OnLinkFault("w1", sessionwatcher.LinkFault{
				Kind: sessionwatcher.LinkFaultDead, Detail: "the shim process is gone",
			})

			// Assert.
			var level string
			for _, record := range log.Records() {
				if record.Operation == "daemon.cmd.lifecycle" {
					level = record.Level
				}
			}
			if level != tt.wantLevel {
				t.Fatalf("lifecycle record level = %q, want %q", level, tt.wantLevel)
			}
		})
	}
}

func TestEveryDiagnosticsFrameReportsItsShimBuild(t *testing.T) {
	tests := []struct {
		name        string
		diagnostics *conversationv1.SessionDiagnostics
		want        string
	}{
		{name: "a healthy frame", diagnostics: &conversationv1.SessionDiagnostics{ShimBuild: "b1",
			Health: &conversationv1.SessionDiagnostics_Healthy{Healthy: &conversationv1.SessionHealthy{}}}, want: "ws-1=b1"},
		{name: "an unhealthy frame", diagnostics: func() *conversationv1.SessionDiagnostics {
			d := unhealthyDiagnostics(&conversationv1.SessionFault{Component: "store", Detail: "down"})
			d.ShimBuild = "b2"
			return d
		}(), want: "ws-1=b2"},
		{name: "a frame naming no build", diagnostics: &conversationv1.SessionDiagnostics{}, want: "ws-1="},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			judge := &fakeBuildJudge{}
			builds := &latebound.Ref[ShimReplacer]{}
			builds.Bind(judge)
			sink := newTestLifecycle(dlog.NewTestLogger())
			sink.shims = builds.Load

			// Act
			sink.OnSessionDiagnostics("ws-1", tc.diagnostics)

			// Assert
			if len(judge.reported) != 1 || judge.reported[0] != tc.want {
				t.Fatalf("reported = %v, want [%s]", judge.reported, tc.want)
			}
		})
	}
}

func TestABuildReportedBeforeTheRolloutExistsIsRecordedNotDropped(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.OnSessionDiagnostics("ws-1", &conversationv1.SessionDiagnostics{ShimBuild: "b1"})

	// Assert
	for _, r := range log.Records() {
		if r.Level == "error" && r.Message == "a shim reported its build before the rollout controller existed" && r.Context["build"] == "b1" {
			return
		}
	}
	t.Fatalf("records = %+v, want the unbound report at ERROR naming the build", log.Records())
}

// fakeFellFree records each workspace the freeness edge told the standing
// closes of.
type fakeFellFree struct{ freed []ids.WorkspaceID }

func (f *fakeFellFree) FellFree(ws ids.WorkspaceID) { f.freed = append(f.freed, ws) }

func TestTheFreenessEdgeReachesTheStandingFinishes(t *testing.T) {
	// Arrange
	closes := &fakeFellFree{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = &fakeFreeQueue{}
	sink.standDowns = built[WithheldRetrier](&fakeRetrier{})
	sink.caches = &fakeCaches{}
	sink.fellFree = closes.FellFree

	// Act
	sink.OnFree("ws-1", true)

	// Assert
	if !slices.Equal(closes.freed, []ids.WorkspaceID{"ws-1"}) {
		t.Fatalf("standing closes told %v, want [ws-1]", closes.freed)
	}
}

// noticingVerbs records the host notifications and ask settles the lifecycle
// sink hands the workspace verbs.
type noticingVerbs struct {
	notified []ids.WorkspaceID
	notes    []sessionwatcher.HostNotification
	settled  []ids.WorkspaceID
}

func (v *noticingVerbs) Notify(_ context.Context, ws ids.WorkspaceID, note sessionwatcher.HostNotification) error {
	v.notified = append(v.notified, ws)
	v.notes = append(v.notes, note)
	return nil
}

func (v *noticingVerbs) AsksSettled(_ context.Context, ws ids.WorkspaceID) error {
	v.settled = append(v.settled, ws)
	return nil
}

func TestAHostNotificationIsRaisedThroughTheWorkspaceVerbs(t *testing.T) {
	// Arrange: a permission ask's notification, the edge that sets the
	// roster's attention marker.
	verbs := &noticingVerbs{}
	forwarder := &latebound.Ref[Attention]{}
	forwarder.Bind(verbs)
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.attention = forwarder.Load
	note := sessionwatcher.HostNotification{Kind: sessionwatcher.NotificationPermissionRequested}

	// Act.
	sink.OnNotification("ws-1", note)

	// Assert.
	if len(verbs.notified) != 1 || verbs.notified[0] != "ws-1" || verbs.notes[0].Kind != note.Kind {
		t.Fatalf("notified %v with %+v, want ws-1's permission notification", verbs.notified, verbs.notes)
	}
}

func TestSettledAsksClearTheAttentionMarkerThroughTheWorkspaceVerbs(t *testing.T) {
	// Arrange.
	verbs := &noticingVerbs{}
	forwarder := &latebound.Ref[Attention]{}
	forwarder.Bind(verbs)
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.attention = forwarder.Load

	// Act.
	sink.OnAsksSettled("ws-1")

	// Assert.
	if len(verbs.settled) != 1 || verbs.settled[0] != "ws-1" {
		t.Fatalf("asks settled for %v, want [ws-1]", verbs.settled)
	}
}

func TestTheFreenessEdgeReachesTheQueue(t *testing.T) {
	// Arrange
	queue := &fakeFreeQueue{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue

	// Act
	sink.OnFree("ws-1", true)

	// Assert
	if len(queue.frees) != 1 || queue.frees[0] != "ws-1" {
		t.Fatalf("frees = %v, want [ws-1]", queue.frees)
	}
}

func TestTheDepartureEdgeReachesTheQueueNamingItsWatcher(t *testing.T) {
	// Arrange
	queue := &fakeFreeQueue{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue
	watcher := &departingWatcher{}
	departure := sessionwatcher.Departure{Ordered: false, Cause: sessionwatcher.DepartureLinkDead}

	// Act
	sink.OnDeparted("ws-1", watcher, departure)

	// Assert
	if len(queue.departures) != 1 {
		t.Fatalf("departures = %d, want exactly one", len(queue.departures))
	}
	got := queue.departures[0]
	if got.ws != "ws-1" || got.departure != departure || got.departed != promptqueue.Watcher(watcher) {
		t.Fatalf("departure = %+v, want ws-1's, naming the watcher that departed", got)
	}
}

func TestTheTurnsAnAdoptionFoundEndedUnobservedReachTheQueue(t *testing.T) {
	// Arrange
	queue := &fakeFreeQueue{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue

	// Act
	sink.OnTurnsEndedUnobserved("ws-1", []ids.TurnID{"turn-1", "turn-2"})

	// Assert
	if got := queue.unobserved["ws-1"]; len(got) != 2 || got[0] != "turn-1" || got[1] != "turn-2" {
		t.Fatalf("unobserved turns handed to the queue = %v, want ws-1's [turn-1 turn-2]", queue.unobserved)
	}
}

func TestAVendorStartedTurnTheWatcherAdoptedReachesTheQueue(t *testing.T) {
	// Arrange
	queue := &fakeFreeQueue{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue

	// Act
	sink.OnTurnAdopted("ws-1", sessionwatcher.AdoptedTurn{Turn: "turn-v", Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_VENDOR_STARTED})

	// Assert
	if len(queue.adopted) != 1 || queue.adopted[0] != "ws-1/turn-v" {
		t.Fatalf("adopted turns handed to the queue = %v, want [ws-1/turn-v]", queue.adopted)
	}
}

func TestATurnTheWatcherFoundHeldAtAttachReachesTheQueue(t *testing.T) {
	// Arrange
	queue := &fakeFreeQueue{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue

	// Act
	sink.OnTurnHeldAtAttach("ws-1", sessionwatcher.AdoptedTurn{Turn: "turn-v"})

	// Assert
	if len(queue.held) != 1 || queue.held[0] != "ws-1/turn-v" {
		t.Fatalf("held turns handed to the queue = %v, want [ws-1/turn-v]", queue.held)
	}
}

func TestAJoinTheWatcherRestoredReachesTheQueue(t *testing.T) {
	// Arrange
	queue := &fakeFreeQueue{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue

	// Act
	sink.OnJoiningRestored("ws-1", "turn-2", "turn-1")

	// Assert
	if len(queue.restored) != 1 || queue.restored[0] != "ws-1/turn-2<-turn-1" {
		t.Fatalf("restored joins handed to the queue = %v, want [ws-1/turn-2<-turn-1]", queue.restored)
	}
}

// fakeShimBouncer records the shim replacements the lifecycle sink asks for,
// and holds each one's Done for the test to settle.
type fakeShimBouncer struct {
	rollout.Controller
	asked []bounceAsk
	err   error
}

// bounceAsk is one BounceShim call.
type bounceAsk struct {
	ws     ids.WorkspaceID
	reason rollout.RelaunchReason
	force  bool
	done   func(error)
}

func (f *fakeShimBouncer) BounceShim(_ context.Context, ws ids.WorkspaceID, reason rollout.RelaunchReason, force bool, endWork func(context.Context), done func(error)) (bounce.Decision, error) {
	f.asked = append(f.asked, bounceAsk{ws: ws, reason: reason, force: force, done: done})
	return bounce.Decision{Now: true}, f.err
}

func queryDiedSink(bouncer *fakeShimBouncer) (*lifecycleSink, *dlog.TestLogger) {
	log := dlog.NewTestLogger()
	builds := &latebound.Ref[ShimReplacer]{}
	builds.Bind(bouncer)
	sink := newTestLifecycle(log)
	sink.shims = builds.Load
	return sink, log
}

// hasLifecycleRecord reports whether a lifecycle record at level carries msg.
func hasLifecycleRecord(log *dlog.TestLogger, level, msg string) bool {
	_, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: level, Message: msg})
	return ok
}

func TestADeadQueryReplacesTheShimAtFreeness(t *testing.T) {
	// Arrange
	bouncer := &fakeShimBouncer{}
	sink, log := queryDiedSink(bouncer)

	// Act
	sink.OnQueryDied("ws-1")

	// Assert
	if len(bouncer.asked) != 1 {
		t.Fatalf("asked = %+v, want one replacement", bouncer.asked)
	}
	if got := bouncer.asked[0]; got.ws != "ws-1" || got.reason != rollout.ReasonQueryDied || got.force || got.done != nil {
		t.Fatalf("asked = %+v, want an unforced query_died replacement of ws-1 whose outcome BounceShim records alone", got)
	}
	if !hasLifecycleRecord(log, "info", "the session's vendor query died; its shim is replaced through the bounce registry") {
		t.Fatalf("records = %+v, want the replacement stated", log.Records())
	}
}

func TestADeadQueryBeforeTheRolloutExistsIsRecordedNotDropped(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.OnQueryDied("ws-1")

	// Assert
	if !hasLifecycleRecord(log, "error", "a session's query died before the rollout controller existed; nothing restarts it") {
		t.Fatalf("records = %+v, want the unbound death at ERROR", log.Records())
	}
}

func TestARefusedReplacementOfADeadQueryIsNotStatedAsTaken(t *testing.T) {
	// Arrange
	bouncer := &fakeShimBouncer{err: errors.New("refused")}
	sink, log := queryDiedSink(bouncer)

	// Act
	sink.OnQueryDied("ws-1")

	// Assert
	if hasLifecycleRecord(log, "info", "the session's vendor query died; its shim is replaced through the bounce registry") {
		t.Fatalf("records = %+v, want no replacement stated for a refusal", log.Records())
	}
}

func TestAStaleSkillSetReplacesTheShimAtItsNextIdlePoint(t *testing.T) {
	// Arrange
	bouncer := &fakeShimBouncer{}
	sink, log := queryDiedSink(bouncer)

	// Act
	sink.OnSkillsChanged("ws-1", []string{"/c/skills/new"})

	// Assert
	if len(bouncer.asked) != 1 {
		t.Fatalf("asked = %+v, want one replacement", bouncer.asked)
	}
	if got := bouncer.asked[0]; got.ws != "ws-1" || got.reason != rollout.ReasonSkillsChanged || got.force || got.done != nil {
		t.Fatalf("asked = %+v, want an UNFORCED skills_changed replacement of ws-1, which waits for the next idle point", got)
	}
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Message: "the session's vendor skill set went stale; its shim is replaced at its next idle point through the bounce registry"})
	if !ok {
		t.Fatalf("records = %+v, want the replacement stated", log.Records())
	}
	if paths, _ := rec.Context["paths"].([]string); len(paths) != 1 || paths[0] != "/c/skills/new" {
		t.Fatalf("stated paths = %v, want the shim's", rec.Context["paths"])
	}
}

func TestAStaleSkillSetBeforeTheRolloutExistsIsRecordedNotDropped(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.OnSkillsChanged("ws-1", []string{"/c/skills/new"})

	// Assert
	if !hasLifecycleRecord(log, "error", "a session's skill set went stale before the rollout controller existed; nothing replaces its shim") {
		t.Fatalf("records = %+v, want the unbound stale set at ERROR", log.Records())
	}
}

func TestARefusedReplacementOfAStaleSkillSetIsNotStatedAsTaken(t *testing.T) {
	// Arrange
	bouncer := &fakeShimBouncer{err: errors.New("refused")}
	sink, log := queryDiedSink(bouncer)

	// Act
	sink.OnSkillsChanged("ws-1", []string{"/c/skills/new"})

	// Assert
	if hasLifecycleRecord(log, "info", "the session's vendor skill set went stale; its shim is replaced at its next idle point through the bounce registry") {
		t.Fatalf("records = %+v, want no replacement stated for a refusal", log.Records())
	}
}

// Every replacement the lifecycle sink asks for goes through replaceShim:
// unforced, its outcome left to BounceShim, and stated with the workspace, the
// reason and the decision. A caller that hand-rolled its own request would
// drift from that shape, and fails here.
func TestEveryLifecycleReplacementSharesOneShape(t *testing.T) {
	tests := []struct {
		name   string
		ask    func(*lifecycleSink)
		reason rollout.RelaunchReason
	}{
		{"a dead query", func(s *lifecycleSink) { s.OnQueryDied("ws-1") }, rollout.ReasonQueryDied},
		{"a stale skill set", func(s *lifecycleSink) { s.OnSkillsChanged("ws-1", []string{"/c/skills/x"}) }, rollout.ReasonSkillsChanged},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			bouncer := &fakeShimBouncer{}
			sink, log := queryDiedSink(bouncer)

			// Act
			tc.ask(sink)

			// Assert
			if len(bouncer.asked) != 1 || bouncer.asked[0].reason != tc.reason || bouncer.asked[0].force || bouncer.asked[0].done != nil {
				t.Fatalf("asked = %+v, want one unforced %s replacement whose outcome BounceShim records", bouncer.asked, tc.reason)
			}
			rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.cmd.lifecycle"})
			if !ok || rec.Context[dlog.KeyWorkspaceID] != "ws-1" || rec.Context["reason"] != string(tc.reason) || rec.Context["bounced_now"] != true {
				t.Fatalf("stated = %+v (found %v), want the workspace, the reason and the decision", rec, ok)
			}
		})
	}
}

func TestReplaceShimStatesNothingOverARefusal(t *testing.T) {
	// Arrange
	bouncer := &fakeShimBouncer{err: errors.New("refused")}
	sink, log := queryDiedSink(bouncer)

	// Act
	sink.replaceShim("ws-1", rollout.ReasonSkillsChanged, dlog.Context{}, logsite.Msg("unbound"), logsite.Msg("stated"))

	// Assert
	if hasLifecycleRecord(log, "info", "stated") || hasLifecycleRecord(log, "error", "unbound") {
		t.Fatalf("records = %+v, want nothing stated over BounceShim's own refusal record", log.Records())
	}
}

func TestReplaceShimWithNoRolloutSaysUnboundAtError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.replaceShim("ws-1", rollout.ReasonQueryDied, dlog.Context{"extra": 1}, logsite.Msg("unbound"), logsite.Msg("stated"))

	// Assert
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Message: "unbound"})
	if !ok || rec.Context[dlog.KeyWorkspaceID] != "ws-1" || rec.Context["reason"] != string(rollout.ReasonQueryDied) || rec.Context["extra"] != 1 {
		t.Fatalf("records = %+v, want the unbound ERROR with the workspace, the reason and the caller's fields", log.Records())
	}
}

// fakeVendorSessions records the resume handles the sink writes.
type fakeVendorSessions struct {
	stored string
	err    error
	set    []string
	// freshErr fails AnnounceFreshConversation; fresh records its writes.
	freshErr error
	fresh    []string
}

func (f *fakeVendorSessions) AnnounceFreshConversation(_ context.Context, _ ids.WorkspaceID, id string) error {
	if f.freshErr != nil {
		return f.freshErr
	}
	f.fresh = append(f.fresh, id)
	return nil
}

func (f *fakeVendorSessions) SetVendorSessionID(_ context.Context, _ ids.WorkspaceID, id string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	previous := f.stored
	f.stored = id
	f.set = append(f.set, id)
	return previous, nil
}

func TestTheVendorSessionIdInForceIsRecordedAsTheResumeHandle(t *testing.T) {
	tests := []struct {
		name     string
		stored   string
		level    string
		msg      string
		previous string
	}{
		{"a rotated id replaces the start's", "vendor-start", "info", "recorded the vendor session id in force as the session's resume handle", "vendor-start"},
		{"the id the record already names is no change", "vendor-now", "debug", "the session record already names the vendor session id in force", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			sessions := &fakeVendorSessions{stored: tt.stored}
			log := dlog.NewTestLogger()
			sink := newTestLifecycle(log)
			sink.sessions = sessions

			// Act
			sink.OnVendorSessionID("ws-1", "vendor-now")

			// Assert
			if sessions.stored != "vendor-now" {
				t.Fatalf("stored = %q, want the id in force", sessions.stored)
			}
			for _, r := range log.Records() {
				if r.Level == tt.level && r.Message == tt.msg && (tt.previous == "" || r.Context["previous_vendor_session_id"] == tt.previous) {
					return
				}
			}
			t.Fatalf("records = %+v, want %q at %s", log.Records(), tt.msg, tt.level)
		})
	}
}

func TestAResumeHandleThatCannotBeRecordedIsAnError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)
	sink.sessions = &fakeVendorSessions{err: errors.New("disk full")}

	// Act
	sink.OnVendorSessionID("ws-1", "vendor-now")

	// Assert
	for _, r := range log.Records() {
		if r.Level == "error" && r.Message == "could not record the vendor session id in force; a later resume names a stale one" && r.Context["cause"] == "disk full" {
			return
		}
	}
	t.Fatalf("records = %+v, want the failed record at ERROR with its cause", log.Records())
}

// ReleaseReconnectHolds records the session-up the sink forwarded.
func (q *fakeFreeQueue) ReleaseReconnectHolds(ws ids.WorkspaceID) {
	q.reconnects = append(q.reconnects, ws)
}

func TestSessionUpReleasesTheQueuesReconnectHolds(t *testing.T) {
	// Arrange
	queue := &fakeFreeQueue{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue

	// Act
	sink.SessionUp("ws-1")

	// Assert
	if len(queue.reconnects) != 1 || queue.reconnects[0] != "ws-1" {
		t.Fatalf("reconnect releases = %v, want ws-1", queue.reconnects)
	}
}

func TestSessionUpBeforeTheQueueIsWiredIsRecordedAtError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.SessionUp("ws-1")

	// Assert
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError && r.Operation == "daemon.cmd.lifecycle" {
			return
		}
	}
	t.Fatalf("records = %+v, want the unwired queue at ERROR", log.Records())
}

func TestALinkEdgeReleasesTheQueuesReconnectHoldsOnlyWhenItComesBack(t *testing.T) {
	cases := []struct {
		name  string
		edges []bool
		want  int
	}{
		{name: "a link coming back after it went down releases them", edges: []bool{false, true}, want: 1},
		{name: "a link's first attachment releases nothing", edges: []bool{true}},
		{name: "a link going down releases nothing", edges: []bool{true, false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			queue := &releaseQueue{released: make(chan ids.WorkspaceID, 4)}
			var ran []string
			sink := newTestLifecycle(dlog.NewTestLogger())
			sink.queue = queue
			sink.async = func(f func()) { ran = append(ran, "off the caller"); f() }

			// Act
			for _, attached := range tc.edges {
				sink.OnLinkChanged("ws-1", attached)
			}

			// Assert
			if got := len(queue.released); got != tc.want || len(ran) != tc.want {
				t.Fatalf("reconnect releases = %d, %d of them off the caller, want %d", got, len(ran), tc.want)
			}
		})
	}
}

func TestEveryLinkEdgePublishesTheHostView(t *testing.T) {
	// Arrange
	var published []ids.WorkspaceID
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.publishHost = func(ws ids.WorkspaceID) { published = append(published, ws) }

	// Act
	sink.OnLinkChanged("ws-1", true)
	sink.OnLinkChanged("ws-1", false)

	// Assert
	if !slices.Equal(published, []ids.WorkspaceID{"ws-1", "ws-1"}) {
		t.Fatalf("published %v, want ws-1's host view once an edge", published)
	}
}

// releaseQueue counts the reconnect releases a sink asked of it.
type releaseQueue struct {
	promptqueue.Queue
	released chan ids.WorkspaceID
}

func (q *releaseQueue) ReleaseReconnectHolds(ws ids.WorkspaceID) { q.released <- ws }

func TestALinkComingBackBeforeTheQueueIsWiredIsRecordedAtError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.OnLinkChanged("ws-1", false)
	sink.OnLinkChanged("ws-1", true)

	// Assert
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError && r.Operation == "daemon.cmd.lifecycle" {
			return
		}
	}
	t.Fatalf("records = %+v, want the unwired queue at ERROR", log.Records())
}

func TestAColdGateChangeSettlesTheQueuesReconnectHolds(t *testing.T) {
	// Arrange
	queue := &releaseQueue{released: make(chan ids.WorkspaceID, 1)}
	var deferred []func()
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = queue
	sink.async = func(f func()) { deferred = append(deferred, f) }

	// Act
	sink.OnColdGateChanged("ws-1")

	// Assert: told off the caller, once.
	if len(queue.released) != 0 || len(deferred) != 1 {
		t.Fatalf("released = %d, deferred = %d; want the release deferred off the caller", len(queue.released), len(deferred))
	}
	deferred[0]()
	if got := <-queue.released; got != "ws-1" {
		t.Fatalf("released = %q, want ws-1", got)
	}
}

func TestAColdGateChangeBeforeTheQueueIsWiredIsRecordedAtError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)

	// Act
	sink.OnColdGateChanged("ws-1")

	// Assert
	r, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.cmd.lifecycle"})
	if !ok || r.Context[dlog.KeyWorkspaceID] != "ws-1" || r.Context["edge"] != "the cold gate changed" {
		t.Fatalf("records = %+v, want the unwired queue at ERROR with its workspace and edge", log.Records())
	}
}

// fakeCaches records every session-up the sink told the cache keeper.
type fakeCaches struct {
	up, free, departed []ids.WorkspaceID
	// workEnded is each free edge's flag, in order.
	workEnded []bool
}

func (c *fakeCaches) SessionUp(ws ids.WorkspaceID)    { c.up = append(c.up, ws) }
func (c *fakeCaches) ShimDeparted(ws ids.WorkspaceID) { c.departed = append(c.departed, ws) }
func (c *fakeCaches) SessionFree(ws ids.WorkspaceID, workEnded bool) {
	c.free = append(c.free, ws)
	c.workEnded = append(c.workEnded, workEnded)
}

func TestTheDepartureEdgeReachesTheCacheKeeper(t *testing.T) {
	// Arrange
	caches := &fakeCaches{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = &fakeFreeQueue{}
	sink.caches = caches

	// Act
	sink.OnDeparted("ws-1", &departingWatcher{}, sessionwatcher.Departure{Ordered: true, Cause: sessionwatcher.DepartureClosed})

	// Assert
	if len(caches.departed) != 1 || caches.departed[0] != "ws-1" {
		t.Fatalf("cache keeper departures = %v, want ws-1", caches.departed)
	}
}

func TestADepartureBeforeTheCacheKeeperIsWiredIsAnError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)
	sink.queue = &fakeFreeQueue{}

	// Act
	sink.OnDeparted("ws-1", &departingWatcher{}, sessionwatcher.Departure{Ordered: true, Cause: sessionwatcher.DepartureClosed})

	// Assert
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.cmd.lifecycle", Message: "a shim departed before the cache keeper was wired; a keep-alive in flight on it is awaited to its bound"}); !ok {
		t.Fatalf("records = %+v, want the wiring defect at error", log.Records())
	}
}

func TestOnFreeTellsTheCacheKeeper(t *testing.T) {
	// Arrange
	caches := &fakeCaches{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = &fakeFreeQueue{}
	sink.standDowns = built[WithheldRetrier](&fakeRetrier{})
	sink.caches = caches

	// Act
	sink.OnFree("ws-1", true)

	// Assert
	if len(caches.free) != 1 || caches.free[0] != "ws-1" {
		t.Fatalf("cache keeper frees = %v, want ws-1", caches.free)
	}
}

func TestOnFreeTellsTheCacheKeeperWhetherWorkEnded(t *testing.T) {
	for _, workEnded := range []bool{true, false} {
		t.Run(fmt.Sprint(workEnded), func(t *testing.T) {
			// Arrange
			caches := &fakeCaches{}
			sink := newTestLifecycle(dlog.NewTestLogger())
			sink.queue = &fakeFreeQueue{}
			sink.standDowns = built[WithheldRetrier](&fakeRetrier{})
			sink.caches = caches

			// Act
			sink.OnFree("ws-1", workEnded)

			// Assert
			if len(caches.workEnded) != 1 || caches.workEnded[0] != workEnded {
				t.Fatalf("workEnded = %v, want [%v]", caches.workEnded, workEnded)
			}
		})
	}
}

func TestSessionUpTellsTheCacheKeeper(t *testing.T) {
	// Arrange
	caches := &fakeCaches{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = &fakeFreeQueue{}
	sink.caches = caches

	// Act
	sink.SessionUp("ws-1")

	// Assert
	if len(caches.up) != 1 || caches.up[0] != "ws-1" {
		t.Fatalf("cache keeper session-ups = %v, want ws-1", caches.up)
	}
}

func TestSessionUpBeforeTheCacheKeeperIsWiredIsRecordedAtError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)
	sink.queue = &fakeFreeQueue{}

	// Act
	sink.SessionUp("ws-1")

	// Assert
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{
		Level: dlog.LevelError, Message: "a session came up before the cache keeper was wired; its keep-alive cadence was not reconciled",
	}); !ok {
		t.Fatalf("records = %+v, want the unwired keeper at ERROR", log.Records())
	}
}

// fakeRetrier records every workspace a deferred stand-down was retried for.
type fakeRetrier struct{ retried []ids.WorkspaceID }

func (f *fakeRetrier) RetryWithheld(ws ids.WorkspaceID) { f.retried = append(f.retried, ws) }

func TestTheFreenessEdgeRetriesADeferredStandDown(t *testing.T) {
	// Arrange
	retrier := &fakeRetrier{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = &fakeFreeQueue{}
	sink.standDowns = built[WithheldRetrier](retrier)

	// Act
	sink.OnFree("ws-1", true)

	// Assert
	if len(retrier.retried) != 1 || retrier.retried[0] != "ws-1" {
		t.Fatalf("retried = %v, want [ws-1]", retrier.retried)
	}
}

func TestASessionComingUpRetriesADeferredStandDown(t *testing.T) {
	// Arrange
	retrier := &fakeRetrier{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = &fakeFreeQueue{}
	sink.standDowns = built[WithheldRetrier](retrier)

	// Act
	sink.SessionUp("ws-1")

	// Assert
	if len(retrier.retried) != 1 || retrier.retried[0] != "ws-1" {
		t.Fatalf("retried = %v, want [ws-1]", retrier.retried)
	}
}

func TestAnEdgeBeforeTheStandDownsAreWiredIsAnError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)
	sink.queue = &fakeFreeQueue{}

	// Act
	sink.OnFree("ws-1", true)

	// Assert
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError && r.Context["edge"] == "free" {
			return
		}
	}
	t.Fatalf("records = %+v, want the unwired edge at ERROR", log.Records())
}

// turnEndOrder records, in one sequence, the queue's turn ends and the
// deploy checks' (turnEndNotifiee).
type turnEndOrder struct {
	promptqueue.Queue
	told []string
}

func (o *turnEndOrder) OnTurnEnded(ws ids.WorkspaceID, turn ids.TurnID, _ sessionwatcher.TurnClose) {
	o.told = append(o.told, "queue "+string(ws)+"/"+string(turn))
}

func (o *turnEndOrder) OnTurnFolded(ws ids.WorkspaceID, turn, into ids.TurnID) {
	o.told = append(o.told, "queue "+string(ws)+"/"+string(turn)+" into "+string(into))
}

func (o *turnEndOrder) turnEnded(ws ids.WorkspaceID) {
	o.told = append(o.told, "checks "+string(ws))
}

func TestATurnsEndReachesTheQueueAndThenTheDeployChecks(t *testing.T) {
	// Arrange
	order := &turnEndOrder{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = order
	sink.turnEnded = order.turnEnded

	// Act
	sink.OnTurnEnded("ws-1", "turn-1", promptstate.CloseCompleted)

	// Assert: the queue stamps the close before the checks read it.
	if !slices.Equal(order.told, []string{"queue ws-1/turn-1", "checks ws-1"}) {
		t.Fatalf("told %v, want the queue, then the deploy checks", order.told)
	}
}

func TestAFoldReachesTheQueueWithTheTurnItNamesAndThenTheDeployChecks(t *testing.T) {
	// Arrange
	order := &turnEndOrder{}
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = order
	sink.turnEnded = order.turnEnded

	// Act
	sink.OnTurnFolded("ws-1", "turn-2", "turn-1")

	// Assert
	if !slices.Equal(order.told, []string{"queue ws-1/turn-2 into turn-1", "checks ws-1"}) {
		t.Fatalf("told %v, want the queue, then the deploy checks", order.told)
	}
}

func TestAFreshAnnouncedConversationIsRecorded(t *testing.T) {
	// Arrange
	sessions := &fakeVendorSessions{}
	log := dlog.NewTestLogger()
	sink := newTestLifecycle(log)
	sink.sessions = sessions

	// Act
	sink.OnConversationAnnouncedFresh("ws-1", "vendor-new")

	// Assert
	if len(sessions.fresh) != 1 || sessions.fresh[0] != "vendor-new" {
		t.Fatalf("fresh = %v, want the announced id recorded once", sessions.fresh)
	}
	for _, r := range log.Records() {
		if r.Level == "debug" && r.Message == "recorded that the rotated conversation is fresh and empty" && r.Context["vendor_session_id"] == "vendor-new" {
			return
		}
	}
	t.Fatalf("records = %+v, want the recorded announcement at debug", log.Records())
}

func TestAFreshAnnouncementThatCannotBeRecordedIsAnError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sessions := &fakeVendorSessions{freshErr: errors.New("disk full")}
	sink := newTestLifecycle(log)
	sink.sessions = sessions

	// Act
	sink.OnConversationAnnouncedFresh("ws-1", "vendor-new")

	// Assert
	if len(sessions.fresh) != 0 {
		t.Fatalf("fresh = %v, want nothing recorded", sessions.fresh)
	}
	for _, r := range log.Records() {
		if r.Level == "error" && r.Message == "could not record that the rotated conversation is fresh and empty; a replaced shim may restore the conversation the rotation left" &&
			r.Context["cause"] == "disk full" && r.Context["vendor_session_id"] == "vendor-new" && r.Context[dlog.KeyWorkspaceID] == "ws-1" {
			return
		}
	}
	t.Fatalf("records = %+v, want the failed record at ERROR with its context", log.Records())
}

// orderedCaches and orderedRetrier record the free edge's calls in order.
type orderedCaches struct {
	fakeCaches
	calls *[]string
}

func (c *orderedCaches) SessionFree(ids.WorkspaceID, bool) {
	*c.calls = append(*c.calls, "record work")
}

type orderedRetrier struct{ calls *[]string }

func (r orderedRetrier) RetryWithheld(ids.WorkspaceID) { *r.calls = append(*r.calls, "retry park") }

// THE WORK IS ON THE RECORD BEFORE A PENDING PARK IS ASKED AGAIN, or the park
// reads the clock from before the turn that just ended (2026-12-24).
func TestOnFreeRecordsTheWorkBeforeItRetriesAStandDown(t *testing.T) {
	// Arrange
	var calls []string
	sink := newTestLifecycle(dlog.NewTestLogger())
	sink.queue = &fakeFreeQueue{}
	sink.standDowns = built[WithheldRetrier](orderedRetrier{&calls})
	sink.caches = &orderedCaches{calls: &calls}

	// Act
	sink.OnFree("ws-1", true)

	// Assert
	if want := []string{"record work", "retry park"}; !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}
