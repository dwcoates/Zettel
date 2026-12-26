package rollout

import (
	"context"
	"fmt"
	"time"

	"zettel/daemon/internal/changesignal"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/landingbound"
	"zettel/logging/clock"
)

// THE SERVING STANDING.
//
// Every per-workspace rpc refuses before it delegates when this daemon is not
// the one serving the workspace, and the two ways that happens are both facts
// the rollout controller already holds: a workspace it TRANSFERRED AWAY during
// a handover, and a workspace a JOINING successor has been told about but has
// not adopted yet. Nothing else in the daemon knows either, so the standing is
// answered here rather than re-derived from the durable serving row — which
// says who owns the workspace but not that a handover is in flight, and
// carries no successor address for the arm that needs one.

// Standing is a workspace's serving standing on THIS daemon.
type Standing int

// The standings.
const (
	// StandingOwned is the ordinary case: this daemon serves the workspace.
	StandingOwned Standing = iota
	// StandingTransferringAway is a workspace this daemon handed to a
	// successor. The successor's address is what the arm carries.
	StandingTransferringAway
	// StandingNotYetAdopted is a workspace a joining daemon knows about from
	// the intent manifest but has not adopted yet.
	StandingNotYetAdopted
)

// String names a standing for a record.
func (s Standing) String() string {
	switch s {
	case StandingTransferringAway:
		return "transferring_away"
	case StandingNotYetAdopted:
		return "not_yet_adopted"
	default:
		return "owned"
	}
}

// Standing answers a workspace's serving standing on this daemon.
//
// EACH NON-OWNED STANDING DERIVES FROM A FACT THAT NAMES THE WORKSPACE, never
// from how this daemon booted (2026-10-30 17:41-17:54: a successor answered
// not_yet_adopted for workspaces it had CREATED itself, because "joining" was
// read as "owns nothing", and they could not be opened until the handover
// ended).
//   - transferring_away: this daemon handed the workspace over, OR it is
//     handing over and the workspace is outside the served set it fixed
//     (the successor minted it after the create gate closed here).
//   - not_yet_adopted: this daemon is still joining (the outgoing daemon
//     lives and may serve any workspace it did not hand over) or the
//     predecessor's manifest names the workspace, and the workspace is
//     neither adopted nor one this daemon created itself; or a daemon older
//     than the predecessor still serves it (elderServed). A created
//     workspace is in no manifest and no other daemon serves it, so it is
//     owned from its creation.
//
// Anything else is OWNED: a daemon refusing on ignorance would refuse every
// ordinary rpc.
func (c *controller) Standing(ws ids.WorkspaceID) Standing {
	c.mu.Lock()
	defer c.unlockUnchanged()
	return c.standingLocked(ws)
}

// DefaultAdoptionWaitBound is how long AwaitAdopted waits for a workspace a joining
// daemon has not adopted yet: the longest its transfer may first wait for
// landings to end, or a merge queue lead's finish to let go, then its adoption.
//
// TWO LANDINGS COST NO MORE THAN ONE. A transfer may have both to wait out, the
// workspace's own merge ending and another merge's landing that closes the
// workspace, but the second began before the transfer did, so they end side by
// side and the transfer waits for both by one deadline
// (merge.SuspendForTransfer).
//
// THE TRANSFER'S WAIT IS INSIDE THIS ONE, so its bound is taken from the same
// number (landingbound.Transfer): the outgoing daemon lets a workspace go only
// once a landing that is ending it has removed its worktrees, or the act its
// lead's finish carries is done, and a caller who gave
// up before that was told of a failure while the handover went as it should.
const DefaultAdoptionWaitBound = landingbound.Transfer + adoptionBound

// adoptionBound is the adoption's own share of DefaultAdoptionWaitBound.
// Measured 2026-11-16 (the 13:32 rollout, 121 workspaces): a workspace's
// adoption landed 3.3s after its transfer was announced at the median and
// 8.05s at the worst, so the bound is about 2.5 times that worst.
const adoptionBound = 20 * time.Second

