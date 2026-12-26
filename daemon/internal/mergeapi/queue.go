package mergeapi

import (
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/mergestate"
)

// AbandonCause names WHY a queued merge left its queue before it ever ran.
// `FeedMergeError` carries ONE `abandoned` arm for every one of them, so the
// cause reaches a reader ONLY as `FeedMergeAbandoned.summary` — which is why
// every cause is declared here, beside the one sentence it resolves to, rather
// than spelled at each call site. The value is also the durable drop reason
// `RemoveMergeQueueEntry` records, so the queue row and the bubble agree.
type AbandonCause string

const (
	// CauseUserDrop is the user taking a queued merge off the queue through
	// UpdateMergeQueue's evict.
	CauseUserDrop AbandonCause = "evicted"
	// CauseUserDequeue is the user releasing the slot in answer to the
	// interrupt's dequeue offer.
	CauseUserDequeue AbandonCause = "dequeued"
	// CauseWorkspaceClosed is the workspace itself being torn down — killed or
	// nuked — while its merge was still waiting.
	CauseWorkspaceClosed AbandonCause = mergestate.MergeLeftWorkspaceClosed
	// CauseForcedFinish is the user closing the workspace over its own merge
	// (a forced finish, DropForForcedFinish): the user released it, and the
	// session ends with the finish, so nobody is told and nothing is brought
	// back up.
	CauseForcedFinish AbandonCause = "closed_over_unfinished_work"
	// CauseDaemonShutdown is the daemon going away under a waiting merge: the
	// queue is durable, so this is only reached at the RESTORE, for a merge the
	// restart could not put back on its queue.
	CauseDaemonShutdown AbandonCause = "daemon_shutdown"
	// CauseAheadDidNotLand is the merge this one was placed behind leaving the
	// queue without landing (mergestate.MergeQueueEntry.AheadFailed): a merge placed
	// behind another depends on it, so it never runs without it.
	CauseAheadDidNotLand AbandonCause = mergestate.MergeLeftAheadDidNotLand
	// CauseAgentGaveUp is the merge's own agent giving it up from a repair
	// turn the queue gave it (GiveUp).
	CauseAgentGaveUp AbandonCause = "gave_up"
	// CauseColdGate is a merge being worked on whose workspace's session
	// parked at its cold gate. It is NO END of the merge: it ends the run and
	// its bubble, and puts the merge back at its place in line, skipped until
	// the gate is passed (coldgate.go, requeues).
	CauseColdGate AbandonCause = "cold_gate"
	// CauseDisabled is a merge being worked on whose workspace was disabled.
	// As CauseColdGate it is no end of the merge: it goes back to its place in
	// line, skipped until the workspace is enabled (disabled.go, requeues).
	CauseDisabled AbandonCause = "disabled"
	// CauseBackloggedAtColdGate is the user hiding a workspace whose merge stood
	// at its cold gate: hiding passes the gate without an answer, and takes
	// the merge off its queue.
	CauseBackloggedAtColdGate AbandonCause = "hidden_at_cold_gate"
	// CauseColdGateAnswerFailed is the queue's one answer to a waiting
	// merge's cold gate, a compaction, failing (answerQueuedColdGate): the
	// failure is final, so the merge leaves its queue as a failed merge
	// (causeFailed, whose off-queue arm and queue change it shares) for the
	// user to answer the gate and requeue it.
	CauseColdGateAnswerFailed AbandonCause = CauseFailed
	// CauseBatchDropped is a merge its batch's mediator, or the lead, took out of its batch
	// (batchrun.go).
	CauseBatchDropped AbandonCause = "dropped_from_batch"
	// CauseInBatch is a merge brought into its batch, which lands with the batch's
	// last merge (bringIn). As CauseColdGate it is no end of the merge: it goes
	// back to its place in line, and concludes once the batch landed.
	CauseInBatch AbandonCause = "in_batch"
	// CauseBatchMoved is a merge admitted for a batch that changed before it was
	// brought in (errNotItsTurn): it goes back to its place in line.
	CauseBatchMoved AbandonCause = "batch_moved"
	// CauseBatchEnded is a merge whose batch's failing tests could not be repaired
	// (testsGaveUp): it goes back to its place in line, to be chosen again.
	CauseBatchEnded AbandonCause = "batch_ended"
	// CausePromptStepAside is a waiting merge stepping off its queue for an
	// imperative prompt its workspace was sent (stepaside.go). The request
	// stands off the queue, and the workspace's next turn end puts it back in
	// line as itself (StepAsideTurnEnded).
	CausePromptStepAside AbandonCause = "prompt_step_aside"
)

