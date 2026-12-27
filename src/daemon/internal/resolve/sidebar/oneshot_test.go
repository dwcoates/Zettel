package sidebar_test

import (
	"testing"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
)

// oneShotWorkspace is the test workspace, created as a one-shot.
func oneShotWorkspace() workspacestate.Workspace {
	ws := workspace(string(theWS), "one")
	ws.OneShot = true
	return ws
}

// prompt starts an ordinary prompt's turn.
func prompt(r sidebarResolver) {
	r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
}

// endTurn ends the turn in flight as completed.
func endTurn(r sidebarResolver) {
	r.SetTurnEnded(theWS, promptstate.CloseCompleted)
}

// mergeFacts builds merge facts in the given state.
func mergeFacts(state string) mergefacts.MergeFacts {
	facts := mergefacts.MergeFacts{State: state}
	if state == "queued" {
		facts.Step = mergefacts.StepEnqueued
	}
	return facts
}

// THE ONE-SHOT MARK IS PRESENCE ALONE (frontend.v1.RosterRowOneShot): it says
// the workspace is a one-shot, for its whole life, whatever it is doing. Which
// arms draw the glyph is the shared vocabulary's, never the daemon's.
func TestOneShotMarkIsPresentExactlyForAOneShot(t *testing.T) {
	cases := []struct {
		name    string
		ws      workspacestate.Workspace
		arrange func(r sidebarResolver)
		want    bool
	}{
		{
			name:    "a workspace that is not a one-shot carries no mark",
			ws:      workspace(string(theWS), "one"),
			arrange: func(r sidebarResolver) { prompt(r); r.AckTurn(theWS) },
			want:    false,
		},
		{
			name:    "a one-shot that is thinking carries the mark",
			ws:      oneShotWorkspace(),
			arrange: func(r sidebarResolver) { prompt(r); r.AckTurn(theWS) },
			want:    true,
		},
		{
			name:    "a one-shot whose turn ended carries the mark",
			ws:      oneShotWorkspace(),
			arrange: func(r sidebarResolver) { prompt(r); endTurn(r) },
			want:    true,
		},
		{
			name:    "a one-shot whose merge failed carries the mark",
			ws:      oneShotWorkspace(),
			arrange: func(r sidebarResolver) { prompt(r); endTurn(r); r.SetMerge(theWS, mergeFacts("failed")) },
			want:    true,
		},
		{
			name:    "a one-shot whose merge is in line carries the mark",
			ws:      oneShotWorkspace(),
			arrange: func(r sidebarResolver) { prompt(r); endTurn(r); r.SetMerge(theWS, mergeFacts("queued")) },
			want:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			r := live(t, arrange(t, tc.ws))

			// Act.
			tc.arrange(r)

			// Assert.
			if got := onlyRow(t, r).GetOneShot() != nil; got != tc.want {
				t.Fatalf("one_shot present = %v, want %v", got, tc.want)
			}
		})
	}
}
