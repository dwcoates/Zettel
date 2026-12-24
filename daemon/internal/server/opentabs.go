package server

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/opentabs"
	"zettel/daemon/internal/workspace"
	"zettel/daemon/internal/wsm"
)

// Opens is what OpenTabs and ReportPageDrawn drive (internal/opentabs): the
// opens themselves, and the page facts an open waits on.
type Opens interface {
	// Run serves one open until every workspace is answered, or ctx ends,
	// or emit fails.
	Run(ctx context.Context, workspaces []opentabs.Workspace, emit opentabs.Emit)
	// PageAttached and PageDetached bracket one page stream's life.
	PageAttached(page string)
	PageDetached(page string)
	// PageServes records a page's accepted subscription naming a workspace.
	PageServes(page string, ws ids.WorkspaceID)
	// PageDrawn records a page of a workspace drawn, answering
	// opentabs.ErrUnknownPage for a page no stream holds.
	PageDrawn(page string, ws ids.WorkspaceID) error
}

// OpenTabs opens the workspaces the editor names (endpoint_open_tabs.proto).
//
// EVERY WORKSPACE IS RESOLVED BEFORE ANYTHING IS SENT OR STARTED: a malformed
// request is InvalidArgument and a registry that cannot be read ends the
// stream with its error, so an open never half-starts. A workspace this daemon
// will not open is answered `refused` with the same checks every
// per-workspace rpc takes (resolveRef); one that is not visible is
// answered `hidden` and nothing is started for it.
//
// A WORKSPACE AN OLDER DAEMON STILL SERVES IS OPENED THERE (carryOpen), as
// every other call about it is forwarded there. An open names many workspaces,
// so no routing rule can forward it whole: refused here instead, naming the
// one address every daemon is reached at, it was asked for again of this same
// daemon at once, over 100 times a second for as long as the older daemon kept
// the workspace (2026-12-23).
func (s *server) OpenTabs(
	ctx context.Context,
	req *connect.Request[zettelv1.OpenTabsRequest],
	out *connect.ServerStream[zettelv1.OpenTabsResponse],
) error {
	const rpc = "OpenTabs"
	if err := validateOpenTabsRequest(req.Msg); err != nil {
		return err
	}
	streamCtx, cancel := s.streamContext(ctx)
	defer cancel()

	workspaces, err := s.resolveOpens(streamCtx, rpc, req)
	if err != nil {
		return err
	}
	s.acceptStream(ctx, rpc)
	s.deps.Opens.Run(streamCtx, workspaces, func(frame *zettelv1.OpenTabsResponse) error {
		if err := out.Send(frame); err != nil {
			s.log.Debug(rpc, "the editor's open stream went away", dlog.Context{"cause": err.Error()})
			return err
		}
		return nil
	})
	return nil
}

// validateOpenTabsRequest is OpenTabsRequest's base function: at least one
// workspace, each named once, each with its ref and its page arm set.
func validateOpenTabsRequest(req *zettelv1.OpenTabsRequest) *connect.Error {
	if len(req.GetWorkspaces()) == 0 {
		return invalid("workspaces", "an open names at least one workspace")
	}
	seen := make(map[string]bool, len(req.GetWorkspaces()))
	for i, w := range req.GetWorkspaces() {
		field := fmt.Sprintf("workspaces[%d]", i)
		if err := validateWorkspaceRef(field+".workspace", w.GetWorkspace()); err != nil {
			return err
		}
		if w.GetPage() == nil {
			return invalid(field+".page", "the page arm says whether the editor loads a web page for it")
		}
		id := w.GetWorkspace().GetId()
		if seen[id] {
			return invalid(field+".workspace.id", fmt.Sprintf("workspace %q is named twice", id))
		}
		seen[id] = true
	}
	return nil
}

// carryOpen is REQ's open of the one workspace ASKED, carried to the daemon at
// TARGET, which serves it. Its frames go to the relay it is given.
func (s *server) carryOpen(rpc, target string, req *connect.Request[zettelv1.OpenTabsRequest], asked *zettelv1.OpenTabsWorkspace) func(context.Context, opentabs.Emit) error {
	return func(ctx context.Context, relay opentabs.Emit) error {
		one := forwardRequest(req)
		one.Msg = &zettelv1.OpenTabsRequest{Workspaces: []*zettelv1.OpenTabsWorkspace{asked}}
		return pipeStream[zettelv1.OpenTabsRequest, zettelv1.OpenTabsResponse](ctx, s, rpc, target, req.Spec().Procedure, one, openRelay(relay), func() {})
	}
}

// openRelay is a carried open's sink: each frame goes to the open it is part
// of.
type openRelay opentabs.Emit

func (r openRelay) Send(frame *zettelv1.OpenTabsResponse) error { return r(frame) }