const (
	// CauseFailed is a merge that ran and gave up.
	CauseFailed = "failed"
	// CauseRestartFailed is a merge a restart left unfinished that could not
	// run again.
	CauseRestartFailed = "restart_failed"
	// CauseFinishFailed is a deploy that failed before it was put in line:
	// its finish stage (finish.go), or its enqueue compaction
	// (enqueuecompaction.go), which ends the finishing.
	CauseFinishFailed = "finish_failed"
	// CauseEnqueueFailed is a request that failed after it was recorded and
	// before it was put in line: its requesting turn's wait, its finish
	// stage's run, or its enqueue compaction (the compaction ended killed,
	// failed or timed out) could not complete. Its workspace was never
	// compacted for the queue, so a requeue of it compacts again
	// (requeueCompaction).
	CauseEnqueueFailed = "enqueue_failed"
)

// AbandonSummaries is the resolved sentence each cause draws as the bubble's
// collapsed line, exactly as `FeedMergeFailed.summary` is drawn.
var AbandonSummaries = map[AbandonCause]string{
	CauseUserDrop:             "the operator evicted this merge from the queue",
	CauseUserDequeue:          "the user released this merge's queue slot",
	CauseWorkspaceClosed:      "the workspace was closed while this merge was waiting in the queue",
	CauseForcedFinish:         "the user closed the workspace while this merge was waiting in the queue",
	CauseDaemonShutdown:       "the daemon shut down while this merge was waiting in the queue, and the restart could not put it back",
	CauseAheadDidNotLand:      "the merge this one was placed behind left the queue without landing",
	CauseAgentGaveUp:          "the merge's own agent gave it up",
	CauseDisabled:             "the workspace is disabled; the merge waits at its place in line until it is enabled",
	CauseColdGate:             "the workspace's session parked at its cold gate; the merge waits at its place in line until the gate is passed",
	CauseBackloggedAtColdGate: "the workspace was backlogged at its cold gate while this merge was waiting in the queue",
	CauseBatchDropped:         "this merge was taken out of its batch",
	CauseInBatch:              "this merge is in its batch; it waits at its place in line for the batch to land",
	CauseBatchMoved:           "this merge's batch changed; it waits at its place in line",
	CauseBatchEnded:           "this merge's batch could not be landed; it waits at its place in line for the next one",
	CausePromptStepAside:      "the workspace was sent an imperative prompt, so this merge stepped off the queue until the workspace has done the work",
	CauseColdGateAnswerFailed: "the queue could not answer the workspace's cold gate by a compaction; the merge left the queue, and the gate stands for the user to answer before the merge is requeued",
}

