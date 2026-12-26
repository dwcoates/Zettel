package mergestate

import (
	"fmt"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/sessionstate"
)

// MergeLedgerEntry is one workspace's merge-lease ledger row: the lease and
// every tab interval recorded under it.
type MergeLedgerEntry struct {
	Workspace ids.WorkspaceID
	Lease     ids.LeaseID
	// Intervals are the rounds recorded under that lease, in order.
	Intervals []sessionstate.TabInterval
	// OpenedAt is when the ledger was opened.
	OpenedAt time.Time
}

// RepoKey identifies one repository's merge queue: the TARGET repository's
// canonical common dir. It is a path rather than a RepoID because the queue is
// keyed by what a merge lands in, which the orchestrator knows before it knows
// any workspace's registered repository.
type RepoKey string

// MergeQueueState is where one queue entry stands.
type MergeQueueState int

// The merge queue states.
const (
	// MergeQueued is waiting for its repository's turn.
	MergeQueued MergeQueueState = iota
	// MergeAdmitted is the entry the orchestrator is running now.
	MergeAdmitted
	// MergeRequested is a merge RECORDED but not yet in line: the turn that
	// asked for it has not ended. It is durable so a daemon exit before that
	// turn's end does not lose the request, and it is in nobody's line and on
	// no client until it is queued.
	MergeRequested
	// MergeRemediating is a merge that STEPPED ASIDE out of line (owner
	// rulings, 2026-10-31 and 2026-11-11) for the repair its Aside names:
	// holding that repair's slot or awaiting it, and put back in line -- at
	// the first waiting place, never ahead of a merge being worked on -- once
	// its repair ends.
	MergeRemediating
)

// MergeMove is which way a one-place move takes a waiting merge in its queue
// (zettel.v1.UpdateMergeQueueRequest's move_up and move_down arms).
type MergeMove int

// The one-place moves. The zero value is no move, so a move left unset is
// refused rather than read as one of them.
const (
	// MergeMoveUp moves a waiting merge one place toward the front.
	MergeMoveUp MergeMove = iota + 1
	// MergeMoveDown moves a waiting merge one place toward the back.
	MergeMoveDown
)

// String names the move in log records.
func (m MergeMove) String() string {
	switch m {
	case MergeMoveUp:
		return "up"
	case MergeMoveDown:
		return "down"
	}
	return fmt.Sprintf("MergeMove(%d)", int(m))
}

// Valid reports whether the move is one of the declared moves.
func (m MergeMove) Valid() bool {
	return m == MergeMoveUp || m == MergeMoveDown
}

// MergeMoveOutcome is what one one-place move (MoveMerge) did: moved the
// merge, or left it where it stands for Result's cause. A move that moved
// nothing is never reported as a move (2026-11-20: a move up answered
// success twice while its merge stayed fourth, behind admitted entries).
type MergeMoveOutcome struct {
	// Result is whether the merge moved, and if not, why.
	Result MergeMoveResult
	// Blocker is the admitted entry directly on the side the merge moved
	// toward, set for MergeMoveBlockedByAdmitted alone.
	Blocker ids.WorkspaceID
}

// Moved reports whether the move moved the merge.
func (o MergeMoveOutcome) Moved() bool {
	return o.Result == MergeMoved
}

// MergeMoveResult is how a one-place move ended. The zero value is no
// result, so an outcome left unset is never read as one of them.
type MergeMoveResult int

// The results of a one-place move.
const (
	// MergeMoved is a move that traded places with the nearest waiting merge
	// on that side.
	MergeMoved MergeMoveResult = iota + 1
	// MergeMoveNotWaiting leaves a merge that is not waiting in line: it
	// runs, is only requested, or stands out of line for a repair.
	MergeMoveNotWaiting
	// MergeMoveAtEdge leaves a merge with no entry in line on that side.
	MergeMoveAtEdge
	// MergeMoveBlockedByAdmitted leaves a merge every entry on whose side is
	// admitted: no waiting merge stands there to trade places with.
	MergeMoveBlockedByAdmitted
)

// String names the result in log records.
func (r MergeMoveResult) String() string {
	switch r {
	case MergeMoved:
		return "moved"
	case MergeMoveNotWaiting:
		return "not_waiting"
	case MergeMoveAtEdge:
		return "at_edge"
	case MergeMoveBlockedByAdmitted:
		return "blocked_by_admitted"
	}
	return fmt.Sprintf("MergeMoveResult(%d)", int(r))
}

