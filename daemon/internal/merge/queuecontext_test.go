package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

func TestAQueueDoesOnlyTheHalvesItsRepositoryLeftOn(t *testing.T) {
	tests := []struct {
		name         string
		off          wsm.QueueContextOptimization
		wantCompacts bool
		wantSwitches []modelSwitch
		wantHeld     bool
	}{
		{name: "the model switch is off", off: wsm.QueueContextOptimization{ModelSwitch: true}, wantCompacts: true},
		{name: "the compaction is off", off: wsm.QueueContextOptimization{Compaction: true},
			wantSwitches: []modelSwitch{{ws: theWorkspace, model: EnqueueModel, applied: true}}, wantHeld: true},
		{name: "both are off", off: wsm.QueueContextOptimization{Compaction: true, ModelSwitch: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.contextOff = tt.off

			// Act
			requestAndWait(t, h)

			// Assert
			if state, _ := h.entryState(); state != wsm.MergeQueued {
				t.Fatalf("queue entry state = %v, want queued", state)
			}
			if got := slices.Equal(h.queueCompactions, []ids.WorkspaceID{theWorkspace}); got != tt.wantCompacts {
				t.Errorf("compactions = %v, want compacted %v", h.queueCompactions, tt.wantCompacts)
			}
			if !slices.Equal(h.modelSwitches, tt.wantSwitches) {
				t.Errorf("model switches = %v, want %v", h.modelSwitches, tt.wantSwitches)
			}
			if _, held := h.db.restoreModels[theWorkspace]; held != tt.wantHeld {
				t.Errorf("a model held for the return = %v, want %v", held, tt.wantHeld)
			}
		})
	}
}

// TestARequestSwitchedBeforeTheSwitchWasTurnedOffReturnsToItsModel pins a
// request the daemon re-runs after a restart, switched by its first run.
func TestARequestSwitchedBeforeTheSwitchWasTurnedOffReturnsToItsModel(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.contextOff = wsm.QueueContextOptimization{ModelSwitch: true}
	h.db.restoreModels[theWorkspace] = "opus"

	// Act
	requestAndWait(t, h)

	// Assert
	if want := []modelSwitch{{ws: theWorkspace, model: "opus"}}; !slices.Equal(h.modelSwitches, want) {
		t.Fatalf("model switches = %v, want its own model restored %v", h.modelSwitches, want)
	}
}

func TestATestRepairOfAMergeTheUserPutInLineSwitchesAndHoldsItsModel(t *testing.T) {
	// Arrange: the user's own ask enters the queue with no switch.
	h := newHarness(t)
	failsOnceThenLands(h)
	delete(h.db.restoreModels, theWorkspace)
	h.db.sessions[theWorkspace] = wsm.Session{Workspace: theWorkspace, Model: testSessionModel}
	h.o.repoOf[theWorkspace] = h.repoKey()

	// Act
	err := h.o.intoRemediationModel(context.Background(), theWorkspace)

	// Assert
	if err != nil || h.db.restoreModels[theWorkspace] != testSessionModel {
		t.Fatalf("intoRemediationModel = %v holding %q, want %q held for its return", err, h.db.restoreModels[theWorkspace], testSessionModel)
	}
	if want := []modelSwitch{{ws: theWorkspace, model: RemediationModel, applied: true}}; !slices.Equal(h.modelSwitches, want) || len(h.queueCompactions) != 1 {
		t.Fatalf("switches = %v, compactions = %v; want %v and one", h.modelSwitches, h.queueCompactions, want)
	}
}

func TestATestRepairIsNotHandedOverWhenItsOwnModelCannotBeHeld(t *testing.T) {
	// Arrange: the workspace has no session to read a model from.
	h := newHarness(t)
	failsOnceThenLands(h)
	delete(h.db.restoreModels, theWorkspace)
	delete(h.db.sessions, theWorkspace)
	h.o.repoOf[theWorkspace] = h.repoKey()

	// Act
	err := h.o.intoRemediationModel(context.Background(), theWorkspace)

	// Assert
	recs := h.recordsFor("error", opEnqueueCompaction, "could not record the model the workspace returns to; the repair is not handed to it")
	if err == nil || len(recs) != 1 || len(h.modelSwitches) != 0 {
		t.Fatalf("intoRemediationModel = %v, records = %v, switches = %v; want the failure recorded once and no switch", err, h.logs.Records(), h.modelSwitches)
	}
}

