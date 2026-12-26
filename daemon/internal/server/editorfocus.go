package server

import (
	"context"
	"errors"

	"connectrpc.com/connect"

	"zettel/daemon/internal/hostapi"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/desktopnotify"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// opEditorFocus is the operation ReportEditorFocus's records carry.
const opEditorFocus = "daemon.server.report_editor_focus"

// Banners is the daemon's desktop banners (desktopnotify.Notifier): the
// claim a focus gain makes among them, the selection that lets every held
// banner go, and the banner an agent asks for on behalf of a workspace.
type Banners interface {
	// Focus is Emacs's desktop focus, the one every banner is decided on. The
	// server is handed no other, so the focus it moves is the banners' own.
	Focus() *desktopnotify.Focus
	// Claim answers the newest held banner and lets go of every banner held.
	Claim() hostapi.Claim
	// Forget lets go of every held banner, for reason.
	Forget(reason string)
	// Notify posts an agent's banner for ws, answering what was decided.
	Notify(ws ids.WorkspaceID, message string) hostapi.Decision
	// NoProgramCause is why no banner program could be resolved, asked only
	// after Notify answered hostapi.NoProgram.
	NoProgramCause() string
	// Clicked relays a click the launcher reported for ws.
	Clicked(ws ids.WorkspaceID)
}

// ReportEditorFocus moves Emacs's desktop focus, which decides every later
// desktop banner. A report that is a FOCUS GAIN claims the newest held banner
// in the same call and answers its workspace, which Emacs selects: one round
// trip from Emacs coming forward to its switch, and no report can land
// between the gain and its claim. A report with no Emacs WatchDaemon stream
// standing is refused: the focus belongs to that stream, and a report with no
// stream has nothing to belong to.
//
// EVERY LIVE DAEMON DECIDES ON THE ONE FOCUS (RelayEditorFocus): each is told
// in this call, and a gain's claim is the newest banner of all of them.
func (s *server) ReportEditorFocus(
	ctx context.Context,
	req *connect.Request[zettelv1.ReportEditorFocusRequest],
) (*connect.Response[zettelv1.ReportEditorFocusResponse], error) {
	if req.Msg.GetFocus().GetFocus() == nil {
		return nil, invalid("focus", "whether Emacs is focused is required")
	}
	focused := isFocused(req.Msg.GetFocus())
	resp := &zettelv1.ReportEditorFocusResponse{}
	// REPORTS ARE TOLD ONWARD IN THE ORDER THEY MOVED THE FOCUS HERE, so no
	// daemon is left deciding on an older one.
	s.focusMu.Lock()
	defer s.focusMu.Unlock()
	gained, stands := s.reportFocus(focused)
	if !stands {
		resp.Result = &zettelv1.ReportEditorFocusResponse_Error{Error: &zettelv1.ReportEditorFocusError{
			Cause: &zettelv1.ReportEditorFocusError_NoEmacsStream{
				NoEmacsStream: &zettelv1.ReportEditorFocusNoEmacsStream{},
			},
		}}
		return connect.NewResponse(resp), nil
	}
	resp.Result = &zettelv1.ReportEditorFocusResponse_Success{Success: s.focusClaim(gained, s.claimAcross(ctx, focused))}
	return connect.NewResponse(resp), nil
}

// reportFocus moves the standing editor's focus here, answering whether that
// was a gain and whether an editor stands to move at all.
func (s *server) reportFocus(focused bool) (gained, stands bool) {
	gained, err := s.deps.Banners.Focus().Report(focused)
	if err == nil {
		return gained, true
	}
	if !errors.Is(err, hostapi.ErrNoEmacsStream) {
		// The focus holder refuses for exactly one reason; any other is a
		// broken invariant, never an arm.
		panic("server: an unrecognized focus refusal: " + err.Error())
	}
	s.log.Info(opEditorFocus, "a focus report arrived with no Emacs stream standing; it was refused", dlog.Context{
		"focused": focused, "cause": err.Error(),
	})
	return false, false
}

// focusClaim answers what an accepted report claimed: nothing unless it is a
// gain, and for a gain the newest held banner's workspace among this daemon's
// and ELSEWHERE, what the other live daemons held, or that none was held.
func (s *server) focusClaim(gained bool, elsewhere []hostapi.Claim) *zettelv1.ReportEditorFocusSuccess {
	if !gained {
		return &zettelv1.ReportEditorFocusSuccess{Claim: &zettelv1.ReportEditorFocusSuccess_NoGain{
			NoGain: &zettelv1.ReportEditorFocusNoGain{},
		}}
	}
	claim := newestClaim(append(elsewhere, s.deps.Banners.Claim()))
	if !claim.Held {
		return &zettelv1.ReportEditorFocusSuccess{Claim: &zettelv1.ReportEditorFocusSuccess_NothingHeld{
			NothingHeld: &zettelv1.ReportEditorFocusNothingHeld{},
		}}
	}
	return &zettelv1.ReportEditorFocusSuccess{Claim: &zettelv1.ReportEditorFocusSuccess_Banner{
		Banner: &zettelv1.ReportEditorFocusBannerClaimed{Workspace: claimRef(claim)},
	}}
}

// isFocused reads the focus arm. The caller has refused an unset arm.
func isFocused(focus *zettelv1.EditorFocus) bool {
	return focus.GetFocused() != nil
}

// EmacsMeasure measures the Emacs whose WatchDaemon stream stands
// (runtimemetrics.Surface is the production one; its off surface measures
// nothing).
type EmacsMeasure interface {
	// AttachEmacs measures the Emacs of pid until the returned release runs.
	AttachEmacs(pid int) (release func())
}
