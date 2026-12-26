package sidebar

import (
	"reflect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/wsm"
)

// RenderLevel exposes renderLevel, the level a render's timing record is
// written at.
var RenderLevel = renderLevel

// SortWorkspaces exposes sortWorkspaces to the external test package.
var SortWorkspaces = sortWorkspaces

// SortRepositories exposes sortRepositories to the external test package.
var SortRepositories = sortRepositories

// SortSubsections exposes sortSubsections to the external test package.
var SortSubsections = sortSubsections

// SortMergedNewestFirst exposes sortMergedNewestFirst to the external test
// package.
var SortMergedNewestFirst = sortMergedNewestFirst

// SortBackloggedNewestFirst exposes sortBackloggedNewestFirst to the external test
// package.
var SortBackloggedNewestFirst = sortBackloggedNewestFirst

// RunningTurnStart exports runningTurnStart, the one reading of "a turn is
// running" off the footer clock.
var RunningTurnStart = runningTurnStart

// DepartureArm exports departureArm, the arms a quiet roster still
// publishes.
var DepartureArm = departureArm

// DrawnArm exports drawnArm, the one arm a workspace's status is drawn with.
var DrawnArm = drawnArm

// ProjectArm exports projectArm, the one projection of the footer's status
// onto a roster arm.
var ProjectArm = projectArm

// PatchedRegistry exposes patchedRegistry, the registry a select's change
// installs into.
var PatchedRegistry = patchedRegistry

// SetOnQueued installs the hook the combined commit tells the queue's depth
// each time a change joins it (combine.go).
func SetOnQueued(r Resolver, hook func(depth int)) { r.(*resolver).onQueued = hook }

// SetOnSettleWaits installs the hook Settle tells each time it waits for an
// earlier batch's report (combine.go).
func SetOnSettleWaits(r Resolver, hook func()) { r.(*resolver).onSettleWaits = hook }

// OwnMergeDrawn exposes ownMergeDrawn to the external test package.
var OwnMergeDrawn = ownMergeDrawn

// OpenCount exposes openCount, the one count every Open-section count is.
var OpenCount = openCount

// UnrenderedHolding answers a resolver whose registry carries WORKSPACES and
// that has rendered nothing yet, as a daemon that just booted or joined is
// until its first render.
func UnrenderedHolding(workspaces ...wsm.Workspace) Resolver {
	c := &core{state: newRosterState(), log: dlog.NewTestSurfaces()}
	c.initQueue()
	c.state.reg.Workspaces = workspaces
	c.state.index = indexRegistry(c.state.reg)
	return c.commitView()
}

// UnrenderedRegistry answers a resolver holding REG that has rendered nothing
// yet, as a daemon that just booted or joined is until its first render.
func UnrenderedRegistry(reg Registry) Resolver {
	c := &core{state: newRosterState(), log: dlog.NewTestSurfaces()}
	c.initQueue()
	c.state.reg = reg
	c.state.index = indexRegistry(c.state.reg)
	return c.commitView()
}

// ClickOf exports clickOf, what a click on a workspace's row does.
var ClickOf = clickOf

// NarrowTabs exposes narrowTabs, so its invariant failure is tested on a
// hand-built tree.
var NarrowTabs = narrowTabs

// HiddenOf exports hiddenOf, the one subtraction of a hidden count.
var HiddenOf = hiddenOf

// KeptTreeIsFresh reports whether the Open tree R's last render drew equals
// one built now from what R holds, field for field, so a move the tree's key
// (openTreeKey) misses, or a render that wrote into the shared tree, is seen.
func KeptTreeIsFresh(r Resolver) bool {
	held := r.(*resolver)
	held.mu.Lock()
	defer held.mu.Unlock()
	log := dlog.Nowhere()
	return reflect.DeepEqual(held.state.tree, held.drawTree(held.queueSpace(log).filing(held.state.record), log))
}

// SameQueue exports sameQueue, whether two statements of a merge queue are
// the same.
var SameQueue = sameQueue
