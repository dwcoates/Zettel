package mergeapi

import (
	"fmt"
	"time"

	"zettel/daemon/internal/ids"
	zettelv1 "zettel/proto/zettel/v1"
)

// This file is the orchestrator's side of a merge OFF ITS QUEUE (owner
// design, 2026-11-12; wsm/offqueue.go is the store's): the merges a queue's
// status lists as having left it without landing, putting one back in line
// as itself (Requeue), ending one (Discard), and refusing an async request
// under a name such a merge holds.

// The refusal arms of a merge off its queue, spelled as the landed
// RequeueMergeError, DiscardMergeError and CreateWorkspaceError arms.
const (
	// ArmUnknownMerge refuses a requeue or discard of a workspace whose merge
	// holds no request, in line or off it.
	ArmUnknownMerge = "unknown_merge"
	// ArmStillQueued refuses a requeue or discard of a merge that stands in
	// line.
	ArmStillQueued = "still_queued"
	// ArmAmbiguousName refuses a requeue or discard by a name two or more
	// requests off their queues share.
	ArmAmbiguousName = "ambiguous_name"
	// ArmBranchGone refuses a requeue whose branch no longer exists.
	ArmBranchGone = "branch_gone"
	// ArmAlreadyLanded refuses a requeue of a merge that landed.
	ArmAlreadyLanded = "already_landed"
	// ArmWorkspaceClosed refuses a requeue of a finished workspace's merge
	// (RequeueMergeError.workspace_finished).
	ArmWorkspaceClosed = "workspace_finished"
	// ArmColdGated is DEPRECATED and never answered (2026-11-20): it refused
	// a requeue of a merge whose workspace is parked at its cold gate. Such
	// a requeue now goes in line and answers the gate by a compaction
	// (Requeue). It stays named because the protobuf still declares its arm.
	ArmColdGated = "cold_gated"
)

// OffQueueCauses maps every cause a request is kept off its queue for onto
// its arm of zettel.v1.MergeQueueStatusOffQueueCause. It is the ONE
// mapping, read by the status, the sidebar and the async-name refusal alike.
// CauseWorkspaceClosed has none: a closed workspace keeps no request.
var OffQueueCauses = map[string]func() *zettelv1.MergeQueueStatusOffQueueCause{
	string(CauseUserDrop): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_Evicted{Evicted: &zettelv1.MergeQueueStatusOffQueueCauseEvicted{}}}
	},
	string(CauseUserDequeue): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_Dequeued{Dequeued: &zettelv1.MergeQueueStatusOffQueueCauseDequeued{}}}
	},
	// A FORCED FINISH'S DROP READS AS AN EVICTION: the user took the merge off.
	// Its record goes with the finish, and stands only when the finish then
	// failed, for the user to requeue.
	string(CauseForcedFinish): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_Evicted{Evicted: &zettelv1.MergeQueueStatusOffQueueCauseEvicted{}}}
	},
	// A STEP ASIDE FOR A PROMPT READS AS A DEQUEUE: the request left its
	// line at the workspace's own instance, and the protobuf declares no arm
	// of its own for it (the store keeps the distinct cause).
	string(CausePromptStepAside): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_Dequeued{Dequeued: &zettelv1.MergeQueueStatusOffQueueCauseDequeued{}}}
	},
	CauseFailed: func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_Failed{Failed: &zettelv1.MergeQueueStatusOffQueueCauseFailed{}}}
	},
	CauseRestartFailed: func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_RestartFailed{RestartFailed: &zettelv1.MergeQueueStatusOffQueueCauseRestartFailed{}}}
	},
	string(CauseDaemonShutdown): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_DaemonShutdown{DaemonShutdown: &zettelv1.MergeQueueStatusOffQueueCauseDaemonShutdown{}}}
	},

	CauseFinishFailed: func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_FinishFailed{FinishFailed: &zettelv1.MergeQueueStatusOffQueueCauseFinishFailed{}}}
	},
	// A REQUEST THAT FAILED BEFORE IT WAS IN LINE reads as a failure: the
	// protobuf declares no arm of its own for it (the store keeps the
	// distinct cause).
	CauseEnqueueFailed: func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_Failed{Failed: &zettelv1.MergeQueueStatusOffQueueCauseFailed{}}}
	},
	string(CauseAheadDidNotLand): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_AheadDidNotLand{AheadDidNotLand: &zettelv1.MergeQueueStatusOffQueueCauseAheadDidNotLand{}}}
	},
	string(CauseBackloggedAtColdGate): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_BackloggedAtColdGate{BackloggedAtColdGate: &zettelv1.MergeQueueStatusOffQueueCauseBackloggedAtColdGate{}}}
	},
	string(CauseBatchDropped): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_DroppedFromBatch{DroppedFromBatch: &zettelv1.MergeQueueStatusOffQueueCauseDroppedFromBatch{}}}
	},
	string(CauseAgentGaveUp): func() *zettelv1.MergeQueueStatusOffQueueCause {
		return &zettelv1.MergeQueueStatusOffQueueCause{Cause: &zettelv1.MergeQueueStatusOffQueueCause_GaveUp{GaveUp: &zettelv1.MergeQueueStatusOffQueueCauseGaveUp{}}}
	},
}

// OffQueueCause answers CAUSE's arm of zettel.v1
// .MergeQueueStatusOffQueueCause. A cause no exit declares is a defect in the
// exit that wrote it, and panics: the store keeps only causes the queue
// spells (wsm.leaveQueueInTx).
func OffQueueCause(cause string) *zettelv1.MergeQueueStatusOffQueueCause {
	build, declared := OffQueueCauses[cause]
	if !declared {
		panic(fmt.Sprintf("merge: a request stands off its queue for the undeclared cause %q", cause))
	}
	return build()
}

// OffQueueMember is one merge standing off its queue, as the status and the
// sidebar list it.
type OffQueueMember struct {
	// Workspace is the merge's workspace: the one landing its own branch, or
	// an async merge's merge workspace.
	Workspace ids.WorkspaceID
	// Name is that workspace's name, which the merge was listed under in
	// line.
	Name string
	// Branch is the branch the request lands.
	Branch string
	// Cause is why it left its queue.
	Cause string
	// LeftAt is when it left.
	LeftAt time.Time
}

// Requeue is one request to put a merge off its queue back in line.
type Requeue struct {
	// Workspace is the merge's workspace.
	Workspace ids.WorkspaceID
	// Front places it at the front; PlaceBehind, when set, directly behind
	// the merge of that name. Neither places it at the back.
	Front       bool
	PlaceBehind string
	// Model, when set, is the model the merge's session resumes under,
	// recorded in the requeue's own store write. The caller checked it
	// against the login's catalog.
	Model string
	// By is who asked, and Asker the asking workspace when an agent did.
	By    Requester
	Asker ids.WorkspaceID
}

// Requeued is what a requeue answers: the merge's one-based place in line,
// and false for it when the daemon is draining (the request is recorded and
// joins the line at the next boot).
type Requeued struct {
	Position int
	InLine   bool
}
