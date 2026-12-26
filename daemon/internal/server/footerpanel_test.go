package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/displaystate"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// openPanels is every panel that can stand open.
var openPanels = []displaystate.FooterPanel{
	displaystate.FooterPanelTokens, displaystate.FooterPanelAgents, displaystate.FooterPanelTasks, displaystate.FooterPanelShells,
	displaystate.FooterPanelMonitors, displaystate.FooterPanelCrons, displaystate.FooterPanelChildren, displaystate.FooterPanelSubscriptions,
}

func openPanelRequest(panel *frontendv1.FooterPanel) *zettelv1.SetFooterPanelRequest {
	return &zettelv1.SetFooterPanelRequest{Workspace: ref(), Choice: &zettelv1.SetFooterPanelRequest_Open{Open: panel}}
}

func closedPanelRequest() *zettelv1.SetFooterPanelRequest {
	return &zettelv1.SetFooterPanelRequest{Workspace: ref(), Choice: &zettelv1.SetFooterPanelRequest_Closed{Closed: &zettelv1.SetFooterPanelClosed{}}}
}

func TestSetFooterPanelRecordsEachChoice(t *testing.T) {
	type choice struct {
		req  *zettelv1.SetFooterPanelRequest
		want displaystate.FooterPanel
	}
	choices := []choice{{req: closedPanelRequest(), want: displaystate.FooterPanelClosed}}
	for _, panel := range openPanels {
		choices = append(choices, choice{req: openPanelRequest(wireFooterPanel(panel)), want: panel})
	}
	for _, c := range choices {
		t.Run(string(c.want), func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			resp, err := h.Client.SetFooterPanel(context.Background(), connect.NewRequest(c.req))

			// Assert
			if err != nil || resp.Msg.GetSuccess() == nil {
				t.Fatalf("SetFooterPanel = (%v, %v), want a success", resp, err)
			}
			if got := h.DB.footerPanels[testWorkspaceID]; got != c.want {
				t.Fatalf("recorded %q, want %q", got, c.want)
			}
		})
	}
}

func TestSetFooterPanelErrors(t *testing.T) {
	unknown := closedPanelRequest()
	unknown.Workspace = &workspacev1.WorkspaceRef{Id: "ws-gone", Dir: "/tmp/ws-gone"}
	tests := []struct {
		name   string
		req    *zettelv1.SetFooterPanelRequest
		setErr error
		code   connect.Code
	}{
		{name: "no choice", req: &zettelv1.SetFooterPanelRequest{Workspace: ref()}, code: connect.CodeInvalidArgument},
		{name: "a panel with no arm", req: openPanelRequest(&frontendv1.FooterPanel{}), code: connect.CodeInvalidArgument},
		{name: "no workspace", req: &zettelv1.SetFooterPanelRequest{Choice: closedPanelRequest().Choice}, code: connect.CodeInvalidArgument},
		{name: "a failed record", req: closedPanelRequest(), setErr: errors.New("disk full"), code: connect.CodeInternal},
		{name: "a workspace the registry lacks", req: unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			h := newHarness(t, logsInto(log))
			h.DB.setFooterPanelErr = tt.setErr

			// Act
			resp, err := h.Client.SetFooterPanel(context.Background(), connect.NewRequest(tt.req))

			// Assert
			if len(h.DB.footerPanels) != 0 {
				t.Fatalf("recorded %v, want nothing", h.DB.footerPanels)
			}
			if tt.code == 0 {
				if err != nil || resp.Msg.GetError().GetUnknownWorkspace() == nil {
					t.Fatalf("= (%v, %v), want unknown_workspace", resp, err)
				}
				return
			}
			if connect.CodeOf(err) != tt.code {
				t.Fatalf("err = %v, want %v", err, tt.code)
			}
			if _, logged := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "SetFooterPanel"}); logged != (tt.setErr != nil) {
				t.Fatalf("logged at ERROR = %v, want %v; records %+v", logged, tt.setErr != nil, log.Records())
			}
		})
	}
}

func TestAnAdoptingPageIsToldItsFootersPanel(t *testing.T) {
	stored := append([]displaystate.FooterPanel{displaystate.FooterPanelNeverTold, displaystate.FooterPanelClosed}, openPanels...)
	for _, panel := range stored {
		t.Run("stored "+string(panel), func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if panel != displaystate.FooterPanelNeverTold {
				h.DB.footerPanels = map[ids.WorkspaceID]displaystate.FooterPanel{testWorkspaceID: panel}
			}
			h.Rollout.adoptWebErr = deployapi.ErrNoTransferAnnounced

			// Act
			resp, err := h.Client.AdoptWebWorkspace(context.Background(), connect.NewRequest(&zettelv1.AdoptWebWorkspaceRequest{Workspace: ref()}))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			told := resp.Msg.GetError().GetNoTransferAnnounced().GetPage().GetAgent().GetFooterPanel()
			got := displaystate.FooterPanelNeverTold
			switch {
			case told.GetClosed() != nil:
				got = displaystate.FooterPanelClosed
			case told.GetOpen() != nil:
				got = footerPanelNamed(told.GetOpen())
			case told.GetNeverTold() == nil:
				t.Fatalf("footer_panel = %v, want one of its arms set", told)
			}
			if got != panel {
				t.Fatalf("told %q, want %q", got, panel)
			}
		})
	}
}

func TestAPanelANewerBuildStoredIsToldAsOpenAndUnnamed(t *testing.T) {
	told := pageFooterPanel("a-later-panel")
	if told.GetOpen() == nil || told.GetOpen().GetPanel() != nil {
		t.Fatalf("told %v, want open with no arm set", told)
	}
}

func TestAnAdoptionIsRefusedBeforeTheRendezvousWhenTheFootersPanelCannotBeRead(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	h := newHarness(t, logsInto(log))
	h.DB.footerPanelErr = errors.New("disk gone")
	adopted := false
	h.Rollout.adopting = func() { adopted = true }

	// Act
	_, err := h.Client.AdoptWebWorkspace(context.Background(), connect.NewRequest(&zettelv1.AdoptWebWorkspaceRequest{Workspace: ref()}))

	// Assert
	if connect.CodeOf(err) != connect.CodeInternal || adopted {
		t.Fatalf("err = %v, adopted = %v; want Internal and nothing adopted", err, adopted)
	}
	if _, logged := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "AdoptWebWorkspace"}); !logged {
		t.Fatalf("records = %+v, want the failed read at ERROR", log.Records())
	}
}

func TestAWorkspaceMayTakeASparePageOnceItsFootersPanelIsTold(t *testing.T) {
	// Arrange
	h := newHarness(t)
	if view := composeHost(t, h); view.SparePageAllowed != nil {
		t.Fatal("a workspace whose choice was never told may take a spare page")
	}

	// Act
	if _, err := h.Client.SetFooterPanel(context.Background(), connect.NewRequest(closedPanelRequest())); err != nil {
		t.Fatal(err)
	}

	// Assert
	if view := composeHost(t, h); view.SparePageAllowed == nil {
		t.Fatal("spare_page_allowed is unset once the choice is told")
	}
}

func TestAFailedFooterPanelReadWithholdsTheHostView(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.DB.footerPanelErr = errors.New("disk gone")
	log := &recordingLogger{}

	// Act
	_, ok := h.Server.(*server).composeHostWorkspace(context.Background(), log, testWorkspaceID)

	// Assert
	if ok || len(log.at("ERROR")) != 1 {
		t.Fatalf("composed = %v, ERROR records = %v; want the view withheld and one record", ok, log.at("ERROR"))
	}
}
