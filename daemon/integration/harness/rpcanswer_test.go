package harness

import (
	"fmt"
	"testing"

	zettelv1 "zettel/proto/zettel/v1"

	"connectrpc.com/connect"
)

// recordingFataler records the failure RequireRPCSuccess reports instead of
// ending the test.
type recordingFataler struct{ failure string }

func (r *recordingFataler) Helper() {}

func (r *recordingFataler) Fatalf(format string, args ...any) {
	r.failure = fmt.Sprintf(format, args...)
}

func TestRequireRPCSuccess(t *testing.T) {
	tests := []struct {
		name        string
		resp        *connect.Response[zettelv1.UpdateMergeQueueResponse]
		err         error
		wantFailure string
		wantMsg     bool
	}{
		{
			name:        "a transport error with a nil response fails without reading it",
			resp:        nil,
			err:         fmt.Errorf("unavailable"),
			wantFailure: "pause = error unavailable, want an answer",
		},
		{
			name: "an error arm fails",
			resp: connect.NewResponse(&zettelv1.UpdateMergeQueueResponse{Result: &zettelv1.UpdateMergeQueueResponse_Error{
				Error: &zettelv1.UpdateMergeQueueError{}}}),
			wantFailure: "pause = ",
		},
		{
			name: "a success answers the message",
			resp: connect.NewResponse(&zettelv1.UpdateMergeQueueResponse{Result: &zettelv1.UpdateMergeQueueResponse_Success{
				Success: &zettelv1.UpdateMergeQueueSuccess{}}}),
			wantMsg: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			rec := &recordingFataler{}

			// Act.
			msg := RequireRPCSuccess(rec, "pause", tt.resp, tt.err)

			// Assert.
			if tt.wantFailure == "" && rec.failure != "" {
				t.Fatalf("failure = %q, want none", rec.failure)
			}
			if tt.wantFailure != "" && (len(rec.failure) < len(tt.wantFailure) || rec.failure[:len(tt.wantFailure)] != tt.wantFailure) {
				t.Fatalf("failure = %q, want it to start %q", rec.failure, tt.wantFailure)
			}
			if (msg != nil) != tt.wantMsg {
				t.Fatalf("msg = %v, want present=%v", msg, tt.wantMsg)
			}
		})
	}
}
