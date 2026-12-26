package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

const setModelOp = "daemon.server.set_workspace_model"

// setModelHarness is a harness whose workspace belongs to a registered
// repository whose login serves the catalog opus and sonnet, and whose
// compaction submits as turn "t-compact".
func setModelHarness(t *testing.T) (*harness, *dlog.TestLogger) {
	t.Helper()
	log := dlog.NewTestLogger()
	h := newHarness(t, logsInto(log))
	repo := registeredRepoRef(h)
	record := h.DB.workspaces[testWorkspaceID]
	record.Repo = ids.RepoID(repo.GetId())
	h.DB.workspaces[testWorkspaceID] = record
	h.Verbs.creationCatalog = workspaceapi.CreationCatalog{ConfigDir: "/home/.claude", Known: true,
		Options: []*conversationv1.ModelOption{modelOption("opus"), modelOption("sonnet")}}
	h.Prompts.outcome.Turn = "t-compact"
	return h, log
}

func setWorkspaceModel(h *harness, model string) (*connect.Response[zettelv1.SetWorkspaceModelResponse], error) {
	return h.Client.SetWorkspaceModel(context.Background(), connect.NewRequest(&zettelv1.SetWorkspaceModelRequest{
		Workspace: ref(), Requester: workspaceRequester(ref()), Model: &conversationv1.AgentModel{Name: model}, IdempotencyKey: "key-1"}))
}

func TestSetWorkspaceModelSetsTheModelOnlyAfterTheCompactionFinished(t *testing.T) {
	// Arrange
	h, log := setModelHarness(t)
	h.Turns.entered = make(chan struct{})
	h.Turns.release = make(chan struct{})
	type answer struct {
		resp *connect.Response[zettelv1.SetWorkspaceModelResponse]
		err  error
	}
	answered := make(chan answer, 1)

	// Act
	go func() {
		resp, err := setWorkspaceModel(h, "sonnet")
		answered <- answer{resp, err}
	}()
	<-h.Turns.entered

	// Assert: while the compaction's end is awaited, it is submitted and the model is not yet set.
	text := h.Prompts.lastSaid.GetContent().GetBlocks()[0].GetText().GetText()
	if text != "/compact" || h.Prompts.lastOrigin != conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_COMPACT || h.Prompts.lastDelivery != promptstate.DeliveryDeferred {
		t.Fatalf("submitted %q as %s %v; want a deferred workspace compaction", text, h.Prompts.lastOrigin, h.Prompts.lastDelivery)
	}
	if h.Prompts.lastKey != "key-1" {
		t.Fatalf("submitted under key %q, want the request's own", h.Prompts.lastKey)
	}
	if h.Verbs.setModel != "" {
		t.Fatalf("the model was set to %q while the compaction was still running", h.Verbs.setModel)
	}
	close(h.Turns.release)
	got := <-answered
	if got.err != nil || got.resp.Msg.GetSuccess() == nil {
		t.Fatalf("SetWorkspaceModel = %v, %v; want success", got.resp, got.err)
	}
	if h.Verbs.setModel != "sonnet" || len(h.Turns.awaited) != 1 || h.Turns.awaited[0] != "t-compact" {
		t.Fatalf("set %q after awaiting %v; want sonnet after the compaction turn", h.Verbs.setModel, h.Turns.awaited)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: setModelOp}); !ok {
		t.Fatalf("records = %+v, want the set recorded", log.Records())
	}
}

