package sidebar

import (
	"reflect"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/ids"
)

// A RENDER COSTS WHAT CHANGED, NOT WHAT THE REGISTRY HOLDS.
//
// A change of what the roster draws republishes all of it, and a render used
// to derive every registered workspace's arm and build every workspace's row,
// closed ones included, resolving a log sink for each by a scan of the registry. On
// 2026-11-23 a handover's successor held 1,529 workspaces, about 1,500 of
// them closed: every edge of every adopted session waited on renders of all
// of them, and `daemon.lockwatch.stall` fired twice on the watchers waiting.
//
// So each workspace's arm and row are KEPT from the render that derived them,
// with the inputs they were derived from (keptKey), and a render derives
// again only those whose inputs moved:
//   - a change about one workspace (a workspace-scoped mutation, the
//     footer's status edge) moves that workspace's version alone;
//   - a registry install moves the version of each workspace whose record or
//     session record changed, and of its parent, whose detail lists it
//     (diffRegistry); any other drawn part of the registry moving moves the
//     epoch;
//   - a merge queue's statement moves the version of what each row draws of
//     the queues, for the rows it moved it for (keepRowQueues);
//   - every other change (the version, incumbent arms, a repository's
//     divergence, a quiet resync) moves the epoch, which every workspace's key
//     carries.
// A row's key also carries what the render decides before any row is drawn
// (its arm, its visibility) and the selection, so a row is rebuilt whenever
// any of them moves. The one arm read off the clock (a backlogged workspace's
// lapsing cache, armReadsClock) is derived on every render.

// keptKey is the inputs of a workspace's kept facts: its own version and the
// roster's epoch.
type keptKey struct {
	version, epoch uint64
}

// rowKey is the inputs of a workspace's kept row: its keptKey and what the
// render decided for it before drawing any row.
type rowKey struct {
	keptKey
	arm        string
	visibility visibilitystate.Visibility
	current    bool
	// page is the page verdict, which a clock flips with no other input.
	page bool
	// queue is what the row draws of the merge queues (kept.queueVersion).
	queue uint64
	// oneShotsMember is whether the render draws the row inside a one-shots
	// space (frontend.v1.RosterRow.one_shots_member).
	oneShotsMember bool
}

// kept is what the renders keep for one workspace.
type kept struct {
	// version moves with every change about the workspace (touch).
	version uint64
	// queueVersion moves with what the workspace's row draws of the merge
	// queues (keepRowQueues). It is the row's alone: no arm reads a queue.
	queueVersion uint64

	// arm and judged are the arms resolveArms last derived, from armKey.
	armKey  keptKey
	armKept bool
	arm     string
	judged  string

	// footer is the workspace's footer as the roster last read it, from
	// footerKey (keepFooter).
	footerKey  keptKey
	footerKept bool
	footer     footerRead

	// row is the row last built, from rowKey; factsKey are the inputs its
	// facts were last derived from, by a full render or a facts-only one.
	rowKey    rowKey
	row       *frontendv1.RosterRow
	factsKey  rowKey
	factsKept bool

	// sink is the workspace's resolved log sink (sinks.go).
	sink sink
}

// registryIndex is what the roster derives from one registry, once per
// install rather than once per render.
type registryIndex struct {
	// at is each workspace's index in the registry's Workspaces.
	at map[ids.WorkspaceID]int
	// sessions are the durable session records, by workspace.
	sessions map[ids.WorkspaceID]*sessionstate.Session
	// children are each workspace's children (childrenOf).
	children map[ids.WorkspaceID][]workspacestate.Workspace
	// lists are the registry sorted into its lists (partitionOf), and closed
	// the closed list in roster order (sortWorkspaces).
	lists  partition
	closed []workspacestate.Workspace
	// mergedNewest is the merged list most recent first
	// (sortMergedNewestFirst), mergedByRepo that order repository by
	// repository, and mergedSet the merged workspaces' ids (mergedSetOf).
	mergedNewest []workspacestate.Workspace
	mergedByRepo map[ids.RepoID][]workspacestate.Workspace
	mergedSet    []ids.WorkspaceID
}

// indexRegistry derives REG's index.
func indexRegistry(reg Registry) registryIndex {
	out := registryIndex{
		at:       make(map[ids.WorkspaceID]int, len(reg.Workspaces)),
		sessions: make(map[ids.WorkspaceID]*sessionstate.Session, len(reg.Sessions)),
		children: childrenOf(reg.Workspaces),
		lists:    partitionOf(reg.Workspaces),
	}
	for i := range reg.Workspaces {
		out.at[reg.Workspaces[i].ID] = i
	}
	for i := range reg.Sessions {
		out.sessions[reg.Sessions[i].Workspace] = &reg.Sessions[i]
	}
	out.closed = sortWorkspaces(out.lists.closed)
	out.mergedSet = mergedSetOf(out.lists.merged)
	out.mergedNewest = sortMergedNewestFirst(out.lists.merged)
	out.mergedByRepo = map[ids.RepoID][]workspacestate.Workspace{}
	for _, ws := range out.mergedNewest {
		out.mergedByRepo[ws.Repo] = append(out.mergedByRepo[ws.Repo], ws)
	}
	return out
}

