package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergeapi"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// readRunTests asks for the tests of the run TOKEN names in the harness
// workspace.
func readRunTests(h *harness, token string) (*connect.Response[zettelv1.ReadMergeTestsRunTestsResponse], error) {
	return h.Client.ReadMergeTestsRunTests(context.Background(), connect.NewRequest(
		&zettelv1.ReadMergeTestsRunTestsRequest{Workspace: ref(), Log: &frontendv1.FeedMergeTestLogToken{Value: token}}))
}

func TestReadMergeTestsRunTestsAnswersTheRunsTests(t *testing.T) {
	// Arrange
	h := newHarness(t)
	want := &zettelv1.ReadMergeTestsRunTestsSuccess{Revision: 3, Suites: []*zettelv1.MergeRunSuiteTests{{Name: "daemon"}}}
	h.Merge.runTests = map[string]*zettelv1.ReadMergeTestsRunTestsSuccess{"lease-1/1": want}

	// Act
	resp, err := readRunTests(h, "lease-1/1")

	// Assert
	if err != nil || !proto.Equal(resp.Msg.GetSuccess(), want) {
		t.Fatalf("ReadMergeTestsRunTests = (%v, %v), want %v", resp, err, want)
	}
}

func TestReadMergeTestsRunTestsRefusesARunThatWroteNoResults(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Merge.logErr = &mergeapi.RefusalError{Arm: mergeapi.ArmNoRunResults, Reason: "no results"}

	// Act
	resp, err := readRunTests(h, "lease-1/1")

	// Assert
	if err != nil || resp.Msg.GetError().GetNoResults() == nil {
		t.Fatalf("ReadMergeTestsRunTests = (%v, %v), want no_results", resp, err)
	}
}

func TestReadMergeTestsRunTestsRefusesARequestWithNoLog(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.Client.ReadMergeTestsRunTests(context.Background(), connect.NewRequest(&zettelv1.ReadMergeTestsRunTestsRequest{Workspace: ref()}))

	// Assert
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("ReadMergeTestsRunTests with no log = %v, want InvalidArgument", err)
	}
}
