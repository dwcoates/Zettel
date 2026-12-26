package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
)

// stampedSubmit is a well-formed submission the editor stamped at AT.
func stampedSubmit(at int64) *zettelv1.SubmitPromptRequest {
	req := submitRequest()
	req.SubmittedAtUnixMs = proto.Int64(at)
	return req
}

func TestEchoPushOfNamesTheDrawThatEndsAStampedPromptsEcho(t *testing.T) {
	const at = int64(1_700_000_000_123)
	delivered := prompthandler.Outcome{
		Recognition: prompthandler.RecognizedNone,
		Turn:        "turn-7",
		Disposition: promptqueue.Disposition{Delivered: true},
	}
	held := delivered
	kind := promptstate.HoldKind(1)
	held.Disposition = promptqueue.Disposition{Held: &kind}
	refused := delivered
	refused.Disposition = promptqueue.Disposition{RefusedArm: promptqueue.ArmMerging}
	turnless := delivered
	turnless.Turn = ""
	panel := prompthandler.Outcome{Recognition: prompthandler.RecognizedPanel}
	turnlessAct := prompthandler.Outcome{Recognition: prompthandler.RecognizedAct}
	turn := &conversationv1.TurnId{Value: "turn-7"}
	row := &zettelv1.WatchWebWorkspaceResponse{Push: &zettelv1.WatchWebWorkspaceResponse_PromptEcho{
		PromptEcho: &zettelv1.WebWorkspacePromptEcho{Turn: turn, SubmittedAtUnixMs: at},
	}}
	card := &zettelv1.WatchWebWorkspaceResponse{Push: &zettelv1.WatchWebWorkspaceResponse_HeldPromptEcho{
		HeldPromptEcho: &zettelv1.WebWorkspaceHeldPromptEcho{Turn: turn, SubmittedAtUnixMs: at},
	}}
	tests := []struct {
		name    string
		req     *zettelv1.SubmitPromptRequest
		outcome prompthandler.Outcome
		want    *zettelv1.WatchWebWorkspaceResponse
	}{
		{"a stamped delivered prompt ends at its row", stampedSubmit(at), delivered, row},
		{"a stamped held prompt ends at its card", stampedSubmit(at), held, card},
		{"an unstamped delivered prompt", submitRequest(), delivered, nil},
		{"an unstamped held prompt", submitRequest(), held, nil},
		{"a stamped refused prompt", stampedSubmit(at), refused, nil},
		{"a stamped prompt with no turn", stampedSubmit(at), turnless, nil},
		{"a stamped command panel", stampedSubmit(at), panel, nil},
		{"a stamped turnless act", stampedSubmit(at), turnlessAct, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			push, ok := echoPushOf(tt.req, tt.outcome)

			// Assert.
			if ok != (tt.want != nil) || !proto.Equal(push, tt.want) {
				t.Fatalf("push = (%v, %v), want %v", push, ok, tt.want)
			}
		})
	}
}

// openWebAttached opens the test workspace's web stream and returns once its
// serving loop runs, so every event emitted afterwards reaches it: the
// transfer notice is replayed to a late subscriber, and the loop reads it only
// after every topic of the stream is subscribed.
func openWebAttached(t *testing.T, h *harness) *connect.ServerStreamForClient[zettelv1.WatchWebWorkspaceResponse] {
	t.Helper()
	h.Server.PushTransferred(testWorkspaceID, "127.0.0.1:4242")
	stream := openWeb(t, h)
	if receiveWebEvent(t, stream).GetTransferred() == nil {
		t.Fatal("the web stream's first event was not the transfer notice")
	}
	return stream
}

func TestASubmittedPromptsEchoIsHandedToItsPage(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.Prompts.outcome = prompthandler.Outcome{
		Recognition: prompthandler.RecognizedNone,
		Turn:        "turn-7",
		Disposition: promptqueue.Disposition{Delivered: true},
	}
	stream := openWebAttached(t, h)

	// Act.
	if _, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(stampedSubmit(1_700_000_000_123))); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}

	// Assert.
	echo := receiveWebEvent(t, stream).GetPromptEcho()
	if echo.GetTurn().GetValue() != "turn-7" || echo.GetSubmittedAtUnixMs() != 1_700_000_000_123 {
		t.Fatalf("echo = %v, want turn-7 submitted at the stamp", echo)
	}
}

