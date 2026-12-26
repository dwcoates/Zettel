package merge

import (
	"context"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

// WHAT A MERGE ASKS OF THE PROMPT QUEUE AND THE VIEWS, each as the few methods
// it calls, so this package links none of their code and a change to how they
// deliver or draw reruns none of its tests (daemon/components.json, "apart").

// PromptQueue is the one delivery path for prompts (promptqueue.Queue).
type PromptQueue interface {
	// Submit delivers a brief, or a displaced turn's prompt back.
	Submit(ctx context.Context, sub promptapi.Submission) (promptapi.Disposition, error)
	// Supersede retires a held brief a newer one says everything of, and
	// answers whether it was retired.
	Supersede(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error)
	// ClaimDisplacedTurn takes a displaced turn's mark exclusively, and answers
	// whether this caller took it.
	ClaimDisplacedTurn(ctx context.Context, ws ids.WorkspaceID, turn, resubmittedAs ids.TurnID) (bool, error)
	// OnLeaseChanged re-evaluates every hold against the workspace's lease.
	OnLeaseChanged(ws ids.WorkspaceID)
	// FlushHeld sends every held prompt to join the running turn.
	FlushHeld(ctx context.Context, ws ids.WorkspaceID) error
	// DeliverHeld delivers the next held entry when nothing runs.
	DeliverHeld(ctx context.Context, ws ids.WorkspaceID) error
}

// Feed carries the merge bubble's rows (feed.Resolver).
type Feed interface {
	// SetOutputAddress installs the address the merge's own turns are drawn at;
	// nil withdraws it.
	SetOutputAddress(ws ids.WorkspaceID, addr *promptstate.OutputAddress)
	// UpsertDurable draws a row a new daemon draws again, and answers whether it
	// had to be written.
	UpsertDurable(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow) bool
	// UpsertDurablePinned is UpsertDurable for a row pinned to its feed's bottom.
	UpsertDurablePinned(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow) bool
	// SetMergeFold folds or unfolds a merge bubble's head row.
	SetMergeFold(ws ids.WorkspaceID, id *frontendv1.FeedId, folded bool) mergefacts.MergeFoldOutcome
}

// Footer draws a workspace's merge in its footer (footer.Resolver).
type Footer interface {
	SetMerge(ws ids.WorkspaceID, facts mergefacts.MergeFacts)
}

// Sidebar draws the merges and their queues in the roster (sidebar.Resolver).
// The orchestrator is the one caller of the three queue methods, each of which
// installs what it states WHOLE.
type Sidebar interface {
	SetMerge(ws ids.WorkspaceID, facts mergefacts.MergeFacts)
	SetMergeQueue(repo mergestate.RepoKey, queue mergeapi.MergeQueue)
	SetGithubQueue(entries []mergeapi.GithubQueueEntry)
	SetOffQueue(entries []mergeapi.OffQueueEntry)
}
