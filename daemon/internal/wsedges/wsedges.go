// Package wsedges is the ONE fan-out of a workspace's lifecycle edges -- a
// turn starting and ending, an ask opening, the workspace's branch landing,
// the workspace closing, the workspace taking a pull request as its own, the
// build carrying its landing running, its merge leaving the queue unlanded,
// its session parking at the cold gate -- to every party that tells agents about them (the
// derived-workspace notices, workspace subscriptions).
//
// EACH EDGE HAS ONE ORIGIN, so no observer can miss one another sees:
//   - a turn starts where the shim took it (promptqueue's turn acknowledgement);
//   - a turn ends where the prompt queue closes it, and a turn that ended
//     while no daemon watched is told as such where an adoption closes it;
//   - an ask opens where the session watcher routes a live question or
//     permission;
//   - a branch lands where the merge queue reports the landing
//     (mergeapi.QueueChangeLanded), which covers a landing that keeps its
//     workspace open as well as one that closes it;
//   - a workspace closes in the registry's MarkFinished, which every close path
//     goes through (Reporter);
//   - a workspace takes a pull request as its own in the registry's
//     SetWorkspaceLink, the one write of an owned link (Reporter);
//   - a merge leaves the queue unlanded where the merge queue reports it
//     (mergeapi.QueueChangeFailed and mergeapi.QueueChangeDequeued), whatever the
//     reason;
//   - a session parks at its cold gate where a shim judges it
//     (workspace.Fleet's ColdGateRaised), not where a recorded gate is raised
//     again;
//   - a workspace is retargeted (its parent or its landing target changes)
//     in the registry's SetParent and RestoreParent, which every retarget goes
//     through (Reporter).
//
// AN OBSERVER NEVER BLOCKS AN EDGE: every method only appends, and its
// delivery runs elsewhere.
package wsedges

