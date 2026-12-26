package workspace

import (
	"context"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergeapi"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// MergeQueue is the merge queue of every repository (merge.Orchestrator).
type MergeQueue interface {
	// ResumeOwnPause resumes the one queue SCOPE names only when the pause
	// standing on it is workspace WS's own AND was made to land a change,
	// answering whether it did: the queue bypass holder lets its own landing
	// pause through at its turn's end, and never a pause the owner asked for,
	// the user's, the host's, or another workspace's.
	ResumeOwnPause(ctx context.Context, scope mergeapi.RepositoryScope, ws ids.WorkspaceID) (bool, error)
	// ProductionStandings answers, for every registered repository that
	// checks its production, whether its checks are paused and its
	// repository lead: what the topbar's production-checks chips draw.
	// One pass covers every repository, so a pass naming many workspaces
	// resolves the repositories once.
	ProductionStandings(ctx context.Context) (map[ids.RepoID]mergeapi.ProductionStanding, error)
	// Evict removes a workspace's merge from the queue. A merge that is
	// already RUNNING is ABANDONED: it is ended through the one release path,
	// which gives back its lease, its queue entry, its ledger interval and its
	// repository's slot, and the call returns once that is done.
	Evict(ctx context.Context, ws ids.WorkspaceID) error
	// DropForForcedFinish is Evict for a workspace the user is closing over
	// its own merge (CauseForcedFinish): nobody is told, and the session its
	// wait parked is not brought back up.
	DropForForcedFinish(ctx context.Context, ws ids.WorkspaceID) error
	// Discard ends a request standing off its queue without landing it
	// (offqueue.go): only the request goes.
	Discard(ctx context.Context, ws ids.WorkspaceID) error
	// Relabel is told WS was renamed: every queue WS stands in is
	// republished, so its entry's label and the line naming the merge ahead
	// read the new name. A workspace on no queue is no change.
	Relabel(ctx context.Context, ws ids.WorkspaceID) error
	// OnInterrupt raises the merge-queue question in the PINNED bubble of a
	// workspace whose sync merge is queued, answering whether it did. It
	// changes nothing on the queue.
	OnInterrupt(ctx context.Context, ws ids.WorkspaceID) bool
	// OnWorkspaceFinished settles what WS's delivered or abandoned finish
	// ended: its dropped off-queue request is republished, and a merge queue
	// lead's check is settled (a fix not yet deploying escalated, a finish not
	// yet deploying ended, an escalation released).
	OnWorkspaceFinished(ctx context.Context, ws ids.WorkspaceID)
	// DisabledChanged is told WS was disabled or enabled, already recorded: a
	// disabled workspace's merge keeps its place in line, skipped until it is
	// enabled (disabled.go). It returns at once.
	DisabledChanged(ws ids.WorkspaceID, disabled bool)
	// OnBacklogged is told WS was backlogged: a merge standing at its cold gate
	// leaves its queue (CauseBackloggedAtColdGate). It returns at once.
	OnBacklogged(ws ids.WorkspaceID)
	// WorkspaceLinksChanged draws again the heads of WS's merges once WS's
	// links changed: a merge's target
	// opens the pull request the workspace owns
	// (frontend.v1.FeedMergeBranchLineTarget.pull_request), which a finish
	// hook stores mid-merge.
	WorkspaceLinksChanged(ws ids.WorkspaceID)
	// Facts reports a workspace's merge facts for the footer and the roster;
	// the bool is false when the workspace has no merge.
	Facts(ws ids.WorkspaceID) (mergeapi.MergeFacts, bool)
	// RetireConcluded retires a CONCLUDED merge's standing state (failed or
	// merged) once the workspace has moved on -- the queue accepted a
	// submission of its own. A merge that is queued or running is untouched.
	RetireConcluded(ctx context.Context, ws ids.WorkspaceID)
	// SuspendForRestart brings a workspace's merge to a stopping point for a
	// RestartWorkspace, exactly as a transfer does, and stops this daemon
	// admitting any merge of it until ResumeAfterRestart. A merge that is
	// still waiting for the workspace to fall free is suspended the same way.
	SuspendForRestart(ctx context.Context, ws ids.WorkspaceID) error
	// ResumeAfterRestart takes the workspace's merges back from their durable
	// rows once the restart's bounce has finished, whatever its outcome: a
	// merge that was waiting waits again on the fresh session. A workspace a
	// transfer took meanwhile stays the transfer's.
	ResumeAfterRestart(ctx context.Context, ws ids.WorkspaceID) error
}
