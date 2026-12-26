package merge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
	"zettel/logging/clock"
)

// TestNewRefusesAnIncompleteDependencySet covers the construction guard:
// missing collaborators are found at construction rather than mid-merge, where
// the failure would land on a half-applied merge.
func TestNewRefusesAnIncompleteDependencySet(t *testing.T) {
	tests := []struct {
		name string
		drop func(*Deps)
		want string
	}{
		{name: "no store", drop: func(d *Deps) { d.DB = nil }, want: "DB"},
		{name: "no reader of a stored row", drop: func(d *Deps) { d.DecodeStoredRow = nil }, want: "DecodeStoredRow"},
		{name: "no git", drop: func(d *Deps) { d.Git = nil }, want: "Git"},
		{name: "no queue", drop: func(d *Deps) { d.Queue = nil }, want: "Queue"},
		{name: "no banners", drop: func(d *Deps) { d.Banners = nil }, want: "Banners"},
		{name: "no brief loader", drop: func(d *Deps) { d.Briefs = nil }, want: "Briefs"},
		{name: "no painter", drop: func(d *Deps) { d.Painter = nil }, want: "Painter"},
		{name: "no test runner", drop: func(d *Deps) { d.TestRunner = nil }, want: "TestRunner"},
		{name: "no test service", drop: func(d *Deps) { d.Tests = nil }, want: "Tests"},
		{name: "no session stop", drop: func(d *Deps) { d.StopSession = nil }, want: "StopSession"},
		{name: "no freeness", drop: func(d *Deps) { d.Freeness = nil }, want: "Freeness"},
		{name: "no rollout trigger", drop: func(d *Deps) { d.Rollout = nil }, want: "Rollout"},
		{name: "no state root", drop: func(d *Deps) { d.StateDir = "" }, want: "StateDir"},
		{name: "no hook runner", drop: func(d *Deps) { d.HookRunner = nil }, want: "HookRunner"},
		{name: "no address of its own", drop: func(d *Deps) { d.SelfAddress = "" }, want: "SelfAddress"},
		{name: "no test command", drop: func(d *Deps) { d.TestCommand = nil }, want: "TestCommand"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a complete set with one collaborator removed.
			h := newHarness(t)
			deps := h.deps()
			tc.drop(&deps)

			// Act.
			_, err := New(deps)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New answered %v, want it to name the missing %s", err, tc.want)
			}
		})
	}
}

// TestNewAcceptsACompleteDependencySet covers the other side of the guard.
func TestNewAcceptsACompleteDependencySet(t *testing.T) {
	// Arrange: every collaborator present.
	h := newHarness(t)

	// Act.
	o, err := New(h.deps())

	// Assert.
	if err != nil || o == nil {
		t.Fatalf("New failed on a complete set: %v", err)
	}
}

func TestAnOrchestratorGivenNoClockWaitsOnTheMachines(t *testing.T) {
	// Arrange
	deps := newHarness(t).deps()
	deps.Waits = nil

	// Act
	o, err := newOrchestrator(deps)

	// Assert
	if err != nil {
		t.Fatalf("newOrchestrator: %v", err)
	}
	if o.deps.Waits != clock.Source(clock.System{}) {
		t.Fatalf("it waits on %T, want the machine's clock", o.deps.Waits)
	}
}

// TestFactsAreAbsentBeforeAnyMerge covers the roster's question for an ordinary
// workspace: it has no merge, which is not the same as a merge in some state.
func TestFactsAreAbsentBeforeAnyMerge(t *testing.T) {
	// Arrange: a workspace that never merged.
	h := newHarness(t)

	// Act.
	_, has := h.o.Facts(theWorkspace)

	// Assert.
	if has {
		t.Fatal("a workspace with no merge reported merge facts")
	}
}

