package prompthandler

import (
	"context"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptapi"
	frontendv1 "zettel/proto/frontend/v1"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// Feed is what the panel calls of the feed (feed.Resolver).
type Feed interface {
	// UpsertCommandPanel mints a NON-DURABLE root-feed row carrying a
	// recognized command's panel. Its FeedId comes from (workspace, the
	// per-workspace monotonically increasing synthesized sequence), so a
	// re-push upserts rather than duplicating. Resolver memory only: never
	// stored, never replayed after a restart, and never in a page.
	UpsertCommandPanel(ws ids.WorkspaceID, panel *frontendv1.FeedCommandPanel) *frontendv1.FeedId
	// UpsertCommandRefused mints a NON-DURABLE root-feed refusal card for a
	// recognized-but-unsupported command. command is the literal as typed,
	// reason is the daemon's composed sentence, and addSupport requests the
	// "engineer support for it" offer marker. Same id minting and the same
	// non-durability as UpsertCommandPanel.
	UpsertCommandRefused(ws ids.WorkspaceID, command string, reason string, addSupport bool) *frontendv1.FeedId
	// ClaimIngress names the turn the entry KEY is being submitted as, BEFORE
	// the queue sees the submission. The held section drops the entry in the
	// same publication that draws that turn as a held prompt or a prompt row.
	ClaimIngress(ws ids.WorkspaceID, key string, turn ids.TurnID)
}

// Queue is what the prompt handler calls of the prompt queue
// (promptqueue.Queue).
type Queue interface {
	// Submit runs one submission through recognition-free delivery: the lease
	// policy, the classifier, the hold decision, and the shim call. The
	// disposition is the answer.
	Submit(ctx context.Context, sub promptapi.Submission) (promptapi.Disposition, error)
	// SubmitSessionAct sends a session act down the same path.
	SubmitSessionAct(ctx context.Context, ws ids.WorkspaceID, act promptapi.Act) error
}