// RunningSummaries are the resolved sentences of a merge abandoned AFTER it
// was admitted. They are separate from abandonSummaries because those say
// "while this merge was waiting in the queue", which is false of a merge that
// ran (2026-09-28: "a merge left the queue without running" was logged for one
// that had run three repair rounds).
var RunningSummaries = map[AbandonCause]string{
	CauseUserDrop:             "the operator evicted this merge while it was running",
	CauseUserDequeue:          "the user took this merge out of the queue while it was running",
	CauseWorkspaceClosed:      "the workspace was closed while this merge was running",
	CauseForcedFinish:         "the user closed the workspace while this merge was running",
	CauseAgentGaveUp:          "the merge's own agent gave it up from its repair turn",
	CauseDisabled:             "the workspace was disabled while this merge was running; it waits at its place in line until the workspace is enabled, and runs again from its start",
	CauseColdGate:             "the workspace's session parked at its cold gate while this merge was running; it waits at its place in line until the gate is passed, and runs again from its start",
	CauseBackloggedAtColdGate: "the workspace was backlogged at its cold gate while this merge was running",
	CauseBatchDropped:         "this merge was taken out of its batch while it was running",
	CauseInBatch:              "this merge was brought into its batch; it waits at its place in line for the batch's tests, and lands with them",
	CauseBatchMoved:           "this merge's batch changed while it was running; it waits at its place in line",
	CauseBatchEnded:           "the tests of this merge's batch could not be repaired; it waits at its place in line for the merge queue lead to choose again",
}

// Releases reports whether C is a RELEASE the user or the operator asked for
// (an evict, a dequeue), as against a merge given up under something else
// ending (its workspace closing, the daemon shutting down). A released merge's
// bubble is closed (closeReleasedBubble).
func (c AbandonCause) Releases() bool {
	return c == CauseUserDrop || c == CauseUserDequeue || c == CauseBackloggedAtColdGate || c == CausePromptStepAside || c == CauseForcedFinish
}

// ReturnsSession reports whether a waiting merge leaving its line for C
// leaves its workspace standing with nothing else to answer for its session:
// an evict, a dequeue, or the merge ahead not landing. The session its wait
// parked (parkQueued) is brought back up for it (returnSession). A close, a
// shutdown, a backlog at a cold gate or a failed gate answer leave it parked.
func (c AbandonCause) ReturnsSession() bool {
	return c == CauseUserDrop || c == CauseUserDequeue || c == CauseAheadDidNotLand || c == CauseBatchDropped
}

// Requeues reports whether C puts the merge back at its place in line rather
// than ending it: its run and its bubble end, its entry stays.
func (c AbandonCause) Requeues() bool {
	return c == CauseColdGate || c == CauseDisabled || c.batches()
}

// batches reports whether C puts the merge back in line for its batch's sake.
func (c AbandonCause) batches() bool {
	return c == CauseInBatch || c == CauseBatchMoved || c == CauseBatchEnded
}

// SummaryRunning resolves the sentence of a merge abandoned while it ran.
func (c AbandonCause) SummaryRunning() (string, bool) {
	sentence, declared := RunningSummaries[c]
	return sentence, declared
}

// Summary resolves one cause's sentence. The bool is false for a cause with no
// declared sentence, which is a programming error rather than an outcome: the
// caller reports it and still ends the bubble, because a reader losing the
// terminal entirely is worse than reading an unpolished one.
func (c AbandonCause) Summary() (string, bool) {
	sentence, declared := AbandonSummaries[c]
	return sentence, declared
}

// MovePlace is where Place puts a waiting merge
// (zettel.v1.UpdateMergeQueueMove.place): the store's place, with the merge
// to go behind named as the queue lists it rather than by its workspace.
type MovePlace struct {
	// Kind is which place.
	Kind mergestate.MergePlaceKind
	// Behind is the name of the merge in line to go directly behind
	// (mergestate.MergePlaceBehind), supplied or resolved (namesMerge).
	Behind string
	// Index is the 0-based waiting place (mergestate.MergePlaceIndex).
	Index int
}

// Fields is the place's own log context.
func (p MovePlace) Fields() dlog.Context {
	fields := dlog.Context{"place": p.Kind.String()}
	switch p.Kind {
	case mergestate.MergePlaceBehind:
		fields["behind"] = p.Behind
	case mergestate.MergePlaceIndex:
		fields["index"] = p.Index
	}
	return fields
}
