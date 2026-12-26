package server

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/viewapi"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptroute"
)

// adoptingOwnership is a workspace whose adoption is under way: it stands at
// REACHED once awaited.
type adoptingOwnership struct {
	fakeOwnership
	reached  workspaceapi.Standing
	awaitErr error
	awaits   int
}

func (o *adoptingOwnership) AwaitAdopted(context.Context, ids.WorkspaceID) (workspaceapi.Standing, error) {
	o.awaits++
	o.standing = o.reached
	return o.reached, o.awaitErr
}

func daemonPrompt() *connect.Request[zettelv1.SubmitPromptRequest] {
	req := connect.NewRequest(&zettelv1.SubmitPromptRequest{
		Workspace: ref(), Said: viewapi.SaidText("a notice"), IdempotencyKey: "key-1",
		Origin:   conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_NOTICE,
		Delivery: zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_DEFERRED.Enum(),
	})
	req.Header().Set(ForwardedHeader, "1")
	req.Header().Set(promptroute.DaemonPromptHeader, "1")
	return req
}

func TestAnotherDaemonsPromptWaitsOutAnAdoptionUnderWay(t *testing.T) {
	tests := []struct {
		name        string
		standing    workspaceapi.Standing
		reached     workspaceapi.Standing
		awaitErr    error
		wantAwaits  int
		wantSubmits int
	}{
		{name: "a workspace served here takes it at once", standing: workspaceapi.StandingOwned, wantSubmits: 1},
		{name: "one being adopted takes it once adopted", standing: workspaceapi.StandingNotYetAdopted, reached: workspaceapi.StandingOwned, wantAwaits: 1, wantSubmits: 1},
		{name: "one never adopted refuses it", standing: workspaceapi.StandingNotYetAdopted, reached: workspaceapi.StandingNotYetAdopted, awaitErr: errors.New("the bound fired"), wantAwaits: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			owner := &adoptingOwnership{fakeOwnership: fakeOwnership{standing: tt.standing}, reached: tt.reached, awaitErr: tt.awaitErr}
			h := newHarness(t, func(d *Deps) { d.Ownership = owner })
			h.Prompts.outcome = promptapi.Outcome{Turn: "turn-1"}

			// Act
			resp, err := h.Unmarked.SubmitPrompt(context.Background(), daemonPrompt())

			// Assert
			if err != nil {
				t.Fatalf("SubmitPrompt: %v", err)
			}
			if owner.awaits != tt.wantAwaits || h.Prompts.submits != tt.wantSubmits {
				t.Fatalf("awaits = %d, submits = %d; want %d and %d", owner.awaits, h.Prompts.submits, tt.wantAwaits, tt.wantSubmits)
			}
			if tt.wantSubmits == 0 {
				if resp.Msg.GetError().GetNotYetAdopted() == nil {
					t.Fatalf("answer = %v, want not_yet_adopted", resp.Msg)
				}
				return
			}
			if got := resp.Msg.GetSuccess().GetTurn().GetTurn().GetValue(); got != "turn-1" {
				t.Fatalf("turn = %q, want turn-1", got)
			}
			if h.Prompts.lastDelivery != promptstate.DeliveryDeferred || h.Prompts.lastOrigin != conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_NOTICE {
				t.Fatalf("submitted as %v with delivery %v, want the origin and delivery sent", h.Prompts.lastOrigin, h.Prompts.lastDelivery)
			}
		})
	}
}

func TestAnotherDaemonsPromptWaitsOutAMoveUnderWay(t *testing.T) {
	refused := fmt.Errorf("submit: %w", bounce.ErrMovedAway)
	tests := []struct {
		name        string
		standing    deployapi.Standing
		settleErr   error
		wantSubmits int
		wantTaken   bool
	}{
		{name: "one undone has it taken here", standing: deployapi.StandingOwned, wantSubmits: 2, wantTaken: true},
		{name: "one that landed sends it on", standing: deployapi.StandingTransferringAway, wantSubmits: 1},
		{name: "one whose end is never seen refuses it", standing: deployapi.StandingOwned, settleErr: errors.New("the bound fired"), wantSubmits: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Prompts.err = refused
			h.Rollout.awaitMoveSettled = func(ids.WorkspaceID) (deployapi.Standing, error) {
				h.Prompts.err, h.Prompts.outcome = nil, promptapi.Outcome{Turn: "turn-1"}
				return tt.standing, tt.settleErr
			}

			// Act
			resp, err := h.Unmarked.SubmitPrompt(context.Background(), daemonPrompt())

			// Assert
			if err != nil || h.Prompts.submits != tt.wantSubmits {
				t.Fatalf("SubmitPrompt error = %v with %d submits, want none with %d", err, h.Prompts.submits, tt.wantSubmits)
			}
			taken, sentOn := resp.Msg.GetSuccess() != nil, resp.Msg.GetError().GetTransferringAway() != nil
			if taken != tt.wantTaken || sentOn == tt.wantTaken {
				t.Fatalf("answer = %v, want it taken here = %v and transferring_away otherwise", resp.Msg, tt.wantTaken)
			}
		})
	}
}

func TestAnotherDaemonsPromptThatIsNotTakenIsAnswered(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode connect.Code
	}{
		{name: "a typed refusal answers its arm", err: &workspaceapi.Refusal{Arm: workspaceapi.ArmTransferringAway, Reason: "moved"}},
		{name: "a failure is an error", err: errors.New("boom"), wantCode: connect.CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Prompts.err = tt.err

			// Act
			resp, err := h.Unmarked.SubmitPrompt(context.Background(), daemonPrompt())

			// Assert
			if tt.wantCode != 0 {
				if connect.CodeOf(err) != tt.wantCode {
					t.Fatalf("error = %v, want code %v", err, tt.wantCode)
				}
				return
			}
			if err != nil || resp.Msg.GetError().GetTransferringAway() == nil {
				t.Fatalf("answer = %v, %v; want transferring_away", resp, err)
			}
		})
	}
}

func TestAnotherDaemonsPromptTakesNothingOfTheUsers(t *testing.T) {
	// Arrange: the user has the most recent of two responses selected.
	h := newHarness(t)
	h.Feed.finals = feedIDs("resp-1-old", "resp-2-new")
	h.Feed.markdown = map[string]string{"resp-2-new": "prior answer"}
	h.Prompts.outcome = promptapi.Outcome{Turn: "turn-1"}
	if _, err := h.Client.SelectFeedRow(context.Background(), connect.NewRequest(boundaryStep(older))); err != nil {
		t.Fatalf("seed selection: %v", err)
	}
	req := daemonPrompt()

	// Act
	if _, err := h.Unmarked.SubmitPrompt(context.Background(), req); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}

	// Assert: the prompt went as sent, and a step older leaves from the
	// selection, which an ended one would restart at the most recent.
	if got := h.Prompts.lastSaid; !proto.Equal(got, req.Msg.GetSaid()) {
		t.Fatalf("said = %v, want it unquoted: %v", got, req.Msg.GetSaid())
	}
	resp, err := h.Client.SelectFeedRow(context.Background(), connect.NewRequest(boundaryStep(older)))
	if err != nil {
		t.Fatalf("SelectFeedRow: %v", err)
	}
	if got := resp.Msg.GetSuccess().GetSelected().GetSelection().GetResponse().GetRow().GetValue(); got != "resp-1-old" {
		t.Fatalf("selected = %q, want resp-1-old: the user's selection stands", got)
	}
}
