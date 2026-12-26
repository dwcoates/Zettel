package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
)

// requeueRequest is the user's requeue of the harness workspace's merge at
// the back.
func requeueRequest() *zettelv1.RequeueMergeRequest {
	return &zettelv1.RequeueMergeRequest{Merge: &zettelv1.RequeueMergeRequest_Workspace{Workspace: ref()}, Requester: userRequester(),
		Placement: &zettelv1.MergeQueuePlacement{Place: &zettelv1.MergeQueuePlacement_Back{Back: &zettelv1.MergeQueuePlacementBack{}}}}
}

func TestRequeueMergeAnswersThePlaceInLine(t *testing.T) {
	cases := []struct {
		name     string
		requeued mergeapi.Requeued
		want     *uint32
	}{
		{name: "in line, its place is answered", requeued: mergeapi.Requeued{Position: 3, InLine: true}, want: ptr(uint32(3))},
		{name: "the daemon draining, no place is answered", requeued: mergeapi.Requeued{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.Merge.requeued = tc.requeued

			// Act.
			resp, err := h.Client.RequeueMerge(context.Background(), connect.NewRequest(requeueRequest()))

			// Assert.
			if err != nil || resp.Msg.GetSuccess() == nil {
				t.Fatalf("RequeueMerge = %v, %v; want success", resp, err)
			}
			got := resp.Msg.GetSuccess().Position
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("position = %v, want %v", got, tc.want)
			}
			if len(h.Merge.requeues) != 1 || h.Merge.requeues[0].By != mergeapi.RequestedByUser || h.Merge.requeues[0].Front {
				t.Fatalf("requeues = %+v, want the user's one requeue at the back", h.Merge.requeues)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestRequeueMergeChecksTheModelAgainstTheCatalogFirst(t *testing.T) {
	cases := []struct {
		name        string
		refused     bool
		wantRequeue bool
	}{
		{name: "a model in the catalog is requeued on", wantRequeue: true},
		{name: "a model out of it is refused and nothing requeued", refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			if tc.refused {
				h.Verbs.catalogErr = &workspaceapi.Refusal{Arm: workspaceapi.ArmNotInCatalog, Reason: "not offered"}
			}
			req := requeueRequest()
			req.Model = &conversationv1.AgentModel{Name: "claude-opus-5-5"}

			// Act.
			resp, err := h.Client.RequeueMerge(context.Background(), connect.NewRequest(req))

			// Assert.
			if err != nil {
				t.Fatalf("RequeueMerge: %v", err)
			}
			if len(h.Verbs.catalogChecked) != 1 || h.Verbs.catalogChecked[0] != "claude-opus-5-5" {
				t.Fatalf("catalog checks = %v, want the requeue's model", h.Verbs.catalogChecked)
			}
			if tc.refused != (resp.Msg.GetError().GetNotInCatalog() != nil) {
				t.Fatalf("result = %v, want refused %v", resp.Msg.GetResult(), tc.refused)
			}
			if (len(h.Merge.requeues) == 1) != tc.wantRequeue || (tc.wantRequeue && h.Merge.requeues[0].Model != "claude-opus-5-5") {
				t.Fatalf("requeues = %+v, want requeued %v on the model", h.Merge.requeues, tc.wantRequeue)
			}
		})
	}
}

func TestRequeueMergeAnswersEachRefusalAsItsArm(t *testing.T) {
	cases := []struct {
		arm  string
		want func(*zettelv1.RequeueMergeError) bool
	}{
		{arm: mergeapi.ArmUnknownMerge, want: func(e *zettelv1.RequeueMergeError) bool { return e.GetUnknownMerge() != nil }},
		{arm: mergeapi.ArmStillQueued, want: func(e *zettelv1.RequeueMergeError) bool { return e.GetStillQueued() != nil }},
		{arm: mergeapi.ArmBranchGone, want: func(e *zettelv1.RequeueMergeError) bool { return e.GetBranchGone().GetBranch() == "feature" }},
		{arm: mergeapi.ArmAlreadyLanded, want: func(e *zettelv1.RequeueMergeError) bool { return e.GetAlreadyLanded() != nil }},
		{arm: mergeapi.ArmWorkspaceClosed, want: func(e *zettelv1.RequeueMergeError) bool { return e.GetWorkspaceFinished() != nil }},
		{arm: mergeapi.ArmColdGated, want: func(e *zettelv1.RequeueMergeError) bool { return e.GetColdGated() != nil }},
		{arm: mergeapi.ArmPlacementBehindNotInLine, want: func(e *zettelv1.RequeueMergeError) bool { return e.GetPlacementBehindNotInLine() != nil }},
	}
	for _, tc := range cases {
		t.Run(tc.arm, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.Merge.requeueErr = &mergeapi.RefusalError{Arm: tc.arm, Workspace: testWorkspaceID, Reason: "refused", Fields: map[string]any{"branch": "feature"}}

			// Act.
			resp, err := h.Client.RequeueMerge(context.Background(), connect.NewRequest(requeueRequest()))

			// Assert.
			if err != nil || !tc.want(resp.Msg.GetError()) {
				t.Fatalf("RequeueMerge = %v, %v; want the %s arm", resp.Msg.GetResult(), err, tc.arm)
			}
		})
	}
}

func TestRequeueMergeRefusesAMissingPlacement(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	req := requeueRequest()
	req.Placement = nil

	// Act.
	_, err := h.Client.RequeueMerge(context.Background(), connect.NewRequest(req))

	// Assert.
	if got := connectCode(t, err); got != connect.CodeInvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", got)
	}
}

func TestDiscardMergeAnswersEachRefusalAsItsArm(t *testing.T) {
	cases := []struct {
		arm  string
		want func(*zettelv1.DiscardMergeError) bool
	}{
		{arm: mergeapi.ArmUnknownMerge, want: func(e *zettelv1.DiscardMergeError) bool { return e.GetUnknownMerge() != nil }},
		{arm: mergeapi.ArmStillQueued, want: func(e *zettelv1.DiscardMergeError) bool { return e.GetStillQueued() != nil }},
	}
	for _, tc := range cases {
		t.Run(tc.arm, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.Merge.discardErr = &mergeapi.RefusalError{Arm: tc.arm, Workspace: testWorkspaceID, Reason: "refused"}

			// Act.
			resp, err := h.Client.DiscardMerge(context.Background(), connect.NewRequest(&zettelv1.DiscardMergeRequest{Merge: &zettelv1.DiscardMergeRequest_Workspace{Workspace: ref()}, Requester: userRequester()}))

			// Assert.
			if err != nil || !tc.want(resp.Msg.GetError()) {
				t.Fatalf("DiscardMerge = %v, %v; want the %s arm", resp.Msg.GetResult(), err, tc.arm)
			}
		})
	}
}