// TestTestCommandRunsTheTreesOwnScript covers the gate's command: the
// config's script under the tree being tested, naming the workspace the run
// is for. No environment points it anywhere else: the retired
// ZETTEL_TEST_ALL_SCRIPT, set, changes nothing.
func TestTestCommandRunsTheTreesOwnScript(t *testing.T) {
	cases := []struct {
		name string
		env  string
	}{
		{name: "nothing set"},
		{name: "the retired override set", env: "/fixtures/test-all.sh"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			t.Setenv("ZETTEL_TEST_ALL_SCRIPT", tc.env)

			// Act.
			got := TestCommandFor("/checkout", "bin/suites.sh", "fix-footer")

			// Assert.
			want := []string{"env", "ZETTEL_TEST_RUN_BY_DAEMON=1", "ZETTEL_TEST_WORKSPACE=fix-footer", "bash", "/checkout/bin/suites.sh"}
			if !slices.Equal(got, want) {
				t.Fatalf("TestCommandFor answered %v, want %v", got, want)
			}
		})
	}
}

func TestAMergeInLineOrInFlightWithNoQueueInstantIsRecorded(t *testing.T) {
	tests := []struct {
		name  string
		facts MergeFacts
	}{
		{name: "queued", facts: MergeFacts{State: StateQueued, Step: mergefacts.StepEnqueued}},
		{name: "merging", facts: MergeFacts{State: StateMerging, Step: mergefacts.StepTesting}},
		{name: "merging from the epoch", facts: MergeFacts{State: StateMerging, QueuedAt: time.UnixMilli(0), Step: mergefacts.StepTesting}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)

			// Act.
			h.o.publish(h.repoKey(), theWorkspace, tc.facts)

			// Assert: recorded with what diagnoses it, and still published.
			record, ok := h.recordFor("error", "daemon.merge.publish")
			if !ok {
				t.Fatal("no daemon.merge.publish error was recorded")
			}
			if record.Context["state"] != tc.facts.State || record.Context["step"] != string(tc.facts.Step) || record.Context["invariant_violation"] == nil {
				t.Fatalf("record context = %v, want the state, the step and the violated invariant", record.Context)
			}
			if got := h.footer.last(); got.State != tc.facts.State {
				t.Fatalf("footer facts = %+v, want the published %q", got, tc.facts.State)
			}
		})
	}
}

func TestAMergeWithItsQueueInstantOrNoneStandingIsNotRecorded(t *testing.T) {
	tests := []struct {
		name  string
		facts MergeFacts
	}{
		{name: "queued with its instant", facts: MergeFacts{State: StateQueued, QueuedAt: time.UnixMilli(1_000), Step: mergefacts.StepEnqueued}},
		{name: "merging with its instant", facts: MergeFacts{State: StateMerging, QueuedAt: time.UnixMilli(1_000), Step: mergefacts.StepTesting}},
		{name: "failed", facts: MergeFacts{State: StateFailed, FailedArea: mergefacts.FailedTests}},
		{name: "merged", facts: MergeFacts{State: StateMerged}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)

			// Act.
			h.o.publish(h.repoKey(), theWorkspace, tc.facts)

			// Assert.
			if record, ok := h.recordFor("error", "daemon.merge.publish"); ok {
				t.Fatalf("recorded %v for a merge that keeps the invariant", record)
			}
		})
	}
}

func TestRegisteredQueuesKeysEveryRegisteredRepositoryInOrder(t *testing.T) {
	// Arrange
	h := newHarness(t)
	other := t.TempDir()
	h.registerRepo("repo-2", other)

	// Act
	got, err := h.o.registeredQueues(context.Background(), "daemon.merge.test")

	// Assert
	if err != nil || len(got) != 2 {
		t.Fatalf("registeredQueues = %+v, %v; want both repositories", got, err)
	}
	if got[0].repository.ID != theRepository || got[0].key != mergestate.RepoKey(h.repoRoot+"/.git") ||
		got[1].repository.ID != "repo-2" || got[1].key != mergestate.RepoKey(other+"/.git") {
		t.Fatalf("registeredQueues = %+v, want each repository keyed by its common dir, in registration order", got)
	}
}

