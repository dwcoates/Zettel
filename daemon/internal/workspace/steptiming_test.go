package workspace

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/readyworktrees"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/workspacesteps"
)

// once answers 1 from the first time HELD says yes, and 0 before.
func once(held func() bool) func() int {
	seen := 0
	return func() int {
		if held() {
			seen = 1
		}
		return seen
	}
}

// openWork is what an open of w1 does, for the work clock: its turn at the
// workspace's directory gate taken, the worktree restored, a merged branch
// carried forward, the finish cleared, the shim's build checked, a one-shot's
// mark taken back and the roster drawn.
func openWork(t *testing.T, f *fixture) []work {
	gate := f.mutable(t).dirGates.For("w1")
	return []work{
		{"gate", once(func() bool {
			if gate.TryLock() {
				gate.Unlock()
				return false
			}
			return true
		})},
		{"restored", func() int { return len(f.git.restored) }},
		{"advanced", func() int { return len(f.git.fastForwarded) }},
		{"reopened", func() int { return len(f.db.reopened) }},
		{"checked_build", func() int { return len(f.rollout.relaunchCalls()) }},
		{"taken_back", once(func() bool { return !f.db.jobs["w1"].OneShot })},
		{"roster", func() int { return len(f.sidebar.snapshotRegistries()) }},
	}
}

func TestAnOpenIsTimedStepByStep(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(t *testing.T, f *fixture)
		wantLabels string
		want       []string
	}{
		{
			name:       "one that is open already",
			arrange:    func(t *testing.T, f *fixture) { f.workspace("w1", t.TempDir()) },
			wantLabels: "open/already_open//none/none",
			want:       []string{"other=", "waiting=gate", "checking=", "reopening=", "staleness=checked_build", "republish=roster"},
		},
		{
			name: "a finished one whose directory is there",
			arrange: func(t *testing.T, f *fixture) {
				ws := f.workspace("w1", t.TempDir())
				ws.Finished = true
				f.db.with(ws)
			},
			wantLabels: "open/ok//none/none",
			want:       []string{"other=", "waiting=gate", "checking=", "reopening=reopened", "staleness=checked_build", "republish=roster"},
		},
		{
			name: "a finished one-shot",
			arrange: func(t *testing.T, f *fixture) {
				ws := f.workspace("w1", t.TempDir())
				ws.Finished, ws.OneShot = true, true
				f.db.with(ws)
				f.db.jobs["w1"] = workspacestate.CreationJob{Workspace: "w1", OneShot: true}
				oneShotBriefs(f)
			},
			wantLabels: "open/ok//none/none",
			want:       []string{"other=", "waiting=gate", "checking=", "reopening=reopened+taken_back", "staleness=checked_build", "republish=roster"},
		},
		{
			name:       "an open one whose directory is gone",
			arrange:    func(t *testing.T, f *fixture) { withBranch(f, goneWorkspace(t, f)) },
			wantLabels: "open/ok//restored/none",
			want:       []string{"other=", "waiting=gate", "checking=", "worktree=restored", "reopening=", "staleness=checked_build", "republish=roster"},
		},
		{
			name: "an open one whose directory came back from a ready worktree",
			arrange: func(t *testing.T, f *fixture) {
				withBranch(f, goneWorkspace(t, f))
				f.worktrees.taken = true
			},
			wantLabels: "open/ok//taken/none",
			want:       []string{"other=", "waiting=gate", "checking=", "worktree=restored", "reopening=", "staleness=checked_build", "republish=roster"},
		},
		{
			name:       "a merged one",
			arrange:    func(t *testing.T, f *fixture) { mergedWorkspace(t, f) },
			wantLabels: "open/ok//restored/none",
			want: []string{"other=", "waiting=gate", "checking=", "worktree=restored", "advancing=advanced", "reopening=reopened",
				"staleness=checked_build", "republish=roster"},
		},
		{
			name:       "one with nothing to restore from",
			arrange:    func(t *testing.T, f *fixture) { goneWorkspace(t, f) },
			wantLabels: "open/refused//none/none",
			want:       []string{"other=", "waiting=gate", "checking=", "worktree="},
		},
		{
			// Refused before its directory gate, so nothing is waited for or
			// checked (TestAnOpenOfAnUnknownWorkspaceMakesNoGate).
			name:       "an unknown one",
			arrange:    func(*testing.T, *fixture) {},
			wantLabels: "open/refused//none/none",
			want:       []string{"other=", "waiting="},
		},
		{
			name: "one whose reopen fails",
			arrange: func(t *testing.T, f *fixture) {
				ws := f.workspace("w1", t.TempDir())
				ws.Finished = true
				f.db.with(ws)
				f.db.setClosedErr = errors.New("database is locked")
			},
			wantLabels: "open/failed//none/none",
			want:       []string{"other=", "waiting=gate", "checking=", "reopening="},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			tt.arrange(t, f)
			stepWork := f.workClock(t, openWork(t, f))

			// Act.
			_ = f.verbs.Open(context.Background(), "w1", nil)

			// Assert.
			got := f.steps.only(t, workspacesteps.Open)
			if labels := stepLabels(got); labels != tt.wantLabels {
				t.Errorf("labels = %s, want %s", labels, tt.wantLabels)
			}
			if steps := stepWork(got); !slices.Equal(steps, tt.want) {
				t.Errorf("steps = %v, want %v", steps, tt.want)
			}
		})
	}
}

func TestAnOpenHandedToAnotherDaemonIsNotTimed(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.owner.standing = StandingTransferringAway

	// Act.
	err := f.verbs.Open(context.Background(), "w1", nil)

	// Assert.
	if !HandedOver(err) {
		t.Fatalf("Open = %v, want it handed over", err)
	}
	if got := f.steps.recorded(); len(got) != 0 {
		t.Fatalf("timings = %+v, want none", got)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelDebug, Operation: opSteps,
		Message: "the operation was handed over or abandoned by its caller; its steps are not recorded"}); !ok {
		t.Fatalf("no record of the timing left out in %+v", f.log.logger.Records())
	}
}