func TestSetWorkspaceModelIsRefused(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		arrange   func(h *harness)
		got       func(*zettelv1.SetWorkspaceModelError) bool
		wantLevel string
		wantArm   string
		// untouched says nothing was compacted.
		untouched bool
	}{
		{name: "a model outside the catalog", model: "gpt", untouched: true, wantLevel: "info", wantArm: "model_not_in_catalog",
			got: func(e *zettelv1.SetWorkspaceModelError) bool {
				n := e.GetModelNotInCatalog()
				return n.GetModel() == "gpt" && n.GetConfigDir() == "/home/.claude" && len(n.GetOptions()) == 2
			}},
		{name: "a login that served no catalog", model: "opus", untouched: true, wantLevel: "info", wantArm: "model_catalog_unknown",
			arrange: func(h *harness) { h.Verbs.creationCatalog = workspaceapi.CreationCatalog{ConfigDir: "/home/.claude"} },
			got:     func(e *zettelv1.SetWorkspaceModelError) bool { return e.GetModelCatalogUnknown() != nil }},
		{name: "a finished workspace", model: "opus", untouched: true, wantLevel: "info", wantArm: "finished",
			arrange: func(h *harness) {
				ws := h.DB.workspaces[testWorkspaceID]
				ws.Finished = true
				h.DB.workspaces[testWorkspaceID] = ws
			},
			got: func(e *zettelv1.SetWorkspaceModelError) bool { return e.GetFinished() != nil }},
		{name: "a session at its cold gate", model: "opus", wantLevel: "debug", wantArm: "cold_gate",
			arrange: func(h *harness) { h.Prompts.err = &workspaceapi.Refusal{Arm: "cold_gate", Reason: "cold"} },
			got:     func(e *zettelv1.SetWorkspaceModelError) bool { return e.GetColdGate() != nil }},
		{name: "a compaction that failed", model: "opus", wantLevel: "error", wantArm: "compaction_failed",
			arrange: func(h *harness) { h.Turns.closes = promptstate.CloseFailed },
			got:     func(e *zettelv1.SetWorkspaceModelError) bool { return e.GetCompactionFailed().GetHow() == "failed" }},
		{name: "a compaction the user interrupted", model: "opus", wantLevel: "error", wantArm: "compaction_failed",
			arrange: func(h *harness) { h.Turns.closes = promptstate.CloseKilled },
			got:     func(e *zettelv1.SetWorkspaceModelError) bool { return e.GetCompactionFailed().GetHow() == "killed" }},
		{name: "a vendor refusing the change", model: "opus", wantLevel: "error", wantArm: "vendor_refused",
			arrange: func(h *harness) {
				h.Verbs.setModelErr = &workspaceapi.ShimRefusal{Arm: workspaceapi.ArmShimVendorRefused, Detail: "no"}
			},
			got: func(e *zettelv1.SetWorkspaceModelError) bool { return e.GetVendorRefused().GetDetail() == "no" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h, log := setModelHarness(t)
			if tt.arrange != nil {
				tt.arrange(h)
			}

			// Act
			resp, err := setWorkspaceModel(h, tt.model)

			// Assert
			if err != nil || !tt.got(resp.Msg.GetError()) {
				t.Fatalf("SetWorkspaceModel = %v, %v; want the %s refusal", resp, err, tt.wantArm)
			}
			if tt.untouched && h.Prompts.submits != 0 {
				t.Fatalf("%d compactions were submitted, want none", h.Prompts.submits)
			}
			if tt.wantArm != "vendor_refused" && h.Verbs.setModel != "" {
				t.Fatalf("the model was set to %q, want it unchanged", h.Verbs.setModel)
			}
			query := dlog.RecordQuery{Level: tt.wantLevel, Operation: setModelOp}
			if tt.wantLevel != "error" {
				query.Message = "answered a typed refusal"
			}
			record, ok := dlog.FindRecord(log.Records(), query)
			if !ok || record.Context["model"] != tt.model || record.Context[dlog.KeyWorkspaceID] != string(testWorkspaceID) {
				t.Fatalf("records = %+v, want a %s record under %s naming the workspace and the model", log.Records(), tt.wantLevel, setModelOp)
			}
		})
	}
}

func TestSetWorkspaceModelFailsLoudly(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
	}{
		{name: "when it cannot await the compaction", arrange: func(h *harness) { h.Turns.err = errors.New("no live session") }},
		{name: "when it cannot read whether the compaction ended", arrange: func(h *harness) { h.DB.turnClosesErr = errors.New("disk gone") }},
		{name: "when it cannot await the workspace's adoption", arrange: func(h *harness) { h.Ownership.adoptErr = errors.New("disk gone") }},
		{name: "when the compaction names no turn", arrange: func(h *harness) { h.Prompts.outcome.Turn = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h, log := setModelHarness(t)
			tt.arrange(h)

			// Act
			_, err := setWorkspaceModel(h, "opus")

			// Assert
			if connectCode(t, err) != connect.CodeInternal || h.Verbs.setModel != "" {
				t.Fatalf("err = %v, set %q; want an internal error and the model unchanged", err, h.Verbs.setModel)
			}
			if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: setModelOp}); !ok {
				t.Fatalf("records = %+v, want the failure recorded", log.Records())
			}
		})
	}
}