// MergeSide is which side of its anchor a move to a place puts a waiting
// merge (zettel.v1.UpdateMergeQueueMoveTo.place).
type MergeSide int

// The sides. The zero value is no side, so a side left unset is refused
// rather than read as one of them.
const (
	// MergeSideAheadOf puts the merge directly ahead of its anchor.
	MergeSideAheadOf MergeSide = iota + 1
	// MergeSideBehind puts the merge directly behind its anchor.
	MergeSideBehind
)

// String names the side in log records.
func (m MergeSide) String() string {
	switch m {
	case MergeSideAheadOf:
		return "ahead_of"
	case MergeSideBehind:
		return "behind"
	}
	return fmt.Sprintf("MergeSide(%d)", int(m))
}

// Valid reports whether the side is one of the declared sides.
func (m MergeSide) Valid() bool {
	return m == MergeSideAheadOf || m == MergeSideBehind
}

// MergePlace is where a move puts a waiting merge among the merges waiting on
// its queue (zettel.v1.UpdateMergeQueueMove.place). Kind says which place;
// Anchor is read only for MergePlaceBehind and Index only for MergePlaceIndex.
type MergePlace struct {
	// Kind is which place.
	Kind MergePlaceKind
	// Anchor is the merge in line to go directly behind (MergePlaceBehind).
	Anchor ids.WorkspaceID
	// Index is the 0-based waiting place (MergePlaceIndex).
	Index int
}

// MergePlaceKind is which place a move puts a waiting merge on.
type MergePlaceKind int

// The places. The zero value is no place, so a place left unset is refused
// rather than read as one of them.
const (
	// MergePlaceFront is the head of the waiting line.
	MergePlaceFront MergePlaceKind = iota + 1
	// MergePlaceBack is the back of the waiting line.
	MergePlaceBack
	// MergePlaceBehind is directly behind a merge in line, waiting or running.
	MergePlaceBehind
	// MergePlaceIndex is a numbered waiting place, counted from 0.
	MergePlaceIndex
)

// String names the place in log records.
func (k MergePlaceKind) String() string {
	switch k {
	case MergePlaceFront:
		return "front"
	case MergePlaceBack:
		return "back"
	case MergePlaceBehind:
		return "behind"
	case MergePlaceIndex:
		return "index"
	}
	return fmt.Sprintf("MergePlaceKind(%d)", int(k))
}

// Valid reports whether the kind is one of the declared places.
func (k MergePlaceKind) Valid() bool {
	return k >= MergePlaceFront && k <= MergePlaceIndex
}

// MergeSourceKind is WHAT a merge lands: the requesting workspace's own
// branch, another workspace's, or a branch that is no workspace.
type MergeSourceKind int

// The merge sources. The zero value is the requester's own branch, which is
// what every row a build before sources existed recorded.
const (
	// MergeSourceOwnBranch is the requesting workspace's own branch.
	MergeSourceOwnBranch MergeSourceKind = iota
	// MergeSourceWorkspace is another open workspace's branch.
	MergeSourceWorkspace
	// MergeSourceBranch is a branch that is no workspace.
	MergeSourceBranch
	// The fourth value (3), the requester's own branch already merged
	// upstream, is RETIRED with the merged-upstream finish: finishing always
	// runs the repository's deploy. A row carrying it fails validation.
)

// ClosesRequester reports whether a landed merge of this source closes the
// workspace that asked for it, which is exactly when keeping that workspace
// open means anything.
func (k MergeSourceKind) ClosesRequester() bool {
	return k == MergeSourceOwnBranch
}

