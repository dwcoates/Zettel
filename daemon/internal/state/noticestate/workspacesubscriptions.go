package noticestate

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"zettel/daemon/internal/ids"
)

// WorkspaceEvent is one lifecycle edge a workspace subscription may ask for
// (zettel.v1.WorkspaceNoticeEvent). ITS VALUES ARE DURABLE bit positions
// and must not be renumbered.
type WorkspaceEvent int

// The events. The zero value is no event.
const (
	WorkspaceEventTurnStarted WorkspaceEvent = iota + 1
	WorkspaceEventTurnEnded
	WorkspaceEventNeedsInput
	// WorkspaceEventRetiredLanded keeps the retired landed event's bit
	// position: no notice says a branch landed, only that its change deployed
	// (WorkspaceEventDeployed). Layout 235 rewrites a stored subscription that
	// held the bit to hold WorkspaceEventDeployed's (retiredlandedevent.go).
	WorkspaceEventRetiredLanded
	WorkspaceEventFinished
	WorkspaceEventPullRequest
	// WorkspaceEventDeployed is the workspace's change deployed: its merge left
	// the deploy queue with nothing more owed. Where the merge queue lead
	// checks the repository's deploys that is its approval, after any
	// remediations (or the check released as escalated, which says the deploy
	// failed); elsewhere, and for a merge into a parent workspace's branch, it
	// is the landing.
	WorkspaceEventDeployed
	// WorkspaceEventEvicted is the workspace's merge leaving its queue
	// without landing.
	WorkspaceEventEvicted
	// WorkspaceEventColdGated is the workspace's session parking at its cold
	// gate.
	WorkspaceEventColdGated
)

// workspaceEvents is every declared event, in order.
var workspaceEvents = []WorkspaceEvent{
	WorkspaceEventTurnStarted, WorkspaceEventTurnEnded, WorkspaceEventNeedsInput, WorkspaceEventFinished,
	WorkspaceEventPullRequest, WorkspaceEventDeployed, WorkspaceEventEvicted, WorkspaceEventColdGated,
}

// String names the event in log records and in a notice.
func (e WorkspaceEvent) String() string {
	switch e {
	case WorkspaceEventTurnStarted:
		return "turn_started"
	case WorkspaceEventTurnEnded:
		return "turn_ended"
	case WorkspaceEventNeedsInput:
		return "needs_input"
	case WorkspaceEventRetiredLanded:
		return "retired_landed"
	case WorkspaceEventFinished:
		return "finished"
	case WorkspaceEventPullRequest:
		return "pull_request"
	case WorkspaceEventDeployed:
		return "deployed"
	case WorkspaceEventEvicted:
		return "evicted"
	case WorkspaceEventColdGated:
		return "cold_gated"
	}
	return fmt.Sprintf("WorkspaceEvent(%d)", int(e))
}

// WorkspaceEvents is a set of events, stored as its bits.
type WorkspaceEvents uint32

// NewWorkspaceEvents is the set of EVENTS; a repeat is one member.
func NewWorkspaceEvents(events ...WorkspaceEvent) WorkspaceEvents {
	var set WorkspaceEvents
	for _, e := range events {
		set |= 1 << uint(e)
	}
	return set
}

// AllWorkspaceEvents is every declared event.
func AllWorkspaceEvents() WorkspaceEvents { return NewWorkspaceEvents(workspaceEvents...) }

// LifecycleWorkspaceEvents is the bundle a subscription names `lifecycle` (and
// the one it holds when it names nothing): the outcomes of a workspace's work.
// Turn events and needs_input are NOT in it, because each notice wakes the
// subscriber at the cost of a full read of its context, so a follower that
// wants them asks for them by name. A pull request taken as the workspace's
// own is not an outcome either; it is how a follower finds a pull request to
// follow.
func LifecycleWorkspaceEvents() WorkspaceEvents {
	return NewWorkspaceEvents(WorkspaceEventFinished, WorkspaceEventDeployed, WorkspaceEventEvicted, WorkspaceEventColdGated)
}

// Members are the set's events, in declared order.
func (s WorkspaceEvents) Members() []WorkspaceEvent {
	var out []WorkspaceEvent
	for _, e := range workspaceEvents {
		if s.Has(e) {
			out = append(out, e)
		}
	}
	return out
}

// Has reports whether E is a member.
func (s WorkspaceEvents) Has(e WorkspaceEvent) bool { return s&(1<<uint(e)) != 0 }

// Valid reports whether the set is non-empty and holds only declared events.
func (s WorkspaceEvents) Valid() bool {
	return s != 0 && s&^AllWorkspaceEvents() == 0
}

// String names the members in order, comma-separated.
func (s WorkspaceEvents) String() string {
	var names []string
	for _, e := range s.Members() {
		names = append(names, e.String())
	}
	return strings.Join(names, ",")
}

// WorkspaceSubscription is one workspace's subscription to another's edges.
type WorkspaceSubscription struct {
	// Subscriber is the workspace whose agent is told.
	Subscriber ids.WorkspaceID
	// Followed is the workspace whose edges are told.
	Followed ids.WorkspaceID
	// Events are the edges told.
	Events WorkspaceEvents
	// SubscribedAt is when the subscription took its current events, zero
	// for a parent's implicit following that no explicit subscription widens.
	SubscribedAt time.Time
	// ParentFollows marks the subscription as the followed workspace's open
	// parent's implicit following: its one update (ParentFollowedEvents).
	ParentFollows bool
	// QueueLeadFollows marks the subscription as the merge queue lead's
	// implicit following of a member of its space (QueueLeadFollowedEvents).
	QueueLeadFollows bool
}

// ParentFollowedEvents are the edges a child's open parent that follows it
// (Workspace.ParentFollows) is told without subscribing
// (zettel.v1.WorkspaceRelationship.child): ONE UPDATE, the
// child's conclusion, and nothing after it (owner request, 2026-11-10:
// constant traffic between workspaces is rarely wanted).
//
//   - A one-shot child's conclusion is its DEPLOYED change.
//   - Any other child's is its first TURN END, which carries what the turn
//     concluded. An ask opened mid-turn keeps the turn open, so a child's
//     opening question never spends the update.
//   - Once the update is told (MarkParentUpdated), the parent follows nothing.
//
// A parent that drives the child's work turn by turn subscribes to it
// explicitly, and that subscription replaces this following whole.
func ParentFollowedEvents(oneShot, updated bool) WorkspaceEvents {
	switch {
	case updated:
		return 0
	case oneShot:
		return NewWorkspaceEvents(WorkspaceEventDeployed)
	default:
		return NewWorkspaceEvents(WorkspaceEventTurnEnded)
	}
}

// QueueLeadFollowedEvents are the edges the merge queue's lead is told of a
// member of its space without subscribing (owner rulings B30 and B32): its
// merge's EVICTION alone, every time it is evicted, and nothing else of it.
// The lead created none of its members, so it is told nothing of their turns
// or their landings; an eviction is the queue's own business, since the
// merge waits on it, or on its owner, to be put back in line or discarded.
func QueueLeadFollowedEvents() WorkspaceEvents {
	return NewWorkspaceEvents(WorkspaceEventEvicted)
}

// ErrUnknownFollowed is a subscription refused because the workspace it
// follows is not registered.
var ErrUnknownFollowed = errors.New("wsm: the followed workspace is not registered")