import (
	"context"
	"fmt"
	"strings"

	"zettel/daemon/internal/edgegate"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

const op = "daemon.wsedges"

// Observer is told each lifecycle edge. Every method returns at once.
type Observer interface {
	// TurnStarted: the shim took a turn of WS.
	TurnStarted(ws ids.WorkspaceID)
	// TurnEnded: a turn of WS ended, however it ended.
	TurnEnded(ws ids.WorkspaceID)
	// TurnEndedUnobserved: turns of WS ended while no daemon watched, and an
	// adoption closed them. No observer reports such an end as news (a
	// change no daemon served is never noticed); it settles what waited on
	// the turn.
	TurnEndedUnobserved(ws ids.WorkspaceID)
	// NeedsInput: a question or a permission of WS opened.
	NeedsInput(ws ids.WorkspaceID)
	// Landed: WS's merge landed in its target.
	Landed(ws ids.WorkspaceID)
	// Finished: an open workspace finished; BEFORE is it as it stood just
	// before, so its MergedAt says whether its branch landed. OUTCOME is how
	// its work ended (landed, delivered or abandoned).
	Finished(before workspacestate.Workspace, outcome workspacestate.FinishOutcome)
	// PullRequestOwned: WS stored an owned link to PR, a GitHub pull request
	// it did not own before.
	PullRequestOwned(ws ids.WorkspaceID, pr linkstate.PullRequestKey)
	// Evicted: WS's merge left its queue without landing. REASON says why in
	// the queue's own words (its recorded cause).
	Evicted(ws ids.WorkspaceID, reason string)
	// ColdGated: WS's session parked at its cold gate, as a shim judged it
	// just now.
	ColdGated(ws ids.WorkspaceID)
	// Retargeted: a workspace's parent or landing target changed, as CHANGE
	// records it (workspacestate.ParentChange): it left one family and joined another.
	Retargeted(change workspacestate.ParentChange)
}

// Observers are the parties told every edge, one named field each. Every one
// is required (New), so an observer the program forgets to connect refuses the
// boot instead of missing every edge in silence.
type Observers struct {
	// DerivedNotices tells a workspace what the workspaces derived from it do.
	DerivedNotices Observer
	// FollowNotices tells a subscriber what the workspaces it follows do.
	FollowNotices Observer
	// IntakeRetirements retires an intake workspace at its turn's end.
	IntakeRetirements Observer
	// StandingFinishes judges the standing finish requests again.
	StandingFinishes Observer
	// Purger learns when a finished workspace's purge is due.
	Purger Observer
	// BypassTurnEnds lets the merge queue through after a bypass turn.
	BypassTurnEnds Observer
	// TurnLatches releases what waits for a turn's end.
	TurnLatches Observer
	// Gathers resolves a gather's target that closes.
	Gathers Observer
	// ReadyWorktrees brings the ready worktrees to a primary branch that moved.
	ReadyWorktrees Observer
}

// named answers every observer with its name, in the order they are told.
func (o Observers) named() []namedObserver {
	return []namedObserver{
		{"derived notices", o.DerivedNotices},
		{"follow notices", o.FollowNotices},
		{"intake retirements", o.IntakeRetirements},
		{"standing finishes", o.StandingFinishes},
		{"purger", o.Purger},
		{"bypass turn ends", o.BypassTurnEnds},
		{"turn latches", o.TurnLatches},
		{"gathers", o.Gathers},
		{"ready worktrees", o.ReadyWorktrees},
	}
}

type namedObserver struct {
	name     string
	observer Observer
}

// Hub fans every edge out to its observers, in the order they were given.
type Hub struct{ observers []Observer }

// EdgeStore is the state client's writes that make an edge, and the reads that
// tell whether one is new.
type EdgeStore interface {
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	PullRequestOwnerOf(ctx context.Context, pr linkstate.PullRequestKey) (linkstate.PullRequestOwner, bool, error)
	MarkFinished(ctx context.Context, id ids.WorkspaceID, finish workspacestate.Finish) error
	SetParent(ctx context.Context, id ids.WorkspaceID, retarget workspacestate.Retarget) (workspacestate.ParentChange, error)
	RestoreParent(ctx context.Context, change workspacestate.ParentChange) (bool, error)
	SetWorkspaceLink(ctx context.Context, id ids.WorkspaceID, set linkstate.LinkSet) ([]linkstate.WorkspaceLink, error)
}

// New builds the hub that tells OBSERVERS every edge, and answers the writes
// that make one, each made through DB and then told to the hub (Reporter),
// which the composition puts in front of the whole state client's own
// (wsm.Beneath). The two come together, so a program that has the hub has the
// writes that report to it. An observer left out is refused by name.
func New(db EdgeStore, observers Observers, log dlog.Logger) (*Hub, *Reporter, error) {
	hub := &Hub{}
	for _, o := range observers.named() {
		if o.observer == nil {
			return nil, nil, fmt.Errorf("wsedges: no %s observer", o.name)
		}
		hub.observers = append(hub.observers, o.observer)
	}
	return hub, &Reporter{db: db, hub: hub, log: log}, nil
}

// TurnStarted implements Observer.
func (h *Hub) TurnStarted(ws ids.WorkspaceID) {
	for _, o := range h.observers {
		o.TurnStarted(ws)
	}
}

// TurnEnded implements Observer.
func (h *Hub) TurnEnded(ws ids.WorkspaceID) {
	for _, o := range h.observers {
		o.TurnEnded(ws)
	}
}

// TurnEndedUnobserved implements Observer.
func (h *Hub) TurnEndedUnobserved(ws ids.WorkspaceID) {
	for _, o := range h.observers {
		o.TurnEndedUnobserved(ws)
	}
}

// NeedsInput implements Observer.
func (h *Hub) NeedsInput(ws ids.WorkspaceID) {
	for _, o := range h.observers {
		o.NeedsInput(ws)
	}
}

// Landed implements Observer.
func (h *Hub) Landed(ws ids.WorkspaceID) {
	for _, o := range h.observers {
		o.Landed(ws)
	}
}

// Finished implements Observer.
func (h *Hub) Finished(before workspacestate.Workspace, outcome workspacestate.FinishOutcome) {
	for _, o := range h.observers {
		o.Finished(before, outcome)
	}
}

// PullRequestOwned implements Observer.
func (h *Hub) PullRequestOwned(ws ids.WorkspaceID, pr linkstate.PullRequestKey) {
	for _, o := range h.observers {
		o.PullRequestOwned(ws, pr)
	}
}

// Retargeted implements Observer.
func (h *Hub) Retargeted(change workspacestate.ParentChange) {
	for _, o := range h.observers {
		o.Retargeted(change)
	}
}

// Evicted implements Observer.
func (h *Hub) Evicted(ws ids.WorkspaceID, reason string) {
	for _, o := range h.observers {
		o.Evicted(ws, reason)
	}
}

// ColdGated implements Observer.
func (h *Hub) ColdGated(ws ids.WorkspaceID) {
	for _, o := range h.observers {
		o.ColdGated(ws)
	}
}

// QueueChanged implements merge.QueueObserver: a landed change is its
// subject's landing edge, and a failed or dequeued one is its subject's
// eviction.
func (h *Hub) QueueChanged(change mergeapi.QueueChange) {
	switch change.Kind {
	case mergeapi.QueueChangeLanded:
		h.Landed(change.Subject.Workspace)
	case mergeapi.QueueChangeFailed, mergeapi.QueueChangeDequeued:
		h.Evicted(change.Subject.Workspace, evictionReason(change))
	}
}

// evictionReason states why a merge left its queue unlanded, in the queue's
// own words: its recorded cause, or, for a failed merge that recorded none,
// that it failed.
func evictionReason(change mergeapi.QueueChange) string {
	if change.Cause == "" {
		return change.Kind.String()
	}
	return strings.ReplaceAll(change.Cause, "_", " ")
}

// Subscribed implements merge.QueueObserver: a queue subscription is no
// workspace edge.
func (h *Hub) Subscribed(ids.WorkspaceID, mergestate.RepoKey, uint64) {}

// Reporter is the writes that make an edge, each told to its hub once made.
//
// A CLOSE of an open workspace is told: every close path -- the user's close
// and kill, a landing's close, the daemon's boot housekeeping -- goes through
// MarkFinished, so wrapping it is what makes a close that tells nobody
// unrepresentable, rather than a hook each path must remember. Re-closing a
// closed row tells nothing.
//
// A PULL REQUEST TAKEN AS THE WORKSPACE'S OWN is told: an owned link is
// stored only through SetWorkspaceLink, and a link that takes a new
// subscription (linkstate.LinkSet.Subscribe) is a pull request the workspace did not
// own before. Storing it again, or relabeling it, takes none and tells
// nothing.
type Reporter struct {
	db  EdgeStore
	hub *Hub
	log dlog.Logger
	// finishes is held from before a finish is stored until it is told.
	finishes edgegate.Gate
}

// ToldStanding answers workspace ID's record as it stands. When it is finished,
// every observer already holds that finish's edge, so whoever reads one and then
// finds no edge of the workspace waiting has been told of the finish.
func (d *Reporter) ToldStanding(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	record, err := d.db.Workspace(ctx, id)
	if err != nil {
		return workspacestate.Workspace{}, fmt.Errorf("wsedges: read how %s stands: %w", id, err)
	}
	d.finishes.Settle()
	return record, nil
}

func (d *Reporter) MarkFinished(ctx context.Context, id ids.WorkspaceID, finish workspacestate.Finish) error {
	before, err := d.db.Workspace(ctx, id)
	if err != nil {
		d.log.Error(op, "could not read a workspace before finishing it, so the finish is refused rather than left untold",
			dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(id), "finish_by": string(finish.By)}, err))
		return fmt.Errorf("wsedges: read %s before its finish: %w", id, err)
	}
	defer d.finishes.Telling()()
	if err := d.db.MarkFinished(ctx, id, finish); err != nil {
		return err
	}
	if !before.Finished {
		d.hub.Finished(before, finish.Outcome)
	}
	return nil
}