// AwaitAdopted implements Controller.
func (c *controller) AwaitAdopted(ctx context.Context, ws ids.WorkspaceID) (Standing, error) {
	limit := c.deps.AdoptionWaitBound
	bound := clock.System{}.NewTimer(limit)
	defer bound.Stop()
	for {
		c.mu.Lock()
		standing := c.standingLocked(ws)
		changed := c.standings.Changed()
		c.unlockUnchanged()
		if standing != StandingNotYetAdopted {
			return standing, nil
		}
		if c.onAdoptionWait != nil {
			c.onAdoptionWait()
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return standing, ctx.Err()
		case <-bound.C:
			err := fmt.Errorf("rollout: workspace %q was not adopted within %s (its adoption is expected within about 8s of its transfer)", ws, limit)
			c.log.Error(opAdopt, "a workspace a caller waited on was not adopted before the bound", dlog.Context{
				dlog.KeyWorkspaceID: string(ws), "bound": limit.String(), "expected": "8.05s", "error": err.Error()})
			return standing, err
		}
	}
}

// standingLocked is Standing under the held lock.
func (c *controller) standingLocked(ws ids.WorkspaceID) Standing {
	if c.transferred[ws] != "" {
		return StandingTransferringAway
	}
	if c.successorsLocked(ws) {
		return StandingTransferringAway
	}
	if c.owned[ws] || c.created[ws] {
		return StandingOwned
	}
	if c.unadoptedLocked(ws) {
		return StandingNotYetAdopted
	}
	return StandingOwned
}

// unadoptedLocked reports that an older daemon may still serve ws, for a
// workspace this daemon does not own. The caller holds c.mu.
func (c *controller) unadoptedLocked(ws ids.WorkspaceID) bool {
	_, elder := c.elderServed[ws]
	return elder || c.joining[ws] || c.joiningMode
}

// successorsLocked reports that a handover in flight fixed a served set this
// workspace is outside of. The caller holds c.mu.
func (c *controller) successorsLocked(ws ids.WorkspaceID) bool {
	slot := c.handover
	return slot != nil && slot.served != nil && !slot.served[ws]
}

// Created implements Controller.
func (c *controller) Created(ws ids.WorkspaceID) {
	c.mu.Lock()
	if c.created == nil {
		c.created = map[ids.WorkspaceID]bool{}
	}
	was := c.created[ws]
	c.created[ws] = true
	joining := c.joiningMode
	c.unlock()
	if !was {
		c.logTransition(opJoin, ws, "serving_standing", "unknown", "owned", dlog.Context{
			"created_here": true, "joining": joining,
		})
		c.mirrorOwnershipChanged()
	}
}

// SuccessorAddress answers the address this daemon's workspaces moved to,
// which is `transferring_away{address}`'s only field. It is the empty string
// when no handover is in flight.
func (c *controller) SuccessorAddress() string {
	c.mu.Lock()
	defer c.unlock()
	if c.successor == "" && c.handover != nil {
		return c.handover.servedSuccessor
	}
	return c.successor
}

// IncumbentAddress implements Controller.
//
// THE INCUMBENT SERVES WHAT THIS DAEMON HAS NOT ADOPTED for as long as this
// daemon is joining, and after its takeover for as long as an older daemon
// still runs its holdouts (eldersRunning). Once none does, no other daemon
// serves anything, so the arm names none and a client waits for the
// adoption.
func (c *controller) IncumbentAddress() string {
	c.mu.Lock()
	defer c.unlock()
	if c.joiningMode || c.eldersRunning {
		return c.deps.IncumbentAddress
	}
	return ""
}

// recordTransfer marks a workspace as handed to the successor at the address
// the announcement named. It is called once per workspace, at the moment the
// transfer notice is pushed: from then on this daemon serves nothing for it.
func (c *controller) recordTransfer(ws ids.WorkspaceID, successor string) {
	c.mu.Lock()
	if c.transferred == nil {
		c.transferred = map[ids.WorkspaceID]string{}
	}
	previous := c.transferred[ws]
	c.transferred[ws] = successor
	c.successor = successor
	c.unlock()
	c.logTransition(opTransfer, ws, "serving_standing", previous, successor, nil)
	c.log.Debug(opTransfer, "the workspace's serving standing is transferring_away", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "successor": successor,
	})
}

