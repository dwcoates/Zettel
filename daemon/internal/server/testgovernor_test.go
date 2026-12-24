package server

import (
	"context"
	"errors"
	"slices"
	"testing"

	"connectrpc.com/connect"

	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// fakeTestGovernor is a scripted switch, recording what it was set to.
type fakeTestGovernor struct {
	off  bool
	err  error
	sets []bool
}

func (f *fakeTestGovernor) Off() (bool, error) { return f.off, f.err }

func (f *fakeTestGovernor) Set(off bool) error {
	f.sets = append(f.sets, off)
	return f.err
}

func TestGetTestGovernorSaysHowTheSwitchStands(t *testing.T) {
	tests := []struct {
		name     string
		off      bool
		err      error
		wantCode connect.Code
	}{
		{name: "on"},
		{name: "off", off: true},
		{name: "a switch that cannot be read", err: errors.New("EIO"), wantCode: connect.CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()
			h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log, workspace: log} })
			h.TestGovernor.off, h.TestGovernor.err = tt.off, tt.err

			// Act.
			resp, err := h.Client.GetTestGovernor(context.Background(), connect.NewRequest(&zettelv1.GetTestGovernorRequest{}))

			// Assert.
			if tt.wantCode != 0 {
				if connect.CodeOf(err) != tt.wantCode {
					t.Fatalf("err = %v, want %v", err, tt.wantCode)
				}
				if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opTestGovernor, Message: "the test CPU governor's switch could not be read"}); !ok {
					t.Fatalf("records = %+v, want the failed read recorded", log.Records())
				}
				return
			}
			if s := resp.Msg.GetSuccess(); err != nil || (s.GetOff() != nil) != tt.off || (s.GetOn() != nil) == tt.off {
				t.Fatalf("GetTestGovernor = %v, %v; want off %v", resp, err, tt.off)
			}
		})
	}
}

func TestUpdateTestGovernorSwitchesOnlyForTheUser(t *testing.T) {
	user, workspace := userRequester(), workspaceRequester(&workspacev1.WorkspaceRef{Id: "ws-1", Dir: "/w"})
	off := &zettelv1.UpdateTestGovernorRequest_Off{Off: &zettelv1.TestGovernorOff{}}
	on := &zettelv1.UpdateTestGovernorRequest_On{On: &zettelv1.TestGovernorOn{}}
	tests := []struct {
		name     string
		req      *zettelv1.UpdateTestGovernorRequest
		err      error
		wantSets []bool
		wantCode connect.Code
		refused  bool
	}{
		{name: "the user turns it off", req: &zettelv1.UpdateTestGovernorRequest{Requester: user, Action: off}, wantSets: []bool{true}},
		{name: "the user turns it on", req: &zettelv1.UpdateTestGovernorRequest{Requester: user, Action: on}, wantSets: []bool{false}},
		{name: "a workspace is refused", req: &zettelv1.UpdateTestGovernorRequest{Requester: workspace, Action: on}, refused: true},
		{name: "a switch that cannot be written", req: &zettelv1.UpdateTestGovernorRequest{Requester: user, Action: off}, err: errors.New("ENOSPC"), wantSets: []bool{true}, wantCode: connect.CodeInternal},
		{name: "no requester", req: &zettelv1.UpdateTestGovernorRequest{Action: off}, wantCode: connect.CodeInvalidArgument},
		{name: "no action", req: &zettelv1.UpdateTestGovernorRequest{Requester: user}, wantCode: connect.CodeInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()
			h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log, workspace: log} })
			h.TestGovernor.err = tt.err

			// Act.
			resp, err := h.Client.UpdateTestGovernor(context.Background(), connect.NewRequest(tt.req))

			// Assert.
			if !slices.Equal(h.TestGovernor.sets, tt.wantSets) {
				t.Fatalf("switched %v, want %v", h.TestGovernor.sets, tt.wantSets)
			}
			if tt.wantCode != 0 {
				if connect.CodeOf(err) != tt.wantCode {
					t.Fatalf("err = %v, want %v", err, tt.wantCode)
				}
				if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opTestGovernor, Message: "the test CPU governor could not be switched"}); ok != (tt.err != nil) {
					t.Fatalf("records = %+v, want a failed switch recorded", log.Records())
				}
				return
			}
			if err != nil || (resp.Msg.GetError().GetUserOnly() != nil) != tt.refused {
				t.Fatalf("UpdateTestGovernor = %v, %v; want refused %v", resp, err, tt.refused)
			}
			if s := resp.Msg.GetSuccess(); !tt.refused && (s.GetOff() != nil) != tt.wantSets[0] {
				t.Fatalf("standing = %v, want off %v", s, tt.wantSets[0])
			}
		})
	}
}
