package workspacestate

import (
	"time"
)

// WorkCause is the real work a RecordWork call records the end or the
// delivery of. It names the edge on the write's record.
type WorkCause string

const (
	// WorkPromptDelivered is a prompt the user or another agent sent being
	// delivered to the session.
	WorkPromptDelivered WorkCause = "prompt_delivered"
	// WorkEnded is a real turn or live detached work ending: the session
	// falling free after work.
	WorkEnded WorkCause = "work_ended"
)

// IdleSince answers when the workspace last did real work: LastWorkAt, or
// its creation when it never has. Every park measures its grace from it.
func (w Workspace) IdleSince() time.Time {
	if w.LastWorkAt != nil {
		return *w.LastWorkAt
	}
	return w.CreatedAt
}

// WorkedSince answers whether the workspace did real work after SINCE, and
// when it last did. A keep-alive's turn and a turn a bounce orphaned are no
// work, so neither keeps a session up past a stand-down asked at SINCE.
func (w Workspace) WorkedSince(since time.Time) (time.Time, bool) {
	at := w.IdleSince()
	return at, at.After(since)
}