func TestATestRepairOfAnUnswitchedMergeRunsOnItsOwnModelWhereTheSwitchIsOff(t *testing.T) {
	// Arrange
	h := newHarness(t)
	failsOnceThenLands(h)
	delete(h.db.restoreModels, theWorkspace)
	h.db.contextOff = wsm.QueueContextOptimization{ModelSwitch: true}

	// Act
	admitted(t, h)

	// Assert
	if len(h.modelSwitches) != 0 || len(h.queueCompactions) != 0 {
		t.Fatalf("switches = %v, compactions = %v; want neither around its repair", h.modelSwitches, h.queueCompactions)
	}
	if got := h.queue.countOrigin(fixOrigin); got != 1 {
		t.Fatalf("repair turns submitted = %d, want 1", got)
	}
}

func TestATestRepairSwitchesWithoutCompactingWhereTheCompactionIsOff(t *testing.T) {
	// Arrange
	h := newHarness(t)
	failsOnceThenLands(h)
	h.db.contextOff = wsm.QueueContextOptimization{Compaction: true}

	// Act
	admitted(t, h)

	// Assert
	want := []modelSwitch{{ws: theWorkspace, model: RemediationModel, applied: true}, {ws: theWorkspace, model: EnqueueModel, applied: true}}
	if !slices.Equal(h.modelSwitches, want) || len(h.queueCompactions) != 0 {
		t.Fatalf("switches = %v, compactions = %v; want %v and none", h.modelSwitches, h.queueCompactions, want)
	}
}

func TestAnUnreadableContextOptimizationKeepsTheMergeOutOfLine(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.contextErr = errors.New("disk I/O error")

	// Act
	requestAndWait(t, h)

	// Assert
	if _, stands := h.entryOf(theWorkspace); stands || len(h.queueCompactions) != 0 || len(h.modelSwitches) != 0 {
		t.Fatalf("stands %v, compactions %v, switches %v; want the request off its queue and nothing done", stands, h.queueCompactions, h.modelSwitches)
	}
	recs := h.recordsFor("error", opEnqueueCompaction, "could not read whether the queue compacts and switches the workspaces entering it; the merge is not put in line")
	if len(recs) != 1 || recs[0].Context["error"] != "disk I/O error" {
		t.Fatalf("records = %v, want one error naming the cause", h.logs.Records())
	}
}

func TestARepairIsNotHandedOverWhenItsModelCannotBeDecided(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		message string
	}{
		{name: "whether the merge switched is unreadable", arrange: func(h *harness) { h.db.switchedErr = errors.New("disk I/O error") },
			message: "could not read whether the merge switched the workspace's model; the repair is not handed to it"},
		{name: "the queue's setting is unreadable", arrange: func(h *harness) { h.db.contextErr = errors.New("disk I/O error") },
			message: "could not read whether the queue compacts before a test repair; the repair is not handed to the workspace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			failsOnceThenLands(h)
			tt.arrange(h)

			// Act
			admitted(t, h)

			// Assert
			if got := h.queue.countOrigin(fixOrigin); got != 0 {
				t.Fatalf("repair turns submitted = %d, want none", got)
			}
			if recs := h.recordsFor("error", opEnqueueCompaction, tt.message); len(recs) != 1 {
				t.Fatalf("records = %v, want one error %q", h.logs.Records(), tt.message)
			}
		})
	}
}

func TestAnUnreadableSwitchIsRecordedAndNothingIsSwitchedBack(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.switchedErr = errors.New("disk I/O error")

	// Act
	h.o.backToEnqueueModel(context.Background(), theWorkspace)

	// Assert
	recs := h.recordsFor("error", opEnqueueCompaction, "could not read whether the merge switched the workspace's model, to switch it back after its test repair")
	if len(recs) != 1 || len(h.modelSwitches) != 0 {
		t.Fatalf("records = %v, switches = %v; want one error and no switch", h.logs.Records(), h.modelSwitches)
	}
}

