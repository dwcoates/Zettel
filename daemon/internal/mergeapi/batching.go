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
	Merges []RefusedBatchMerge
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
	// BatchTesting: its merges are brought together and tested, or land.
	BatchStageTesting BatchStage = iota + 1
	// BatchResolvingConflicts: a conflict of one of its merges is resolved.
	BatchStageResolvingConflicts
	// BatchFixingTests: the tests it failed are fixed, or wait to be.
	BatchStageFixingTests
	// BatchLanded: it landed; its deploy is checked and its merges conclude.
	BatchStageLanded
	// BatchWaiting: nothing of it is at work, and it waits for the head.
	BatchStageWaiting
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
	// Repairing are the batches behind the one at the head: at BatchFixingTests
	// while one's tests are fixed, and at BatchWaiting otherwise.
	Repairing []BatchStatus
}

// BatchStatus is one batch as the status answers it.
type BatchStatus struct {
	Merges []string
	Why    string
	Stage  BatchStage
	// Mediator names the workspace that repairs the batch, empty for the merge
	// queue lead.
	Mediator string
	// Resolving names the merge whose conflict is resolved, at
	// BatchResolvingConflicts; Landed is the commit it landed as, at BatchLanded.
	Resolving, Landed string
	// Passed is, at BatchWaiting at the head, whether its tests passed: only its
	// landing waits.
	Passed bool
}