func TestAThreadQuestionsEchoIsHandedToItsPage(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.Chat.parent = nodeParent("n1", "")
	h.Prompts.outcome = prompthandler.Outcome{
		Recognition: prompthandler.RecognizedNone,
		Turn:        "turn-7",
		Disposition: promptqueue.Disposition{Delivered: true},
	}
	req := stampedSubmit(1_700_000_000_123)
	req.Workspace = withThread(h)
	events := h.Server.(*server).webEventStream(testThreadID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	heard := events.Subscribe(ctx)

	// Act.
	if _, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(req)); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}

	// Assert: an event sent after the answer comes first when no echo was.
	events.Emit(&zettelv1.WatchWebWorkspaceResponse{})
	echo := (<-heard).GetPromptEcho()
	if echo.GetTurn().GetValue() != "turn-7" || echo.GetSubmittedAtUnixMs() != 1_700_000_000_123 {
		t.Fatalf("echo = %v, want turn-7 submitted at the stamp", echo)
	}
}

func TestAHeldPromptsEchoIsHandedToItsPage(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	kind := promptstate.HoldReconnect
	h.Prompts.outcome = prompthandler.Outcome{
		Recognition: prompthandler.RecognizedNone,
		Turn:        "turn-7",
		Disposition: promptqueue.Disposition{Held: &kind},
	}
	stream := openWebAttached(t, h)

	// Act.
	if _, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(stampedSubmit(1_700_000_000_123))); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}

	// Assert.
	echo := receiveWebEvent(t, stream).GetHeldPromptEcho()
	if echo.GetTurn().GetValue() != "turn-7" || echo.GetSubmittedAtUnixMs() != 1_700_000_000_123 {
		t.Fatalf("echo = %v, want turn-7's held echo submitted at the stamp", echo)
	}
}

func TestAPromptEchoIsRecorded(t *testing.T) {
	kind := promptstate.HoldReconnect
	tests := []struct {
		name        string
		disposition promptqueue.Disposition
		held        bool
	}{
		{"a delivered prompt", promptqueue.Disposition{Delivered: true}, false},
		{"a held prompt", promptqueue.Disposition{Held: &kind}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			log := &recordingLogger{}

			// Act.
			h.Server.(*server).pushPromptEcho(log, testWorkspaceID, stampedSubmit(1_700_000_000_123), prompthandler.Outcome{
				Recognition: prompthandler.RecognizedNone,
				Turn:        "turn-7",
				Disposition: tt.disposition,
			})

			// Assert.
			records := log.at("DEBUG")
			if len(records) != 1 || records[0].Operation != "daemon.server.prompt_echo" ||
				records[0].Context["turn"] != "turn-7" || records[0].Context["submitted_at_unix_ms"] != int64(1_700_000_000_123) ||
				records[0].Context["held"] != tt.held || records[0].Context["pages"] != 0 {
				t.Fatalf("records = %+v, want one prompt_echo record naming the turn, the instant, held %v and no listening page", records, tt.held)
			}
		})
	}
}

func TestAnUnstampedPromptsEchoIsNotPushed(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	log := &recordingLogger{}

	// Act.
	h.Server.(*server).pushPromptEcho(log, testWorkspaceID, submitRequest(), prompthandler.Outcome{
		Recognition: prompthandler.RecognizedNone, Turn: "turn-7", Disposition: promptqueue.Disposition{Delivered: true},
	})

	// Assert.
	if records := log.at("DEBUG"); len(records) != 0 {
		t.Fatalf("records = %+v, want none: nothing was handed to a page", records)
	}
}

func TestSubmitPromptRefusesANonPositiveSubmitInstant(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	_, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(stampedSubmit(0)))

	// Assert.
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}
