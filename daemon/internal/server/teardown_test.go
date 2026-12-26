package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/workspaceapi"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// ---- a kill acknowledges at once when the request carries an op_id ----

// receiveProgress reads the next mutation-progress push off STREAM.
func receiveProgress(t *testing.T, stream *connect.ServerStreamForClient[zettelv1.WatchDaemonResponse]) *zettelv1.WorkspaceMutationProgress {
	t.Helper()
	return receivePush(t, stream, "mutation progress", (*zettelv1.WatchDaemonResponse).GetMutationProgress)
}

// hasRecordAt reports whether LOG holds a record at LEVEL for OPERATION.
func hasRecordAt(log *dlog.TestLogger, level, operation string) bool {
	_, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: level, Operation: operation})
	return ok
}

func TestAKillWithAnOpIDIsAcceptedAndItsEndPushed(t *testing.T) {
	tests := []struct {
		name        string
		teardownErr error
		wantFailed  bool
	}{
		{name: "the session died", teardownErr: nil, wantFailed: false},
		{name: "the teardown failed", teardownErr: errors.New("could not stop the shim"), wantFailed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			log := dlog.NewTestLogger()
			h.Surfaces.workspace = log
			h.Verbs.teardownErr = tt.teardownErr
			stream := proveDaemonSubscription(t, h)

			// Act.
			resp, err := h.Client.KillWorkspace(context.Background(),
				connect.NewRequest(&zettelv1.KillWorkspaceRequest{Workspace: ref(), OpId: proto.String("op-kill")}))

			// Assert.
			if err != nil {
				t.Fatalf("KillWorkspace: %v", err)
			}
			if got := resp.Msg.GetAccepted().GetOpId(); got != "op-kill" {
				t.Fatalf("result = %v, want accepted echoing op-kill", resp.Msg.GetResult())
			}
			prog := receiveProgress(t, stream)
			if prog.GetOpId() != "op-kill" {
				t.Fatalf("op_id = %q, want op-kill", prog.GetOpId())
			}
			if got := prog.GetKill().GetFailed() != nil; got != tt.wantFailed {
				t.Fatalf("kill step = %v, want failed=%v", prog.GetKill().GetStep(), tt.wantFailed)
			}
			if tt.wantFailed {
				if prog.GetKill().GetFailed().GetInternal() != tt.teardownErr.Error() {
					t.Fatalf("failed = %v, want the teardown's own sentence", prog.GetKill().GetFailed())
				}
				if !hasRecordAt(log, dlog.LevelError, opServerTeardown) {
					t.Fatalf("records = %+v, want the failed teardown at ERROR", log.Records())
				}
			}
		})
	}
}

func TestAnAcceptedTeardownOutlivesTheRequestThatAcceptedIt(t *testing.T) {
	// Arrange: the teardown waits until the request's context is cancelled.
	h := newHarness(t)
	h.Verbs.teardownRan = make(chan error, 1)
	h.Verbs.teardownRelease = make(chan struct{})
	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act.
	resp, err := h.Client.KillWorkspace(reqCtx,
		connect.NewRequest(&zettelv1.KillWorkspaceRequest{Workspace: ref(), OpId: proto.String("op-kill")}))
	if err != nil || resp.Msg.GetAccepted() == nil {
		t.Fatalf("KillWorkspace = (%v, %v), want accepted", resp, err)
	}
	cancel()
	close(h.Verbs.teardownRelease)

	// Assert.
	if err := <-h.Verbs.teardownRan; err != nil {
		t.Fatalf("teardown context = %v, want it alive after the request was cancelled", err)
	}
}

func TestARefusedFastHalfIsAnsweredOnTheRPC(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.Verbs.beginErr = &workspaceapi.Refusal{Rpc: "KillWorkspace", Arm: "unknown_workspace", Reason: "no such workspace", NotFound: true}
	h.Verbs.teardownRan = make(chan error, 1)

	// Act.
	resp, err := h.Client.KillWorkspace(context.Background(),
		connect.NewRequest(&zettelv1.KillWorkspaceRequest{Workspace: ref(), OpId: proto.String("op-kill")}))

	// Assert.
	if err != nil {
		t.Fatalf("KillWorkspace: %v", err)
	}
	if resp.Msg.GetError().GetUnknownWorkspace() == nil {
		t.Fatalf("result = %v, want unknown_workspace", resp.Msg.GetResult())
	}
	select {
	case <-h.Verbs.teardownRan:
		t.Fatal("a refused kill ran its teardown")
	default:
	}
}

// TestAKillsTerminalReachesTheHostStreamsAlreadyOpen: the session's death is
// written by the teardown, so the host view the fast half published shows the
// session still up, and only the one after the teardown tells Emacs it ended.
func TestAKillsTerminalReachesTheHostStreamsAlreadyOpen(t *testing.T) {
	tests := []struct {
		name string
		opID *string
	}{
		{name: "the kill answers once it is done"},
		{name: "the kill is accepted and its teardown detached", opID: proto.String("op-kill")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.DB.sessions = map[ids.WorkspaceID]sessionstate.Session{testWorkspaceID: {Workspace: testWorkspaceID, VendorSessionID: "vendor-1"}}
			h.Facts.facts[testWorkspaceID] = liveFacts()
			h.Verbs.teardownWork = func() {
				h.DB.sessions[testWorkspaceID] = sessionstate.Session{
					Workspace: testWorkspaceID, VendorSessionID: "vendor-1", Terminal: &sessionstate.SessionTerminal{Kind: "killed"},
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), openBound)
			defer cancel()
			stream := openHostStream(t, h, ctx)

			// Act.
			if _, err := h.Client.KillWorkspace(ctx, connect.NewRequest(&zettelv1.KillWorkspaceRequest{Workspace: ref(), OpId: tt.opID})); err != nil {
				t.Fatalf("KillWorkspace: %v", err)
			}

			// Assert.
			terminal := receivePush(t, stream, "the terminal host view", func(r *zettelv1.WatchHostWorkspaceResponse) *zettelv1.HostSessionTerminal {
				return r.GetHost().GetExisting().GetTerminal()
			})
			if !terminal.GetRehydratable() {
				t.Fatalf("terminal = %v, want a killed session rehydratable", terminal)
			}
		})
	}
}

func TestAKillWithoutAnOpIDAnswersOnceTheTeardownIsDone(t *testing.T) {
	tests := []struct {
		name        string
		teardownErr error
		wantSuccess bool
	}{
		{name: "the teardown finished", wantSuccess: true},
		{name: "the teardown failed", teardownErr: errors.New("could not stop the shim"), wantSuccess: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.Verbs.teardownErr = tt.teardownErr

			// Act.
			resp, err := h.Client.KillWorkspace(context.Background(),
				connect.NewRequest(&zettelv1.KillWorkspaceRequest{Workspace: ref()}))

			// Assert.
			if tt.wantSuccess {
				if err != nil || resp.Msg.GetSuccess() == nil {
					t.Fatalf("KillWorkspace = (%v, %v), want success", resp, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("KillWorkspace = %v, want the teardown's failure", resp.Msg.GetResult())
			}
		})
	}
}
