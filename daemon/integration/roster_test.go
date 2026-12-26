//go:build integration

package integration

import (
	"testing"
	"zettel/protohelpers/oneofarm"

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

// ---------------------------------------------------------------------------
// Roster status arms: each of the seven arms below is asserted ON ITS OWN,
// never inside a disjunction with a sibling arm (audit-3 critique 23), driven
// from the real cause internal/resolve/sidebar/status.go's sessionArm and
// mergeArm read facts from.
// ---------------------------------------------------------------------------

// rosterStatusName answers which arm of RosterRow.status a row carries, by the
// proto's own field name, so a walk can be recorded and compared as data.
func rosterStatusName(row *frontendv1.RosterRow) string {
	if name, ok := oneofarm.Name(row, "status"); ok {
		return name
	}
	return "<unset>"
}

// TestRosterBringUpWalkIsMonotoneFromAColdSubmit pins the arm walk a workspace
// is published through when its FIRST prompt brings its session up: none ->
// init -> thinking, each step no earlier than the one before, and never
// `ready`. The cold submit's wait on the vendor sits inside the vendor-wait
// hold, which the daemon draws as `thinking` (sidebar.drawnArm), so
// `submitting` is a step the walk may take once the hold has ended and is
// never required.
//
// Two defects sat in that walk, both found in a headless run's cold start. The
// rpc mints the turn and parks it under the revival hold, and the roster
// learned of the turn only when the hold was released -- so between the shim's
// SessionStarted and the release it read a live idle session with no turn and
// published `ready` for a workspace whose prompt the daemon had already
// accepted. And the session watcher, born on a connected link, applied the
// client's replayed bring-up `dialing` as a live transition and walked the
// row back to `init` right after `submitting`.
func TestRosterBringUpWalkIsMonotoneFromAColdSubmit(t *testing.T) {
	t.Parallel()
	// Arrange: registered, never opened, the roster watched from before the
	// prompt so every push of the walk is on the stream.
	f := newCanonicalRegistered(t)
	roster := f.d.WatchRoster()
	awaitRoster(t, f.d, roster, "the registered row", func(r *frontendv1.RosterPush) bool {
		return rosterRow(r, f.ws.GetId()) != nil
	})

	// Act: the first prompt revives the workspace, which spawns the fake shim
	// and delivers the prompt once the session is up.
	resp := f.submit("bring the session up", "k-cold-walk", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT)
	if resp.GetSuccess().GetTurn().GetTurn().GetValue() == "" {
		t.Fatalf("SubmitPrompt on a cold workspace = %v, want a minted TurnId", resp)
	}
	shim := f.d.ShimAt(f.d.SocketPath(f.ws) + ".ctl")
	shim.ExpectStartSession()
	shim.ExpectStartTurn()

	// Assert: every arm the row was published through, up to thinking, in
	// the order it was published, with consecutive repeats collapsed.
	var walk []string
	for {
		r := harness.AwaitNext(t, f.d.Ctx(), roster, "the next roster push of the bring-up walk")
		row := rosterRow(r, f.ws.GetId())
		if row == nil {
			continue
		}
		name := rosterStatusName(row)
		if len(walk) == 0 || walk[len(walk)-1] != name {
			walk = append(walk, name)
		}
		if name == "thinking" {
			break
		}
	}
	rank := map[string]int{"none": 0, "init": 1, "submitting": 2, "thinking": 3}
	last := -1
	for _, arm := range walk {
		r, known := rank[arm]
		if !known {
			t.Fatalf("the bring-up walk published %q; the walk is none -> init -> (submitting) -> thinking, and the whole walk was %v", arm, walk)
		}
		if r < last {
			t.Fatalf("the bring-up walk stepped back to %q; the whole walk was %v", arm, walk)
		}
		last = r
	}
	for _, want := range []string{"init"} {
		seen := false
		for _, arm := range walk {
			if arm == want {
				seen = true
			}
		}
		if !seen {
			t.Fatalf("the bring-up walk never published %q; the whole walk was %v", want, walk)
		}
	}
}
