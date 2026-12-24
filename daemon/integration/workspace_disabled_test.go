//go:build integration

package integration

import (
	"testing"

	"connectrpc.com/connect"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
)

// setDisabled disables f's workspace, or enables it.
func (f *fixture) setDisabled(disabled bool) {
	f.t.Helper()
	req := &zettelv1.SetWorkspaceDisabledRequest{Workspace: f.ws,
		State: &zettelv1.SetWorkspaceDisabledRequest_Enable{Enable: &zettelv1.SetWorkspaceDisabledEnable{}}}
	if disabled {
		req.State = &zettelv1.SetWorkspaceDisabledRequest_Disable{Disable: &zettelv1.SetWorkspaceDisabledDisable{}}
	}
	resp, err := f.d.Client().SetWorkspaceDisabled(f.d.Ctx(), connect.NewRequest(req))
	if err != nil || resp.Msg.GetSuccess() == nil {
		f.t.Fatalf("SetWorkspaceDisabled(%v) = %v, %v; want success", disabled, resp, err)
	}
}

func TestADisabledWorkspaceRunsNoSessionAndTakesNoPromptUntilEnabled(t *testing.T) {
	t.Parallel()
	// Arrange: a live session. The declared records are the session's stop.
	f := newCanonical(t)
	f.d.ExpectWarnings("daemon.shimclient.redial", "daemon.sessionwatcher.reopen", "daemon.health.open_fault", "daemon.sessionwatcher.link_fault",
		"daemon.sessionwatcher.watch_agent", "daemon.sessionwatcher.watch_session",
		"daemon.shimclient.exit", "daemon.shimclient.kill_session")
	f.shim.ExpectStartSession()
	feed := f.watchRootFeed()

	// Act
	f.setDisabled(true)

	// Assert: the session is gone, the feed says so, and a prompt is refused.
	f.shim.AwaitGone()
	awaitRow(t, f, feed, "the disabled row", func(r *frontendv1.FeedRow) bool {
		return r.GetWorkspaceDisabled().GetNotice().GetText() != ""
	})
	resp := f.submit("hello", "k-disabled-"+f.ws.GetId(), conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT)
	if resp.GetError().GetWorkspaceDisabled() == nil {
		t.Fatalf("SubmitPrompt = %v; want workspace_disabled", resp)
	}

	// Act: enabled, it opens as any workspace does.
	f.setDisabled(false)
	harness.OpenAndStart(t, f.d, f.ws)

	// Assert
	f.d.ShimAt(f.d.SocketPath(f.ws) + ".ctl").ExpectStartSession()
}
