package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/workspaceapi"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// readRunOutput asks for the output of the run at ROW of the harness
// workspace.
func readRunOutput(h *harness, row string) (*connect.Response[zettelv1.ReadMergeTestsRunOutputResponse], error) {
	return h.Client.ReadMergeTestsRunOutput(context.Background(), connect.NewRequest(
		&zettelv1.ReadMergeTestsRunOutputRequest{Workspace: ref(), Row: &frontendv1.FeedId{Value: row}}))
}

func TestReadMergeTestsRunOutputAnswersTheStoredOutput(t *testing.T) {
	// Arrange
	h := newHarness(t)
	want := &frontendv1.FeedMergeTestsRunPaintedOutput{Suites: []*frontendv1.FeedMergeTestSuitePaintedOutput{
		{SuiteName: "daemon", Spans: []*frontendv1.FeedMergeTestSpan{{Text: "FAIL a", PaintClass: "ansi-fg-red"}}},
	}}
	h.DB.runOutputs = map[ids.WorkspaceID]map[string]*frontendv1.FeedMergeTestsRunPaintedOutput{
		ids.WorkspaceID(ref().GetId()): {"run-1": want},
	}

	// Act
	resp, err := readRunOutput(h, "run-1")

	// Assert
	if err != nil {
		t.Fatalf("ReadMergeTestsRunOutput: %v", err)
	}
	if got := resp.Msg.GetSuccess().GetOutput(); !proto.Equal(got, want) {
		t.Fatalf("output = %v, want %v", got, want)
	}
}

func TestReadMergeTestsRunOutputRefusesARunWithNoneStored(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := readRunOutput(h, "run-1")

	// Assert
	if err != nil || resp.Msg.GetError().GetNoStoredOutput().GetRow().GetValue() != "run-1" {
		t.Fatalf("ReadMergeTestsRunOutput = (%v, %v), want no_stored_output echoing run-1", resp, err)
	}
}

func TestReadMergeTestsRunOutputSurfacesAStoreFailure(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	h := newHarness(t)
	h.Surfaces.workspace = log
	h.DB.runOutputErr = errors.New("database is locked")

	// Act
	_, err := readRunOutput(h, "run-1")

	// Assert
	if code := connectCode(t, err); code != connect.CodeInternal {
		t.Fatalf("code = %v, want Internal", code)
	}
	for _, record := range log.Records() {
		if record.Level == "error" && record.Operation == "ReadMergeTestsRunOutput" && record.Context["cause"] == "database is locked" {
			return
		}
	}
	t.Fatalf("no error record named the failure: %+v", log.Records())
}

func TestReadMergeTestsRunOutputRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := h.Client.ReadMergeTestsRunOutput(context.Background(), connect.NewRequest(&zettelv1.ReadMergeTestsRunOutputRequest{
		Workspace: &workspacev1.WorkspaceRef{Id: "ws-nope"}, Row: &frontendv1.FeedId{Value: "run-1"}}))

	// Assert
	if err != nil || resp.Msg.GetError().GetUnknownWorkspace() == nil {
		t.Fatalf("ReadMergeTestsRunOutput = (%v, %v), want unknown_workspace", resp, err)
	}
}

func TestReadMergeTestsRunOutputOfAWorkspaceNotAdoptedYetSaysSo(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Ownership.standing = workspaceapi.StandingNotYetAdopted

	// Act
	resp, err := readRunOutput(h, "run-1")

	// Assert
	if err != nil || resp.Msg.GetError().GetNotYetAdopted() == nil {
		t.Fatalf("ReadMergeTestsRunOutput = (%v, %v), want not_yet_adopted", resp, err)
	}
}

func TestReadMergeTestsRunOutputRefusesARequestWithNoRow(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.Client.ReadMergeTestsRunOutput(context.Background(), connect.NewRequest(&zettelv1.ReadMergeTestsRunOutputRequest{Workspace: ref()}))

	// Assert
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("ReadMergeTestsRunOutput with no row = %v, want InvalidArgument", err)
	}
}
