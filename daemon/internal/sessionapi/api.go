package sessionapi

import (
	"slices"
	"sort"
	"time"

	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
)

// LiveWorkSet is the set of detached work items currently live on a session:
// detached subagents and detached shells. An EMPTY set plus no turn in flight
// is what freeness means.
type LiveWorkSet struct {
	// Agents are the live detached subagents.
	Agents []*conversationv1.AgentId
	// Shells are the live detached shells.
	Shells []*conversationv1.DetachedWorkId
	// Monitors are the live background watchers. A monitor opens no stream
	// of its own (the contract gives it none; its feed entry is its call's
	// tool-call card, drawn from the call's own frames), so the watcher
	// tracks its liveness from the announcement and from the monitor
	// activity's own terminal. It counts toward freeness like any other
	// detached item: a session with a live monitor is not free.
	Monitors []*conversationv1.DetachedWorkId
	// Pending are the items the shim's live-work level names whose
	// announcement has not arrived yet, so nothing says what they are. They
	// are LIVE -- freeness counts them -- and a view draws them once their
	// announcement describes them and they move to their own kind's list.
	Pending []*conversationv1.DetachedWorkId
	// ProcessEnded is true on the one publication that follows the vendor
	// process ending -- the shim departing, or the session's query dying --
	// so a view can tell work that LOST its process (nothing will ever state
	// its outcome from that process) from work that simply left the level
	// (whose outcome is on its way).
	ProcessEnded bool
}

// Empty reports whether any detached work is live.
func (s LiveWorkSet) Empty() bool {
	return len(s.Agents) == 0 && len(s.Shells) == 0 && len(s.Monitors) == 0 && len(s.Pending) == 0
}

// AgentMembers answers the set's subagents by value: each live agent's id and
// each pending handle (a pending item is a subagent the level named before its
// announcement described it).
func (s LiveWorkSet) AgentMembers() map[string]struct{} {
	members := make(map[string]struct{}, len(s.Agents)+len(s.Pending))
	for _, agent := range s.Agents {
		members[agent.GetValue()] = struct{}{}
	}
	for _, handle := range s.Pending {
		members[handle.GetValue()] = struct{}{}
	}
	return members
}

// AgentsNewSince answers, sorted, the set's AgentMembers that PREV did not
// hold: the subagents the watcher admitted since the publication PREV was read
// from.
//
// A SUBAGENT NEW TO THE SET IS RUNNING, EVEN ONE A VIEW SAW END. The watcher
// lists a handle it retired only once a live-work level has dropped it, and
// every level naming it after that states a NEW run of the same handle (a
// subagent that resumes on its own keeps its handle; watcher.heldByLevel). So
// a view that took a run's end as final takes a subagent new to the set as
// that new run, and draws it live again.
func (s LiveWorkSet) AgentsNewSince(prev map[string]struct{}) []string {
	var fresh []string
	for id := range s.AgentMembers() {
		if _, held := prev[id]; !held {
			fresh = append(fresh, id)
		}
	}
	sort.Strings(fresh)
	return fresh
}

// The prefixes a live item's record name carries: its kind, then its handle.
const (
	NameAgent   = "agent:"
	NameShell   = "shell:"
	NameMonitor = "monitor:"
	NamePending = "pending:"
)

// Names spells every live item for a record, kind and handle ("agent:<id>",
// "shell:<id>", "monitor:<id>", "pending:<id>"), sorted, so a record of what
// a wait is waiting on names each item the way every live-work record does.
func (s LiveWorkSet) Names() []string {
	names := make([]string, 0, len(s.Agents)+len(s.Shells)+len(s.Monitors)+len(s.Pending))
	for _, a := range s.Agents {
		names = append(names, NameAgent+a.GetValue())
	}
	for _, w := range s.Shells {
		names = append(names, NameShell+w.GetValue())
	}
	for _, w := range s.Monitors {
		names = append(names, NameMonitor+w.GetValue())
	}
	for _, w := range s.Pending {
		names = append(names, NamePending+w.GetValue())
	}
	sort.Strings(names)
	return names
}

// Handles answers the handle of every live item of every kind, sorted, each
// once: its length is how many background processes a person is told are
// running, and the handles are what a rollback may be allowed to end. A handle
// names one item whatever its kind, as the shim names it.
func (s LiveWorkSet) Handles() []string {
	handles := make([]string, 0, len(s.Agents)+len(s.Shells)+len(s.Monitors)+len(s.Pending))
	for _, agent := range s.Agents {
		handles = append(handles, agent.GetValue())
	}
	for _, kind := range [][]*conversationv1.DetachedWorkId{s.Shells, s.Monitors, s.Pending} {
		for _, work := range kind {
			handles = append(handles, work.GetValue())
		}
	}
	slices.Sort(handles)
	return slices.Compact(handles)
}

