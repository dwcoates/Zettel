package promptqueue

import (
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/ids"
)

// THE CLASSIFIER IS READIED WHILE THE PERSON TYPES (classifier.Judge.Prepare):
// a prompt sent while a turn runs waits for a verdict, and most of that wait is
// a vendor process starting. An edit of the composer behind a running turn says
// a prompt is likely, so the process is started then.

// ComposerEdited implements Queue. Nothing is readied for a prompt that would
// not be classified: one sent with no turn running, behind a context cut, or
// behind a turn that is stopping, or in a workspace another daemon now serves.
// Nor is anything for the change a send makes.
func (q *queue) ComposerEdited(ws ids.WorkspaceID) {
	if q.takeComposerSent(ws) {
		return
	}
	running, ok := q.turnInFlight(ws)
	if !ok || q.isStopping(ws, running) || q.movedAway(ws) {
		return
	}
	if _, cut := q.runningCut(ws); cut {
		return
	}
	q.deps.Judge.Prepare(ws, running)
	// THE TURN MAY HAVE CLOSED BETWEEN THE READING AND THE PREPARING, its close
	// then finding nothing to stop. The watcher lets a turn go before its close
	// is recorded, so either this reading sees it gone or that close is still
	// to come (turnClosed). A seal is the same: it stands before it stops what
	// is ready (SealMove).
	if !q.isRunning(ws, running) || q.movedAway(ws) {
		q.deps.Judge.Unprepare(running)
	}
}

// noteComposerSent records that the person sent sub: the composer is emptied
// next, and that change comes as an edit does, after the send in most cases.
// One that came before it leaves the next real edit unheeded: a prompt typed
// loses one keystroke of the process's head start, and one pasted whole and
// sent has no process ready, so it is judged by one started for it.
func (q *queue) noteComposerSent(sub Submission) {
	if sub.Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stateLocked(sub.WS).composerSent = true
}

// takeComposerSent reports that the composer's change now is the one its last
// send makes, once a send.
func (q *queue) takeComposerSent(ws ids.WorkspaceID) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	state, ok := q.states[ws]
	if !ok || !state.composerSent {
		return false
	}
	state.composerSent = false
	return true
}

// unprepareMoved stops the process ready behind the running turn of ws, which
// another daemon now serves: that turn's close is not this queue's to see.
func (q *queue) unprepareMoved(ws ids.WorkspaceID) {
	if running, ok := q.turnInFlight(ws); ok {
		q.deps.Judge.Unprepare(running)
	}
}
