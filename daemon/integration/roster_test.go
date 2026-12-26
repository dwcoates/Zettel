//go:build integration

package integration

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/integration/harness"
)

func TestRosterStatusFollowsTheSessionLifecycle(t *testing.T) {
	t.Parallel()
	// Arrange
	f := newCanonical(t)
	roster := f.d.WatchRoster()
	statusIs := func(pred func(*frontendv1.RosterRow) bool) func(*frontendv1.RosterPush) bool {
		return func(r *frontendv1.RosterPush) bool {
			row := rosterRow(r, f.ws.GetId())
			return row != nil && pred(row)
		}
	}
	ready := awaitRoster(t, f.d, roster, "ready after readiness", statusIs(func(row *frontendv1.RosterRow) bool { return row.GetReady() != nil }))
	if got := ready.GetWorkspaces().GetVersion().GetText(); got != harness.PinnedVersion {
		t.Fatalf("the roster's version = %q, want the pinned checkout's %s", got, harness.PinnedVersion)
	}

	// Act / Assert: thinking during a turn.
	resp := f.submit("do the thing", "k-lifecycle", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT)
	turn := resp.GetSuccess().GetTurn().GetTurn()
	if turn.GetValue() == "" {
		t.Fatalf("SubmitPrompt = %v, want a minted TurnId", resp)
	}
	awaitRoster(t, f.d, roster, "thinking during a turn", statusIs(func(row *frontendv1.RosterRow) bool { return row.GetThinking() != nil }))

	// Act / Assert: permission while a permission card is open.
	f.shim.PushAgentFrame(mainAgent, updateFrame(mainAgent, &conversationv1.AgentUpdate{
		Update: &conversationv1.AgentUpdate_Permission{Permission: openPermission("perm-1", "act-1")},
	}))
	awaitRoster(t, f.d, roster, "permission while a permission is open", statusIs(func(row *frontendv1.RosterRow) bool { return row.GetPermission() != nil }))

	// Act / Assert: done after the turn concludes.
	f.shim.PushAgentFrame(mainAgent, updateFrame(mainAgent, &conversationv1.AgentUpdate{
		Update: &conversationv1.AgentUpdate_Permission{Permission: answeredPermission("perm-1", "act-1")},
	}))
	f.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
	awaitRoster(t, f.d, roster, "done after the turn concludes", statusIs(func(row *frontendv1.RosterRow) bool { return row.GetDone() != nil }))

	// Act / Assert: idle_async, FULL, as soon as detached work runs, without
	// waiting for the user to interact with the turn end.
	pushDetachedShell(f.shim, "work-1", "sleep 1")
	if watched := f.shim.ExpectWatchBash().GetWork().GetValue(); watched != "work-1" {
		t.Fatalf("the daemon watched the shell %q, want work-1", watched)
	}
	awaitRoster(t, f.d, roster, "idle_async with detached work over the turn end",
		statusIs(func(row *frontendv1.RosterRow) bool { return row.GetIdleAsync() != nil && row.GetViewed() == nil }))
	f.d.AwaitWorkspaceLogOperation(f.ws.GetDir(), "daemon.sidebar.async_outranks_turn_end")

	// Act / Assert: the user scrolling the idle_async row's feed moments after
	// the turn ended stamps its interaction recency and draws it PARTIAL: any
	// interaction after a turn's end views the row.
	reportScrolled(t, f.d, f.ws)
	awaitRoster(t, f.d, roster, "idle_async, viewed, its recency stamped, after the user scrolled",
		statusIs(func(row *frontendv1.RosterRow) bool {
			return row.GetIdleAsync() != nil && row.GetViewed() != nil && row.GetLastInteracted() != nil
		}))
	f.d.AwaitWorkspaceLogOperation(f.ws.GetDir(), "daemon.sidebar.row_viewed")
}
