package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"
)

func TestAnswerUnrefusedPrintsTheAnswerOrSaysTheCallFailed(t *testing.T) {
	on := connect.NewResponse(&zettelv1.GetTestGovernorResponse{Result: &zettelv1.GetTestGovernorResponse_Success{
		Success: &zettelv1.TestGovernorStanding{Standing: &zettelv1.TestGovernorStanding_On{On: &zettelv1.TestGovernorOn{}}}}})
	tests := []struct {
		name            string
		resp            *connect.Response[zettelv1.GetTestGovernorResponse]
		err             error
		code            int
		wantOut, wantEr string
	}{
		{name: "an answer", resp: on, code: exitSuccess, wantOut: `"on"`},
		{name: "a dry run sent nothing", err: errDryRun, code: exitSuccess},
		{name: "a failed call", err: errors.New("the daemon is gone"), code: exitFailure, wantEr: "the daemon failed the call: the daemon is gone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var out, errOut bytes.Buffer
			c := &cliCall{out: &out, errOut: &errOut}

			// Act
			code := answerUnrefused(c, tt.resp, tt.err)

			// Assert
			if code != tt.code || !strings.Contains(out.String(), tt.wantOut) || !strings.Contains(errOut.String(), tt.wantEr) {
				t.Fatalf("exit %d, out %q, stderr %q; want %d, %q, %q", code, out.String(), errOut.String(), tt.code, tt.wantOut, tt.wantEr)
			}
		})
	}
}