// untransfer undoes recordTransfer for a workspace this daemon took back: its
// per-workspace rpcs are served here again, and the rendezvous its
// announcement armed is settled and disarmed so nothing waits on an adoption
// that will not happen here.
func (c *controller) untransfer(ws ids.WorkspaceID) (wasTransferred bool) {
	c.mu.Lock()
	previous, wasTransferred := c.transferred[ws]
	delete(c.transferred, ws)
	e, armed := c.rendezvous[ws]
	delete(c.rendezvous, ws)
	c.unlock()
	if armed {
		e.settle(ErrReclaimed)
	}
	c.logTransition(opTransfer, ws, "serving_standing", previous, "", dlog.Context{"reclaimed": true})
	return wasTransferred
}

// ServesIntake implements Controller.
//
// THE TWO DAEMONS OF A HANDOVER NEVER BOTH ANSWER TRUE. The incumbent answers
// false from the moment it claims the rollout slot, before it spawns anything;
// the successor answers false until it owns every workspace it was handed,
// which is only after the incumbent released each of them. A handover that is
// abandoned empties the slot, so the incumbent takes intake again. One whose
// transfers partly failed keeps its slot (it does not exit), and the successor
// never finishes joining, so NEITHER takes intake: the entries wait on disk,
// beside the ERROR that handover already stated, rather than being taken by a
// daemon that may not serve their workspace.
func (c *controller) ServesIntake() bool {
	c.mu.Lock()
	defer c.unlock()
	return c.servesIntakeLocked()
}

// servesIntakeLocked is ServesIntake under the held lock.
func (c *controller) servesIntakeLocked() bool {
	return !c.stillJoiningLocked() && c.handover == nil
}

// IntakeChanged implements Controller.
func (c *controller) IntakeChanged() <-chan struct{} {
	c.mu.Lock()
	defer c.unlock()
	return c.intake.changed.Changed()
}

// ServesQueue implements Controller.
//
// THE MERGE QUEUE NEVER ADVANCES ACROSS A HANDOVER (owner ruling,
// 2026-11-13). The incumbent answers false from the moment it claims the
// rollout slot, before it spawns anything, so no merge lands while the two
// daemons trade workspaces; the successor answers true from the moment it
// owns the first workspace it was handed, which is the moment it is fully
// up, without waiting for the rest (ServesWorkspace holds each merge to its
// own workspace's transfer). A handover that is abandoned empties the slot,
// and the incumbent's queue runs again.
func (c *controller) ServesQueue() bool {
	c.mu.Lock()
	defer c.unlock()
	return c.servesQueueLocked()
}

// servesQueueLocked is ServesQueue under the held lock.
func (c *controller) servesQueueLocked() bool {
	if c.handover != nil {
		return false
	}
	if !c.joiningMode {
		return true
	}
	if !c.manifestSeen {
		return false
	}
	for ws := range c.joining {
		if c.owned[ws] {
			return true
		}
	}
	return len(c.joining) == 0
}

// QueueChanged implements Controller.
func (c *controller) QueueChanged() <-chan struct{} {
	c.mu.Lock()
	defer c.unlock()
	return c.queue.changed.Changed()
}

// ServesWorkspace implements Controller: false for a workspace this daemon
// handed to a successor, and, while joining, for every one it neither finished
// adopting nor created.
func (c *controller) ServesWorkspace(ws ids.WorkspaceID) bool {
	_, here := c.WhoServes(ws)
	return here
}

// UnknownDaemon is WhoServes' name for a daemon it was not told: a workspace
// handed here by a manifest that named no outgoing daemon, or one no manifest
// named while this daemon is still joining.
const UnknownDaemon = "unknown"

// WhoServes implements Controller.
func (c *controller) WhoServes(ws ids.WorkspaceID) (daemon string, here bool) {
	c.mu.Lock()
	defer c.unlock()
	if successor, gone := c.transferred[ws]; gone {
		return namedDaemon(successor), false
	}
	// UNTIL THE TAKEOVER THIS DAEMON KNOWS OF NO ELDER, so every workspace it
	// neither adopted nor created may be another's (servedByOlderLocked): the
	// queue runs from the first adoption on, and read as this daemon's, a
	// workspace an elder ran a turn in could lose its worktree to a landing.
	if !c.servedByOlderLocked(ws) {
		return string(c.deps.Instance), true
	}
	// A WORKSPACE HANDED HERE AND NOT ADOPTED YET is still its outgoing
	// daemon's, after this daemon's takeover too: an older daemon keeps its
	// holdouts until each is free to move (adoptStragglers marks owned only
	// what no daemon serves).
	// So is one an older daemon still serves that no manifest named.
	if elder, ok := c.elderServed[ws]; ok {
		return namedDaemon(string(elder)), false
	}
	var outgoing string
	if e, armed := c.rendezvous[ws]; armed {
		outgoing = string(e.outgoing)
	}
	return namedDaemon(outgoing), false
}