// offQueueAnswer is what a requeue or a discard answered, in the terms the
// two share.
type offQueueAnswer struct {
	success            bool
	unknown, stillInIt bool
	shared             uint32
}

// offQueueRPCs are the two calls that act on a merge off its queue, asked by
// its NAME. acted answers the workspaces the orchestrator was asked to act on.
var offQueueRPCs = []struct {
	name  string
	call  func(h *harness, name string) (offQueueAnswer, error)
	acted func(h *harness) []ids.WorkspaceID
}{
	{name: "RequeueMerge", call: func(h *harness, name string) (offQueueAnswer, error) {
		req := requeueRequest()
		req.Merge = &zettelv1.RequeueMergeRequest_Name{Name: name}
		resp, err := h.Client.RequeueMerge(context.Background(), connect.NewRequest(req))
		if err != nil {
			return offQueueAnswer{}, err
		}
		e := resp.Msg.GetError()
		return offQueueAnswer{success: resp.Msg.GetSuccess() != nil, unknown: e.GetUnknownMerge() != nil, stillInIt: e.GetStillQueued() != nil, shared: e.GetAmbiguousName().GetMerges()}, nil
	}, acted: func(h *harness) []ids.WorkspaceID {
		var out []ids.WorkspaceID
		for _, requeue := range h.Merge.requeues {
			out = append(out, requeue.Workspace)
		}
		return out
	}},
	{name: "DiscardMerge", call: func(h *harness, name string) (offQueueAnswer, error) {
		resp, err := h.Client.DiscardMerge(context.Background(), connect.NewRequest(&zettelv1.DiscardMergeRequest{
			Merge: &zettelv1.DiscardMergeRequest_Name{Name: name}, Requester: userRequester()}))
		if err != nil {
			return offQueueAnswer{}, err
		}
		e := resp.Msg.GetError()
		return offQueueAnswer{success: resp.Msg.GetSuccess() != nil, unknown: e.GetUnknownMerge() != nil, stillInIt: e.GetStillQueued() != nil, shared: e.GetAmbiguousName().GetMerges()}, nil
	}, acted: func(h *harness) []ids.WorkspaceID { return h.Merge.discards }},
}

func TestAMergeOffItsQueueIsActedOnByItsName(t *testing.T) {
	for _, rpc := range offQueueRPCs {
		t.Run(rpc.name, func(t *testing.T) {
			// Arrange
			log := &recordingLogger{}
			h := newHarness(t, func(d *Deps) { d.Log = &fakeSurfaces{global: log} })
			h.Merge.named = map[string]ids.WorkspaceID{"fix": testWorkspaceID}

			// Act
			got, err := rpc.call(h, "fix")

			// Assert: acted on, and who asked recorded with the name.
			if err != nil || !got.success {
				t.Fatalf("%s = %+v, %v; want success", rpc.name, got, err)
			}
			if acted := rpc.acted(h); len(acted) != 1 || acted[0] != testWorkspaceID {
				t.Fatalf("acted on %v, want %s", acted, testWorkspaceID)
			}
			if asks := offQueueAsks(log, "asked to act on a merge off its queue"); len(asks) != 1 || asks[0].Context["name"] != "fix" ||
				asks[0].Context["target"] != string(testWorkspaceID) || asks[0].Context["requested_by"] != mergeapi.RequestedByUser.String() {
				t.Fatalf("asks recorded = %+v, want the user's one ask for fix", asks)
			}
		})
	}
}

