package server

import (
	"context"

	"connectrpc.com/connect"

	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// opFooterPanel is the operation the footer panel's records are written under.
const opFooterPanel = "daemon.server.footer_panel"

// SetFooterPanel records which panel of the footer a workspace's reader has
// open, for its page's next load, and republishes the host view: the first
// choice told is what lets Emacs tie a spare page to the workspace.
func (s *server) SetFooterPanel(
	ctx context.Context,
	req *connect.Request[zettelv1.SetFooterPanelRequest],
) (*connect.Response[zettelv1.SetFooterPanelResponse], error) {
	const rpc = "SetFooterPanel"
	if err := validateSetFooterPanelRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.SetFooterPanelResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	panel := viewstate.FooterPanelClosed
	if open := req.Msg.GetOpen(); open != nil {
		panel = footerPanelNamed(open)
	}
	if err := s.deps.DB.SetFooterPanel(ctx, subject.Record.ID, panel); err != nil {
		return nil, fail(subject.Log, rpc, err)
	}
	subject.Log.Debug(opFooterPanel, "recorded what the reader has open in the footer", dlog.Context{"panel": string(panel)})
	s.PublishHostWorkspace(ctx, subject.Record.ID)
	resp.Result = &zettelv1.SetFooterPanelResponse_Success{Success: &zettelv1.SetFooterPanelSuccess{}}
	return connect.NewResponse(resp), nil
}

// footerPanelNamed is the stored name of a panel the wire names, and
// FooterPanelNeverTold for one with no arm set or an arm this build does not
// know, which validation refuses.
func footerPanelNamed(panel *frontendv1.FooterPanel) viewstate.FooterPanel {
	switch panel.GetPanel().(type) {
	case *frontendv1.FooterPanel_Tokens:
		return viewstate.FooterPanelTokens
	case *frontendv1.FooterPanel_Agents:
		return viewstate.FooterPanelAgents
	case *frontendv1.FooterPanel_Tasks:
		return viewstate.FooterPanelTasks
	case *frontendv1.FooterPanel_Shells:
		return viewstate.FooterPanelShells
	case *frontendv1.FooterPanel_Monitors:
		return viewstate.FooterPanelMonitors
	case *frontendv1.FooterPanel_Crons:
		return viewstate.FooterPanelCrons
	case *frontendv1.FooterPanel_Children:
		return viewstate.FooterPanelChildren
	case *frontendv1.FooterPanel_Subscriptions:
		return viewstate.FooterPanelSubscriptions
	default:
		return viewstate.FooterPanelNeverTold
	}
}

// wireFooterPanel names an open PANEL on the wire. A name this build does not
// know was stored by a newer one, and is sent with no arm set, as the contract
// says.
func wireFooterPanel(panel viewstate.FooterPanel) *frontendv1.FooterPanel {
	switch panel {
	case viewstate.FooterPanelTokens:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Tokens{Tokens: &frontendv1.FooterPanelTokens{}}}
	case viewstate.FooterPanelAgents:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Agents{Agents: &frontendv1.FooterPanelAgents{}}}
	case viewstate.FooterPanelTasks:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Tasks{Tasks: &frontendv1.FooterPanelTasks{}}}
	case viewstate.FooterPanelShells:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Shells{Shells: &frontendv1.FooterPanelShells{}}}
	case viewstate.FooterPanelMonitors:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Monitors{Monitors: &frontendv1.FooterPanelMonitors{}}}
	case viewstate.FooterPanelCrons:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Crons{Crons: &frontendv1.FooterPanelCrons{}}}
	case viewstate.FooterPanelChildren:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Children{Children: &frontendv1.FooterPanelChildren{}}}
	case viewstate.FooterPanelSubscriptions:
		return &frontendv1.FooterPanel{Panel: &frontendv1.FooterPanel_Subscriptions{Subscriptions: &frontendv1.FooterPanelSubscriptions{}}}
	default:
		return &frontendv1.FooterPanel{}
	}
}

// pageFooterPanel is what an adopting page is told of its workspace's footer.
func pageFooterPanel(panel viewstate.FooterPanel) *zettelv1.WebWorkspacePageFooterPanel {
	switch panel {
	case viewstate.FooterPanelNeverTold:
		return &zettelv1.WebWorkspacePageFooterPanel{Standing: &zettelv1.WebWorkspacePageFooterPanel_NeverTold{
			NeverTold: &zettelv1.WebWorkspacePageFooterPanelNeverTold{},
		}}
	case viewstate.FooterPanelClosed:
		return &zettelv1.WebWorkspacePageFooterPanel{Standing: &zettelv1.WebWorkspacePageFooterPanel_Closed{
			Closed: &zettelv1.WebWorkspacePageFooterPanelClosed{},
		}}
	default:
		return &zettelv1.WebWorkspacePageFooterPanel{Standing: &zettelv1.WebWorkspacePageFooterPanel_Open{Open: wireFooterPanel(panel)}}
	}
}

// webPageFor reads what the page a webview mounts for RECORD needs: which body
// it is and, for an agent workspace, the footer's panel.
func (s *server) webPageFor(ctx context.Context, record workspacestate.WorkspaceHead) (*zettelv1.WebWorkspacePage, error) {
	if record.IsThread() {
		return &zettelv1.WebWorkspacePage{Kind: &zettelv1.WebWorkspacePage_Thread{Thread: &zettelv1.WebWorkspacePageThread{}}}, nil
	}
	panel, err := s.deps.DB.FooterPanel(ctx, record.ID)
	if err != nil {
		return nil, err
	}
	return &zettelv1.WebWorkspacePage{Kind: &zettelv1.WebWorkspacePage_Agent{
		Agent: &zettelv1.WebWorkspacePageAgent{FooterPanel: pageFooterPanel(panel)},
	}}, nil
}