func (d *Reporter) SetParent(ctx context.Context, id ids.WorkspaceID, retarget workspacestate.Retarget) (workspacestate.ParentChange, error) {
	change, err := d.db.SetParent(ctx, id, retarget)
	if err != nil {
		return workspacestate.ParentChange{}, err
	}
	d.hub.Retargeted(change)
	return change, nil
}

func (d *Reporter) RestoreParent(ctx context.Context, change workspacestate.ParentChange) (bool, error) {
	stale, err := d.db.RestoreParent(ctx, change)
	if err != nil || stale {
		return stale, err
	}
	d.hub.Retargeted(workspacestate.ParentChange{Workspace: change.Workspace, Before: change.After, After: change.Before})
	return false, nil
}

func (d *Reporter) SetWorkspaceLink(ctx context.Context, id ids.WorkspaceID, set linkstate.LinkSet) ([]linkstate.WorkspaceLink, error) {
	// A PULL REQUEST NEWLY OWNED is the edge: an owned link stored again, or
	// relabeled, while its workspace already owns it is none. The store is
	// the one writer of ownership, so the read before the write sees every
	// ownership an earlier write recorded.
	newlyOwned := false
	if set.Owned && set.PullRequest != nil {
		owner, found, err := d.db.PullRequestOwnerOf(ctx, *set.PullRequest)
		if err != nil {
			return nil, err
		}
		newlyOwned = !found || owner.Closed || owner.Workspace != id
	}
	links, err := d.db.SetWorkspaceLink(ctx, id, set)
	if err != nil {
		return nil, err
	}
	if newlyOwned {
		d.hub.PullRequestOwned(id, *set.PullRequest)
	}
	return links, nil
}
