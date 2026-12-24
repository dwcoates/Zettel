package server

import (
	"sync"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/ids"
)

// hostMentions decides when one host stream is sent its workspace's mention
// targets. The first set goes out at once, so a fresh subscription hydrates
// its composer. A later one goes out only while the workspace is the selected
// one, since no other composer is on screen, and only after the selection that
// put it there was answered, so the set is never in front of the switch. A
// roster that comes while the workspace may not be sent a set is HELD, only
// the newest one, and not even resolved until it may be.
//
// The stream's own goroutine owns it.
type hostMentions struct {
	tracker *mentionTargetsTracker
	selects *unansweredSelects
	// held is the newest roster no set was resolved from, nil for none.
	held *frontendRoster
	// answered closes when the select requests that hold the set back are
	// answered; nil while none does, so a select on it waits forever.
	answered <-chan struct{}
}

// offer takes the roster now in force, and answers the set to send from it.
func (m *hostMentions) offer(roster *frontendRoster) (*frontendv1.WorkspaceMentionTargets, bool) {
	m.held = roster
	return m.resume()
}

// resume answers the set the held roster owes the stream, false for none: no
// roster is held, the workspace may not be sent one yet, or the set is the one
// it was last sent. The stream calls it again when `answered` closes.
func (m *hostMentions) resume() (*frontendv1.WorkspaceMentionTargets, bool) {
	m.answered = nil
	if m.held == nil {
		return nil, false
	}
	if m.tracker.last != nil {
		if m.held.GetWorkspaces().GetCurrent().GetWorkspace().GetId() != m.tracker.viewer {
			return nil, false
		}
		if answered := m.selects.unanswered(ids.WorkspaceID(m.tracker.viewer)); answered != nil {
			m.answered = answered
			return nil, false
		}
	}
	roster := m.held
	m.held = nil
	return m.tracker.next(roster)
}

// unansweredSelects counts, per workspace, the select requests the server has
// begun and not yet answered. The zero value holds none.
type unansweredSelects struct {
	mu sync.Mutex
	by map[ids.WorkspaceID]*unansweredSelect
}

// unansweredSelect is one workspace's requests: how many, and the channel
// closed when the last of them is answered.
type unansweredSelect struct {
	requests int
	answered chan struct{}
}

// begin counts a select request of WS, and answers the function that says it
// was answered, which the caller runs exactly once.
func (u *unansweredSelects) begin(ws ids.WorkspaceID) (done func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	entry := u.by[ws]
	if entry == nil {
		entry = &unansweredSelect{answered: make(chan struct{})}
		if u.by == nil {
			u.by = map[ids.WorkspaceID]*unansweredSelect{}
		}
		u.by[ws] = entry
	}
	entry.requests++
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		entry.requests--
		if entry.requests == 0 {
			delete(u.by, ws)
			close(entry.answered)
		}
	}
}

// unanswered answers the channel closed once WS has no select request left to
// answer, nil when it has none now.
func (u *unansweredSelects) unanswered(ws ids.WorkspaceID) <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	if entry := u.by[ws]; entry != nil {
		return entry.answered
	}
	return nil
}