// NotificationKind names what a host notification is about. A typed spelling
// rather than a bare string so a new kind is a compiler-visible addition
// rather than a literal invented at a call site.
type NotificationKind string

// The notification kinds.
const (
	// NotificationAgentAddressed is an agent addressing the user — today a
	// blocked question, whose header is the notification's text.
	NotificationAgentAddressed NotificationKind = "agent_addressed"
	// NotificationPermissionRequested is an agent blocked on consent, with the
	// gated call's tool named.
	NotificationPermissionRequested NotificationKind = "permission_requested"
	// NotificationQuestionAsked is a question batch blocking the agent, which
	// gets a permission ask's attention treatment. It carries the first
	// question's chip label, as HostNotificationQuestionAsked.header does.
	NotificationQuestionAsked NotificationKind = "question_asked"
)

// HostNotification is a notification bound for the workspace's host stream:
// what raises the roster's attention marker.
type HostNotification struct {
	// Text is the notification line.
	Text string
	// At is when it was raised.
	At time.Time
	// Kind names it.
	Kind NotificationKind
	// ToolName is set for a permission notification, empty otherwise. It is
	// HostNotificationPermissionRequested.tool_name.
	ToolName string
	// Header is set for a question notification, empty otherwise. It is
	// HostNotificationQuestionAsked.header: the first question's chip label.
	Header string
}

// PlaceOf is where one served entry sits in its conversation: its
// HistoryEntryAt.place, whichever arm established it (a producer's recorded
// place or the store's received stand-in order identically). Nil when the
// serving side stated no place at all.
func PlaceOf(at *conversationv1.HistoryEntryAt) *conversationv1.ConversationPlace {
	if place := at.GetRecordedPlace(); place != nil {
		return place
	}
	return at.GetReceivedPlace()
}

// Departure is how a watched shim went away. See LifecycleSink.OnDeparted.
type Departure struct {
	// Ordered reports that this daemon ended the session itself -- a stop, a
	// kill, a stand-down, a session it announced as ending -- rather than the
	// shim dying on its own.
	Ordered bool
	// Cause names the edge that established the departure.
	Cause DepartureCause
}

// DepartureCause is the edge a departure was established on.
type DepartureCause string

// The departure causes.
const (
	// DepartureLinkDead is the shim's process observed gone: the link went
	// dead while the watcher was open.
	DepartureLinkDead DepartureCause = "link_dead"
	// DepartureClosed is the watcher closed on a session that was ending or
	// whose process was already reaped.
	DepartureClosed DepartureCause = "watcher_closed"
	// DepartureNotTakenUp is a session its shim handed on that no other shim
	// took up (Lost).
	DepartureNotTakenUp DepartureCause = "not_taken_up"
)

// OpenTurn is one turn row open when a watcher attached.
type OpenTurn struct {
	ID ids.TurnID
	// StartedAt is when the turn row was opened.
	StartedAt time.Time
}

// AdoptedTurn is a turn the shim adopted, as its prompt row announced it or,
// for one found held at attach, as the session's facts state it.
type AdoptedTurn struct {
	// Turn is the turn the shim minted.
	Turn ids.TurnID
	// Origin is the prompt row's origin, one promptorigin.Adopted names.
	// UNSPECIFIED only for a turn held at attach by a shim that predates
	// SessionStarted.adopted_turns.
	Origin conversationv1.PromptOrigin
	// Said is what the prompt row says: the claude.ai prompt's text for a
	// REMOTE_CONTROL turn, nothing for a VENDOR_STARTED one.
	Said *conversationv1.UserSaid
	// StartedAt is when the shim adopted the turn, stated only for one held at
	// attach; nil means it is starting now, or the shim did not say.
	StartedAt *time.Time
}

// WatchStart is what the caller learned when it opened the session, and how the
// watcher's watches begin. The watcher needs both: the SessionStarted states
// the LEVEL it must open watches for (the turn in flight and every live
// detached item), and the Opening decides whether each opening page is the
// first page (a replay) or a catch-up from a predecessor's pointers. See
// opening.go.
type WatchStart struct {
	// Started is StartSession's success, whole.
	Started *conversationv1.SessionStarted
	// Opening is REQUIRED: Start refuses the zero value.
	Opening Opening
	// OpenAtAttach is the workspace's turn rows that were OPEN when this
	// watcher attached to an already-running shim: the adoption's snapshot,
	// taken before the adopted client could be served. When the session facts
	// arrive, every one the shim does not name as its turn in flight, a turn
	// waiting behind it, or a turn joining it ended while no daemon was
	// watching, and is handed to LifecycleSink.OnTurnsEndedUnobserved. A turn delivered after the snapshot
	// is never in it, so a turn this daemon opens is never closed this way.
	// The one the shim names as its turn in flight is still running: the
	// views are told it stands (OnTurnRunningAtAttach), from its row's own
	// start.
	OpenAtAttach []OpenTurn
}