func TestRegisteredQueuesPassesOverARepositoryWhoseKeyCannotBeRead(t *testing.T) {
	// Arrange
	h := newHarness(t)
	gone := t.TempDir()
	h.registerRepo("repo-2", gone)
	h.git.commonDirErrs = map[string]error{gone: errors.New("not a git repository")}

	// Act
	got, err := h.o.registeredQueues(context.Background(), "daemon.merge.test")

	// Assert
	if err != nil || len(got) != 1 || got[0].repository.ID != theRepository {
		t.Fatalf("registeredQueues = %+v, %v; want the readable repository alone", got, err)
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelWarn, Operation: "daemon.merge.test"})
	if cause, _ := record.Context["error"].(string); !ok || record.Context["repository"] != gone || !strings.Contains(cause, "not a git repository") {
		t.Fatalf("records = %+v, want a WARN naming the repository passed over and why", h.logs.Records())
	}
}

func TestRegisteredQueuesSurfacesAFailedRegistryRead(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.reposErr = errors.New("database is closed")

	// Act
	got, err := h.o.registeredQueues(context.Background(), "daemon.merge.test")

	// Assert
	if err == nil || got != nil {
		t.Fatalf("registeredQueues = %+v, %v; want the registry's error", got, err)
	}
}

func TestKeyedLockCallSitesShareTheOrchestratorsSets(t *testing.T) {
	cases := []struct {
		name   string
		answer func(*harness) *sync.Mutex
		stored func(*harness) *sync.Mutex
	}{
		{
			name:   "the line lock",
			answer: func(h *harness) *sync.Mutex { return h.o.lineLock(h.repoKey()) },
			stored: func(h *harness) *sync.Mutex { return h.o.lines.For(h.repoKey()) },
		},
		{
			name:   "the drop lock",
			answer: func(h *harness) *sync.Mutex { return h.o.dropLock(theWorkspace) },
			stored: func(h *harness) *sync.Mutex { return h.o.dropLocks.For(theWorkspace) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)

			// Act.
			first, again := tc.answer(h), tc.answer(h)

			// Assert.
			if first == nil || first != again || tc.stored(h) != first {
				t.Fatalf("answered %p then %p, set holds %p; want one lock, kept in the orchestrator's set", first, again, tc.stored(h))
			}
		})
	}
}

// sinklessSurfaces fails every workspace's log sink with err.
type sinklessSurfaces struct {
	dlog.Surfaces
	err error
}

func (s sinklessSurfaces) Workspace(string) (dlog.Logger, error) { return nil, s.err }

func (s sinklessSurfaces) WorkspaceOrCentral(dir string) dlog.Logger {
	return s.Global().With(dlog.Context{dlog.KeyUnroutableWorkspace: dir})
}

// A MERGE'S RECORD IS NEVER LOST, whatever its workspace's log sink: each case
// is one way the sink resolves or does not, and what says so.
func TestAWorkspacesRecordReachesALogWhateverItsSinkDoes(t *testing.T) {
	tests := []struct {
		name    string
		ws      ids.WorkspaceID
		readErr error
		sinkErr error
		// wantWorkspace is whether the record goes to the workspace's own log;
		// wantLevel and wantText are the record of why it does not, none when
		// that is ordinary, and causeKey the field it names its cause by.
		wantWorkspace                 bool
		wantLevel, wantText, causeKey string
	}{
		{name: "a served workspace", ws: theWorkspace, wantWorkspace: true},
		{name: "a purged workspace", ws: "ws-purged"},
		{name: "a directory since removed", ws: theWorkspace, sinkErr: dlog.ErrWorkspaceDirGone},
		{name: "a directory that cannot be read", ws: theWorkspace, readErr: errors.New("database is locked"),
			wantLevel: dlog.LevelError, wantText: "could not read a workspace's directory; its merge's record goes to the global log", causeKey: "error"},
		{name: "a read its context cut", ws: theWorkspace, readErr: context.Canceled,
			wantLevel: dlog.LevelInfo, wantText: "a workspace's directory was not read, its context ending first; its merge's record goes to the global log", causeKey: "error"},
		{name: "a sink that cannot be opened", ws: theWorkspace, sinkErr: errors.New("permission denied"),
			wantLevel: dlog.LevelError, wantText: "could not open a workspace's log sink; its merge's record goes to the global log", causeKey: "cause"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.workspaceErr = tt.readErr
			if tt.sinkErr != nil {
				h.o.deps.Log = sinklessSurfaces{Surfaces: h.logs, err: tt.sinkErr}
			}

			// Act
			h.o.log(context.Background(), tt.ws).Info("daemon.merge.test", "the caller's own record", nil)

			// Assert
			rec, ok := h.recordFor(dlog.LevelInfo, "daemon.merge.test")
			if !ok {
				t.Fatalf("records = %+v, want the caller's record kept", h.logs.Records())
			}
			if own := rec.Context[dlog.KeyWorkspaceID] != nil; own != tt.wantWorkspace {
				t.Fatalf("the record went to the workspace's own log: %v, want %v (%+v)", own, tt.wantWorkspace, rec)
			}
			why := dlog.FilterRecords(h.logs.Records(), dlog.RecordQuery{Operation: opWorkspaceLog})
			if tt.wantLevel == "" {
				if len(why) != 0 {
					t.Fatalf("records = %+v, want nothing said of an ordinary case", why)
				}
				return
			}
			if len(why) != 1 || why[0].Level != tt.wantLevel || why[0].Message != tt.wantText || why[0].Context[dlog.KeyWorkspaceID] != string(tt.ws) || why[0].Context[tt.causeKey] == nil {
				t.Fatalf("records = %+v, want one %s saying %q with the workspace and the cause", why, tt.wantLevel, tt.wantText)
			}
		})
	}
}

