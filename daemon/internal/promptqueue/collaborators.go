package promptqueue

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/viewapi"
	conversationv1 "zettel/proto/conversation/v1"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// Sidebar is the roster (sidebar.Resolver).
type Sidebar interface {
	// SetTurn installs the accepted turn, nil when none is in flight. It is
	// what raises `submitting` the instant StartTurn is accepted, and what
	// tells a `/clear` and a compaction apart from an ordinary prompt — the
	// three draw different dots and only the daemon knows which act it sent.
	SetTurn(ws ids.WorkspaceID, turn *viewapi.TurnStarted)
	// AckTurn records that the SHIM has taken the turn, which is what ends the
	// row's `submitting` window. The shim's answer to StartTurn is the ack; a
	// turn that then produces no activity at all still leaves `submitting`,
	// which names a window that is over.
	AckTurn(ws ids.WorkspaceID)
	// SetTurnEnded installs how the last turn ended, which is what tells
	// `done`, `interrupted` and `turn_failed` apart. No agent terminal states it: a user interrupt
	// is a DAEMON fact, so the roster is told directly.
	SetTurnEnded(ws ids.WorkspaceID, how promptstate.TurnClose)
}

// Feed is what the queue calls of the feed (feed.Resolver).
type Feed interface {
	// OutputAddress answers a copy of the address standing for one
	// workspace, nil when none stands. The prompt queue reads it as it
	// records a turn the lease holder started.
	OutputAddress(ws ids.WorkspaceID) *promptstate.OutputAddress
	// HandTurn hands over what a turn's record says of its drawing: the address
	// it draws at and the workspace whose agent sent it. It is the ONE way a
	// turn's record reaches the feed from outside, so a caller cannot hand one
	// fact and forget the other.
	HandTurn(t promptstate.Turn)
	// DrawAcceptedPrompt draws an accepted prompt's row at the address its turn
	// draws at (HandTurn), the instant the prompt queue accepts it.
	DrawAcceptedPrompt(ws ids.WorkspaceID, turn ids.TurnID, origin conversationv1.PromptOrigin, said *conversationv1.UserSaid)
	// OnClearReceived draws a /clear's cleared divider the moment the daemon
	// accepts it, BEFORE the shim round-trip: the red bar and the cleared feed
	// appear instantly, and the shim's later ContextCut confirms the same row in
	// place with its "context cleared" subtext. It also registers the turn as a
	// directive so it draws no user-prompt bubble and its terminal draws no
	// "response cut short" bubble.
	OnClearReceived(ws ids.WorkspaceID, turn ids.TurnID)
	// OnCompactReceived registers a /compact as a directive turn so it, too,
	// draws no user-prompt bubble. It draws no optimistic divider — a
	// compaction's divider carries a summary that does not exist until the shim
	// compacts.
	OnCompactReceived(ws ids.WorkspaceID, turn ids.TurnID)
	// OnContextCutAborted undoes a directive turn the shim refused before any
	// turn ran: it retires the optimistic /clear divider and forgets the turn, so
	// no phantom bar is left and the feed recovers to what it showed before.
	OnContextCutAborted(ws ids.WorkspaceID, turn ids.TurnID)
	// OnTurnClosed is THE DOOR'S FEED HALF: the prompt queue's door closed a
	// turn's durable row with this close. A turn this feed already ended (its
	// own terminal drew the ending) is left as it is; any other turn it has
	// seen opened is ended from the close, so every turn that ends has exactly
	// one ending row. See turnclosed.go.
	OnTurnClosed(ws ids.WorkspaceID, turn ids.TurnID, close promptstate.RecordedClose)
	// AnsweredSince reports whether such agent output was first drawn live
	// in the root feed at or after a moment, or the feed began watching the
	// workspace no earlier than it: whether a prompt held at that moment has
	// been followed by anything a reader sees as an answer.
	AnsweredSince(ws ids.WorkspaceID, at time.Time) bool
	// RollBackTurns removes turns from the feed for good (rollback.go). The
	// removal always happens; an error says only that recording it durably
	// failed, already logged and raised. A released workspace's turns are
	// recorded all the same (latewrites.go).
	RollBackTurns(ws ids.WorkspaceID, turns []ids.TurnID) error
	// OnPromptRetired removes every row OnPrompt drew for a prompt the store
	// retired (WatchAgentResponse.retired): the user-prompt row, or an agent
	// prompt's two ends.
	OnPromptRetired(ws ids.WorkspaceID, prompt *conversationv1.AgentPrompt)
}

// Footer is what the queue calls of the footer (footer.Resolver).
type Footer interface {
	// SetTurn installs the accepted turn, nil when no turn is in flight. It is
	// what raises `thinking · submitting` the instant StartTurn is accepted
	// and what starts the strip's clock.
	SetTurn(ws ids.WorkspaceID, turn *viewapi.TurnStarted)
	// AckTurn records that the SHIM took the turn, beside the roster's own
	// AckTurn: it ends `working · submitting`.
	AckTurn(ws ids.WorkspaceID)
	// OnSubmission is one move of a prompt's delivery before the session takes
	// it: held, classifying, interjecting or coalesced.
	OnSubmission(ws ids.WorkspaceID, sub viewapi.FooterSubmission)
	// RetryStanding reports whether the vendor is retrying the running turn's
	// call — the footer's `blocked · api_retrying`. The prompt queue reads it
	// so a prompt sent during the retry interrupts the wait instead of
	// joining a turn that cannot reach a tool boundary until the API answers.
	RetryStanding(ws ids.WorkspaceID) bool
	// VendorBlock reports the standing MID-SESSION vendor block by name —
	// auth, usage_limit, billing, vendor_error, or api_retrying — false when
	// none stands (vendorblock.go). The prompt queue reads it: while one
	// stands, a submitted prompt is held on the after-reconnect hold,
	// unclassified, and the edge on which it stops standing releases it.
	VendorBlock(ws ids.WorkspaceID) (string, bool)
	// SetInterrupting fires the waiting-interrupting status the MOMENT an
	// interrupt registers, before the real turn end arrives.
	SetInterrupting(ws ids.WorkspaceID, on bool)
	// SetTurnEnded takes the close the prompt queue's door recorded for the
	// last turn, beside the roster's own SetTurnEnded, and raises the TURN
	// FAULT that close and the turn's recorded failure resolve to
	// (ladder.ResolveTurnFault): `vendor_fault · vendor_error` or
	// `zettel_fault · turn_died`, standing until the next turn starts.
	SetTurnEnded(ws ids.WorkspaceID, how promptstate.TurnClose)
}