// resolveOpens resolves every workspace of REQ's open: its refusal, or its
// visibility, name and page, and the older daemon that serves it, if one does.
func (s *server) resolveOpens(ctx context.Context, rpc string, req *connect.Request[zettelv1.OpenTabsRequest]) ([]opentabs.Workspace, error) {
	asked := req.Msg.GetWorkspaces()
	out := make([]opentabs.Workspace, len(asked))
	var records []wsm.Workspace
	at := map[ids.WorkspaceID]int{}
	for i, w := range asked {
		ref := w.GetWorkspace()
		out[i] = opentabs.Workspace{Ref: ref, Name: ref.GetId(), Page: w.GetLoading() != nil}
		subject, r, err := s.resolveRef(ctx, rpc, ref)
		if err != nil {
			return nil, failResolution(s.log, rpc, err)
		}
		if r != nil && r.Arm == workspace.ArmNotYetAdopted {
			// AN OPEN CARRIED HERE IS NEVER CARRIED ON, as no forwarded call is.
			target, elsewhere := "", false
			if req.Header().Get(ForwardedHeader) == "" {
				if target, elsewhere, err = s.servingTarget(ctx, rpc, ids.WorkspaceID(ref.GetId())); err != nil {
					return nil, failResolution(s.log, rpc, err)
				}
			}
			if elsewhere {
				out[i].Carry = s.carryOpen(rpc, target, req, w)
				if subject, r, err = s.resolveRegistered(ctx, rpc, ref); err != nil {
					return nil, failResolution(s.log, rpc, err)
				}
			} else {
				// NO OTHER DAEMON SERVES IT, so the refusal names none and
				// the editor waits for the adoption.
				delete(r.Fields, "address")
			}
		}
		if r != nil {
			refused := &zettelv1.OpenTabsOpenedRefused{}
			if !setArm(refused.ProtoReflect(), r.Arm, r.Fields) {
				s.log.Error(rpc, "a workspace was refused with an arm OpenTabs does not carry", dlog.Context{
					dlog.KeyWorkspaceID: ref.GetId(), "arm": r.Arm, "reason": r.Reason,
					"invariant_violation": "every refusal resolveRef answers is an OpenTabsOpenedRefused arm",
				})
				return nil, connect.NewError(connect.CodeInternal,
					fmt.Errorf("%s: workspace %q: refusal arm %q has no OpenTabs arm", rpc, ref.GetId(), r.Arm))
			}
			out[i].Refused = refused
			continue
		}
		// THE VISIBILITY FILTER READS THE WHOLE ROW, which the resolution's
		// head does not carry.
		record, err := s.wholeRow(ctx, subject)
		if err != nil {
			return nil, failResolution(subject.Log, rpc, err)
		}
		out[i].Name = subject.Record.Name
		at[subject.Record.ID] = i
		records = append(records, record)
	}
	// ONE READ OF THE FOLDS, through the one filter every bring-up shares, by
	// the roster's live visibility: the editor opens a workspace the moment a
	// push shows it, before the store's copy is written.
	_, withheld, err := bringup.OnlyVisible(ctx, s.deps.DB, s.log, bringup.WithLiveVisibility(records, s.deps.Sidebar.Visibility))
	if err != nil {
		return nil, fail(s.log, rpc, err)
	}
	for _, ws := range withheld {
		out[at[ws.ID]].Hidden = true
	}
	return out, nil
}

// ReportPageDrawn records that a workspace's page drew its conversation
// (endpoint_report_page_drawn.proto). The fact lives with the page's stream.
func (s *server) ReportPageDrawn(
	ctx context.Context,
	req *connect.Request[zettelv1.ReportPageDrawnRequest],
) (*connect.Response[zettelv1.ReportPageDrawnResponse], error) {
	const rpc = "ReportPageDrawn"
	if err := validateWorkspaceRef("workspace", req.Msg.GetWorkspace()); err != nil {
		return nil, err
	}
	if req.Msg.GetPage() == "" {
		return nil, invalid("page", "the page's connection id is required")
	}
	resp := &zettelv1.ReportPageDrawnResponse{}
	subject, r, err := s.resolveRegistered(ctx, rpc, req.Msg.GetWorkspace())
	if err != nil {
		return nil, failResolution(s.log, rpc, err)
	}
	if r != nil {
		if cerr := s.refuse(s.log, rpc, resp, *r); cerr != nil {
			return nil, cerr
		}
		return connect.NewResponse(resp), nil
	}
	if err := s.deps.Opens.PageDrawn(req.Msg.GetPage(), subject.Record.ID); err != nil {
		if !errors.Is(err, opentabs.ErrUnknownPage) {
			return nil, fail(s.log, rpc, err)
		}
		if cerr := s.refuse(s.log, rpc, resp, refusal{
			Arm: "unknown_page", Reason: err.Error(), Info: true,
		}); cerr != nil {
			return nil, cerr
		}
		return connect.NewResponse(resp), nil
	}
	s.log.Debug(rpc, "a page reported its workspace drawn", dlog.Context{
		"page": req.Msg.GetPage(), dlog.KeyWorkspaceID: string(subject.Record.ID),
	})
	resp.Result = &zettelv1.ReportPageDrawnResponse_Success{Success: &zettelv1.ReportPageDrawnSuccess{}}
	return connect.NewResponse(resp), nil
}

// pageSubscriptionWorkspace names the workspace a page subscription serves:
// the arms that watch one workspace's conversation surfaces. A feed's token
// is opaque here and the roster, daemon and login watches name no
// conversation, so they serve none.
func pageSubscriptionWorkspace(req *zettelv1.SubscribePageRequest) (ids.WorkspaceID, bool) {
	var id string
	switch watch := req.GetRequest().(type) {
	case *zettelv1.SubscribePageRequest_WebWorkspace:
		id = watch.WebWorkspace.GetWorkspace().GetId()
	case *zettelv1.SubscribePageRequest_Topbar:
		id = watch.Topbar.GetWorkspace().GetId()
	case *zettelv1.SubscribePageRequest_Footer:
		id = watch.Footer.GetWorkspace().GetId()
	}
	return ids.WorkspaceID(id), id != ""
}