// offQueueAsks answers LOG's INFO records of an ask to act on a merge off its
// queue that say MESSAGE.
func offQueueAsks(log *recordingLogger, message string) []logRecord {
	var out []logRecord
	for _, rec := range log.at("INFO") {
		if rec.Operation == "daemon.server.off_queue_merge" && rec.Message == message {
			out = append(out, rec)
		}
	}
	return out
}

func TestANameThatResolvesToNoMergeIsRefusedAndActsOnNone(t *testing.T) {
	refusals := []struct {
		err  *mergeapi.RefusalError
		want offQueueAnswer
	}{
		{err: &mergeapi.RefusalError{Arm: mergeapi.ArmUnknownMerge, Reason: "none"}, want: offQueueAnswer{unknown: true}},
		{err: &mergeapi.RefusalError{Arm: mergeapi.ArmStillQueued, Reason: "in line"}, want: offQueueAnswer{stillInIt: true}},
		{err: &mergeapi.RefusalError{Arm: mergeapi.ArmAmbiguousName, Reason: "two", Fields: map[string]any{"merges": uint32(2)}}, want: offQueueAnswer{shared: 2}},
	}
	for _, rpc := range offQueueRPCs {
		for _, tc := range refusals {
			t.Run(rpc.name+" "+tc.err.Arm, func(t *testing.T) {
				// Arrange
				log := &recordingLogger{}
				h := newHarness(t, func(d *Deps) { d.Log = &fakeSurfaces{global: log} })
				h.Merge.namedErr = tc.err

				// Act
				got, err := rpc.call(h, "fix")

				// Assert
				if err != nil || got != tc.want {
					t.Fatalf("%s = %+v, %v; want %+v", rpc.name, got, err, tc.want)
				}
				if acted := rpc.acted(h); len(acted) != 0 {
					t.Fatalf("a refused name acted on %v", acted)
				}
				if asks := offQueueAsks(log, "refused to act on a merge off its queue: its name resolves to none"); len(asks) != 1 ||
					asks[0].Context["name"] != "fix" || asks[0].Context["arm"] != tc.err.Arm || asks[0].Context["rpc"] != rpc.name {
					t.Fatalf("refusals recorded = %+v, want the one for fix", asks)
				}
			})
		}
	}
}

func TestANameThatCannotBeResolvedFailsTheCall(t *testing.T) {
	for _, rpc := range offQueueRPCs {
		t.Run(rpc.name, func(t *testing.T) {
			// Arrange
			log := &recordingLogger{}
			h := newHarness(t, func(d *Deps) { d.Log = &fakeSurfaces{global: log} })
			h.Merge.namedErr = errors.New("the store is gone")

			// Act
			_, err := rpc.call(h, "fix")

			// Assert: an internal failure, recorded, and nothing acted on.
			if got := connectCode(t, err); got != connect.CodeInternal {
				t.Fatalf("code = %v, want Internal", got)
			}
			if acted := rpc.acted(h); len(acted) != 0 {
				t.Fatalf("an unresolved name acted on %v", acted)
			}
			recorded := 0
			for _, rec := range log.at("ERROR") {
				if rec.Context["cause"] == "the store is gone" {
					recorded++
				}
			}
			if recorded != 1 {
				t.Fatalf("records = %v, want the failure once at ERROR", log.records())
			}
		})
	}
}

func TestABlankMergeNameIsRefusedAsMalformed(t *testing.T) {
	for _, rpc := range offQueueRPCs {
		t.Run(rpc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			_, err := rpc.call(h, " ")

			// Assert
			if got := connectCode(t, err); got != connect.CodeInvalidArgument {
				t.Fatalf("code = %v, want InvalidArgument", got)
			}
		})
	}
}

func TestAnActionThatNamesNoMergeIsRefusedAsMalformed(t *testing.T) {
	// Arrange
	requeue := requeueRequest()
	requeue.Merge = nil
	tests := []struct {
		name string
		err  *connect.Error
	}{
		{name: "requeue", err: validateRequeueMergeRequest(requeue)},
		{name: "discard", err: validateDiscardMergeRequest(&zettelv1.DiscardMergeRequest{Requester: userRequester()})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Assert
			if tt.err == nil || tt.err.Code() != connect.CodeInvalidArgument {
				t.Fatalf("validation = %v, want InvalidArgument", tt.err)
			}
		})
	}
}

func TestStatusListsTheMergesOffTheQueueUnderTheirCause(t *testing.T) {
	// Arrange.
	status := mergeapi.QueueStatus{OffQueue: []mergeapi.OffQueueMember{{Workspace: "ws-m", Name: "fix", Branch: "fix", Cause: string(mergeapi.CauseUserDrop)}}}

	// Act.
	got := mergeQueueStatusOf(status).GetOffQueue()

	// Assert.
	if len(got) != 1 || got[0].GetName() != "fix" || got[0].GetCause().GetEvicted() == nil {
		t.Fatalf("off queue = %v, want the evicted merge", got)
	}
}
