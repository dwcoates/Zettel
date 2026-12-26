package mergeapi

import (
	"time"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// The facts the merge queue summary (zettel.v1.GetMergeQueueSummary) is
// composed from, beyond what the queue's status already answers: the pause's
// record, the deploy hold, each merge's place marks, and the active merge's
// repairs and version. Everything is read in one pass per queue, and the text
// itself is composed in queuesummary, the one place that writes it.

// SummaryEntry is one merge of a queue as the summary tells it.
type SummaryEntry struct {
	// Member is the merge as the queue's status lists it.
	Member QueueMember
	// Out reports a merge out of line for a repair.
	Out bool
	// EnqueuedAt is when it joined the queue.
	EnqueuedAt time.Time
	// ColdGated reports that its workspace stands at its cold gate.
	ColdGated bool
	// Disabled reports that its workspace is disabled.
	Disabled bool
	// WaitsOnName is the merge it is placed behind, "" while it waits on none
	// that still stands.
	WaitsOnName string
	// ActiveSince is when its active stretch began, zero while it waits.
	ActiveSince time.Time
	// Version is how it moves the version once it lands, nil when it moves
	// none.
	Version *mergestate.VersionIncrement
}

// SummaryActive is what the summary tells of the merge running now.
type SummaryActive struct {
	SummaryEntry
	// FixAttempts and ConflictAttempts are the repair rounds so far.
	FixAttempts      int
	ConflictAttempts int
	// FailingSuites and ConflictFiles are what the repairs were for.
	FailingSuites []string
	ConflictFiles []string
	// NextVersion is the tag the merge will create, "" when it moves none or
	// the repository's tags could not be read (VersionErr says which).
	NextVersion string
	// VersionErr is why NextVersion could not be told, nil otherwise.
	VersionErr error
}

// SummaryFacts is one repository's queue as the summary needs it.
type SummaryFacts struct {
	// Status is the queue as GetMergeQueueStatus answers it.
	Status QueueStatus
	// Pause is the standing pause, nil while the queue is not paused.
	Pause *mergestate.MergeQueuePause
	// DeployHold is the repository's deploy hold.
	DeployHold deploystate.DeployHold
	// Entries are the merges in line then out of line, each as its status
	// lists it.
	Entries []SummaryEntry
	// Active is the merge running now, nil when none runs.
	Active *SummaryActive
}