func TestSetContextOptimizationChangesOnlyTheHalvesNamed(t *testing.T) {
	on, off := true, false
	tests := []struct {
		name   string
		from   wsm.QueueContextOptimization
		change ContextOptimizationChange
		want   wsm.QueueContextOptimization
	}{
		{name: "the model switch off", change: ContextOptimizationChange{ModelSwitch: &off}, want: wsm.QueueContextOptimization{Compaction: true}},
		{name: "the compaction off", change: ContextOptimizationChange{Compaction: &off}, want: wsm.QueueContextOptimization{ModelSwitch: true}},
		{name: "both off", change: ContextOptimizationChange{Compaction: &off, ModelSwitch: &off}},
		{name: "one back on", from: wsm.QueueContextOptimization{Compaction: true, ModelSwitch: true}, change: ContextOptimizationChange{Compaction: &on},
			want: wsm.QueueContextOptimization{Compaction: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.contextOff = tt.from

			// Act
			err := h.o.SetContextOptimization(context.Background(), theScope, tt.change)

			// Assert
			got, _ := h.db.QueueContextOptimizationOf(context.Background(), h.repoKey())
			if err != nil || got != tt.want {
				t.Fatalf("SetContextOptimization = %v, leaving %+v; want %+v", err, got, tt.want)
			}
			if rec, ok := h.recordFor(dlog.LevelInfo, opQueueContext); !ok || rec.Context["compaction"] != tt.want.Compaction || rec.Context["model_switch"] != tt.want.ModelSwitch {
				t.Fatalf("record = %+v (found %v), want both halves named", rec, ok)
			}
		})
	}
}

func TestSetContextOptimizationRefusesAnUnknownRepository(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	err := h.o.SetContextOptimization(context.Background(), RepositoryScope{ID: "no-such"}, ContextOptimizationChange{})

	// Assert
	if refusal, refused := Refused(err); !refused || refusal.Arm != ArmUnknownRepository {
		t.Fatalf("SetContextOptimization = %v, want unknown_repository", err)
	}
}

func TestSetContextOptimizationSurfacesAStoreFailure(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		message string
	}{
		{name: "the read fails", arrange: func(h *harness) { h.db.contextErr = errors.New("disk I/O error") }, message: "could not read the queue's context optimization"},
		{name: "the write fails", arrange: func(h *harness) { h.db.setContextErr = errors.New("disk I/O error") }, message: "could not record the queue's context optimization"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(h)

			// Act
			err := h.o.SetContextOptimization(context.Background(), theScope, ContextOptimizationChange{})

			// Assert
			if err == nil || len(h.recordsFor("error", opQueueContext, tt.message)) != 1 {
				t.Fatalf("SetContextOptimization = %v with records %v, want the failure answered and recorded once", err, h.logs.Records())
			}
		})
	}
}

func TestTheQueueLeadsOwnRepairFollowsTheQueueItLeads(t *testing.T) {
	tests := []struct {
		name        string
		off         wsm.QueueContextOptimization
		switches    []modelSwitch
		compactions int
	}{
		{name: "both on", switches: []modelSwitch{{ws: "ws-fixer", model: RemediationModel, applied: true}}, compactions: 1},
		{name: "the switch off", off: wsm.QueueContextOptimization{ModelSwitch: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			h.db.contextOff = tt.off

			// Act
			err := h.o.intoRemediationModel(context.Background(), "ws-fixer")

			// Assert
			if err != nil || !slices.Equal(h.modelSwitches, tt.switches) || len(h.queueCompactions) != tt.compactions {
				t.Fatalf("intoRemediationModel = %v, switches = %v, compactions = %v; want %v and %d", err, h.modelSwitches, h.queueCompactions, tt.switches, tt.compactions)
			}
			if held, ok := h.db.restoreModels["ws-fixer"]; ok {
				t.Fatalf("held %q for the lead, whose finish has no ending that restores it", held)
			}
		})
	}
}
