package server

import (
	"context"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// TestGovernor is the switch of the host's test CPU governor
// (testgovernor.Switch), which the governor of every test run reads for
// itself: the daemon only sets it and says how it stands.
type TestGovernor interface {
	Off() (bool, error)
	Set(off bool) error
}

const opTestGovernor = "daemon.server.test_governor"

// testGovernorStanding draws the switch.
func testGovernorStanding(off bool) *zettelv1.TestGovernorStanding {
	if off {
		return &zettelv1.TestGovernorStanding{Standing: &zettelv1.TestGovernorStanding_Off{Off: &zettelv1.TestGovernorOff{}}}
	}
	return &zettelv1.TestGovernorStanding{Standing: &zettelv1.TestGovernorStanding_On{On: &zettelv1.TestGovernorOn{}}}
}

// GetTestGovernor answers whether the host's test CPU governor is on.
func (s *server) GetTestGovernor(
	_ context.Context,
	_ *connect.Request[zettelv1.GetTestGovernorRequest],
) (*connect.Response[zettelv1.GetTestGovernorResponse], error) {
	off, err := s.deps.TestGovernor.Off()
	if err != nil {
		s.log.Error(opTestGovernor, "the test CPU governor's switch could not be read", dlog.Context{"cause": err.Error()})
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&zettelv1.GetTestGovernorResponse{Result: &zettelv1.GetTestGovernorResponse_Success{Success: testGovernorStanding(off)}}), nil
}

// UpdateTestGovernor turns the host's test CPU governor off or on. THE SWITCH
// IS THE USER'S ALONE (owner ruling, 2026-12-22): a workspace is refused.
func (s *server) UpdateTestGovernor(
	_ context.Context,
	req *connect.Request[zettelv1.UpdateTestGovernorRequest],
) (*connect.Response[zettelv1.UpdateTestGovernorResponse], error) {
	const rpc = "UpdateTestGovernor"
	if err := validateUpdateTestGovernorRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.UpdateTestGovernorResponse{}
	if asker := req.Msg.GetRequester().GetWorkspace(); asker != nil {
		return answer(resp, s.refuse(s.log, rpc, resp, s.fill(refusal{Arm: "user_only",
			Reason: "workspace " + asker.GetWorkspace().GetId() + " asked to switch the test CPU governor, which only the user may", Info: true})))
	}
	off := req.Msg.GetOff() != nil
	if err := s.deps.TestGovernor.Set(off); err != nil {
		s.log.Error(opTestGovernor, "the test CPU governor could not be switched", dlog.Context{"off": off, "cause": err.Error()})
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.log.Info(opTestGovernor, "the user switched the test CPU governor", dlog.Context{"off": off})
	resp.Result = &zettelv1.UpdateTestGovernorResponse_Success{Success: testGovernorStanding(off)}
	return connect.NewResponse(resp), nil
}