// TestSetWorkspaceModelAnswersAHandoverUnderItsWait pins that a handover taking
// the workspace while its compaction runs is answered as its typed arm, never
// as a failed rpc: ten model changes failed at the 2026-12-25 handover.
func TestSetWorkspaceModelAnswersAHandoverUnderItsWait(t *testing.T) {
	// Arrange
	h, log := setModelHarness(t)
	h.Turns.err = workspaceapi.ErrTurnMovedAway

	// Act
	resp, err := setWorkspaceModel(h, "opus")

	// Assert
	if err != nil || resp.Msg.GetError().GetTransferringAway().GetAddress() == "" || h.Verbs.setModel != "" {
		t.Fatalf("SetWorkspaceModel = %v, %v, set %q; want transferring_away and the model unchanged", resp, err, h.Verbs.setModel)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: setModelOp, Message: "answered a typed refusal"}); !ok {
		t.Fatalf("records = %+v, want the refusal at INFO", log.Records())
	}
	if record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error"}); ok {
		t.Fatalf("recorded at ERROR: %+v", record)
	}
}

// TestARepeatedSetWorkspaceModelTakesUpTheCompactionAlreadySubmitted pins what
// makes the repeat after a handover safe: the key's earlier compaction is
// awaited, by its record when it ended before this daemon served the workspace.
func TestARepeatedSetWorkspaceModelTakesUpTheCompactionAlreadySubmitted(t *testing.T) {
	tests := []struct {
		name      string
		closes    map[ids.TurnID]promptstate.RecordedClose
		wantWaits int
		wantSet   string
	}{
		{name: "one still running is awaited", wantWaits: 1, wantSet: "sonnet"},
		{name: "one recorded as completed is not", closes: map[ids.TurnID]promptstate.RecordedClose{"t-first": {How: promptstate.CloseCompleted}}, wantSet: "sonnet"},
		{name: "one recorded as failed leaves the model", closes: map[ids.TurnID]promptstate.RecordedClose{"t-first": {How: promptstate.CloseFailed}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h, _ := setModelHarness(t)
			h.Prompts.err = &promptapi.DuplicateSubmission{Turn: "t-first"}
			h.DB.turnCloses = tt.closes

			// Act
			resp, err := setWorkspaceModel(h, "sonnet")

			// Assert
			if err != nil || (resp.Msg.GetSuccess() != nil) != (tt.wantSet != "") || h.Verbs.setModel != tt.wantSet {
				t.Fatalf("SetWorkspaceModel = %v, %v, set %q; want %q set", resp, err, h.Verbs.setModel, tt.wantSet)
			}
			if len(h.Turns.awaited) != tt.wantWaits || (tt.wantWaits > 0 && h.Turns.awaited[0] != "t-first") {
				t.Fatalf("awaited %v, want %d waits, on t-first", h.Turns.awaited, tt.wantWaits)
			}
		})
	}
}

func TestSetWorkspaceModelRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange
	h, _ := setModelHarness(t)
	missing := ref()
	missing.Id = "ws-missing"

	// Act
	resp, err := h.Client.SetWorkspaceModel(context.Background(), connect.NewRequest(&zettelv1.SetWorkspaceModelRequest{
		Workspace: missing, Requester: userRequester(), Model: &conversationv1.AgentModel{Name: "opus"}, IdempotencyKey: "key-1"}))

	// Assert
	if err != nil || resp.Msg.GetError().GetUnknownWorkspace() == nil || h.Prompts.submits != 0 {
		t.Fatalf("SetWorkspaceModel = %v, %v, submits %d; want unknown_workspace and no compaction", resp, err, h.Prompts.submits)
	}
}

func TestSetWorkspaceModelRejectsAMalformedRequest(t *testing.T) {
	tests := []struct {
		name string
		edit func(*zettelv1.SetWorkspaceModelRequest)
	}{
		{name: "no model", edit: func(r *zettelv1.SetWorkspaceModelRequest) { r.Model = nil }},
		{name: "a blank model name", edit: func(r *zettelv1.SetWorkspaceModelRequest) { r.Model = &conversationv1.AgentModel{} }},
		{name: "no requester", edit: func(r *zettelv1.SetWorkspaceModelRequest) { r.Requester = nil }},
		{name: "no idempotency key", edit: func(r *zettelv1.SetWorkspaceModelRequest) { r.IdempotencyKey = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h, _ := setModelHarness(t)
			req := &zettelv1.SetWorkspaceModelRequest{Workspace: ref(), Requester: userRequester(), Model: &conversationv1.AgentModel{Name: "opus"}, IdempotencyKey: "key-1"}
			tt.edit(req)

			// Act
			_, err := h.Client.SetWorkspaceModel(context.Background(), connect.NewRequest(req))

			// Assert
			if connectCode(t, err) != connect.CodeInvalidArgument || h.Prompts.submits != 0 {
				t.Fatalf("err = %v, submits %d; want invalid_argument and no compaction", err, h.Prompts.submits)
			}
		})
	}
}