// MergesComing implements Controller. Until the takeover this daemon knows of no
// elder, so every workspace it neither owns nor created may be on its way.
func (c *controller) MergesComing(ws ids.WorkspaceID) bool {
	c.mu.Lock()
	defer c.unlock()
	if c.mergesHanded[ws] || c.transferred[ws] != "" {
		return false
	}
	if c.joiningMode {
		return c.joining[ws] || (!c.owned[ws] && !c.created[ws])
	}
	// ONE THE MANIFEST NAMED STAYS ON AN OLDER DAEMON until its work there ends,
	// so only an adoption begun here brings its merges.
	e, armed := c.rendezvous[ws]
	return c.joining[ws] && (c.owned[ws] || armed && e.adopting)
}

// namedDaemon is NAME, or UnknownDaemon for an empty one.
func namedDaemon(name string) string {
	if name == "" {
		return UnknownDaemon
	}
	return name
}

// KnownServed implements Controller.
func (c *controller) KnownServed(ws ids.WorkspaceID) bool {
	c.mu.Lock()
	defer c.unlock()
	return c.standingLocked(ws) == StandingOwned && !c.ownerUnknownLocked(ws)
}

// ownerUnknownLocked reports that WS may be an older daemon's, because which
// workspaces those serve could not be read (servedUnknown) and nothing else says
// it is this daemon's. The caller holds c.mu.
func (c *controller) ownerUnknownLocked(ws ids.WorkspaceID) bool {
	return c.servedUnknown && !c.owned[ws] && !c.created[ws]
}

// answerLatch is one standing answer as of the last unlock, and the
// broadcast its changes are announced on. Its zero value is ready; the
// caller sets the answer before any waiter reads it.
type answerLatch struct {
	answer  bool
	changed changesignal.Signal
}

// set records ANSWER, announcing it when it changed.
func (l *answerLatch) set(answer bool) {
	if answer == l.answer {
		return
	}
	l.answer = answer
	l.changed.Notify()
}

// servesBasis is everything WhoServes decides on, in a form two unlocks can
// compare. Every one of its sets changes by gaining or losing workspaces, never
// by trading one for another in a single critical section, so its size changes
// whenever it does.
type servesBasis struct {
	transferred, owned, created, elderServed, joining int
	joiningMode                                       bool
}

// servesBasisLocked is the basis WhoServes answers on now. The lock is held.
func (c *controller) servesBasisLocked() servesBasis {
	return servesBasis{
		transferred: len(c.transferred), owned: len(c.owned), created: len(c.created),
		elderServed: len(c.elderServed), joining: len(c.joining), joiningMode: c.joiningMode,
	}
}

// ServingChanged implements Controller.
func (c *controller) ServingChanged() <-chan struct{} {
	c.mu.Lock()
	defer c.unlock()
	return c.servesChanged.Changed()
}

// unlock releases mu, first signaling a change of ServesIntake's,
// ServesQueue's or ServesWorkspace's answer that the critical section made: the
// one place their waiters are told, so every mutation of the fields the answers
// read tells them.
func (c *controller) unlock() {
	if basis := c.servesBasisLocked(); basis != c.serves {
		c.serves = basis
		c.servesChanged.Notify()
	}
	c.intake.set(c.servesIntakeLocked())
	c.standings.Notify()
	c.queue.set(c.servesQueueLocked())
	c.mu.Unlock()
}

// unlockUnchanged releases mu after a critical section that only read, telling
// nobody.
//
// A WAIT ON A STANDING READS IT THIS WAY, and so does Standing. A wait that
// looked and released through unlock closed the channel it had just taken,
// so it woke itself, and every other wait, again and again, a core's work for
// as long as the wait stood.
func (c *controller) unlockUnchanged() { c.mu.Unlock() }