// MergeSource is one merge's source, stored with its queue entry so a restart
// runs the merge that was asked for.
type MergeSource struct {
	// Kind is the source's arm.
	Kind MergeSourceKind
	// KeepOpen keeps the requester open once its own branch lands. Only the
	// own-branch source carries it.
	KeepOpen bool
	// Workspace is the other workspace, for MergeSourceWorkspace only.
	Workspace ids.WorkspaceID
	// Branch is the branch's name: the named branch for MergeSourceBranch, and
	// the branch checked out in the workspace's worktree when the request was
	// made for every other arm (empty on a request an earlier build recorded).
	Branch string
	// Front puts the merge at the FRONT of its queue when it is put in line
	// (QueueMerge): ahead of every merge still waiting, never ahead of the one
	// already running. Any arm may ask for it; a hotfix that must land before
	// the work already waiting is what it is for.
	Front bool
	// Behind puts the merge DIRECTLY BEHIND the named merge (by its queue
	// workspace) when it is put in line, instead of at the back or the front;
	// "" places it by Front. It takes its neighbor's front mark, so a front
	// merge never ends up behind an ordinary one: behind the running merge it
	// is the first in line, marked front; behind a waiting merge it takes
	// that merge's mark. A merge that has left the line by then left its
	// place at the head of the waiting line, which is where this merge goes.
	// Only a REQUEST carries it: the ask is spent once the merge is placed.
	// The wait it asks for is not: the request records it as the entry's
	// WaitsOn, which stands until the merge ahead leaves the queue.
	Behind ids.WorkspaceID
	// BehindName is the name the request placed the merge behind, as the
	// queue listed it then (merge.Request.PlaceBehind): the name a held or
	// failed merge's records and sentences give its anchor. Set exactly when
	// Behind is, and only on a request.
	BehindName string
	// Version is what the request said about Zettel's version
	// (zettel.v1.FinishWorkspaceLand.version_increment), nil when it said
	// nothing. A landing is versioned or not by where it lands, never by this.
	Version *VersionIncrement
	// ProfileGate profiles the merge's test gate
	// (zettel.v1.FinishWorkspaceRequest.profile_gate, or a one-shot's own,
	// LandingEffects.ProfileGate): the gate runs its tests with testrun's
	// --profile.
	ProfileGate bool
}

// LandingEffects are what a ONE-SHOT does once its own branch lands, beyond
// landing it, fixed when it was created (zettel.v1.CreateWorkspaceOneShot):
// its creator decided them, never the one-shot. A workspace created with none
// records nil.
type LandingEffects struct {
	// CloseAfter is another workspace closed once the one-shot lands
	// (zettel.v1.CreateWorkspaceOneShot.close_after), empty for none.
	// Never the one-shot itself or its requester.
	CloseAfter ids.WorkspaceID
	// CleanupDir is the worktree that had the one-shot's source branch checked
	// out when it was created, removed once the one-shot lands
	// (zettel.v1.CreateWorkspaceOneShot.cleanup_source_worktree); empty
	// when none was asked for or none qualified (a registered workspace's,
	// the requester's, the main worktree).
	CleanupDir string
	// CompactRequester compacts the requesting workspace's conversation once
	// the one-shot lands
	// (zettel.v1.CreateWorkspaceOneShot.compact_requester_after).
	CompactRequester bool
	// ProfileGate profiles the one-shot's merge test gate
	// (zettel.v1.CreateWorkspaceOneShot.profile_gate).
	ProfileGate bool
}

// Zero reports whether the effects do nothing beyond the landing.
func (e LandingEffects) Zero() bool { return e == LandingEffects{} }

// MergeQueueEntry is one workspace's place in its repository's merge queue. The
// queue is DURABLE so a restart re-enqueues exactly what was waiting, in the
// order it was waiting in.
type MergeQueueEntry struct {
	// Repo is the queue's repository key.
	Repo RepoKey
	// Workspace is the workspace whose merge is queued.
	Workspace ids.WorkspaceID
	// Position is the entry's one-based place in the queue's order.
	Position int
	// State is where the entry stands.
	State MergeQueueState
	// Source is what the merge lands.
	Source MergeSource
	// EnqueuedAt is when it joined the queue.
	EnqueuedAt time.Time
	// Ledger is the merge bubble's ledger identity, written when the merge
	// was put in line; empty while it is only requested, and on a row an
	// earlier build queued.
	Ledger ids.LeaseID
	// Slot is the place the entry holds (MergeSlot), and SlotSince the
	// moment it took it: written in the same store write that moved it there,
	// so a restart or a handover reads the same moment. The roster's clock for
	// every active slot ticks from SlotSince.
	Slot      MergeSlot
	SlotSince time.Time
	// ColdGated reports that the entry's workspace stands at its cold gate
	// (mergecoldgate.go): the entry keeps its place in line and is skipped,
	// never admitted, until the gate is passed.
	ColdGated bool
	// Disabled reports that the entry's workspace is disabled, read from the
	// workspace's own record: the entry keeps its place in line and is skipped,
	// never admitted, until the workspace is enabled (merge/disabled.go).
	Disabled bool
	// Clock is how long the merge has been active, or has waited
	// (MergeClock): stamped in the same store write that changed its slot or
	// state, so a restart or a handover reads the same clock.
	Clock MergeClock
	// Aside is the repair a remediating entry is out of line for, and so
	// the repair slot it holds or awaits; MergeAsideNone for every other
	// entry.
	Aside MergeAside
	// WaitsOn is the merge this one was placed behind (MergeSource.Behind),
	// recorded with the request and kept for the entry's life, and
	// WaitsOnName the name it was placed behind by. "" for a merge placed by
	// the front mark or at the back.
	WaitsOn     ids.WorkspaceID
	WaitsOnName string
	// WaitsOnLeft is the cause WaitsOn's merge left the queue for, written in
	// the transaction that removed it (settleWaitsOn): "" while it still
	// stands, MergeLeftLanded once it landed, and any other cause when it
	// left without landing. WaitsOn's merge coming back, requeued or asked for
	// again, takes such a cause back (resumeWaitsOn): it stands in the queue.
	WaitsOnLeft string
	// Resolved is the rebase the merge's own conflict repair worked on, left
	// standing in its worktree for the merge to continue
	// (mergeresolvedrebase.go); nil when the merge has none.
	Resolved *ResolvedRebase
	// CloseAfter is the other workspace the merge's one-shot was created to
	// close once it lands (LandingEffects.CloseAfter), "" for none.
	// CloseAfterName is its name, "" for one with no record, and
	// CloseAfterFinished reports that it has finished already, so the landing
	// closes nothing of it. All are read from the workspaces' own records with
	// the entry, never stored on it.
	CloseAfter         ids.WorkspaceID
	CloseAfterName     string
	CloseAfterFinished bool
}