// record answers WS's record in the registry the roster holds, through its
// index, and whether the registry carries it. The record is the registry's
// own, read and never written. Caller holds mu.
func (r *rosterState) record(ws ids.WorkspaceID) (*workspacestate.Workspace, bool) {
	at, ok := r.index.at[ws]
	if !ok {
		return nil, false
	}
	return &r.reg.Workspaces[at], true
}

// keptOf answers WS's kept facts, made at the first ask. Caller holds mu.
func (r *rosterState) keptOf(ws ids.WorkspaceID) *kept {
	k, ok := r.kept[ws]
	if !ok {
		k = &kept{}
		r.kept[ws] = k
	}
	return k
}

// touch moves WS's version: every fact kept for it is derived again.
// Caller holds mu.
func (r *rosterState) touch(ws ids.WorkspaceID) {
	r.keptOf(ws).version++
	delete(r.restamped, ws)
}

// touchAll moves the epoch: every fact kept for every workspace is derived
// again. Caller holds mu.
func (r *rosterState) touchAll() {
	r.epoch++
	clear(r.restamped)
}

// keyOf answers WS's keptKey now. Caller holds mu.
func (r *rosterState) keyOf(ws ids.WorkspaceID) keptKey {
	return keptKey{version: r.keptOf(ws).version, epoch: r.epoch}
}

// rowKeyOf answers the key WS's row is drawn from in this render, whose arm
// for it is ARM. Caller holds mu.
func (r *resolver) rowKeyOf(ws ids.WorkspaceID, arm string, rc rowContext) rowKey {
	return rowKey{
		keptKey:    r.state.keyOf(ws),
		arm:        arm,
		visibility: r.state.visibility[ws],
		current:    rc.selected != nil && *rc.selected == ws,
		page:       r.state.page[ws],
		queue:      r.state.keptOf(ws).queueVersion,
		// A MOVE INTO OR OUT OF THE ONE-SHOTS SPACE redraws the row, whose
		// marker says where it is drawn.
		oneShotsMember: r.state.oneShotsMembers[ws],
	}
}

// setRegistry installs REG as the registry the roster holds, with its index,
// and moves the version of everything it changed (diffRegistry). Every
// install of a registry goes through it. It answers whether REG differs from
// the one before in anything a roster is resolved from. Caller holds mu.
func (r *resolver) setRegistry(reg Registry) bool {
	before, beforeIndex, seen := r.state.reg, r.state.index, r.state.regSeen
	r.state.reg = reg
	r.state.index = indexRegistry(reg)
	r.keepMergedMentions()
	if !seen {
		r.state.installs++
		r.state.touchAll()
		return true
	}
	moved := diffRegistry(r.state, before, beforeIndex, reg)
	if moved {
		r.state.installs++
	}
	return moved
}

// diffRegistry moves the version of every workspace whose record or session
// record differs between BEFORE and AFTER, and of each such workspace's
// parent before and after (detail lists its children); a workspace AFTER no
// longer carries moves its parent's. Any other part of the registry moving
// moves the epoch. It answers whether anything differed but the revision: a
// workspace that left, or one whose place among the records moved, is a
// difference no version tells of. Caller holds mu.
func diffRegistry(state *rosterState, before Registry, beforeIndex registryIndex, after Registry) bool {
	if !sameArrangement(before, after) {
		state.touchAll()
		return true
	}
	moved := len(before.Workspaces) != len(after.Workspaces) || !sameSelection(before.Current, after.Current)
	touchWithParent := func(ws workspacestate.Workspace) {
		moved = true
		state.touch(ws.ID)
		if ws.Parent != nil {
			state.touch(*ws.Parent)
		}
	}
	seen := make(map[ids.WorkspaceID]bool, len(after.Workspaces))
	for i := range after.Workspaces {
		rec := &after.Workspaces[i]
		seen[rec.ID] = true
		at, ok := beforeIndex.at[rec.ID]
		if !ok {
			touchWithParent(*rec)
			continue
		}
		moved = moved || at != i
		old := &before.Workspaces[at]
		if !reflect.DeepEqual(*old, *rec) {
			touchWithParent(*old)
			touchWithParent(*rec)
			continue
		}
		if !reflect.DeepEqual(beforeIndex.sessions[rec.ID], state.index.sessions[rec.ID]) {
			touchWithParent(*rec)
		}
	}
	for i := range before.Workspaces {
		if old := before.Workspaces[i]; !seen[old.ID] && old.Parent != nil {
			state.touch(*old.Parent)
		}
	}
	return moved
}

// sameArrangement reports whether BEFORE and AFTER agree on every part of a
// registry but its workspaces, their sessions and its selection, which
// diffRegistry and the row keys follow on their own, and its revision, which
// no row draws.
func sameArrangement(before, after Registry) bool {
	return reflect.DeepEqual(before.Repositories, after.Repositories) &&
		reflect.DeepEqual(before.Subsections, after.Subsections) &&
		reflect.DeepEqual(before.RepositoryBlocks, after.RepositoryBlocks) &&
		reflect.DeepEqual(before.Tasks, after.Tasks) &&
		reflect.DeepEqual(before.View, after.View)
}
