package turnpathtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/ids"
)

// asPrompt runs ACT as a step and answers its error, for a delivery the shim
// refuses.
func asPrompt(d *Driver, act func(ctx context.Context) error) error {
	var refused error
	d.Do("deliver", func(ctx context.Context) error { refused = act(ctx); return nil })
	return refused
}

const fromThePage = conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT

func TestTheShimRefusesADeliveryItsRunningTurnRulesOut(t *testing.T) {
	tests := []struct {
		name    string
		running bool
		deliver func(ctx context.Context, s sender) error
		want    string
	}{
		{"a start while a turn runs", true, func(ctx context.Context, s sender) error {
			_, err := s.StartTurn(ctx, "turn-2", Said("two"), fromThePage, nil)
			return err
		}, "was started while turn"},
		{"a join with no turn to join", false, func(ctx context.Context, s sender) error {
			_, err := s.JoinRunningTurn(ctx, "turn-2", Said("two"), fromThePage, nil)
			return err
		}, "no turn is open"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := New(t)
			ws := d.OpenWorkspace("feature")
			if tt.running {
				ws.Submit("one")
			}
			before := ws.Running()

			// Act
			err := asPrompt(d, func(ctx context.Context) error { return tt.deliver(ctx, sender{shim: ws.shim}) })

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("the delivery answered %v, want a refusal saying %q", err, tt.want)
			}
			if got := ws.Running(); got != before {
				t.Fatalf("the refused delivery left turn %q running, want %q", got, before)
			}
		})
	}
}

func TestTheShimRefusesOneStartWithTheCauseItWasGiven(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	cause := errors.New("the vendor would not start")
	ws.RefusesNextStart(cause)
	start := func(turn ids.TurnID) error {
		return asPrompt(d, func(ctx context.Context) error {
			_, err := sender{shim: ws.shim}.StartTurn(ctx, turn, Said("one"), fromThePage, nil)
			return err
		})
	}

	// Act
	first, second := start("turn-1"), start("turn-2")

	// Assert
	if !errors.Is(first, cause) || second != nil || ws.Running() != "turn-2" {
		t.Fatalf("the starts answered %v then %v with %q running; want the cause once, then the second turn", first, second, ws.Running())
	}
}

func TestAnOpeningNeverTakenIsAnswered(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.RegisterWorkspace("feature")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Act
	err := ws.shim.awaitOpened(ctx)

	// Assert
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), string(ws.ID)) {
		t.Fatalf("the wait answered %v, want the session that never took its opening named", err)
	}
}

func TestAnUnopenedStreamServesNothing(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.RegisterWorkspace("feature")

	// Act, Assert
	tests := []struct {
		name  string
		serve func() error
	}{
		{"a session update", func() error { return ws.shim.serveUpdate(&conversationv1.SessionUpdate{}) }},
		{"a frame of an agent nobody watches", func() error {
			return ws.shim.serveFrame("agent-never", "turn-1", "key", &conversationv1.AgentFrame{})
		}},
		{"a frame of a shell nobody watches", func() error { return ws.shim.serveBash("shell-never", &conversationv1.AgentBash{}) }},
	}
	for _, tt := range tests {
		if err := tt.serve(); err == nil {
			t.Errorf("%s was served with no watch open", tt.name)
		}
	}
	if !ws.shim.fresh() {
		t.Error("an entry the shim could not serve was kept on its book")
	}
}

// TestAnActivityKeepsOneEntryOnItsBook proves the store's rule: an upsert key's
// later frames rewrite the row its first one made.
func TestAnActivityKeepsOneEntryOnItsBook(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	ws.Submit("one")

	// Act: a response in three frames.
	ws.Say("the answer")

	// Assert
	book := ws.shim.books[MainAgent]
	if len(book) != 2 {
		t.Fatalf("the book holds %d entries, want the prompt and the response", len(book))
	}
	if got := book[1].GetEntry().GetAgentFrame().GetUpdate().GetActivity().GetResponse().GetSuccess().GetProse().GetMarkdown(); got != "the answer" {
		t.Fatalf("the kept response says %q, want its last frame's", got)
	}
}

func TestAnAgentsPromptAndTheSessionsSettingsAreTold(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	s := sender{shim: ws.shim}

	// Act
	err := errors.Join(
		s.PromptAgent(t.Context(), &conversationv1.AgentId{Value: "agent-1"}, Said("go on")),
		s.SetModel(t.Context(), "a-model"),
		s.SetPermissionMode(t.Context(), "plan"),
		s.RollBackTurn(t.Context(), "turn-1"),
	)

	// Assert
	if err != nil {
		t.Fatalf("the shim refused: %v", err)
	}
	for edge, want := range map[string]any{
		"Shim.PromptAgent": "agent-1", "Shim.SetModel": "a-model",
		"Shim.SetPermissionMode": "plan", "Shim.RollBackTurn": ids.TurnID("turn-1"),
	} {
		if got := d.Told.Of(edge, ws.ID); !slices.Equal(got, []any{want}) {
			t.Errorf("%s was told %v, want %v once", edge, got, want)
		}
	}
}

func TestAReadOfNoBookIsRefused(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	h := histories{of: d.shimOf, told: d.Told}

	// Act
	_, unknown := h.ReadHistory(t.Context(), "ws-never", nil, nil)
	_, unserved := h.ReadHistory(t.Context(), ws.ID, nil, &conversationv1.HistoryPointer{Value: "p-never"})
	_, inherited := h.ReadInherited(t.Context(), ws.ID, nil, nil, 0)
	_, peer := h.ResolvePeerDelivery(t.Context(), ws.ID, "delivery-1")
	_, task := h.ResolveVendorTask(t.Context(), ws.ID, "session-1", "task-1")

	// Assert
	for name, err := range map[string]error{
		"a workspace never opened": unknown, "a pointer never served": unserved, "an inherited page": inherited,
		"a peer delivery": peer, "a vendor task": task,
	} {
		if err == nil {
			t.Errorf("the read of %s was answered", name)
		}
	}
}

// TestEachEntryIsPlacedAfterTheOneBefore proves the places move though the
// clock stands still, so the feed orders a session's rows as they were served.
func TestEachEntryIsPlacedAfterTheOneBefore(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")

	// Act
	ws.Submit("first")
	ws.Answer("one")

	// Assert
	book := ws.shim.books[MainAgent]
	for i := 1; i < len(book); i++ {
		if before, at := book[i-1].GetRecordedPlace().GetAtMs(), book[i].GetRecordedPlace().GetAtMs(); at <= before {
			t.Fatalf("entry %d is placed at %d, want after %d", i, at, before)
		}
	}
	if len(book) < 3 {
		t.Fatalf("the book holds %d entries, want the prompt, the response and the end", len(book))
	}
}