func TestATimedOperationIsRecordedStepByStep(t *testing.T) {
	// Arrange: the restore takes 1ms and the staleness check 10ms.
	f := newFixture(t)
	withBranch(f, goneWorkspace(t, f))
	f.workClock(t, []work{
		{"restored", func() int { return len(f.git.restored) }},
		{"checked_build", func() int { return len(f.rollout.relaunchCalls()) }},
	})

	// Act.
	if err := f.verbs.Open(context.Background(), "w1", nil); err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Assert.
	record := stepRecord(t, f, "timed the open step by step")
	got := map[string]any{}
	for _, field := range []string{dlog.KeyWorkspaceID, "outcome", "worktree", "held", "total_ms", "steps_ms"} {
		got[field] = record.Context[field]
	}
	want := map[string]any{dlog.KeyWorkspaceID: "w1", "outcome": "ok", "worktree": "restored", "held": "none", "total_ms": int64(11),
		"steps_ms": map[string]int64{"other": 0, "waiting": 0, "checking": 0, "worktree": 1, "reopening": 0, "staleness": 10, "republish": 0}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("record = %v, want %v", got, want)
	}
}

// stepRecord is the record MESSAGE of a step timing.
func stepRecord(t *testing.T, f *fixture, message string) dlog.Record {
	t.Helper()
	record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opSteps, Message: message})
	if !ok {
		t.Fatalf("no record %q in %+v", message, f.log.logger.Records())
	}
	return record
}

// TestATimingIsRecordedInItsWorkspacesOwnLog pins where each timing is written:
// the fixture's per-workspace logger names its directory, and the central one
// names none.
func TestATimingIsRecordedInItsWorkspacesOwnLog(t *testing.T) {
	create := func(t *testing.T, f *fixture) {
		t.Setenv(PrefixEnv, "ABC")
		_, _ = f.verbs.Create(context.Background(), standardSpec(t, f))
	}
	open := func(_ *testing.T, f *fixture) { _ = f.verbs.Open(context.Background(), "w1", nil) }
	tests := []struct {
		name    string
		arrange func(t *testing.T, f *fixture)
		act     func(t *testing.T, f *fixture)
		message string
		// want answers the directory the record's logger is for; "" is central.
		want func(f *fixture) string
	}{
		{
			name:    "an open's",
			arrange: func(t *testing.T, f *fixture) { f.workspace("w1", t.TempDir()) },
			act:     open, message: "timed the open step by step",
			want: func(f *fixture) string { return f.db.workspaces["w1"].Dir },
		},
		{
			name:    "an open's of an unknown workspace is central",
			arrange: func(*testing.T, *fixture) {},
			act:     open, message: "timed the open step by step",
			want: func(*fixture) string { return "" },
		},
		{
			name:    "a create's",
			arrange: func(*testing.T, *fixture) {},
			act:     create, message: "timed the create step by step",
			want: func(f *fixture) string { return f.git.created[0].WorktreeDir },
		},
		{
			name:    "a failed create's is central",
			arrange: func(_ *testing.T, f *fixture) { f.git.createErr = errors.New("branch already checked out") },
			act:     create, message: "timed the create step by step",
			want: func(*fixture) string { return "" },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			tt.arrange(t, f)

			// Act.
			tt.act(t, f)

			// Assert.
			dir, _ := stepRecord(t, f, tt.message).Context["dir"].(string)
			if want := tt.want(f); dir != want {
				t.Fatalf("the record's directory = %q, want %q", dir, want)
			}
		})
	}
}

func TestWorktreeSource(t *testing.T) {
	tests := []struct {
		name       string
		origin     readyworktrees.Origin
		checkedOut workspacesteps.WorktreeSource
		want       workspacesteps.WorktreeSource
	}{
		{"a ready one a create took", readyworktrees.Taken, workspacesteps.WorktreeMade, workspacesteps.WorktreeTaken},
		{"a ready one an open took", readyworktrees.Taken, workspacesteps.WorktreeRestored, workspacesteps.WorktreeTaken},
		{"one a create made", readyworktrees.Made, workspacesteps.WorktreeMade, workspacesteps.WorktreeMade},
		{"one an open made", readyworktrees.Made, workspacesteps.WorktreeRestored, workspacesteps.WorktreeRestored},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := worktreeSource(tt.origin, tt.checkedOut); got != tt.want {
				t.Fatalf("worktreeSource(%s, %s) = %s, want %s", tt.origin, tt.checkedOut, got, tt.want)
			}
		})
	}
}

func TestWorktreeSourcePanicsOnAnOriginItDoesNotKnow(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic, want one: a new origin must be given its label")
		}
	}()
	worktreeSource("", workspacesteps.WorktreeMade)
}

func TestStepsOutcome(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want workspacesteps.Outcome
	}{
		{"no error", nil, workspacesteps.OK},
		{"a typed refusal", fmt.Errorf("create: %w", &Refusal{Arm: ArmNamingFailed}), workspacesteps.Refused},
		{"a family rule's refusal", fmt.Errorf("open: %w", &workspacestate.ParentNotOpenError{Parent: workspacestate.FamilyRef{ID: "parent"}}), workspacesteps.Refused},
		{"any other error", errors.New("database is locked"), workspacesteps.Failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stepsOutcome(tt.err); got != tt.want {
				t.Fatalf("stepsOutcome(%v) = %s, want %s", tt.err, got, tt.want)
			}
		})
	}
}
