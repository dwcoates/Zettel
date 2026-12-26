package promptqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
)

// disable marks the harness's workspace disabled, or enabled.
func (h *harness) disable(disabled bool) {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	record := h.db.workspaces[theWorkspace]
	record.DisabledAt = nil
	if disabled {
		at := time.Unix(100, 0)
		record.DisabledAt = &at
	}
	h.db.workspaces[theWorkspace] = record
}

func TestSubmitToADisabledWorkspaceIsRefusedWhoeverSentIt(t *testing.T) {
	for _, origin := range []conversationv1.PromptOrigin{
		conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT,
		conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT,
		conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_COMPACT_AFTER,
		conversationv1.PromptOrigin_PROMPT_ORIGIN_DERIVED_WORKSPACE_NOTICE,
	} {
		t.Run(origin.String(), func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.disable(true)
			sub := submission("t1", "hello")
			sub.Origin = origin
			if origin == conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT {
				sender := theSender
				sub.SentBy = &sender
			}

			// Act
			_, err := h.q.Submit(context.Background(), sub)

			// Assert
			if !errors.Is(err, ErrWorkspaceDisabled) {
				t.Fatalf("err = %v, want ErrWorkspaceDisabled", err)
			}
			if len(h.sender.started()) != 0 || len(h.db.held) != 0 {
				t.Fatalf("started = %v, held = %v; want nothing", h.sender.started(), h.db.held)
			}
		})
	}
}

func TestSubmitReadsAnUnreadableRecordAsAFailure(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.workspaceErr = errors.New("disk I/O error")

	// Act
	err := h.q.refuseDisabled(context.Background(), theWorkspace, h.log.Global())

	// Assert
	if err == nil || errors.Is(err, ErrWorkspaceDisabled) {
		t.Fatalf("err = %v, want the read's own failure", err)
	}
}

func TestDriveWaitingBringsTheSessionUpOnlyForAWaitingPrompt(t *testing.T) {
	tests := []struct {
		name string
		held bool
		shim bool
		want int
	}{
		{name: "a held prompt and no shim", held: true, want: 1},
		{name: "a held prompt and a live shim", held: true, shim: true},
		{name: "nothing held"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.noSession = !tt.shim
			if tt.held {
				putHeld(t, h, promptstate.HeldPrompt{Turn: "t1", Said: userSaid("later")})
			}

			// Act
			err := h.q.DriveWaiting(context.Background(), theWorkspace)
			h.waitRevivals()

			// Assert
			if err != nil || h.revivals != tt.want {
				t.Fatalf("DriveWaiting = %v, revivals = %d; want %d", err, h.revivals, tt.want)
			}
		})
	}
}

func TestADisabledWorkspaceIsPoppedNothing(t *testing.T) {
	// Arrange: a turn runs and a prompt is held behind it when the disable lands.
	h := newHarness(t)
	putHeld(t, h, promptstate.HeldPrompt{Turn: "t2", Said: userSaid("next")})
	h.disable(true)

	// Act
	h.q.OnTurnEnded(theWorkspace, "t1", promptstate.CloseCompleted)

	// Assert
	if got := h.sender.started(); len(got) != 0 {
		t.Fatalf("started = %v, want the held prompt left held", got)
	}
}