// Closes answers every workspace the merge's landing closes (MergeSource.Closes),
// one already finished among them.
func (e MergeQueueEntry) Closes() []ids.WorkspaceID {
	return e.Source.Closes(e.Workspace, &LandingEffects{CloseAfter: e.CloseAfter})
}

// Touches answers every workspace whose files or session the merge changes:
// its own first, whatever becomes of it at the landing, then each other one
// the landing closes, less a CloseAfter that has finished already.
func (e MergeQueueEntry) Touches() []ids.WorkspaceID {
	out := []ids.WorkspaceID{e.Workspace}
	for _, ws := range e.Closes() {
		if ws != e.Workspace && !(ws == e.CloseAfter && e.CloseAfterFinished) {
			out = append(out, ws)
		}
	}
	return out
}

// MergeLeftLanded is the removal cause of a merge that landed, the one cause
// that releases the merges placed behind it rather than failing them.
const MergeLeftLanded = "merged"

// MergeLeftWorkspaceClosed is the removal cause of a merge whose workspace was
// closed (killed, nuked) under it: the close is the merge's explicit end, so
// it keeps no request off the queue.
const MergeLeftWorkspaceClosed = "workspace_closed"

// EndsRequest reports whether a merge that leaves its queue for CAUSE ends its
// request rather than keeping it off the queue (offqueue.go): a landing, its
// workspace's close, or a removal only to be put straight back in line
// (MergeLeftToReturn), which must never leave a second copy of the request
// behind. Every other cause keeps it.
func EndsRequest(cause string) bool {
	return cause == MergeLeftLanded || cause == MergeLeftWorkspaceClosed || cause == MergeLeftToReturn
}

// MergeLeftToReturn is the removal cause of a merge a restart takes out of
// line only to put straight back in it under the same workspace: no
// departure, so the merges placed behind it keep waiting on it.
const MergeLeftToReturn = "restart_resume"

// HeldBehind reports whether the entry waits on a merge ahead of it that
// still stands in the queue: such an entry is neither admitted, nor picked,
// nor chained until that merge leaves (merge.nextInLine).
func (e MergeQueueEntry) HeldBehind() bool {
	return e.WaitsOn != "" && e.WaitsOnLeft == ""
}

// AheadFailed reports whether the merge this entry waits on left the queue
// without landing, so this entry fails too.
func (e MergeQueueEntry) AheadFailed() bool {
	return e.WaitsOnLeft != "" && e.WaitsOnLeft != MergeLeftLanded
}

// AheadLanded reports whether the merge this entry waits on has landed.
func (e MergeQueueEntry) AheadLanded() bool {
	return e.WaitsOnLeft == MergeLeftLanded
}

// MergeLeftAheadDidNotLand is the removal cause of a merge whose merge ahead
// left the queue without landing. The store removes an entry for it only while
// the entry still records that (AheadFailed), else ErrMergeAheadReturned.
const MergeLeftAheadDidNotLand = "ahead_did_not_land"