func TestAWorkspaceWhoseDirectoryCouldNotBeReadIsAskedForAgain(t *testing.T) {
	// Arrange: one failed read.
	h := newHarness(t)
	h.db.workspaceErr = errors.New("database is locked")
	h.o.log(context.Background(), theWorkspace)
	h.db.workspaceErr = nil

	// Act
	h.o.log(context.Background(), theWorkspace).Info("daemon.merge.test", "a later record", nil)

	// Assert
	if rec, ok := h.recordFor(dlog.LevelInfo, "daemon.merge.test"); !ok || rec.Context[dlog.KeyWorkspaceID] == nil {
		t.Fatalf("record = %+v (found %v), want it in the workspace's own log", rec, ok)
	}
}

func TestInstallLeavesTheFactsItsChangeDeclines(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	told := factsTold(h)
	var standing MergeFacts

	// Act
	h.o.install(h.repoKey(), theWorkspace, func(now MergeFacts, stands bool) (MergeFacts, bool) {
		standing = now
		return MergeFacts{State: StateMerged}, false
	}, true)

	// Assert
	if standing.State != StateQueued || h.factsOf(theWorkspace).State != StateQueued || factsTold(h) != told {
		t.Fatalf("offered %+v, standing %+v, told %d more; want the standing facts offered and left", standing, h.factsOf(theWorkspace), factsTold(h)-told)
	}
}

// A MERGE'S PROGRESS WITHIN A STEP IS NO MOVE: counted, it would have the whole
// line redrawn again for every suite edge and every replayed commit.
func TestAPublicationIsAMoveOnlyWhenItsStateOrStepChanges(t *testing.T) {
	standing := MergeFacts{State: StateMerging, Step: mergefacts.StepRebasing, QueuedAt: time.UnixMilli(5), Replayed: 1, Total: 9}
	tests := []struct {
		name      string
		change    func(*MergeFacts)
		wantMoves uint64
	}{
		{name: "another commit replayed", change: func(f *MergeFacts) { f.Replayed = 2 }},
		{name: "another line of the step", change: func(f *MergeFacts) { f.Line = committingLine("merge(x): y") }},
		{name: "another step", change: func(f *MergeFacts) { f.Step = mergefacts.StepTesting }, wantMoves: 1},
		{name: "another state", change: func(f *MergeFacts) { f.State = StateFailed }, wantMoves: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			enqueue(t, h)
			ledger, _ := h.o.leaseOf(theWorkspace)
			h.o.publish(h.repoKey(), theWorkspace, standing)
			before := h.o.drawMoves[ledger]
			next := standing
			tt.change(&next)

			// Act
			h.o.publish(h.repoKey(), theWorkspace, next)

			// Assert
			if got := h.o.drawMoves[ledger] - before; got != tt.wantMoves {
				t.Fatalf("%d moves counted, want %d", got, tt.wantMoves)
			}
		})
	}
}
