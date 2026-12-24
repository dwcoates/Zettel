//go:build integration

package integration

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// origin is the closed-attribution value every test in this suite submits
// with, unless the bullet under test is specifically about attribution.
const origin = conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT

// promptHeldEntry finds a tray item's HeldPrompt by its turn, or nil.
func promptHeldEntry(tray *frontendv1.FeedHeld, turn *conversationv1.TurnId) *frontendv1.HeldPrompt {
	for _, item := range tray.GetItems() {
		if p := item.GetPrompt(); p != nil && p.GetTurn().GetValue() == turn.GetValue() {
			return p
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Interrupt
// ---------------------------------------------------------------------------

func TestResendingInterruptWithConfirmAgentsStopsThem(t *testing.T) {
	t.Parallel()
	// Arrange
	f := newCanonical(t)
	// The first, unconfirmed interrupt is refused at WARN while detached work
	// is live.
	f.d.ExpectWarnings("daemon.workspace.interrupt")
	f.submit("start the work", "k-running", origin)
	f.shim.ExpectStartTurn()
	f.shim.PushAgentFrame(mainAgent, detachedWorkFrame(mainAgent, detachedSubagent("work-1", "sub-1", "reviewing the diff")))
	// The LIVE-WORK SET is what the interrupt's challenge counts, and the
	// watcher's own record of it is the edge that says it changed. The footer's
	// background chip cannot serve as the signal: a turn is in flight here, and
	// thinking outranks background in the status tree.
	awaitLiveWork(t, f, 1)
	first, err := f.d.Client().Interrupt(f.d.Ctx(), connect.NewRequest(&zettelv1.InterruptRequest{
		Workspace: f.ws,
		Target:    &zettelv1.InterruptRequest_Turn{Turn: &zettelv1.InterruptTurn{}},
	}))
	harness.RequireRPCAnswered(t, "the first Interrupt{turn}", first, err)
	if first.Msg.GetError().GetConfirmRequired() == nil {
		t.Fatalf("the first Interrupt{turn} = (%v), want confirm_required to set up the challenge", first.Msg)
	}

	// Act
	_, err = f.d.Client().Interrupt(f.d.Ctx(), connect.NewRequest(&zettelv1.InterruptRequest{
		Workspace:     f.ws,
		Target:        &zettelv1.InterruptRequest_Turn{Turn: &zettelv1.InterruptTurn{}},
		ConfirmAgents: true,
	}))

	// Assert
	if err != nil {
		t.Fatalf("Interrupt{turn, confirm_agents} = error %v, want a success", err)
	}
	f.shim.ExpectKillTurn()
	if got := f.shim.ExpectUpdateAgent(); got.GetInput().GetStop() == nil || got.GetTarget().GetValue() != "sub-1" {
		t.Fatalf("the confirmed interrupt's UpdateAgent = %v, want the stop arm on the detached subagent sub-1", got)
	}
}

// ---------------------------------------------------------------------------
// prompt_test.go helpers
// ---------------------------------------------------------------------------

// promptRestartDaemon stops the fixture's daemon and starts a fresh one on
// the same state root (so wsm.db, and this test's fake-git world, persist),
// updating the fixture's own daemon in place. EXPECT are the warnings the new
// daemon writes as it boots (harness.Opts.ExpectWarnings).
func promptRestartDaemon(t *testing.T, f *fixture, expect ...string) *harness.Daemon {
	t.Helper()
	f.d.Stop()
	nd := harness.StartDaemon(t, harness.Opts{StateDir: f.d.StateDir, ExpectWarnings: expect})
	f.d = nd
	return nd
}

// awaitView is AwaitView bound to the fixture's daemon context.
func awaitView[T any](t *testing.T, f *fixture, s *harness.Stream[T], what string, pred func(T) bool) T {
	t.Helper()
	return harness.AwaitView(t, f.d.Ctx(), s, what, pred)
}
