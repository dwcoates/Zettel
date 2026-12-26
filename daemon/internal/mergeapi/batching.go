package mergeapi

import (
	"time"
)

const (
	// ArmBatchRefused refuses the lead's word on a batch
	// (UpdateMergeQueueError.batch_refused); its why is in BatchRefusal.
	ArmBatchRefused = "batch_refused"
)

// BatchRefusal is why the lead's word on a batch was refused: exactly one of
// its members is set. It is carried in RefusalError.Fields under
// BatchRefusalField.
type BatchRefusal struct {
	NotAsked bool
	// Name is why the mediator's name cannot be taken.
	Name string
	// Closed is why the batch takes no more merges.
	Closed string
	// Waiting is a waiting batch that can take the merges a new one was asked of.
	Waiting *WaitingBatch
	// TooMany names the batches that stand, as many as may.
	TooMany []string
	Merges  []RefusedBatchMerge
}

// WaitingBatch is a batch that can take merges a new one was asked of.
type WaitingBatch struct {
	// Batch is its name, Merges the merges it can take, and Room how many more it
	// takes.
	Batch  string
	Merges []string
	Room   int
}

// BatchRefusalField names the refusal's place in RefusalError.Fields.
const BatchRefusalField = "batch"

// RefusedBatchMerge is one merge a choice got wrong.
type RefusedBatchMerge struct {
	Name, Why string
	// Closest are the names nearest to a name no merge has.
	Closest []string
}

// BatchStage is where a batch stands, as the status and the sidebar say it.
type BatchStage int

const (
	// BatchStageTesting: at the head, its merges are brought together and tested, or land.
	BatchStageTesting BatchStage = iota + 1
	// BatchStageResolvingConflicts: a conflict of one of its merges is resolved.
	BatchStageResolvingConflicts
	// BatchStageFixingTests: the tests it failed are fixed, or wait to be.
	BatchStageFixingTests
	// BatchStageLanded: it landed; its deploy is checked and its merges conclude.
	BatchStageLanded
	// BatchStageWaiting: nothing of it is at work. It waits for the head, or, at
	// the head, for its last deploy. Only a waiting batch takes more merges.
	BatchStageWaiting
	// BatchStageRebasing: its merges are rebased behind the head.
	BatchStageRebasing
)

// BatchingStatus is a queue's batching mode as its status answers it.
type BatchingStatus struct {
	On bool
	// AskedAt is when the lead was last asked for a batch it has not chosen,
	// zero when none is asked for.
	AskedAt time.Time
	// Unanswered is whether the lead chose none though it was asked twice.
	Unanswered bool
	// Batch is the batch at the head, or the last one that landed while none is;
	// nil for neither.
	Batch *BatchStatus
	// Repairing are the batches behind the one at the head.
	Repairing []BatchStatus
}

// BatchStatus is one batch as the status answers it.
type BatchStatus struct {
	Merges []string
	Why    string
	Stage  BatchStage
	// Mediator is what the batch goes by, the name of the workspace that repairs it:
	// its mediator, or a batch of one's own merge. Empty for the merge queue lead.
	Mediator string
	// Resolving names the merge whose conflict is resolved, at
	// BatchStageResolvingConflicts; Landed is the commit it landed as, at
	// BatchStageLanded.
	Resolving, Landed string
	// Passed is, at BatchStageWaiting at the head, whether its tests passed: only its
	// landing waits.
	Passed bool
}
