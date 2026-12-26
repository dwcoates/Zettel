package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
)

func TestAQueueDoesOnlyTheHalvesItsRepositoryLeftOn(t *testing.T) {
	tests := []struct {
		name         string
		off          mergestate.QueueContextOptimization
		wantCompacts bool
		wantSwitches []modelSwitch
		wantHeld     bool
	}{
		{name: "the model switch is off", off: mergestate.QueueContextOptimization{ModelSwitch: true}, wantCompacts: true},
		{name: "the compaction is off", off: mergestate.QueueContextOptimization{Compaction: true},
			wantSwitches: []modelSwitch{{ws: theWorkspace, model: EnqueueModel, applied: true}}, wantHeld: true},
		{name: "both are off", off: mergestate.QueueContextOptimization{Compaction: true, ModelSwitch: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.contextOff = tt.off

			// Act
			requestAndWait(t, h)

			// Assert
			if state, _ := h.entryState(); state != mergestate.MergeQueued {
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
	h.db.contextOff = mergestate.QueueContextOptimization{ModelSwitch: true}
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
	h.db.sessions[theWorkspace] = sessionstate.Session{Workspace: theWorkspace, Model: testSessionModel}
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
	h.db.contextOff = mergestate.QueueContextOptimization{ModelSwitch: true}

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
	h.db.contextOff = mergestate.QueueContextOptimization{Compaction: true}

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
		from   mergestate.QueueContextOptimization
		change ContextOptimizationChange
		want   mergestate.QueueContextOptimization
	}{
		{name: "the model switch off", change: ContextOptimizationChange{ModelSwitch: &off}, want: mergestate.QueueContextOptimization{Compaction: true}},
		{name: "the compaction off", change: ContextOptimizationChange{Compaction: &off}, want: mergestate.QueueContextOptimization{ModelSwitch: true}},
		{name: "both off", change: ContextOptimizationChange{Compaction: &off, ModelSwitch: &off}},
		{name: "one back on", from: mergestate.QueueContextOptimization{Compaction: true, ModelSwitch: true}, change: ContextOptimizationChange{Compaction: &on},
			want: mergestate.QueueContextOptimization{Compaction: true}},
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
		off         mergestate.QueueContextOptimization
		switches    []modelSwitch
		compactions int
	}{
		{name: "both on", switches: []modelSwitch{{ws: "ws-fixer", model: RemediationModel, applied: true}}, compactions: 1},
		{name: "the switch off", off: mergestate.QueueContextOptimization{ModelSwitch: true}},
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

// TestARestoreCutShortKeepsTheModelHeld pins that a switch back its request's
// end or a handover cut ends the request with its model still held, so the
// daemon that re-runs the request restores it, and records no error.
func TestARestoreCutShortKeepsTheModelHeld(t *testing.T) {
	withdraw := func(h *harness) func() { return func() { h.o.withdrawRequest(theWorkspace) } }
	tests := []struct {
		name    string
		arrange func(h *harness)
	}{
		{name: "the withdrawal cuts the read", arrange: func(h *harness) { h.db.duringRestoreRead = withdraw(h) }},
		{name: "the withdrawal cuts the switch", arrange: func(h *harness) {
			h.duringModelSwitch, h.modelSwitchErr = withdraw(h), context.Canceled
		}},
		{name: "the workspace moved to the successor", arrange: func(h *harness) { h.modelSwitchErr = bounce.ErrMovedAway }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.contextOff = mergestate.QueueContextOptimization{ModelSwitch: true}
			h.db.restoreModels[theWorkspace] = "opus"
			tt.arrange(h)

			// Act
			requestAndWait(t, h)

			// Assert
			if got := h.db.restoreModels[theWorkspace]; got != "opus" {
				t.Errorf("model held = %q, want opus kept for the re-run", got)
			}
			if _, logged := h.recordFor("error", opEnqueueCompaction); logged {
				t.Errorf("records = %v, want no error", h.logs.Records())
			}
			if len(h.queueCompactions) != 0 {
				t.Errorf("compactions = %v, want none once the restore was cut", h.queueCompactions)
			}
			if state, _ := h.entryState(); state != mergestate.MergeRequested {
				t.Errorf("queue entry state = %v, want still only requested", state)
			}
		})
	}
}

func TestAFailedRestoreOnEntryIsRecordedAndTheMergeGoesInLine(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(h *harness)
		message  string
		wantHeld bool
	}{
		{name: "the read fails", arrange: func(h *harness) { h.db.restoreReadErr = errors.New("disk I/O error") },
			message: "could not read the model the handed-back workspace returns to; its model is not restored", wantHeld: true},
		{name: "the switch fails", arrange: func(h *harness) { h.modelSwitchErr = errors.New("not_in_catalog") },
			message: "could not switch the handed-back workspace back to its model"},
		{name: "the clear fails", arrange: func(h *harness) { h.db.restoreClearErr = errors.New("disk I/O error") },
			message: "switched the handed-back workspace back to its model but could not forget it; the model stays held", wantHeld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.contextOff = mergestate.QueueContextOptimization{ModelSwitch: true}
			h.db.restoreModels[theWorkspace] = "opus"
			tt.arrange(h)

			// Act
			requestAndWait(t, h)

			// Assert
			if recs := h.recordsFor("error", opEnqueueCompaction, tt.message); len(recs) != 1 {
				t.Fatalf("records = %v, want one error %q", h.logs.Records(), tt.message)
			}
			if _, held := h.db.restoreModels[theWorkspace]; held != tt.wantHeld {
				t.Fatalf("model held = %v, want %v", held, tt.wantHeld)
			}
			if state, _ := h.entryState(); state != mergestate.MergeQueued {
				t.Fatalf("queue entry state = %v, want queued", state)
			}
		})
	}
}

func TestAHandbackRestoresTheModelThoughItsContextEnded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.restoreModels[theWorkspace] = "opus"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	h.o.handBackInPlace(ctx, theWorkspace, Ending{Kind: EndingFailed})

	// Assert
	if want := []modelSwitch{{ws: theWorkspace, model: "opus"}}; !slices.Equal(h.modelSwitches, want) {
		t.Fatalf("switches = %v, want %v", h.modelSwitches, want)
	}
	if held, ok := h.db.restoreModels[theWorkspace]; ok {
		t.Fatalf("model held = %q, want it forgotten once restored", held)
	}
}

func TestASwitchBackCutByItsRunsEndIsNoError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.restoreModels[theWorkspace] = "opus"
	ctx, cancel := context.WithCancel(context.Background())
	h.duringModelSwitch, h.modelSwitchErr = cancel, context.Canceled

	// Act
	h.o.backToEnqueueModel(ctx, theWorkspace)

	// Assert
	if _, logged := h.recordFor("error", opEnqueueCompaction); logged {
		t.Fatalf("records = %v, want no error", h.logs.Records())
	}
	if recs := h.recordsFor("info", opEnqueueCompaction, "the merge's run ended while the workspace was switched back to the queue's model after its test repair"); len(recs) != 1 {
		t.Fatalf("records = %v, want the cut recorded once at info", h.logs.Records())
	}
}

func TestPuttingARequestInLineIsAnErrorOnlyWhileItStands(t *testing.T) {
	tests := []struct {
		name      string
		withdrawn bool
		err       error
		level     string
		message   string
	}{
		{name: "the request was withdrawn", withdrawn: true, err: context.Canceled, level: "info", message: "the merge request was withdrawn as it was put in line"},
		{name: "the store broke", err: errors.New("disk I/O error"), level: "error", message: "could not put the merge request in line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the model switch is the last step before the line.
			h := newHarness(t)
			h.db.queueErr = tt.err
			if tt.withdrawn {
				h.duringModelSwitch = func() { h.o.withdrawRequest(theWorkspace) }
			}

			// Act
			requestAndWait(t, h)

			// Assert
			if recs := h.recordsFor(tt.level, "daemon.merge.request", tt.message); len(recs) != 1 {
				t.Fatalf("records = %v, want one %q at %s", h.logs.Records(), tt.message, tt.level)
			}
			if _, logged := h.recordFor("error", "daemon.merge.request"); logged != (tt.level == "error") {
				t.Fatalf("records = %v, want an error only for a broken store", h.logs.Records())
			}
		})
	}
}
