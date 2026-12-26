package server

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"

	"zettel/daemon/internal/sidebarapi"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// opRecencyReach is the operation ReportRecencyReach's records carry.
const opRecencyReach = "daemon.server.report_recency_reach"

// ReportRecencyReach installs Emacs's recency reach, which the roster draws
// as its open rows' gutters (endpoint_report_recency_reach.proto). The reach
// belongs to Emacs's WatchDaemon stream, so a report with none standing is
// refused, exactly as a focus report is (ReportEditorFocus).
//
// EVERY LIVE DAEMON HOLDS THE ONE REACH: each other one is told in this call,
// so the daemon that accepts next draws the gutters from its first page. A
// report another daemon sent on is told to nobody.
func (s *server) ReportRecencyReach(
	ctx context.Context,
	req *connect.Request[zettelv1.ReportRecencyReachRequest],
) (*connect.Response[zettelv1.ReportRecencyReachResponse], error) {
	reach, err := recencyReachOf(req.Msg.GetReaches())
	if err != nil {
		return nil, err
	}
	onward := req.Header().Get(ForwardedHeader) == ""
	if onward {
		// REPORTS ARE TOLD ONWARD IN THE ORDER THEY WERE TAKEN HERE.
		s.reachMu.Lock()
		defer s.reachMu.Unlock()
	}
	resp := &zettelv1.ReportRecencyReachResponse{}
	if err := s.deps.Sidebar.ReportRecencyReach(reach); err != nil {
		if !errors.Is(err, sidebarapi.ErrNoEmacsStream) {
			// The roster refuses a report for exactly one reason; any other is
			// a broken invariant, never an arm.
			panic("server: ReportRecencyReach: an unrecognized refusal: " + err.Error())
		}
		s.log.Info(opRecencyReach, "a recency reach arrived with no Emacs stream standing; it was refused", dlog.Context{
			"reaches": len(reach), "cause": err.Error(),
		})
		resp.Result = &zettelv1.ReportRecencyReachResponse_Error{Error: &zettelv1.ReportRecencyReachError{
			Cause: &zettelv1.ReportRecencyReachError_NoEmacsStream{
				NoEmacsStream: &zettelv1.ReportRecencyReachNoEmacsStream{},
			},
		}}
		return connect.NewResponse(resp), nil
	}
	s.log.Debug(opRecencyReach, "the roster took Emacs's recency reach", dlog.Context{"reaches": len(reach)})
	s.setReach(req.Msg.GetReaches())
	if onward {
		tellPeers(s, func(address string) struct{} { s.relayReach(ctx, address, req.Msg.GetReaches()); return struct{}{} })
	}
	resp.Result = &zettelv1.ReportRecencyReachResponse_Success{Success: &zettelv1.ReportRecencyReachSuccess{}}
	return connect.NewResponse(resp), nil
}

// setReach records REACHES as what the standing Emacs last reported, nil for
// an Emacs that has reported none.
func (s *server) setReach(reaches []*zettelv1.RecencyReach) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reaches = reaches
}

// restateReach tells the daemon at ADDRESS, which just stood the editor, the
// reach Emacs last reported here; one with none reported is told nothing.
func (s *server) restateReach(ctx context.Context, address string) {
	s.reachMu.Lock()
	defer s.reachMu.Unlock()
	s.mu.Lock()
	reaches := s.reaches
	s.mu.Unlock()
	if reaches == nil {
		return
	}
	s.relayReach(ctx, address, reaches)
}

// relayReach tells the daemon at ADDRESS that Emacs's reach is REACHES.
func (s *server) relayReach(caller context.Context, address string, reaches []*zettelv1.RecencyReach) {
	resp, told := tellPeer[zettelv1.ReportRecencyReachRequest, zettelv1.ReportRecencyReachResponse](
		caller, s, opRecencyReach, address, zettelv1connect.ZettelReportRecencyReachProcedure,
		&zettelv1.ReportRecencyReachRequest{Reaches: reaches}, dlog.Context{"reaches": len(reaches)})
	if told && resp.GetSuccess() == nil {
		s.peerLacksEditor(opRecencyReach, address)
	}
}

// recencyReachOf reads REACHES into the roster's gutters by workspace,
// refusing a malformed report as Connect InvalidArgument: a reach naming no
// workspace, one named twice, no direction, or zero presses.
func recencyReachOf(reaches []*zettelv1.RecencyReach) (sidebarapi.RecencyReach, error) {
	out := sidebarapi.RecencyReach{}
	for i, reach := range reaches {
		field := fmt.Sprintf("reaches[%d]", i)
		id := ids.WorkspaceID(reach.GetWorkspace().GetId())
		if id == "" {
			return nil, invalid(field+".workspace", "the reached workspace is required")
		}
		if _, seen := out[id]; seen {
			return nil, invalid(field+".workspace", fmt.Sprintf("workspace %s is reached twice", id))
		}
		gutter, err := recencyGutterOf(reach, field)
		if err != nil {
			return nil, err
		}
		out[id] = gutter
	}
	return out, nil
}

// recencyGutterOf answers REACH's direction as the open row's gutter.
func recencyGutterOf(reach *zettelv1.RecencyReach, field string) (*frontendv1.RosterOpenRowRecencyGutter, error) {
	switch d := reach.GetDirection().(type) {
	case *zettelv1.RecencyReach_Older:
		if d.Older.GetPresses() == 0 {
			return nil, invalid(field+".older.presses", "a reach is at least one press")
		}
		return &frontendv1.RosterOpenRowRecencyGutter{Reach: &frontendv1.RosterOpenRowRecencyGutter_Older{
			Older: &frontendv1.RosterOpenRowRecencyGutterOlder{Presses: d.Older.GetPresses()},
		}}, nil
	case *zettelv1.RecencyReach_Newer:
		if d.Newer.GetPresses() == 0 {
			return nil, invalid(field+".newer.presses", "a reach is at least one press")
		}
		return &frontendv1.RosterOpenRowRecencyGutter{Reach: &frontendv1.RosterOpenRowRecencyGutter_Newer{
			Newer: &frontendv1.RosterOpenRowRecencyGutterNewer{Presses: d.Newer.GetPresses()},
		}}, nil
	case nil:
		return nil, invalid(field+".direction", "which chord reaches the tab is required")
	default:
		panic(fmt.Sprintf("server: ReportRecencyReach: an unhandled direction arm %T", d))
	}
}
