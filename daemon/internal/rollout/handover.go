package rollout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/logsite"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/backoff"
	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/logging/clock"
)

// FaultAdoptionExpired is the fault kind an expired adoption window records.
const FaultAdoptionExpired = health.KindAdoptionWindowExpired

// handoverPlan is what the announcement settled and the transfers run on: the
// successor's address, the two lists `served` split, and the participants each
// workspace had AT THE ANNOUNCEMENT.
type handoverPlan struct {
	successor  string
	workspaces []workspacestate.Workspace
	// untransferable is what is stood down here before the exit instead of
	// moving (served), and whatever finished before its transfer could hand it
	// over (endFinished), which mu guards.
	untransferable []workspacestate.Workspace
	snapshot       map[ids.WorkspaceID]Participants
	// folded marks each workspace that was not visible when the handover was
	// announced, by its persisted visibility (foldedRows). A folded workspace
	// transfers after every unfolded one.
	folded map[ids.WorkspaceID]bool
	forced bool
	fields dlog.Context
	// restart marks a STOP-THEN-START rollout (Restart): no successor is
	// listening, so a workspace's serving stands down with no transfer notice
	// and no adoption window, and the end spawns a replacement and exits.
	restart bool
	// slot is the rollout slot a restart claimed, released if it abandons.
	slot *handoverSlot
	// mu guards moved, finished, reoffers and untransferable.
	mu sync.Mutex
	// moved is what each of a restart's stand-downs took, so an abandoned
	// restart takes every one of them back.
	moved map[ids.WorkspaceID]movedWorkspace
	// finished is what finished before its transfer could hand it over
	// (endFinished), so an abandoned restart lets go of what the transfer took
	// of each.
	finished []finishedWorkspace
	// reclaimed counts the workspaces this daemon took BACK after handing
	// them toward the successor and will not offer again: a take-back that
	// did not finish cleanly (one that did is offered again, errServedWhole). A
	// reclaimed workspace is served here again, so a handover with any
	// cannot finish and does not exit.
	reclaimed atomic.Int32
	// reoffers counts, per workspace, the times an expired adoption window
	// sent it back to the successor; it paces the next offer.
	reoffers map[ids.WorkspaceID]int
}

// errServedWhole marks a transfer that failed while the workspace was still
// whole here: nothing reached the successor, or the take-back finished
// cleanly. Such a workspace is offered to the successor again (reoffer).
//
// A HANDOVER CONVERGES; A FAILED TRANSFER DOES NOT END IT. A transfer that
// failed used to count against the handover for good: the incumbent logged
// that it could not finish and kept serving, while the successor kept every
// workspace it had already adopted and waited on an exit that never came --
// two daemons serving one fleet, and a fresh Emacs, linked by daemon.addr to
// the incumbent, refused every workspace (2026-10-26: one waiting merge's
// rebase took 2.3s to let go of a 2s bound, and 58 of 59 workspaces stood on
// the successor until the incumbent was stopped by hand).
var errServedWhole = errors.New("rollout: the workspace is served here whole; it is offered to the successor again")

// failedTransfer is a transfer's failure past its quiesce: its cause, joined
// with the take-back's own failure when the take-back did not finish cleanly
// -- never offered again, as a take-back that did not finish would move what
// is not whole -- and with errServedWhole when it did.
func failedTransfer(cause, takeBack error) error {
	if takeBack != nil {
		return errors.Join(cause, takeBack)
	}
	return errors.Join(cause, errServedWhole)
}

// ErrAlreadyRollingOut refuses a second handover while one is in flight.
//
// A HANDOVER IN FLIGHT IS NEVER STARTED AGAIN. It may stand for as long as a
// workspace stays busy, and its successor was spawned from the build on disk
// when it began; a second handover would spawn a second successor beside the
// first, and the two would race for every workspace this daemon releases.
type ErrAlreadyRollingOut struct {
	// WaitingOn is the workspaces the handover in flight has not transferred.
	WaitingOn []ids.WorkspaceID
}

func (e *ErrAlreadyRollingOut) Error() string {
	return fmt.Sprintf("rollout: a handover is already in flight, waiting on %d workspace(s)", len(e.WaitingOn))
}

// RollingOut implements Controller: whether a handover is in flight, and the
// workspaces it has not transferred yet.
func (c *controller) RollingOut() ([]ids.WorkspaceID, bool) {
	c.mu.Lock()
	defer c.unlock()
	if c.handover == nil {
		return nil, false
	}
	return c.waitingLocked(), true
}

// waitingLocked lists the workspaces the handover in flight is still
// transferring, sorted: its own holdouts. It never reads the adopt
// rendezvous, which on a daemon that once joined still holds the workspaces
// it adopted then, closed ones among them (2026-11-15: a refused deploy named
// two closed workspaces the handover was not waiting on). The caller holds
// c.mu.
func (c *controller) waitingLocked() []ids.WorkspaceID {
	waiting := make([]ids.WorkspaceID, 0, len(c.handover.holdouts))
	for ws := range c.handover.holdouts {
		waiting = append(waiting, ws)
	}
	sort.Slice(waiting, func(i, j int) bool { return waiting[i] < waiting[j] })
	return waiting
}

// handoverSlot is the one handover in flight and the successor it spawned.
type handoverSlot struct {
	// successor is nil until the spawn answers a process; from then on the
	// slot owns it.
	successor Successor
	// armed is the rendezvous entries this handover's announcement armed, so
	// an abandoned handover disarms exactly what it armed.
	armed []ids.WorkspaceID
	// served is the WHOLE of what this daemon serves for the handover, fixed
	// when the create gate is closed and the list is taken (beginHandover).
	// Nil until then. From then on a workspace absent from it is the
	// successor's (it was created there), so this daemon answers it
	// transferring_away to successor rather than serving it.
	served map[ids.WorkspaceID]bool
	// servedSuccessor is the address served's absentees are pointed to.
	servedSuccessor string
	// holdouts is every workspace this handover asked to transfer whose
	// transfer has not finished: what a refused second handover names. Nil
	// until the served set is fixed.
	holdouts map[ids.WorkspaceID]bool
	// sealed is set once this daemon takes no more workspaces from an older
	// one (sealAdoptions): whatever is still unadopted moves to the newest
	// daemon, never through this one.
	sealed bool
	// restart is set for a layout restart's (beginRestart), whose workspaces
	// move to no daemon that runs yet.
	restart bool
}

// claimHandover claims the successor slot, or refuses naming what the
// handover in flight is still waiting on. The slot is never emptied on
// success: a handover that completes ends in this process's exit.
//
// THE SCHEDULED DRAIN STANDS ASIDE WITH THE CLAIM. A handover detaches each
// session it moves, which a drain waiting for that workspace read as quiet:
// it stopped the daemon with seven workspaces not yet transferred
// (2026-12-23). A daemon already exiting for a schedule claims nothing.
//
// A SLOT HELD AGAINST ROLLOUTS IS WAITED FOR (HoldRollouts), never refused: its
// holder gives it back within seconds, and a refused deploy would not run again.
func (c *controller) claimHandover(ctx context.Context) (*handoverSlot, error) {
	slot := &handoverSlot{}
	if err := c.lockUnheld(ctx); err != nil {
		return nil, err
	}
	if c.handover != nil {
		err := &ErrAlreadyRollingOut{WaitingOn: c.waitingLocked()}
		c.unlock()
		return nil, err
	}
	c.handover = slot
	c.unlock()
	if err := c.deps.StandDrainAside(); err != nil {
		c.mu.Lock()
		c.handover = nil
		c.unlock()
		return nil, fmt.Errorf("rollout: claim the handover: %w", err)
	}
	return slot, nil
}

// abandonHandover ends a handover that FAILED before it was accepted: it stops
// the successor the slot holds, disarms the rendezvous the announcement armed,
// and only then empties the slot, so the next attempt is not refused by one
// that will never finish.
//
// THE SLOT IS EMPTIED ONLY ON THE SUCCESSOR'S CONFIRMED DEATH. A successor
// that would not stop is still a joining daemon polling the manifest path;
// emptying the slot then would let the next deploy spawn a second one beside
// it, and the two would race for every workspace. So the slot stays claimed,
// every later handover is refused as already in flight, and the record below
// names the pid-bearing cause for the operator.
func (c *controller) abandonHandover(ctx context.Context, slot *handoverSlot, fields dlog.Context, cause error) {
	c.reopenCreates("the handover was abandoned", fields)
	if slot.successor != nil {
		if err := slot.successor.Stop(ctx); err != nil {
			c.log.Error(opHandover, "the abandoned handover's successor could not be stopped; the handover stays in flight so no second successor is spawned beside it",
				dlog.WithCause(dlog.Merge(fields, dlog.Context{"abandoned_because": cause.Error()}), err))
			return
		}
		c.log.Info(opHandover, "stopped the abandoned handover's successor", fields)
	}
	c.mu.Lock()
	for _, ws := range slot.armed {
		delete(c.rendezvous, ws)
	}
	if c.handover == slot {
		c.handover = nil
	}
	c.unlock()
	c.deps.StandDrainBack()
	for _, ws := range slot.armed {
		c.logTransition(opHandover, ws, "rendezvous", "armed", "unarmed", dlog.Context{"abandoned": true})
	}
	c.log.Info(opHandover, "the abandoned handover released its slot; the next handover may begin", fields)
}

// fixServed records the handover's served set on its slot. The create gate
// is already closed, so nothing joins this daemon's set after it: every
// workspace outside it was minted by the successor, and is answered
// transferring_away to it (Standing) and never brought up here.
func (c *controller) fixServed(slot *handoverSlot, successor string, workspaces, untransferable []workspacestate.Workspace, fields dlog.Context) {
	served := make(map[ids.WorkspaceID]bool, len(workspaces)+len(untransferable))
	for _, ws := range workspaces {
		served[ws.ID] = true
	}
	for _, ws := range untransferable {
		served[ws.ID] = true
	}
	holdouts := make(map[ids.WorkspaceID]bool, len(workspaces))
	for _, ws := range workspaces {
		holdouts[ws.ID] = true
	}
	c.mu.Lock()
	slot.served, slot.servedSuccessor, slot.holdouts = served, successor, holdouts
	c.unlock()
	c.log.Info(opHandover, "fixed the handover's served set; any other workspace is the successor's", dlog.Merge(fields, dlog.Context{
		"served": len(served),
	}))
}

// beginHandover is everything up to and including the announcement and the
// intent manifest: SPAWN, list what is served, ANNOUNCE, snapshot, record.
// It is bounded — nothing in it waits on a workspace — which is what lets a
// caller answer "the rollout was accepted" before the unbounded part starts.
//
// EVERY FAILURE PAST THE CLAIM ABANDONS THE HANDOVER through one door
// (abandonHandover), which stops whatever successor the spawn started before
// it lets the slot go.
func (c *controller) beginHandover(ctx context.Context, ask Ask) (*handoverPlan, error) {
	force := ask.Force
	slot, err := c.claimHandover(ctx)
	if err != nil {
		// INFO, NOT WARN: the refusal is the contract's own answer to a caller
		// that asked twice, and nothing about it is wrong with this daemon. A
		// wait for a held slot recorded its own end.
		if !errors.Is(err, ErrRolloutsHeld) {
			c.log.Info(opHandover, "refused a handover while one is already in flight",
				dlog.WithCause(dlog.Context{"self_address": c.deps.SelfAddress}, err))
		}
		return nil, err
	}
	fields := dlog.Context{"self_address": c.deps.SelfAddress, "forced": force}
	if err := c.clearStaleManifest(fields); err != nil {
		c.abandonHandover(ctx, slot, fields, err)
		return nil, err
	}
	successor, err := c.deps.Spawner.Spawn(ctx, c.deps.SelfAddress)
	if successor != nil {
		slot.successor = successor
	}
	if err != nil {
		c.log.Error(opHandover, "the successor did not come up; nothing was announced",
			dlog.WithCause(dlog.Merge(fields, dlog.Context{"successor_started": successor != nil}), err))
		c.openSuccessorFault(ctx, err, fields)
		c.abandonHandover(ctx, slot, fields, err)
		return nil, fmt.Errorf("rollout: handover: spawn the successor: %w", err)
	}
	address := successor.Address()
	fields = dlog.Merge(fields, dlog.Context{"successor": address, "successor_pid": successor.PID()})
	// NOTHING IS ANNOUNCED, QUIESCED OR TRANSFERRED TO A SUCCESSOR THAT HAS
	// NOT ANSWERED. Its address report only says its listener is bound; the
	// 2026-09-27 successor bound, reported, and died 3ms later on a state
	// layout it could not read, and every workspace handed to it was left
	// held with no daemon serving it. So the handover stops here, before a
	// single workspace is touched, unless the successor answers a health
	// probe -- and a successor that dies first is named with its exit.
	ready, cancelReady := clock.System{}.WithTimeout(ctx, c.deps.ReadyBound)
	err = successor.Ready(ready)
	cancelReady()
	if err != nil {
		c.log.Error(opHandover, "the successor never proved it was serving; the handover is abandoned before any workspace was quiesced or announced, and this daemon keeps serving",
			dlog.WithCause(dlog.Merge(fields, dlog.Context{"ready_bound": c.deps.ReadyBound.String()}), err))
		c.openSuccessorFault(ctx, err, fields)
		c.abandonHandover(ctx, slot, fields, err)
		return nil, fmt.Errorf("rollout: handover: the successor never proved it was serving: %w", err)
	}
	c.log.Info(opHandover, "the successor answered its health probe; it is serving in joining mode", fields)
	c.closeSuccessorFaults(ctx, fields)

	if err := c.closeCreates(c.lifetime(ctx), address, fields); err != nil {
		c.abandonHandover(ctx, slot, fields, err)
		return nil, err
	}

	// NO WORKSPACE JOINS THIS DAEMON'S SET ONCE IT IS LISTED: the creates are
	// closed above, and the adoptions from an older daemon here.
	if err := c.sealAdoptions(ctx, slot, fields); err != nil {
		c.abandonHandover(ctx, slot, fields, err)
		return nil, err
	}
	workspaces, untransferable, err := c.served(ctx)
	if err != nil {
		c.log.Error(opHandover, "could not list what this daemon serves; the handover is abandoned before anything was announced",
			dlog.WithCause(fields, err))
		c.abandonHandover(ctx, slot, fields, err)
		return nil, err
	}
	// THE VISIBILITY IS READ BEFORE THE ANNOUNCEMENT, from the workspaces
	// listed above, as the participants are snapshotted at it: what the
	// handover loads and in what order it moves the workspaces are decided
	// from the sidebar as it stood when it began,
	// never from what it has become by each transfer (owner ruling,
	// 2026-11-13).
	folded := foldedRows(workspaces)
	workspaces = unfoldedFirst(c.adoptionOrdered(workspaces), folded)
	c.fixServed(slot, address, workspaces, untransferable, fields)
	// THE SUCCESSOR KNOWS EMACS BEFORE THE FIRST WORKSPACE IS ITS OWN: what it
	// has for Emacs about a workspace it adopted reaches Emacs through this
	// daemon, until Emacs links to it.
	c.deps.Pusher.RelayEditors()

	announced := daemonaddr.ClientAddress(c.deps.SharedAddress(), address)
	c.deps.Announcer.ShutdownAnnounced(&zettelv1.DaemonShutdownAnnounced{
		Address: &announced,
		Cause: &zettelv1.DaemonShutdownCause{
			Kind: &zettelv1.DaemonShutdownCause_SelfMergeRollout{
				SelfMergeRollout: &zettelv1.DaemonShutdownSelfMergeRollout{},
			},
		},
		ExpectedOutageMs: int64(c.deps.ExpectedOutage / 1e6),
		MintedAtMs:       milliseconds(c.deps.Clock.Now()),
	})

	// THE SNAPSHOT IS TAKEN HERE, at the announcement, for every workspace at
	// once — not per workspace as each transfer comes round, by which time a
	// client that acted on the announcement would already have moved.
	snapshot := make(map[ids.WorkspaceID]Participants, len(workspaces))
	c.mu.Lock()
	for _, ws := range workspaces {
		p := c.deps.Participants.Participants(ws.ID)
		snapshot[ws.ID] = p
		c.rendezvous[ws.ID] = &entry{servedHere: true, expected: p, run: newAdoptionRun()}
		slot.armed = append(slot.armed, ws.ID)
	}
	c.unlock()
	for _, ws := range workspaces {
		p := snapshot[ws.ID]
		c.logTransition(opHandover, ws.ID, "rendezvous", "unarmed", "armed", dlog.Context{
			"expected_host": p.Host,
			"expected_web":  p.Web,
		})
	}
	c.log.Info(opHandover, "announced the stand-down and snapshotted the expected participants",
		dlog.Merge(fields, dlog.Context{"workspaces": len(workspaces)}))

	manifest := c.manifest(ctx, address, workspaces, snapshot)
	manifest.Forced = force
	manifest.Deploy = true
	manifest.DeployStartedAt = ask.DeployStartedAt
	manifest.DeployQueued = ask.Queued
	manifest.HotReload = ask.HotReload
	if err := c.writeManifest(ctx, manifest); err != nil {
		// THE ANNOUNCEMENT HAS GONE OUT, and there is no arm that retracts it:
		// a client that dialed the successor sees it stop, and goes on being
		// served here, where nothing was quiesced or released. What must not
		// happen is the successor waiting forever for this manifest.
		c.log.Error(opHandover, "the intent manifest could not be written after the announcement; the handover is abandoned and its successor stopped",
			dlog.WithCause(dlog.Merge(fields, dlog.Context{"workspaces": len(workspaces)}), err))
		c.abandonHandover(ctx, slot, fields, err)
		return nil, err
	}
	return &handoverPlan{
		successor:      address,
		workspaces:     workspaces,
		untransferable: untransferable,
		snapshot:       snapshot,
		folded:         folded,
		forced:         force,
		fields:         fields,
	}, nil
}

// adoptionOrdered orders WORKSPACES as the successor adopts them: the one the
// user is viewing, then those with work in flight, then the rest, each group
// in the order it came. The transfers are asked for, and the manifest's
// sessions written, in this order.
func (c *controller) adoptionOrdered(workspaces []workspacestate.Workspace) []workspacestate.Workspace {
	out := slices.Clone(workspaces)
	slices.SortStableFunc(out, func(a, b workspacestate.Workspace) int {
		return int(c.rankAtHandover(a)) - int(c.rankAtHandover(b))
	})
	return out
}

// rankAtHandover is WS's adoption rank as this daemon writes it into the
// manifest (rankOf of its session).
func (c *controller) rankAtHandover(ws workspacestate.Workspace) adoptionRank {
	return rankOf(ManifestSession{Viewed: ws.Current, WorkInFlight: c.workInFlight(ws.ID)})
}

// workInFlight reports whether WS has a turn or detached work running: not
// free, as the carry's mid-work reads it (carry.go).
func (c *controller) workInFlight(ws ids.WorkspaceID) bool {
	return c.deps.Freeness == nil || !c.deps.Freeness.Free(ws)
}

// foldedRows answers, for each of WORKSPACES, whether the user cannot see it:
// its persisted visibility (workspacestate.Workspace.Visibility), the one fact every
// per-workspace allocation is gated on, so what a handover moves last is
// exactly what the editor holds nothing for.
func foldedRows(workspaces []workspacestate.Workspace) map[ids.WorkspaceID]bool {
	out := make(map[ids.WorkspaceID]bool, len(workspaces))
	for _, ws := range workspaces {
		out[ws.ID] = !ws.Visibility.Visible()
	}
	return out
}

// unfoldedFirst orders WORKSPACES with every unfolded one before every folded
// one, each group in the order it came.
func unfoldedFirst(workspaces []workspacestate.Workspace, folded map[ids.WorkspaceID]bool) []workspacestate.Workspace {
	out := make([]workspacestate.Workspace, 0, len(workspaces))
	for _, ws := range workspaces {
		if !folded[ws.ID] {
			out = append(out, ws)
		}
	}
	for _, ws := range workspaces {
		if folded[ws.ID] {
			out = append(out, ws)
		}
	}
	return out
}

// completeHandover is the UNBOUNDED half: every workspace's transfer is
// asked of the prompt queue's bounce registry, every unfolded workspace's at
// once and then every folded one's.
//
// A HANDOVER NEVER WAITS ON WORK (owner ruling, 2026-09-27). Each transfer
// asks for the DISPATCH-QUIET gate, so the registry takes it the moment no
// delivery is mid-flight, turn and detached work notwithstanding: the transfer
// detaches the shim without stopping anything, and the successor adopts it
// mid-turn. Only a transfer the successor REFUSED to adopt mid-work (an old
// shim) is asked again at freeness (offerAgain).
//
// THE LAYOUT RESTART ASKS FOR THE SAME GATE (owner ruling, 2026-09-30: a
// restart moves each workspace the moment it is available, and only a shim
// replacement waits for work). Its stand-down detaches the running shim and
// seals the carry exactly as a transfer does, and the replacement's boot
// adopts the shim mid-turn and takes the carry up (TakeUpRestartCarries).
// Waiting for freeness bought nothing, because every shim keeps running, and
// one busy workspace held every other one down with it.
//
// ONE goroutine follows the handover to its end — the transfers, the adoption
// windows, the stand-down of what cannot be transferred, the exit — and it
// names the workspaces still being waited on every HoldoutWarnEvery. Nothing
// waits per workspace.
func (c *controller) completeHandover(ctx context.Context, plan *handoverPlan) {
	fields := plan.fields
	var windows sync.WaitGroup
	outcomes := make(chan transferOutcome, len(plan.workspaces))
	// THE UNFOLDED MOVE FIRST (owner ruling, 2026-11-13). The folded ones are
	// asked for only once every unfolded transfer has RUN, or has been
	// registered behind work of its own, so no folded transfer competes with
	// an unfolded one for the successor's adoption.
	var unfolded, folded []workspacestate.Workspace
	for _, ws := range plan.workspaces {
		if plan.folded[ws.ID] {
			folded = append(folded, ws)
		} else {
			unfolded = append(unfolded, ws)
		}
	}
	var first sync.WaitGroup
	requested := 0
	for _, ws := range unfolded {
		first.Add(1)
		if c.requestTransfer(ctx, ws, plan, &windows, outcomes, sync.OnceFunc(first.Done)) {
			requested++
		}
	}
	c.handoverDone.Add(1)
	inflight.Standing(func() {
		defer c.handoverDone.Done()
		first.Wait()
		if len(folded) > 0 {
			c.log.Info(opTransfer, "every unfolded workspace's transfer has run or waits on its work; transferring the folded ones",
				dlog.Merge(fields, dlog.Context{"unfolded": len(unfolded), "folded": len(folded)}))
		}
		var pass sync.WaitGroup
		for _, ws := range folded {
			pass.Add(1)
			if c.requestTransfer(ctx, ws, plan, &windows, outcomes, sync.OnceFunc(pass.Done)) {
				requested++
			}
		}
		pass.Wait()
		if !plan.restart {
			c.yieldToSuccessor(ctx, fields)
		}
		refused := len(plan.workspaces) - requested
		c.followHandover(ctx, plan, outcomes, requested, refused, &windows)
	})
}

// yieldToSuccessor gives the boot claim to the successor at the end of the
// handover's TRANSFER PASS: every workspace has moved, or waits on work of its
// own, which this daemon keeps serving and moves the moment it is free,
// however long that takes (owner ruling, 2026-11-16). The successor takes
// over at once (docs/investigations/2026-11-16-several-daemons-plan.md, phase
// 2): it advertises, says the deploy is done, serves the queue and takes the
// next deploy, never waiting on a busy workspace here. A yield that fails is
// recorded and the successor takes over at this daemon's exit, as before.
//
// THE MERGES RUNNING HERE LET GO BEFORE THE YIELD. The successor reviews the
// queues the moment it takes over, and reads a merge lease no run of its own
// holds as a dead process's: a waiting member's background rebase still
// running here then had its lease released under it (2026-11-19,
// monthly-spend-usage-line: "lease ... not found" at the rebase's own
// release, the drain having begun after the yield). Drained first, every
// lease such a merge holds is given back, or left to its recorded resume,
// before the successor can read it, and the queues are the successor's alone
// from the yield on.
func (c *controller) yieldToSuccessor(ctx context.Context, fields dlog.Context) {
	if c.deps.YieldBootClaim == nil {
		return
	}
	c.deps.Merges.Drain(context.WithoutCancel(ctx))
	c.mu.Lock()
	holdouts := len(c.handover.holdouts)
	c.unlock()
	if err := c.deps.YieldBootClaim(); err != nil {
		c.log.Error(opHandover, "the transfer pass is over but the boot claim could not be yielded; the successor takes over at this daemon's exit", dlog.WithCause(fields, err))
		return
	}
	c.log.Info(opHandover, "the transfer pass is over: the successor takes over now, and this daemon serves what is still busy here until each workspace is free to move",
		dlog.Merge(fields, dlog.Context{"holdouts": holdouts}))
	// THE PAGES MOVE AT THE PROMOTION, ONCE. Each web page kept its stream
	// here through its workspace's adoption; ended now, it reattaches at the
	// successor, the only daemon accepting, however long this one goes on
	// serving the workspaces still busy here.
	c.deps.Pusher.EndPageStreams()
	// EMACS MOVES AT THE PROMOTION TOO, and is on both daemons as it does.
	c.deps.Pusher.MoveEditorsToSuccessor()
}

// transferRequest is the one bounce request a transfer of WS is asked with.
// DONE is told how the transfer ended.
//
// THE ADOPTION WINDOW OPENS ONLY ONCE THE TRANSFER'S BOUNCE HAS FINISHED
// (the finished channel). The window's take-back ends the drain the bounce
// keeps and may ask for the next transfer, and both are the registry's to
// judge against that bounce: a take-back that ran before the bounce finished
// found no kept drain to end, and the next transfer it asked for joined the
// finishing one and never ran. The workspace then stood drained on a daemon
// that had taken it back, refusing every prompt, for as long as that daemon
// lived (seven workspaces, 2026-12-24T02:48).
func (c *controller) transferRequest(ws workspacestate.Workspace, plan *handoverPlan, windows *sync.WaitGroup, gate bounce.Gate, force bool, done func(error)) bounce.Request {
	finished := make(chan struct{})
	return c.timeTransfer(ws.ID, bounce.Request{
		Reason:       string(ReasonHandoverTransfer),
		Force:        force,
		KeepDraining: true,
		WaitFor:      gate,
		Run: func(runCtx context.Context, _ ids.WorkspaceID) error {
			return c.transfer(runCtx, ws, plan, windows, finished)
		},
		Done: func(err error) {
			close(finished)
			done(err)
		},
	})
}

// requestTransfer asks the bounce registry for WS's transfer and answers
// whether it was taken. SETTLED is called once the transfer has run, or at
// once when it was refused or registered behind the workspace's own work.
func (c *controller) requestTransfer(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, windows *sync.WaitGroup, outcomes chan<- transferOutcome, settled func()) bool {
	fields := plan.fields
	req := c.transferRequest(ws, plan, windows, bounce.GateDispatchQuiet, plan.forced, func(err error) {
		settled()
		outcomes <- transferOutcome{ws: ws.ID, err: err}
	})
	decision, err := c.deps.Bounces.RequestBounce(ctx, ws.ID, req)
	if err != nil {
		settled()
		c.log.Error(opTransfer, "the bounce registry refused the workspace's transfer; the handover cannot finish while this daemon still serves it",
			dlog.WithCause(dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws.ID)}), err))
		return false
	}
	if !decision.Now {
		settled()
	}
	c.log.Info(opTransfer, "asked the bounce registry to transfer the workspace", dlog.Merge(fields, dlog.Context{
		dlog.KeyWorkspaceID: string(ws.ID),
		"now":               decision.Now,
		"forced":            decision.Forced,
		"turn_in_flight":    decision.TurnInFlight,
		"detached_work":     decision.DetachedWork,
		"folded":            plan.folded[ws.ID],
	}))
	return true
}

// reportHeldFreeTransfers records at ERROR every holdout of HOLDOUTS that is
// free: a transfer waits only on a delivery mid-flight, or on freeness when
// it is offered again, so a free workspace whose transfer is still pending is
// held by something no transfer may wait on (2026-11-15: two merges' leases
// held 0.444.10's handover for half an hour behind a 10m WARN cadence).
func (c *controller) reportHeldFreeTransfers(holdouts []string, fields dlog.Context) {
	var free []string
	for _, ws := range holdouts {
		if c.deps.Freeness != nil && c.deps.Freeness.Free(ids.WorkspaceID(ws)) {
			free = append(free, ws)
		}
	}
	if len(free) == 0 {
		return
	}
	c.log.Error(opHandover, "free workspaces' transfers are still pending; a free workspace's transfer waits on nothing, so something holds it that never may",
		dlog.Merge(fields, dlog.Context{"free_holdouts": free,
			"invariant_violation": "a handover's transfer of a free workspace is taken at once"}))
}

// transferOutcome is one transfer's end.
type transferOutcome struct {
	ws  ids.WorkspaceID
	err error
}

// transferFinishedMessage is followHandover's record of taking one transfer's
// outcome. Without it the follower's progress through a successful transfer
// was invisible: only a failure was recorded.
const transferFinishedMessage = "a workspace's transfer request finished"

// followHandover waits for every requested transfer to finish, names the
// holdouts on the cadence, and exits once every workspace has moved.
func (c *controller) followHandover(ctx context.Context, plan *handoverPlan, outcomes <-chan transferOutcome, requested, refused int, windows *sync.WaitGroup) {
	fields := plan.fields
	pending := make(map[ids.WorkspaceID]bool, requested)
	for _, ws := range plan.workspaces {
		pending[ws.ID] = true
	}
	byID := make(map[ids.WorkspaceID]workspacestate.Workspace, len(plan.workspaces))
	for _, ws := range plan.workspaces {
		byID[ws.ID] = ws
	}
	failed := refused
	for warnings := 0; requested > 0; {
		select {
		case <-ctx.Done():
			c.log.Debug(opHandover, "the daemon's lifetime ended while transfers were still pending",
				dlog.Merge(fields, dlog.Context{"pending": len(pending)}))
			return
		case out := <-outcomes:
			requested--
			delete(pending, out.ws)
			c.mu.Lock()
			delete(c.handover.holdouts, out.ws)
			c.unlock()
			c.log.Debug(opTransfer, transferFinishedMessage,
				dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(out.ws), "pending": requested}))
			switch {
			case out.err == nil:
			case !plan.restart && errors.Is(out.err, errServedWhole):
				wsFields := dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(out.ws)})
				c.log.Error(opTransfer, "a workspace's transfer failed; it is served here whole and is offered to the successor again",
					dlog.WithCause(wsFields, out.err))
				windows.Add(1)
				inflight.Standing(func() {
					ws := byID[out.ws]
					defer windows.Done()
					if c.reoffer(ctx, ws, plan, windows, logsite.Msg(reofferAfterFailedTransfer), wsFields) {
						plan.reclaimed.Add(1)
					}
				})
			default:
				failed++
				c.log.Error(opTransfer, "a workspace's transfer failed; it stays served by this daemon",
					dlog.WithCause(dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(out.ws)}), out.err))
			}
		case <-c.deps.Clock.After(c.deps.HoldoutWarnEvery):
			warnings++
			holdouts := make([]string, 0, len(pending))
			for ws := range pending {
				holdouts = append(holdouts, string(ws))
			}
			sort.Strings(holdouts)
			c.reportHeldFreeTransfers(holdouts, fields)
			c.log.Warn(opHandover, "still waiting for workspaces to fall free; nothing will be interrupted to hurry them",
				dlog.Merge(fields, dlog.Context{
					"holdouts": holdouts,
					"warnings": warnings,
					"cadence":  c.deps.HoldoutWarnEvery.String(),
				}))
		}
	}

	// THE OUTGOING DAEMON TIMES THE WINDOW, so it must still be alive when the
	// window closes: letting the windows settle before the exit is what makes
	// the accountability record get written at all.
	windows.Wait()

	if plan.restart {
		c.finishRestart(ctx, plan, failed)
		return
	}
	if plan.reclaimed.Load() > 0 || failed > 0 {
		// THIS PROCESS LIVES ON, so a finished workspace's hold that was left to
		// end with it is released now. A failure is recorded where it happens
		// (releaseHold), and nothing here waits on it.
		_ = c.releaseLeftHolds(ctx, plan)
	}
	if reclaimed := plan.reclaimed.Load(); reclaimed > 0 {
		// THE RECLAIMED ARE SERVED HERE AGAIN, so exiting would abandon them
		// exactly as a failed transfer would.
		c.log.Error(opHandover, "the handover cannot finish: workspaces whose adoption never landed were reclaimed and are served here again; not exiting",
			dlog.Merge(fields, dlog.Context{"reclaimed": reclaimed, "untransferred": failed}))
		c.clearDeployLine("workspaces were reclaimed", fields)
		c.reopenCreates("the handover cannot finish and this daemon keeps serving", fields)
		return
	}
	if failed > 0 {
		// A WORKSPACE THIS DAEMON STILL SERVES IS NOT ABANDONED. Exiting would
		// leave it with no daemon at all; staying leaves the two-daemon steady
		// state the ruling accepts, loudly.
		c.log.Error(opHandover, "the handover cannot finish: workspaces that did not transfer are still served here; not exiting",
			dlog.Merge(fields, dlog.Context{"untransferred": failed}))
		c.clearDeployLine("workspaces did not transfer", fields)
		c.reopenCreates("the handover cannot finish and this daemon keeps serving", fields)
		return
	}

	// NOTHING IS LEFT STANDING. Every workspace this daemon served has either
	// moved to the successor above or is stood down here; the exit below owns
	// no process either way.
	c.standDownTheUntransferred(ctx, plan.untransferable)

	// THE MERGES STILL RUNNING HERE LET GO BEFORE THE EXIT BEGINS, for a
	// handover whose boot claim was never yielded (yieldToSuccessor drained
	// them there otherwise, and this drain then finds nothing): the successor
	// takes over the moment this daemon's shutdown begins, and its queue
	// review would read a lease a live rebase here still held as a dead
	// process's (2026-11-16, linux-runtime-port).
	c.deps.Merges.Drain(context.WithoutCancel(ctx))
	c.log.Info(opHandover, "every workspace is transferred; exiting", fields)
	if err := c.deps.Exit(ctx); err != nil {
		c.log.Error(opHandover, "the orderly exit could not be started", dlog.WithCause(fields, err))
	}
}

// transfer moves one workspace to the successor. It is the bounce registry's
// action for a handover: the registry has already decided the workspace is
// free (or the handover is forced) and drained its dispatch.
//
// EVERY FAILURE PAST THE QUIESCE TAKES THE WORKSPACE BACK (reclaim): the hold
// it took is released and, if the shim was already detached, the running shim
// is re-adopted, so a transfer that failed leaves the workspace served HERE --
// never held by a lease nobody will release.
func (c *controller) transfer(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, windows *sync.WaitGroup, finished <-chan struct{}) error {
	successor, err := c.transferTarget(ctx, ws, plan)
	if err != nil {
		// NOTHING WAS TOUCHED: the workspace is served here as it was, and
		// offered again.
		return errors.Join(fmt.Errorf("rollout: transfer %q: %w", ws.ID, err), errServedWhole)
	}
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws.ID), "successor": successor}
	// THE WORKSPACE'S OWN LOG SAYS WHY TWO DAEMONS WRITE FOR IT. For the
	// length of a transfer this daemon and its successor both record about
	// the workspace, and a reader of that one log saw two pids publishing
	// different statuses with nothing there to say which one owned it.
	wsLog := c.deps.Log.WorkspaceOrCentral(ws.Dir)
	if !plan.restart {
		wsLog.Info(opTransfer, "a deploy found this daemon's build older, so it is handing the workspace to its successor; both daemons write for the workspace until the transfer lands",
			dlog.Merge(plan.fields, fields))
	}

	// QUIESCE FIRST. From here on this daemon does NO work for the workspace:
	// every arrival is held rather than served, so nothing the successor is
	// about to own is still moving under it.
	//
	// A FINISHED WORKSPACE IS REFUSED THE HOLD, and its transfer goes on without
	// one to its end (endFinished). It finished after the handover listed it, or
	// an earlier offer that found it finished was taken back. Failed here, every
	// later offer failed the same way, the last one surrendered the workspace
	// with a fault it did not have, and a restart was abandoned for it.
	//
	// A WORKSPACE THE SUCCESSOR ALREADY SERVES IS REFUSED IT TOO, by this
	// daemon: an earlier offer that failed was answered that the successor owns
	// it, or it was finished here and reopened there. A hold taken here would
	// refuse the successor's prompts, and nothing there would ever drain it.
	owner, elsewhere, err := c.servedElsewhere(ctx, ws.ID)
	if err != nil {
		c.log.Error(opTransfer, "could not read which daemon serves the workspace before holding its intake", dlog.WithCause(fields, err))
		// NOTHING WAS TOUCHED: the workspace is served here as it was.
		return errors.Join(fmt.Errorf("rollout: transfer %q: read its serving: %w", ws.ID, err), errServedWhole)
	}
	var lease ids.LeaseID
	if !elsewhere {
		lease, err = c.deps.Quiesce(ctx, ws.ID)
	}
	finishedAlready := errors.Is(err, workspacestate.ErrFinished)
	unheld := elsewhere || finishedAlready
	if err != nil && !finishedAlready {
		c.log.Error(opTransfer, "could not quiesce the workspace's intake", dlog.WithCause(fields, err))
		// NOTHING WAS TOUCHED: the workspace is served here as it was.
		return errors.Join(fmt.Errorf("rollout: transfer %q: quiesce: %w", ws.ID, err), errServedWhole)
	}
	fields["lease"] = string(lease)
	switch {
	case elsewhere:
		c.log.Info(opTransfer, "the successor already owns the workspace; its intake is not held here", dlog.Merge(fields, dlog.Context{"owner": string(owner)}))
	case finishedAlready:
		c.log.Info(opTransfer, "the workspace is finished, so its intake is not held; its transfer goes on without a hold", fields)
	default:
		c.log.Debug(opTransfer, "quiesced the workspace's intake", fields)
	}

	// A TAKE-BACK BEFORE THE DETACH RE-ATTACHES NOTHING. The shim is still held
	// here while it lives, and one gone by then was stopped by the landing that
	// was waited out: dialing it failed, which made the take-back unclean, and
	// an unclean one is never offered again and keeps this daemon from exiting.
	//
	// THE MERGE STOPS BEFORE ITS SESSION MOVES. A merge drives this
	// workspace's own session, so it is suspended at a stopping point here,
	// while the shim is still this daemon's, and the adopting daemon resumes
	// it at its recorded step (merge/transfer.go).
	if err := c.deps.Merges.SuspendForTransfer(ctx, ws.ID); err != nil {
		c.log.Error(opTransfer, "could not suspend the workspace's merge for its transfer; taking the workspace back", dlog.WithCause(fields, err))
		return failedTransfer(fmt.Errorf("rollout: transfer %q: suspend the merge: %w", ws.ID, err),
			c.takeBack(ctx, ws.ID, lease, false, nil, fields))
	}

	// THE WORKSPACE IS READ AGAIN AFTER THE WAIT. Its merge may have been past
	// its landing, and the suspension waited that landing out: it finished the
	// workspace and removed its worktree. A finished workspace is never handed
	// over (served), whenever it finished.
	record, err := c.deps.DB.Workspace(ctx, ws.ID)
	if err != nil {
		c.log.Error(opTransfer, "could not read the workspace again once its merge had let go; taking the workspace back", dlog.WithCause(fields, err))
		return failedTransfer(fmt.Errorf("rollout: transfer %q: read the workspace again: %w", ws.ID, err),
			c.takeBack(ctx, ws.ID, lease, false, nil, fields))
	}
	if record.Finished {
		return c.endFinished(ctx, record, plan, successor, lease, fields)
	}
	if unheld {
		// REOPENED DURING THE WAIT, with nothing holding its intake. It is never
		// handed over like that, so its hold is taken now, as any open
		// workspace's is. Its merges stay suspended, and its dispatch drained by
		// the transfer's own bounce, so nothing began in between.
		//
		// REOPENED ON THE SUCCESSOR, it is the successor's already (its finish had
		// freed the serving row), and nothing would ever drain a hold taken here.
		_, elsewhere, err := c.servedElsewhere(ctx, ws.ID)
		if err != nil {
			c.log.Error(opTransfer, "could not read which daemon serves the reopened workspace; taking the workspace back", dlog.WithCause(fields, err))
			return failedTransfer(fmt.Errorf("rollout: transfer %q: read the reopened workspace's serving: %w", ws.ID, err),
				c.takeBack(ctx, ws.ID, "", false, nil, fields))
		}
		if elsewhere {
			return c.endMoved(ctx, ws, plan, successor, "", nil, fields)
		}
		lease, err = c.deps.Quiesce(ctx, ws.ID)
		if errors.Is(err, workspacestate.ErrFinished) {
			// FINISHED ONCE MORE since it was read.
			return c.endFinished(ctx, record, plan, successor, "", fields)
		}
		if err != nil {
			c.log.Error(opTransfer, "could not quiesce the reopened workspace's intake; taking the workspace back", dlog.WithCause(fields, err))
			return failedTransfer(fmt.Errorf("rollout: transfer %q: quiesce the reopened workspace: %w", ws.ID, err),
				c.takeBack(ctx, ws.ID, "", false, nil, fields))
		}
		fields["lease"] = string(lease)
		c.log.Info(opTransfer, "the workspace was reopened while its transfer went on without a hold; its intake is held now", fields)
	}

	// SEAL, THEN CARRY, BEFORE THE RELEASE. The queue's memory of the work
	// in flight -- its acts, its running cut, its semantic head -- and the
	// standing cold gate are written into the workspace's carry here, while
	// this daemon still owns the serving row: the successor reads the carry
	// only after the release below, which is the durable edge proving it was
	// written. A restart carries too: its replacement's boot reads the carry
	// once this process has exited.
	move, err := c.seal(ctx, ws.ID, lease, fields)
	if err != nil {
		return failedTransfer(err, c.takeBack(ctx, ws.ID, lease, false, move, fields))
	}

	// THE HOLD GOES WITH THE CARRY that names it. The successor's drain
	// releases it, so this daemon's exit must not: three adoptions failed on
	// holds the exiting incumbent had released under them (2026-12-23). A
	// restart keeps its holds: its replacement drains none, and they end with
	// this process.
	if !plan.restart && lease != "" {
		c.deps.DB.HandOffLease(lease)
	}

	// From the detach on, a take-back re-attaches the shim held here now.
	_, hadShim := c.deps.Shims.Client(ws.ID)

	// DETACH, NEVER KILL. The shim keeps running and KEEPS its kernel lock
	// through the whole handover; the lock is the shim's, and the successor
	// dials the still-locked process. The watches close WITH the detach: the
	// shim is the successor's from here, and its streams ending later are the
	// successor's business, never this daemon's fault.
	handed, err := c.deps.Shims.HandOver(ws.ID)
	switch {
	case err != nil:
		c.log.Error(opTransfer, "could not hand the workspace's shim over; taking the workspace back", dlog.WithCause(fields, err))
		return failedTransfer(fmt.Errorf("rollout: transfer %q: hand over the shim: %w", ws.ID, err),
			c.takeBack(ctx, ws.ID, lease, hadShim, move, fields))
	case handed:
		c.log.Debug(opTransfer, "detached from the workspace's shim, leaving it running", fields)
	default:
		c.log.Debug(opTransfer, "the workspace has no live shim to detach from", fields)
	}

	moved, err := c.releaseServing(ctx, ws.ID, fields)
	if err != nil {
		return failedTransfer(fmt.Errorf("rollout: transfer %q: release serving: %w", ws.ID, err),
			c.takeBack(ctx, ws.ID, lease, hadShim, move, fields))
	}
	if moved {
		// It was finished here and reopened on the successor while this
		// transfer ran.
		return c.endMoved(ctx, ws, plan, successor, lease, move, fields)
	}

	if plan.restart {
		// A RESTART HAS NO SUCCESSOR TO NAME: the workspace stays this
		// daemon's, its intake held, until the process exits and the
		// replacement adopts its shim at boot.
		plan.mu.Lock()
		plan.moved[ws.ID] = movedWorkspace{lease: lease, detached: handed, move: move}
		plan.mu.Unlock()
		c.log.Info(opTransfer, "stood the workspace's serving down for the restart; its shim keeps running for the replacement", fields)
		return nil
	}

	c.recordTransfer(ws.ID, successor)
	c.deps.Pusher.PushTransferred(ws.ID, daemonaddr.ClientAddress(c.deps.SharedAddress(), successor))
	c.log.Info(opTransfer, "pushed the transfer notice on the workspace's host and web streams",
		dlog.Merge(fields, dlog.Context{"expected_host": move.participants.Host, "expected_web": move.participants.Web,
			"page_at_announcement": plan.snapshot[ws.ID].Web, "folded": plan.folded[ws.ID]}))
	wsLog.Info(opTransfer, "the workspace is the successor's now; any later record from this daemon about it is the predecessor winding down, not the workspace's status",
		dlog.Merge(plan.fields, fields))

	windows.Add(1)
	inflight.Standing(func() {
		defer windows.Done()
		// The registry tells every request's Done right behind its run, so
		// this wait is one lock hand-over long (transferRequest).
		<-finished
		if c.timeAdoption(ctx, ws, plan, lease, handed, move, windows, fields) {
			plan.reclaimed.Add(1)
		}
	})
	return nil
}

// endFinished ends the transfer of WS, which finished before the transfer could
// hand it over: before its intake was held, or while the transfer waited for its
// merge. Nothing is handed over: no carry, no notice, no adoption window. The
// successor, whose manifest names the workspace, takes the finished
// record up on its facts once the serving row is free. An error is a failed
// transfer's (failedTransfer): the workspace is taken back and offered again.
//
// THE QUEUE IS SEALED ALL THE SAME, because the registry holds a move that
// finished without sealing as a broken carry, and the replacements the move
// took with it are its to answer: nothing is left to replace.
//
// A SHIM STILL LIVE HERE IS STOOD DOWN BEFORE THE ROW IS RELEASED. Some finishes
// are recorded before the session is stopped (a landing's, a remediation's
// close), and a forced stop can fail. This build's successor claims no finished
// workspace and dials no shim of one (wsm.ClaimUnownedServing), but an older
// build's claims a free row and dials whatever shim holds the workspace's lock,
// so a shim still held here would be held by both daemons.
//
// A STAND-DOWN THAT FAILS DOES NOT FAIL THE TRANSFER. The fleet lets go of a
// session before it stops the shim, so this daemon holds nothing of it any more:
// another offer, or the exit, finds no shim to stand down. The process may live
// on with the workspace's lock, and the last daemon to run stops it
// (standDownFinished).
//
// IT IS STOOD DOWN ONCE MORE BEFORE THE EXIT (untransferable), for a session
// whose start was under way when the workspace finished: its shim comes up here
// after this, and would outlive this daemon with the workspace's lock.
//
// THE SERVING ROW IS RELEASED HERE TOO. The finish released it and nobody claims
// it again, but an older build's daemon may have claimed it since.
//
// THE HOLD ENDS HERE, since no carry names it to the successor. There is none
// when the workspace was already finished at the quiesce. A release that
// fails is recorded by releaseHold and does not fail the transfer: the hold
// then ends with this process, and a handover kept from its exit would only
// make it last longer. The plan keeps such a hold, because a rollout that cannot
// finish keeps the process alive and must release it (releaseLeftHolds).
//
// REOPENED ON THE SUCCESSOR SINCE IT WAS READ, it is not finished but moved
// (endMoved), and its shim is not this daemon's to stop.
func (c *controller) endFinished(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, successor string, lease ids.LeaseID, fields dlog.Context) error {
	_, elsewhere, err := c.servedElsewhere(ctx, ws.ID)
	if err != nil {
		c.log.Error(opTransfer, "could not read which daemon serves the finished workspace; taking the workspace back", dlog.WithCause(fields, err))
		return failedTransfer(fmt.Errorf("rollout: transfer %q: read the finished workspace's serving: %w", ws.ID, err),
			c.takeBack(ctx, ws.ID, lease, false, nil, fields))
	}
	if elsewhere {
		return c.endMoved(ctx, ws, plan, successor, lease, nil, fields)
	}
	handoff, carried, err := c.deps.Bounces.SealMove(ctx, ws.ID)
	if err != nil {
		c.log.Error(opTransfer, "could not seal the queue of a finished workspace; taking the workspace back", dlog.WithCause(fields, err))
		return failedTransfer(fmt.Errorf("rollout: transfer %q: seal the finished workspace: %w", ws.ID, err),
			c.takeBack(ctx, ws.ID, lease, false, nil, fields))
	}
	move := &sealedMove{handoff: handoff, carried: carried}
	switch live, err := c.standDownLive(ctx, ws.ID); {
	case err != nil:
		c.log.Error(opTransfer, "the finished workspace's shim would not stand down; this daemon holds it no more, and it may live on with the workspace lock",
			dlog.WithCause(fields, err))
	case live:
		c.log.Info(opTransfer, "stood down the shim the finished workspace still had here", fields)
	}
	if _, err := c.releaseServing(ctx, ws.ID, fields); err != nil {
		return failedTransfer(fmt.Errorf("rollout: transfer %q: release the finished workspace's serving: %w", ws.ID, err),
			c.takeBack(ctx, ws.ID, lease, false, move, fields))
	}
	tellCarried(move, bounce.ErrUnregistered)
	ended := finishedWorkspace{ws: ws.ID}
	if c.releaseHold(context.WithoutCancel(ctx), ws.ID, lease, fields) != nil {
		c.log.Debug(opTransfer, "the finished workspace's hold is left to end with this daemon", fields)
		ended.lease = lease
	}
	plan.mu.Lock()
	plan.untransferable = append(plan.untransferable, ws)
	plan.finished = append(plan.finished, ended)
	plan.mu.Unlock()
	// WHAT IS ASKED OF THE WORKSPACE FROM HERE GOES TO THE SUCCESSOR, as for
	// any workspace finished before the handover began (successorsLocked). A
	// restart has none: the workspace stays this daemon's until it exits.
	if !plan.restart {
		c.recordTransfer(ws.ID, successor)
	}
	c.log.Info(opTransfer, "the workspace finished before its transfer could hand it over; nothing is handed over", fields)
	return nil
}

// servedElsewhere answers the daemon other than this one whose name WS's
// serving row holds, and whether there is one. The caller records a failed read.
func (c *controller) servedElsewhere(ctx context.Context, ws ids.WorkspaceID) (ids.InstanceID, bool, error) {
	owner, err := c.deps.DB.Serving(ctx, ws)
	if err != nil {
		return "", false, err
	}
	if owner == nil || *owner == c.deps.Instance {
		return "", false, nil
	}
	return *owner, true, nil
}

// endMoved ends the transfer of WS, which the successor serves already: it was
// finished here and reopened there. The successor began serving it without this
// transfer, so it reads no carry of it and drains no hold of it.
//
// NOTHING IS WAITED FOR, and what the transfer took ends here: its LEASE, handed
// off or not, and the carry MOVE wrote. Left, the hold refused the workspace
// every prompt on the successor until a later boot, a carry written mid-work
// held the adoption window open for its whole length, and the next daemon to
// read the carry recorded it as a stale one.
//
// THE QUEUE IS SEALED ALL THE SAME when MOVE is nil, for the reason endFinished
// seals it. The replacements it carried went across: the successor judges the
// shim it serves.
//
// A SHIM STILL LIVE HERE IS DETACHED, NEVER STOPPED: the successor may be using
// it.
//
// THE WORKSPACE'S FACTS ARE THE SUCCESSOR'S, said first (Deps.FactsReleased): no
// release here says so, and a take-back below that wins the row settles them.
func (c *controller) endMoved(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, successor string, lease ids.LeaseID, move *sealedMove, fields dlog.Context) error {
	c.deps.FactsReleased(ws.ID)
	if move == nil {
		handoff, carried, err := c.deps.Bounces.SealMove(ctx, ws.ID)
		if err != nil {
			c.log.Error(opTransfer, "could not seal the queue of a workspace the successor already owns", dlog.WithCause(fields, err))
			return failedTransfer(fmt.Errorf("rollout: transfer %q: seal the moved workspace: %w", ws.ID, err),
				c.takeBackMoved(ctx, ws.ID, lease, nil, fields))
		}
		move = &sealedMove{handoff: handoff, carried: carried}
	}
	if _, err := c.deps.Shims.HandOver(ws.ID); err != nil {
		c.log.Error(opTransfer, "could not let go of the shim of a workspace the successor already owns", dlog.WithCause(fields, err))
		return failedTransfer(fmt.Errorf("rollout: transfer %q: let go of the moved workspace's shim: %w", ws.ID, err),
			c.takeBackMoved(ctx, ws.ID, lease, move, fields))
	}
	c.endUnreadCarry(ctx, ws.ID, lease, move, fields)
	handedAcross(move)
	if !plan.restart {
		c.recordTransfer(ws.ID, successor)
		c.deps.Pusher.PushTransferred(ws.ID, daemonaddr.ClientAddress(c.deps.SharedAddress(), successor))
		// AFTER THE NOTICE, so a page still attached has its ending first.
		c.handedForGood(ws.ID)
	}
	c.log.Info(opTransfer, "the successor served the workspace before this transfer could hand it over; nothing is handed over and no adoption is waited for", fields)
	return nil
}

// endUnreadCarry ends what the transfer of WS took for a successor that
// serves WS already and reads no carry of it: its LEASE, handed off or not, and
// the carry MOVE wrote. A failure is recorded where it is met and changes
// nothing for the caller.
func (c *controller) endUnreadCarry(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, move *sealedMove, fields dlog.Context) {
	if lease != "" {
		c.deps.DB.TakeBackLease(lease)
		if c.releaseHold(context.WithoutCancel(ctx), ws, lease, fields) != nil {
			c.log.Debug(opTransfer, "the hold of the workspace the successor already owned is left to end with this daemon", fields)
		}
	}
	if move != nil && move.written && c.removeCarry(ws) != nil {
		c.log.Debug(opTransfer, "the unread carry of the workspace the successor already owned is left on disk; the next transfer replaces it", fields)
	}
}

// releaseLeftHolds releases every hold a finished workspace's transfer took and
// could not release, for a rollout that cannot finish: the process those holds
// were left to end with lives on. Its answer joins the releases that failed
// again.
func (c *controller) releaseLeftHolds(ctx context.Context, plan *handoverPlan) error {
	plan.mu.Lock()
	finished := slices.Clone(plan.finished)
	plan.mu.Unlock()
	var failures []error
	for _, f := range finished {
		if f.lease == "" {
			continue
		}
		fields := dlog.Merge(plan.fields, dlog.Context{dlog.KeyWorkspaceID: string(f.ws), "lease": string(f.lease)})
		if err := c.releaseHold(context.WithoutCancel(ctx), f.ws, f.lease, fields); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// takeBack is a failed transfer's reclaim: the workspace never reached the
// successor, so it is served here again. Its answer is the reclaim's own
// failure, joined onto the transfer's.
func (c *controller) takeBack(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, hadShim bool, move *sealedMove, fields dlog.Context) error {
	// The transfer's bounce is still running here and FAILS, which is what
	// resumes the registry's dispatch; there is no kept drain to end. The
	// replacements it was carrying are asked for again while it still runs,
	// and its failure leaves them registered here.
	_, err := c.reclaim(ctx, ws, lease, hadShim, rowKept, move, fields)
	return err
}

// takeBackMoved is takeBack for a workspace the successor serves already
// (endMoved).
func (c *controller) takeBackMoved(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, move *sealedMove, fields dlog.Context) error {
	_, err := c.reclaim(ctx, ws, lease, false, rowMoved, move, fields)
	return err
}

// takenRow is what became of a workspace's serving row before its take-back
// (reclaim).
type takenRow int

const (
	// rowKept: this daemon never released it, so it serves the workspace still,
	// unless the workspace finished and was reopened on the successor.
	rowKept takenRow = iota
	// rowMoved: the successor claimed it, having reopened the workspace.
	rowMoved
	// rowReleased: this daemon released it to a successor, which may have
	// claimed it since.
	rowReleased
	// rowReleasedToNone: this daemon released it to a replacement that was never
	// spawned, so no other daemon can have claimed it.
	rowReleasedToNone
)

// released reports whether this daemon gave the row up. The transfer's bounce
// has finished then, and its carry has a reader.
func (r takenRow) released() bool { return r == rowReleased || r == rowReleasedToNone }

// ours reports whether no other daemon can serve the workspace, so that it is
// this daemon's even when the claim could not be made.
func (r takenRow) ours() bool { return r == rowKept || r == rowReleasedToNone }

// reclaim takes a workspace this daemon handed toward the successor BACK and
// serves it again. It answers whether the workspace is this daemon's again:
// false when the successor already owns it, which is not a failure.
//
// THE SERVING ROW ARBITRATES. The successor's adoption and this reclaim race
// for the same released row, and ClaimUnownedServing lets exactly one of them
// win; only the winner dials the shim. A successor that won has adopted the
// workspace, and there is nothing to take back.
//
// A FINISHED WORKSPACE HAS NO ROW TO RACE FOR (sessionstate.ServingClaim.Finished). It
// is taken back with nothing claimed, attached or drawn, so that what the
// transfer took here -- its hold, its sealed queue, its drain, its merges'
// mark -- ends here. It is then offered again, and that transfer ends it
// (endFinished). A successor that took it up at the same time released the
// hold first, which releaseHold accepts.
//
// THE HOLD IS RELEASED ON EVERY PATH PAST A WON CLAIM, the shim re-attach's
// failure included: a workspace served here with its quiesce hold standing is
// the 2026-09-27 defect -- `restarting` drawn forever, every prompt refused.
// A shim that will not re-attach leaves the workspace served without a
// session, which its next prompt's revival adopts or replaces.
//
// A HOLD THAT WAS NEVER HANDED OFF IS RELEASED HERE ON EVERY OTHER PATH TOO
// (releaseKeptHold): no carry names it, so no other daemon ever would. A
// handed-off one is its carry's reader's to drain, and the carry has a reader
// only once this daemon released the row (takenRow.released): before that,
// another daemon serves the workspace because it was reopened there, so the hold
// and the carry both end here (endUnreadCarry).
//
// A CLAIM THAT FAILS DOES NOT END THE TAKE-BACK OF A WORKSPACE THAT IS OURS
// (takenRow.ours): no other daemon can serve it, so all of it is given back
// here, and the failure is answered with the rest. Left at the claim, its hold
// refused every prompt and stopped its repository's merge queue, and its merges
// were marked as another daemon's, for as long as this one ran.
//
// THE REPLACEMENTS THE MOVE CARRIED ARE ANSWERED ON EVERY PATH: asked for here
// again on a take-back, told they went across when the successor owns the
// workspace, and told the failure when the claim could not be made. Untold,
// their requesters would wait for as long as this daemon runs.
//
// It runs on a context the handover's own cancellation cannot refuse: the
// release it owes is exactly what must not be skipped.
//
// A RELEASED ROW'S BOUNCE HAS FINISHED: the registry then keeps the workspace
// drained for its new owner, and that drain is ended here so dispatch resumes on
// this daemon.
//
// A SEALED MOVE IS PUT BACK before the drain ends -- the queue's acts, cut and
// head are this daemon's again when dispatch resumes -- and the replacements
// it carried are asked for here after it, when the registry can take them.
func (c *controller) reclaim(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, reattach bool, row takenRow, move *sealedMove, fields dlog.Context) (bool, error) {
	ctx = context.WithoutCancel(ctx)
	var failures []error
	claim, err := c.deps.DB.ClaimUnownedServing(ctx, ws, c.deps.Instance)
	switch {
	case err != nil && row.ours():
		c.log.Error(opTransfer, "the serving ownership of a workspace no other daemon can serve could not be claimed; it is taken back all the same",
			dlog.WithCause(fields, err))
		failures = append(failures, fmt.Errorf("rollout: reclaim %q: claim serving: %w", ws, err))
	case err != nil:
		c.log.Error(opTransfer, "could not take the workspace back: its serving ownership could not be claimed; a hold it handed off to a carry's reader stays until a successor or a later boot releases it",
			dlog.WithCause(fields, err))
		if row.released() {
			c.releaseKeptHold(ctx, ws, lease, fields)
		} else {
			c.endUnreadCarry(ctx, ws, lease, move, fields)
		}
		err = fmt.Errorf("rollout: reclaim %q: claim serving: %w", ws, err)
		tellCarried(move, err)
		return false, err
	case !claim.Claimed && !claim.Finished:
		c.log.Info(opTransfer, "the successor already owns the workspace; nothing to take back",
			dlog.Merge(fields, dlog.Context{"owner": string(claim.Holder)}))
		if row.released() {
			c.releaseKeptHold(ctx, ws, lease, fields)
		} else {
			// NO RELEASE HERE SAID SO: the successor claimed the row itself.
			c.deps.FactsReleased(ws)
			c.endUnreadCarry(ctx, ws, lease, move, fields)
		}
		handedAcross(move)
		return false, nil
	}
	defer c.beginTakeBack(ws)()
	c.deps.TakeFeedRows(ws)
	// THE HOLD IS THIS DAEMON'S AGAIN with the workspace, so it ends with this
	// process whatever becomes of its release below.
	if lease != "" {
		c.deps.DB.TakeBackLease(lease)
	}
	// THE ROW'S FACTS ARE THIS DAEMON'S AGAIN, so its roster hands the store
	// again what it refused while another daemon held the row
	// (sidebar.Resolver.SettleFacts). BEFORE ANY CALL IS ANSWERED HERE AGAIN
	// (untransfer): a view the user made while the shim was being re-attached
	// was taken for one of another daemon's row, and lost.
	c.deps.FactsSettled(ws)
	// THE NOTICE THAT IT MOVED IS WITHDRAWN with the move, when one went
	// out. Left standing, it was replayed to the page reloaded back onto this
	// daemon, which went quiet, and it swallowed the next transfer's
	// identical notice.
	if c.untransfer(ws) {
		c.deps.Pusher.RetractTransferred(ws)
	}
	if claim.Finished {
		c.deps.Shims.ReclaimedFinished(ws)
	} else {
		c.deps.Shims.Reclaimed(ws)
	}
	if _, live := c.deps.Shims.Client(ws); reattach && !live && !claim.Finished {
		if _, err := c.deps.Shims.Adopt(ctx, ws); err != nil {
			c.log.Error(opTransfer, "the taken-back workspace's running shim could not be re-attached; it is served without a session until its next prompt revives one",
				dlog.WithCause(fields, err))
			failures = append(failures, fmt.Errorf("rollout: reclaim %q: re-attach the shim: %w", ws, err))
		} else if move != nil && move.parked {
			// A PARKED SHIM ANNOUNCES NO FACTS: it runs no session, so the wait
			// could only expire, and an expiry made the take-back unclean -- never
			// offered again, its incumbent never exiting, and Emacs held between
			// the two daemons (2026-10-25: fourteen cold-gated workspaces).
			c.log.Debug(opTransfer, "the re-attached shim stands at a cold gate and runs no session; there are no session facts to wait for", fields)
		} else if err := c.awaitReattachedFacts(ctx, ws, fields); err != nil {
			failures = append(failures, err)
		}
	}
	if err := c.unseal(ctx, ws, move, fields); err != nil {
		failures = append(failures, err)
	}
	if err := c.releaseHold(ctx, ws, lease, fields); err != nil {
		failures = append(failures, err)
	}
	if row.released() {
		c.deps.Bounces.EndKeptDrain(ws)
	}
	if err := c.reRequest(ctx, ws, move, fields); err != nil {
		failures = append(failures, err)
	}
	c.takeMergesBack(ctx, ws, fields)
	if claim.Finished {
		c.log.Info(opTransfer, "the workspace finished during its transfer; what the transfer took of it is given back, and no daemon serves it", fields)
		return true, errors.Join(failures...)
	}
	c.TakeUpOwedMove(ctx, ws)
	if c.deps.PublishViews != nil {
		if err := c.deps.PublishViews(ctx, ws); err != nil {
			c.log.Error(opTransfer, "the taken-back workspace's views could not be republished", dlog.WithCause(fields, err))
			failures = append(failures, fmt.Errorf("rollout: reclaim %q: publish views: %w", ws, err))
		}
	}
	c.log.Info(opTransfer, "took the workspace back; this daemon serves it again", fields)
	return true, errors.Join(failures...)
}

// takeMergesBack resumes here the merges a transfer suspended, the workspace
// being this daemon's again.
//
// AN EXITING DAEMON TAKES NONE BACK. The exit is what cut the transfer then,
// its merge's wait included, so the merge may not have let go yet, and the
// next daemon to serve the workspace takes it from its rows.
//
// A TAKE-BACK THAT FAILS IS THE QUEUE'S TO REPEAT (merge/owedtakeback.go): it
// is recorded here, and the workspace is taken back whole all the same. Read
// as an unclean take-back, it kept the workspace from ever being offered again,
// and so this daemon from its exit.
func (c *controller) takeMergesBack(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) {
	if c.lifetime(ctx).Err() != nil {
		c.log.Info(opTransfer, "the daemon is exiting; the taken-back workspace's merges are left to the next daemon that serves it", fields)
		return
	}
	if err := c.deps.Merges.AdoptWorkspace(context.WithoutCancel(ctx), ws); err != nil {
		c.log.Error(opTransfer, "the taken-back workspace's merges could not be taken back", dlog.WithCause(fields, err))
	}
}

// awaitReattachedFacts waits, bounded by Deps.FactsBound, for a re-attached
// shim's re-announced session facts to be taken up.
//
// NOTHING IS JUDGED AGAINST A RE-ATTACHED SHIM BEFORE ITS FACTS ARE IN. Until
// the new watcher takes up the re-announcement it answers no turn in flight
// for a turn the shim is running, and the take-back's next steps -- the drain
// it ends, the replacements it asks for again, a refused move's transfer at
// freeness -- read that as free. The fallback transfer at "freeness" then ran
// mid-turn (~1 in 15 integration runs under -parallel 8: asked at .372, facts in
// at .374).
func (c *controller) awaitReattachedFacts(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) error {
	facts, cancel := clock.System{}.WithTimeout(ctx, c.deps.FactsBound)
	defer cancel()
	if err := c.deps.Shims.AwaitFacts(facts, ws); err != nil {
		c.log.Error(opTransfer, "the re-attached shim never re-announced its session facts; this daemon cannot see its turn in flight, and the workspace is drawn degraded until it does",
			dlog.WithCause(dlog.Merge(fields, dlog.Context{"facts_bound": c.deps.FactsBound.String()}), err))
		// THE WORKSPACE STAYS USABLE (owner ruling, 2026-09-28): prompts are
		// still delivered and matched to their replies by id, so the take-back
		// goes on; every status surface draws the degraded rung until the
		// shim's session start lifts it.
		if c.deps.StateUnreported != nil {
			c.deps.StateUnreported(ws, true)
		}
		return fmt.Errorf("rollout: reclaim %q: await the re-attached shim's facts: %w", ws, err)
	}
	c.log.Debug(opTransfer, "the re-attached shim's session facts are taken up", fields)
	return nil
}

// releaseKeptHold releases the hold of a transfer whose workspace is not taken
// back, unless it was handed off with a carry (wsm.HandOffLease), whose reader
// drains it. Its failure is recorded by releaseHold and changes nothing for
// the caller: the hold then ends with this process.
func (c *controller) releaseKeptHold(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, fields dlog.Context) {
	if lease == "" {
		c.log.Debug(opTransfer, "the transfer took no hold of its own; none is released", fields)
		return
	}
	if c.deps.DB.LeaseHandedOff(lease) {
		c.log.Debug(opTransfer, "the transfer's hold went with its carry; the carry's reader drains it", fields)
		return
	}
	if c.releaseHold(ctx, ws, lease, fields) != nil {
		c.log.Debug(opTransfer, "the hold of the workspace not taken back is left to end with this daemon", fields)
	}
}

// releaseHold releases the quiesce hold a transfer took -- by its own id, never
// another holder's -- and tells the queue, which is what drains the intake it
// held, and the host view, whose composer arm the hold is.
//
// A FINISHED WORKSPACE'S HOLD MAY ALREADY BE GONE: no serving row arbitrates
// one, so its successor may have taken it up and drained the hold its carry
// named. The release is then done, and recorded at INFO; a hold missing from
// an open workspace is an ERROR as any other failure.
func (c *controller) releaseHold(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, fields dlog.Context) error {
	if lease == "" {
		c.log.Debug(opTransfer, "the transfer took no hold of its own; another holder's lease is left as it stands", fields)
		c.deps.LeaseChanged(ws)
		c.publishHost(ws)
		return nil
	}
	if err := c.deps.DB.ReleaseLease(ctx, lease); errors.Is(err, state.ErrNotFound) && c.closedUnder(ctx, ws, opTransfer, fields) {
		c.log.Info(opTransfer, "the finished workspace's hold was already released by the successor that took it up", dlog.WithCause(fields, err))
	} else if err != nil {
		c.log.Error(opTransfer, "could not release the transfer's hold; it stays until this daemon's state handle closes",
			dlog.WithCause(fields, err))
		return fmt.Errorf("rollout: release the hold %s of %q: %w", lease, ws, err)
	}
	c.deps.LeaseChanged(ws)
	c.publishHost(ws)
	c.log.Debug(opTransfer, "released the transfer's hold", fields)
	return nil
}

// releaseServing clears this daemon's serving claim. The successor waits for
// this release before beginning adoption, so the normal path owns and clears
// the row here. The already-released and already-moved arms preserve a durable
// completed edge if an incumbent resumes after losing an operation's answer;
// moved reports the second, where another instance already serves it. Either way
// the workspace's facts are no longer this daemon's (Deps.FactsReleased).
func (c *controller) releaseServing(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) (moved bool, err error) {
	owner, err := c.deps.DB.Serving(ctx, ws)
	if err != nil {
		c.log.Error(opTransfer, "could not read serving ownership before releasing it", dlog.WithCause(fields, err))
		return false, err
	}
	if owner == nil {
		c.log.Debug(opTransfer, "serving ownership was already released", fields)
		// WRITTEN WHILE NO DAEMON HAS CLAIMED THE ROW, as giveUpServing's is.
		if err := c.deps.FlushRoster(ctx, ws); err != nil {
			c.log.Error(opTransfer, "could not write what the roster derived of a workspace already released", dlog.WithCause(fields, err))
			return false, fmt.Errorf("rollout: write what the roster derived of %q: %w", ws, err)
		}
		c.deps.FactsReleased(ws)
		return false, nil
	}
	if *owner != c.deps.Instance {
		c.log.Info(opTransfer, "the successor already owns the workspace", dlog.Merge(fields, dlog.Context{
			"owner": string(*owner),
		}))
		c.deps.FactsReleased(ws)
		return true, nil
	}
	if err := c.giveUpServing(ctx, ws); err != nil {
		c.log.Error(opTransfer, "could not release serving ownership", dlog.WithCause(fields, err))
		return false, err
	}
	c.log.Debug(opTransfer, "released serving ownership", fields)
	return false, nil
}

// giveUpServing releases this daemon's serving row of WS, once everything its
// roster derived of WS is written (Deps.FlushRoster). A flush that fails keeps
// the row: released then, the next daemon would draw the workspace without what
// this one had seen of it.
//
// WHAT THE ROSTER DERIVES BETWEEN THE TWO is written while no daemon has claimed
// the row yet, and refused after. The workspace is quiesced and its shim let go
// by then, so that is an interaction in the last instant, never a turn's end.
func (c *controller) giveUpServing(ctx context.Context, ws ids.WorkspaceID) error {
	if err := c.deps.FlushRoster(ctx, ws); err != nil {
		return fmt.Errorf("rollout: write what the roster derived of %q: %w", ws, err)
	}
	return c.releaseRow(ctx, ws)
}

// releaseRow is the one release of a serving row: the workspace's facts are the
// next daemon's from there.
func (c *controller) releaseRow(ctx context.Context, ws ids.WorkspaceID) error {
	if err := c.deps.DB.ReleaseServing(ctx, ws, c.deps.Instance); err != nil {
		return err
	}
	c.deps.FactsReleased(ws)
	return nil
}

// timeAdoption gives the successor its window, and TAKES THE WORKSPACE BACK
// when it expires. It answers whether it did.
//
// AN EXPIRED WINDOW RECLAIMS; it does not merely record. Before this, expiry
// only opened the workspace's fault and left it quiesced, detached and
// released -- served by no daemon, its hold standing -- until a later boot
// (2026-09-27: five workspaces, then every prompt refused for hours). Now the
// workspace is reclaimed through the serving row's arbitration: a successor
// that adopted in the last instant keeps it, and otherwise this daemon serves
// it again with its hold released. The fault is still opened, as the record
// of an adoption that never landed.
//
// lease is the hold this transfer took, which the successor drains and the
// window waits on (see adopted), and which a reclaim releases.
//
// A MID-WORK ADOPTION THE SUCCESSOR REFUSED is taken back the same way, at
// once, and the workspace is transferred again at freeness
// (offerAgain); the fault is not opened, because nothing failed: an old
// shim is simply moved the old way.
//
// It answers whether the workspace ends this daemon's again.
func (c *controller) timeAdoption(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, lease ids.LeaseID, detached bool, move *sealedMove, windows *sync.WaitGroup, fields dlog.Context) bool {
	switch c.awaitAdoption(ctx, ws.ID, lease, detached, move, fields) {
	case adoptionLanded:
		handedAcross(move)
		c.handedForGood(ws.ID)
		return false
	case adoptionRefused:
		// THE WORKSPACE WAITS HERE FOR ITS WORK TO END, however long that
		// takes (owner ruling, 2026-11-15), so the merge the handover paused
		// goes back in line rather than hold the successor's queue.
		if err := c.deps.Merges.ReturnPausedMerges(ctx, ws.ID); err != nil {
			c.log.Error(opTransfer, "the paused merge of a workspace that waits here for its work could not be put back in line; it holds the successor's queue until the workspace moves", dlog.WithCause(fields, err))
		}
		return c.offerAgain(ctx, ws, plan, windows, bounce.GateFreeness, fields)
	case adoptionRefusedLate:
		return c.reoffer(ctx, ws, plan, windows, logsite.Msg(reofferAfterLateFacts), fields)
	case adoptionExpired:
		return c.reoffer(ctx, ws, plan, windows, logsite.Msg(reofferAfterExpiry), fields)
	case adoptionTakenBack:
		return true
	default:
		return false
	}
}

// Why reoffer offers a workspace again, as its record says it.
const (
	reofferAfterExpiry         = "the workspace was taken back after its adoption window expired; it is offered to the successor again"
	reofferAfterFailedTransfer = "the workspace's transfer failed with the workspace whole here; it is offered to the successor again"
	reofferAfterLateFacts      = "the successor refused the mid-work adoption because the adopted shim's facts came too late; the workspace is offered to the successor again mid-work"
)

// reoffer sends a workspace taken back whole -- its adoption window expired,
// or its transfer failed (errServedWhole) -- back to the successor, at the
// handover's own dispatch-quiet gate, once its pacing delay has passed, and answers whether it ends
// this daemon's. why is the record's message.
//
// A TAKEN-BACK WORKSPACE IS OFFERED AGAIN, NOT KEPT. Keeping it was the
// handover's end: the incumbent logged that it could not finish and served
// the workspace alone for as long as it lived, while the successor waited on
// its exit to take over -- nine hours on 2026-10-12, with Emacs attached to
// the old daemon and unable to read its roster. The next offer goes out with
// a fresh transfer notice and a fresh carry, so whatever kept the last one
// from landing (a page sent quiet, a participant gone) is not repeated.
//
// THE OFFERS ARE PACED. A successor that cannot adopt the workspace at all
// would otherwise hold it quiesced for one window in every two; the delay
// doubles from one adoption window up to the holdout cadence, and every
// expiry is already recorded at ERROR with the workspace's own fault.
func (c *controller) reoffer(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, windows *sync.WaitGroup, why logsite.Message, fields dlog.Context) bool {
	plan.mu.Lock()
	if plan.reoffers == nil {
		plan.reoffers = map[ids.WorkspaceID]int{}
	}
	plan.reoffers[ws.ID]++
	attempt := plan.reoffers[ws.ID]
	plan.mu.Unlock()
	if attempt > maxReoffers {
		return c.surrender(ctx, ws, plan, attempt-1, fields)
	}
	delay := backoff.Doubling(c.deps.AdoptionWindow, c.deps.HoldoutWarnEvery, attempt)
	c.log.Log(dlog.LevelInfo, opHandover, why, dlog.Merge(fields, dlog.Context{"attempt": attempt, "delay": delay.String()}))
	select {
	case <-ctx.Done():
		c.log.Debug(opHandover, "the daemon's lifetime ended before the workspace was offered again", fields)
		return false
	case <-c.deps.Clock.After(delay):
	}
	// THE NEXT OFFER TAKES THE HANDOVER'S OWN GATE. A workspace taken back
	// whole was refused nothing: it moves the moment it is available, as it
	// first did, its merge suspended by the transfer. Offered at freeness it
	// waited for every lease to let go, and a merge held by a hard-stopped
	// queue never does: on 2026-11-10 one such workspace held a handover open
	// for over an hour, with the front door on the incumbent refusing every
	// verb of each workspace it had already handed over.
	return c.offerAgain(ctx, ws, plan, windows, bounce.GateDispatchQuiet, fields)
}

// openAdoptionFault opens the workspace's adoption_window_expired fault, the
// one record every adoption that never landed leaves on the health and footer
// path, and says so at ERROR under operation when it cannot be written.
func (c *controller) openAdoptionFault(ctx context.Context, ws ids.WorkspaceID, operation, detail string, evidence map[string]string, fields dlog.Context) {
	workspace := ws
	if _, err := c.deps.DB.OpenFault(context.WithoutCancel(ctx), viewstate.Fault{
		Workspace: &workspace,
		Kind:      FaultAdoptionExpired,
		Detail:    detail,
		Evidence:  evidence,
		OpenedAt:  c.deps.Clock.Now(),
	}); err != nil {
		c.log.Error(operation, "could not record the workspace's failed adoption", dlog.WithCause(fields, err))
	}
}

// maxReoffers bounds how many times a workspace taken back whole is offered
// to the successor again. Unbounded, a workspace the successor would never
// adopt kept both daemons alive forever (2026-10-30: six take-backs of one
// workspace, the incumbent never exiting, the successor never taking over).
const maxReoffers = 3

// surrender ends the take-back cycle of a workspace the successor did not
// adopt in maxReoffers offers: the cycle's end is recorded loudly as the
// workspace's fault, its shim is stood down, and its serving row is released
// with no adoption window, so the successor's own retrying adoption takes it
// over on its facts alone (a free lock: adopted session-less, and started
// there). It answers whether the workspace stays this daemon's, which is only
// when its merge would not let go, or its record or its row failed it.
//
// ITS MERGE STOPS FIRST, AS IN EVERY TRANSFER: a merge here drives the session
// this stands down, and the successor resumes the merge the moment it adopts
// the workspace. THE WORKSPACE IS THEN READ AGAIN, since a landing waited out
// may have finished it: nothing of a finished one is handed over, so none of
// it failed, and the successor takes its finished record up.
//
// THE INCUMBENT MUST FINISH. A workspace kept here keeps the incumbent alive
// and the successor joining; one handed over session-less costs only its
// session's restart.
func (c *controller) surrender(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, offers int, fields dlog.Context) bool {
	evidence := dlog.Context{"offers": offers, "max_reoffers": maxReoffers}
	if err := c.deps.Merges.SuspendForTransfer(ctx, ws.ID); err != nil {
		c.log.Error(opHandover, "the merge of the workspace to surrender would not let go; the workspace stays served here",
			dlog.WithCause(dlog.Merge(fields, evidence), err))
		c.takeMergesBack(ctx, ws.ID, fields)
		return true
	}
	record, err := c.deps.DB.Workspace(ctx, ws.ID)
	if err != nil {
		c.log.Error(opHandover, "the workspace to surrender could not be read again once its merge had let go; it stays served here",
			dlog.WithCause(dlog.Merge(fields, evidence), err))
		c.takeMergesBack(ctx, ws.ID, fields)
		return true
	}
	_, elsewhere, err := c.servedElsewhere(ctx, ws.ID)
	if err != nil {
		c.log.Error(opHandover, "could not read which daemon serves the workspace to surrender; it stays served here",
			dlog.WithCause(dlog.Merge(fields, evidence), err))
		c.takeMergesBack(ctx, ws.ID, fields)
		return true
	}
	if elsewhere {
		// THE SUCCESSOR SERVES IT ALREADY, so nothing failed of it and its
		// session is not this daemon's to end.
		c.detachUntransferred(ws.ID, fields)
		c.recordTransfer(ws.ID, plan.successor)
		c.log.Info(opHandover, "the successor already serves the workspace that was to be surrendered; nothing is stood down",
			dlog.Merge(fields, evidence))
		c.handedForGood(ws.ID)
		return false
	}
	if record.Finished {
		c.log.Info(opHandover, "the workspace finished before it was surrendered; the successor takes its finished record up",
			dlog.Merge(fields, evidence))
	} else {
		c.openAdoptionFault(ctx, ws.ID, opHandover,
			fmt.Sprintf("the successor did not adopt this workspace in %d offers; its session was stood down and the workspace handed over without one",
				offers),
			map[string]string{
				"offers":       fmt.Sprint(offers),
				"max_reoffers": fmt.Sprint(maxReoffers),
				"disposition":  "surrendered_sessionless",
			}, dlog.Merge(fields, evidence))
		c.log.Error(opHandover, "the successor did not adopt the workspace in every offer; standing its session down and handing it over without one",
			dlog.Merge(fields, evidence))
	}
	if _, err := c.standDownLive(ctx, ws.ID); err != nil {
		c.log.Error(opHandover, "the surrendered workspace's shim would not stand down; it keeps the workspace lock",
			dlog.WithCause(dlog.Merge(fields, evidence), err))
	}
	if _, err := c.releaseServing(ctx, ws.ID, fields); err != nil {
		c.log.Error(opHandover, "the surrendered workspace's serving row could not be released; it stays served here",
			dlog.WithCause(dlog.Merge(fields, evidence), err))
		c.takeMergesBack(ctx, ws.ID, fields)
		return true
	}
	c.recordTransfer(ws.ID, plan.successor)
	c.log.Info(opHandover, "handed the workspace over without a session; the successor adopts it on its facts",
		dlog.Merge(fields, evidence))
	c.handedForGood(ws.ID)
	return false
}

// handedForGood is THE ONE MOMENT AFTER WHICH A TAKE-BACK CANNOT HAPPEN, and
// releases what this daemon holds for WS. A transfer's window decides once
// between the take-back and the landing (awaitAdoption), and a workspace is
// surrendered only after its last take-back, so the goroutine that reaches
// here is the only one that could have reclaimed the workspace, and it has
// not.
func (c *controller) handedForGood(ws ids.WorkspaceID) {
	c.deps.ReleaseWorkspace(ws)
}

// adoptionOutcome is how one transfer's adoption window ended.
type adoptionOutcome int

// The adoption outcomes.
const (
	// adoptionAbandoned is the window ending with its context, or a take-back
	// that could not be made: nothing more is decided here.
	adoptionAbandoned adoptionOutcome = iota
	// adoptionLanded is the successor owning the workspace.
	adoptionLanded
	// adoptionTakenBack is a take-back that did not finish cleanly: the
	// workspace is served here and is not offered again.
	adoptionTakenBack
	// adoptionExpired is an expired window the workspace was cleanly taken
	// back on; it is offered to the successor again (reoffer).
	adoptionExpired
	// adoptionRefused is a mid-work adoption the successor refused because
	// the shim cannot be adopted mid-work; the workspace was taken back to be
	// transferred again at freeness.
	adoptionRefused
	// adoptionRefusedLate is a mid-work adoption the successor refused
	// because the adopted shim's facts came too late; the workspace was taken
	// back to be offered again mid-work (reoffer).
	adoptionRefusedLate
)

// landed is adoptionState's answer, further requiring that the successor has
// CONSUMED the carry when it was written mid-work. Serving ownership and the
// drained hold are not the proof then: a mid-work adoption the successor
// refuses gives the row back -- read from the row alone, that refusal would
// have been taken for an adoption, and the workspace left served by no daemon.
func (c *controller) landed(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, move *sealedMove, fields dlog.Context) (done, draining bool) {
	done, draining = c.adoptionState(ctx, ws, lease, fields)
	if !done && !draining && c.finishedTakenUp(ctx, ws, move, fields) {
		return true, false
	}
	if !done || c.carryConsumed(ws, move, fields) {
		return done, draining
	}
	return false, true
}

// finishedTakenUp reports whether the successor has taken up a workspace that
// finished after this daemon handed it over. Nobody serves a finished
// workspace, so its serving row never names the successor, and the carry gone
// from disk is the proof instead: the successor retires it after it drained
// the hold the carry names.
func (c *controller) finishedTakenUp(ctx context.Context, ws ids.WorkspaceID, move *sealedMove, fields dlog.Context) bool {
	if move == nil || !move.written || !c.carryGone(ws, fields) {
		return false
	}
	if !c.closedUnder(ctx, ws, opAdoption, fields) {
		return false
	}
	c.log.Debug(opAdoption, "the workspace finished, and the successor took it up and retired its carry", fields)
	return true
}

// carryConsumed reports whether a mid-work move's carry has been taken up by
// the successor. A move that carried nothing mid-work has nothing to consume.
func (c *controller) carryConsumed(ws ids.WorkspaceID, move *sealedMove, fields dlog.Context) bool {
	if move == nil || !move.midWork {
		return true
	}
	return c.carryGone(ws, fields)
}

// carryGone reports whether WS's carry is off the disk. A stat that fails is
// recorded at ERROR and answers false.
func (c *controller) carryGone(ws ids.WorkspaceID, fields dlog.Context) bool {
	_, err := os.Stat(c.carryPath(ws))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true
	case err != nil:
		c.log.Error(opAdoption, "could not read whether the successor consumed the carry; the adoption window bounds the wait", dlog.WithCause(fields, err))
	}
	return false
}

// awaitAdoption is the window itself.
func (c *controller) awaitAdoption(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, detached bool, move *sealedMove, fields dlog.Context) adoptionOutcome {
	// THE WINDOW IS A DEADLINE, NOT A DELAY. The rendezvous closes the moment
	// every expected participant has adopted, and waiting on it is what lets
	// the outgoing daemon exit as soon as the successor is serving. Slept out
	// instead, the exit is held for the whole window after the last transfer
	// even when the adoption landed immediately — precisely the outage the
	// handover exists to bound.
	//
	// Two things end the wait early: the rendezvous closing (the participants
	// adopted through this daemon's own handlers) and serving ownership moving
	// to the successor with the handed hold drained (the headless case,
	// claimed inside the successor's Join, which this daemon observes as the
	// successor's commits to the shared state database; see adopted for why
	// the claim alone is not enough). The successor's refusal of a mid-work
	// adoption is a file it writes beside the carry. Both are reported by
	// handoverChanges, so the look runs once per change, never on a timer.
	//
	// THE WATCH STANDS BEFORE THE FIRST LOOK, and the window is armed only
	// after both. A look taken before the watch stood missed a refusal (or a
	// claim) written in between: no change was ever reported for it, and the
	// workspace waited out the whole window to be reclaimed as an expiry
	// (pathfollow.Follow: check after it returns, and after every receive).
	changes, stopChanges := c.handoverChanges(ctx)
	defer stopChanges()
	// An adoption that already landed needs no window: the headless case claims
	// serving inside Join, before the push it is answering was even read.
	if done, _ := c.landed(ctx, ws, lease, move, fields); done {
		return adoptionLanded
	}
	if move != nil && move.midWork && c.refusedMidWork(ws) {
		return c.takeBackRefused(ctx, ws, lease, detached, move, fields)
	}
	expired := c.deps.Clock.After(c.deps.AdoptionWindow)
	done := c.rendezvousDone(ws)
	claimSeen := false
	for waiting := true; waiting; {
		select {
		case <-ctx.Done():
			c.log.Debug(opAdoption, "the adoption window ended with its context", fields)
			return adoptionAbandoned
		case <-done:
			done = nil
			if c.carryConsumed(ws, move, fields) {
				c.log.Debug(opAdoption, "the rendezvous completed inside its window", fields)
				return adoptionLanded
			}
		case err := <-changes:
			if err != nil {
				c.log.Error(opAdoption, "could not watch the successor's adoption; the window decides it", dlog.WithCause(fields, err))
				changes = nil
				continue
			}
			if move != nil && move.midWork && c.refusedMidWork(ws) {
				return c.takeBackRefused(ctx, ws, lease, detached, move, fields)
			}
			landed, draining := c.landed(ctx, ws, lease, move, fields)
			if landed {
				return adoptionLanded
			}
			if draining && !claimSeen {
				claimSeen = true
				c.log.Debug(opAdoption, "the successor claimed the workspace; the window stays open until it drains the handover hold", fields)
			}
		case <-expired:
			// A RENDEZVOUS THAT CLOSED BEFORE THE WINDOW FIRED IS A LANDING.
			// When both are ready at once, select picks between them at random,
			// so the expiry could take back a workspace its successor had
			// already adopted. The closed rendezvous is read first, so a landed
			// adoption always wins.
			if rendezvousClosed(done) && c.carryConsumed(ws, move, fields) {
				c.log.Debug(opAdoption, "the rendezvous completed as its window fired; the adoption landed", fields)
				return adoptionLanded
			}
			waiting = false
		}
	}
	window := dlog.Context{"adoption_window": c.deps.AdoptionWindow.String()}
	reclaimed, err := c.reclaim(ctx, ws, lease, detached, rowReleased, move, dlog.Merge(fields, window))
	if !reclaimed {
		if err == nil {
			// The arbitration answered for the successor: it adopted in the
			// window's last instant.
			return adoptionLanded
		}
		c.log.Error(opAdoption, "the adoption window expired and the workspace could not be taken back",
			dlog.WithCause(dlog.Merge(fields, window), err))
		return adoptionAbandoned
	}
	if err == nil && c.closedUnder(ctx, ws, opAdoption, fields) {
		// NOTHING OF A FINISHED WORKSPACE FAILED: no daemon was to serve it, and
		// none does. The next offer ends its transfer (endFinished).
		c.log.Info(opAdoption, "the adoption window expired on a workspace that finished meanwhile; what the transfer took of it was given back", dlog.Merge(fields, window))
		return adoptionExpired
	}
	c.openAdoptionFault(ctx, ws, opAdoption,
		fmt.Sprintf("the successor did not claim this workspace within the %s adoption window; this daemon took it back",
			c.deps.AdoptionWindow),
		map[string]string{"adoption_window": c.deps.AdoptionWindow.String()}, fields)
	if err != nil {
		c.log.Error(opAdoption, "the adoption window expired; the workspace was taken back, but not cleanly",
			dlog.WithCause(dlog.Merge(fields, window), err))
		return adoptionTakenBack
	}
	c.log.Error(opAdoption, "the adoption window expired; the successor never adopted the workspace, so this daemon took it back and serves it again",
		dlog.Merge(fields, window))
	return adoptionExpired
}

// takeBackRefused takes back a workspace whose mid-work adoption the
// successor refused. The successor gave the serving row back before it wrote
// its refusal, so this daemon's claim is the one that stands.
func (c *controller) takeBackRefused(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, detached bool, move *sealedMove, fields dlog.Context) adoptionOutcome {
	// THE KIND IS READ BEFORE THE TAKE-BACK, which retires the marker. A
	// marker that cannot be read is stated at ERROR and offered again at
	// freeness, the gate that is never unsafe whatever the refusal was.
	kind := refusalIncompatible
	if r, err := c.readRefusal(ws); err != nil {
		c.log.Error(opAdoption, "could not read why the successor refused the mid-work adoption; the workspace is transferred again at freeness", dlog.WithCause(fields, err))
	} else {
		kind = r.Kind
	}
	fields = dlog.Merge(fields, dlog.Context{"refusal": string(kind)})
	c.log.With(fields).Info(opAdoption, "the successor refused to adopt the workspace mid-work; taking it back, and it {next}", dlog.Context{"next": kind.next()})
	reclaimed, err := c.reclaim(ctx, ws, lease, detached, rowReleased, move, fields)
	switch {
	case !reclaimed && err == nil:
		// The arbitration answered for the successor after all.
		return adoptionLanded
	case !reclaimed:
		c.log.Error(opAdoption, "the successor refused the mid-work adoption and the workspace could not be taken back", dlog.WithCause(fields, err))
		return adoptionAbandoned
	case err != nil:
		// TAKEN BACK, NOT CLEANLY: it is served here, and a second transfer
		// over a take-back that did not finish would move what is not whole.
		c.log.Error(opAdoption, "the refused workspace was taken back, but not cleanly; it is not transferred again", dlog.WithCause(fields, err))
		return adoptionTakenBack
	}
	if kind == refusalFactsLate {
		return adoptionRefusedLate
	}
	return adoptionRefused
}

// offerAgain transfers a workspace taken back to the successor once more, at
// GATE: at freeness for one whose mid-work adoption the successor refused
// (the old way, which is never unsafe), and at the handover's own dispatch
// quiet for one taken back whole (reoffer). It waits for that transfer to
// run, naming the workspace on the holdout cadence while it waits, and
// answers whether the workspace ends this daemon's.
func (c *controller) offerAgain(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan, windows *sync.WaitGroup, gate bounce.Gate, fields dlog.Context) bool {
	outcome := make(chan error, 1)
	fields = dlog.Merge(fields, dlog.Context{"gate": gate.String()})
	// NEVER FORCED, a forced handover's included: a forced transfer runs at
	// once, mid-work again, and a successor that refused it would refuse it
	// again.
	decision, err := c.deps.Bounces.RequestBounce(ctx, ws.ID,
		c.transferRequest(ws, plan, windows, gate, false, func(err error) { outcome <- err }))
	if err != nil {
		c.log.Error(opTransfer, "the bounce registry refused the workspace's next transfer; the workspace stays served here", dlog.WithCause(fields, err))
		return true
	}
	c.log.Info(opTransfer, "asked the bounce registry to transfer the workspace again", dlog.Merge(fields, dlog.Context{
		"now": decision.Now, "turn_in_flight": decision.TurnInFlight, "detached_work": decision.DetachedWork,
	}))
	for warnings := 0; ; {
		select {
		case <-ctx.Done():
			c.log.Debug(opHandover, "the daemon's lifetime ended while the workspace's next transfer was pending", fields)
			return false
		case err := <-outcome:
			if err != nil && errors.Is(err, errServedWhole) {
				c.log.Error(opTransfer, "the workspace's next transfer failed; the workspace is served here whole and is offered again", dlog.WithCause(fields, err))
				return c.reoffer(ctx, ws, plan, windows, logsite.Msg(reofferAfterFailedTransfer), fields)
			}
			if err != nil {
				c.log.Error(opTransfer, "the workspace's next transfer failed; the workspace stays served here", dlog.WithCause(fields, err))
				return true
			}
			// Its own adoption window, already counted in windows, decides
			// the rest.
			return false
		case <-c.deps.Clock.After(c.deps.HoldoutWarnEvery):
			warnings++
			c.log.Warn(opHandover, "still waiting for workspaces to fall free; nothing will be interrupted to hurry them",
				dlog.Merge(plan.fields, dlog.Context{
					"holdouts": []string{string(ws.ID)},
					"warnings": warnings,
					"cadence":  c.deps.HoldoutWarnEvery.String(),
				}))
		}
	}
}

// rendezvousClosed reports, without waiting, whether done has closed. A nil
// done (no rendezvous, or one already read) is not closed.
func rendezvousClosed(done <-chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// rendezvousDone answers the channel that closes when this workspace's
// adoption completes, or a nil channel (which blocks forever) when no
// rendezvous is armed for it.
func (c *controller) rendezvousDone(ws ids.WorkspaceID) <-chan struct{} {
	c.mu.Lock()
	defer c.unlock()
	if e, ok := c.rendezvous[ws]; ok {
		return e.run.done
	}
	return nil
}

// adopted reports whether some OTHER daemon instance now serves the workspace
// AND has drained the hold this transfer handed it. Both are WSM facts, which
// is the only evidence of a completed adoption the outgoing daemon has: there
// is no daemon-to-daemon channel.
//
// SERVING OWNERSHIP ALONE IS NOT A FINISHED ADOPTION. The successor claims the
// row BEFORE it dials the shim and drains the handover hold (adopt.go), and
// from that claim on the hold is the successor's to release. Ending the window
// at the claim let this daemon exit while the successor was still dialing, and
// its state handle's close released the hold it took -- so the successor's
// drain found its lease gone (`wsm: not found`) and the adoption failed
// (TestABusyWorkspaceIsNotTransferredUntilItsTurnEndsThenItsHeldIntakeDrainsInOrder,
// ~1 in 2600 at -parallel 8). The window now stays open until the hold is gone
// too, so the successor's drain always happens before this daemon exits. An
// empty lease is another holder's hold, which this transfer never took and so
// never waits on.
func (c *controller) adopted(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, fields dlog.Context) bool {
	done, _ := c.adoptionState(ctx, ws, lease, fields)
	return done
}

// adoptionState is adopted's answer plus whether the successor has CLAIMED the
// workspace but not yet drained the hold, so a window can say so once.
func (c *controller) adoptionState(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, fields dlog.Context) (done, draining bool) {
	owner, err := c.deps.DB.Serving(ctx, ws)
	if err != nil {
		c.log.Error(opAdoption, "could not read serving ownership", dlog.WithCause(fields, err))
		return false, false
	}
	if owner == nil || *owner == c.deps.Instance {
		return false, false
	}
	fields = dlog.Merge(fields, dlog.Context{"owner": string(*owner)})
	if lease != "" {
		standing, held, err := c.deps.DB.Lease(ctx, ws)
		if err != nil {
			c.log.Error(opAdoption, "could not read whether the successor drained the handover hold", dlog.WithCause(fields, err))
			return false, false
		}
		if held && standing.ID == lease {
			// Recorded once per window by the caller, not once per look.
			return false, true
		}
	}
	c.log.Debug(opAdoption, "the successor owns the workspace and drained the handover hold", fields)
	return true, false
}

// served lists the workspaces this daemon currently serves, SPLIT IN TWO:
// the ones a handover moves, and the ones it cannot. Serving ownership is the
// WSM fact that arbitrates the overlap, so it — not "has a shim" — is what
// decides whether a workspace is this daemon's at all.
//
// THE SECOND LIST IS NOT A LEFTOVER, IT IS AN OBLIGATION. Every workspace this
// daemon serves leaves the handover one of exactly two ways: transferred to
// the successor, or stood down. There is no third way, because this daemon is
// about to exit and nothing else knows the shim exists.
func (c *controller) served(ctx context.Context) (transfer, untransferable []workspacestate.Workspace, err error) {
	all, err := c.deps.DB.ListWorkspaces(ctx)
	if err != nil {
		c.log.Error(opHandover, "could not list the workspaces to hand over", dlog.WithCause(nil, err))
		return nil, nil, fmt.Errorf("rollout: handover: %w", err)
	}
	out := make([]workspacestate.Workspace, 0, len(all))
	var left []workspacestate.Workspace
	for _, ws := range all {
		// A CLOSED WORKSPACE IS NEVER TRANSFERRED, whatever its serving row
		// says. Every close releases serving (wsm.MarkFinished), so a closed row
		// still naming an instance is a stale record, and transferring it made
		// every later deploy hand over a workspace the owner had killed
		// (2026-09-27, 498b3b658c074bf4). A live shim for one still leaves
		// with this daemon's obligation: it is stood down, never orphaned.
		if ws.Finished {
			if _, live := c.deps.Shims.Client(ws.ID); live {
				c.log.Info(opHandover, "a closed workspace still has a live session; it is stood down, not handed over",
					dlog.Context{dlog.KeyWorkspaceID: string(ws.ID)})
				left = append(left, ws)
				continue
			}
			c.log.Debug(opHandover, "a closed workspace is served by no daemon; it is not handed over",
				dlog.Context{dlog.KeyWorkspaceID: string(ws.ID)})
			continue
		}
		owner, err := c.deps.DB.Serving(ctx, ws.ID)
		if err != nil {
			c.log.Error(opHandover, "could not read a workspace's serving ownership",
				dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(ws.ID)}, err))
			return nil, nil, fmt.Errorf("rollout: handover: %w", err)
		}
		if owner == nil || *owner != c.deps.Instance {
			// A LIVE SESSION IS THE TRUTH, the row is only its record. A
			// workspace this daemon holds a live shim client for IS served
			// by this daemon whatever the row says, and skipping it is how a
			// cold-started daemon's handover orphaned three live shims
			// (2026-09-24: the rows named dead instance ce34b5e9cd834d09, the
			// successor adopted nothing). The disagreement is an invariant
			// violation -- every bring-up claims serving (workspace
			// claimServing) -- so it is stated at ERROR, the row is repaired
			// so the transfer's release and the successor's adoption see this
			// daemon as the owner, and the workspace is handed over.
			if _, live := c.deps.Shims.Client(ws.ID); !live {
				c.log.Debug(opHandover, "a workspace this daemon holds no session for is served by another instance or none; it is not handed over",
					dlog.Context{dlog.KeyWorkspaceID: string(ws.ID), "owner": ids.Optional(owner)})
				continue
			}
			err := c.reclaimLiveSession(ctx, ws.ID, owner)
			if errors.Is(err, workspacestate.ErrFinished) {
				// IT FINISHED SINCE THE LIST WAS READ: a closed workspace with
				// a live session, as above.
				left = append(left, ws)
				continue
			}
			if err != nil {
				return nil, nil, err
			}
		}
		// A WORKSPACE WHOSE WORKTREE IS GONE HAS NOTHING TO HAND OVER. A merged
		// workspace's worktree is removed at the merge's terminal while its
		// registry row survives, and the successor cannot even resolve a log
		// sink for a directory that is not there — so it fails that adoption,
		// and the incumbent then waits out a whole adoption window for a
		// workspace nobody can serve.
		//
		// ITS SHIM IS STILL RUNNING, THOUGH, and that is why this is a second
		// list rather than a `continue`. The merge does not stop the session it
		// merged, so a self-merge rollout — merge a workspace, the daemon
		// reloads itself — used to exit with that shim standing: not
		// transferred, so not detached and nothing to adopt; not swept, because
		// a handover deliberately never runs the immediate shutdown's sweep.
		// It held both kernel locks and ~95 MiB for as long as the machine
		// stayed up, and the next daemon read its locks as a live session on a
		// worktree that no longer exists.
		if _, statErr := os.Stat(ws.Dir); statErr != nil {
			c.log.Info(opHandover, "the workspace's worktree is gone; it is not handed over",
				dlog.Context{dlog.KeyWorkspaceID: string(ws.ID), "dir": ws.Dir, "cause": statErr.Error()})
			left = append(left, ws)
			continue
		}
		out = append(out, ws)
	}
	return out, left, nil
}

// reclaimLiveSession repairs the serving row of a workspace this daemon holds
// a live session for while the row names another instance (or none), stating
// the violation at ERROR. A claim that fails abandons the handover: the
// transfer would then release nothing and the successor would refuse the
// adoption of a workspace "served by an unexpected daemon". A workspace that
// finished meanwhile is served by nobody: its claim is refused with
// workspacestate.ErrFinished, and its shim is stood down with the untransferable ones.
func (c *controller) reclaimLiveSession(ctx context.Context, ws ids.WorkspaceID, owner *ids.InstanceID) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "owner": ids.Optional(owner), "instance": string(c.deps.Instance)}
	err := c.deps.DB.ClaimServing(ctx, ws, c.deps.Instance)
	if errors.Is(err, workspacestate.ErrFinished) {
		c.log.Info(opHandover, "the workspace finished as the handover listed it; its live session is stood down, not handed over", dlog.WithCause(fields, err))
		return fmt.Errorf("rollout: handover: reclaim serving for %q: %w", ws, err)
	}
	c.log.Error(opHandover, "this daemon holds a live session for a workspace whose serving row names another instance; the live session is the truth, so it is reclaimed and handed over", fields)
	if err != nil {
		c.log.Error(opHandover, "could not reclaim serving ownership of a workspace this daemon holds a live session for", dlog.WithCause(fields, err))
		return fmt.Errorf("rollout: handover: reclaim serving for %q: %w", ws, err)
	}
	return nil
}

// standDownTheUntransferred stops the shim of every workspace this daemon
// serves and is NOT handing over, so the exit below leaves nothing behind.
//
// IT RUNS AT THE EXIT, not at the split, because until the transfers are done
// this daemon is still the one serving everything and a stand-down is time
// spent inside the announced outage. By here every transfer has landed and the
// only thing left to do is leave cleanly.
//
// IT GOES THROUGH THE FLEET, never through the client directly. The fleet ends
// the SESSION before the process -- the shim writes its own terminals as the
// session ends, and a signal alone gives it no chance to -- and, before either,
// it tells the session watcher. A watcher that has not been told reads this
// daemon's own act as a transport fault: it records a severing at ERROR, marks
// the link degraded, and reopens watches at a shim the next line is about to
// stop.
//
// THE SERVING ROW IS READ FIRST. A workspace that was finished here may have
// been reopened on the successor since, whose prompts then run on a shim that
// came up here after the finish. That shim is the successor's: it is detached
// (detachUntransferred), as a handed-over one is. A row that cannot be read
// leaves the shim running too, because a stopped one may be mid-turn there.
//
// NOTHING HERE MAY STOP THE EXIT, so each failure is recorded at ERROR and the
// walk continues: a shim that would not go is a leaked process the caller
// cannot do anything about, and this record is the only thing that will ever
// say so, while an exit skipped over one leaks the daemon as well.
func (c *controller) standDownTheUntransferred(ctx context.Context, workspaces []workspacestate.Workspace) {
	for _, ws := range workspaces {
		fields := dlog.Context{dlog.KeyWorkspaceID: string(ws.ID), "dir": ws.Dir}
		owner, elsewhere, err := c.servedElsewhere(ctx, ws.ID)
		if err != nil {
			c.log.Error(opHandover, "could not read which daemon serves an untransferred workspace; a shim it has here is left running for the next daemon to adopt",
				dlog.WithCause(fields, err))
			continue
		}
		if elsewhere {
			c.detachUntransferred(ws.ID, dlog.Merge(fields, dlog.Context{"owner": string(owner)}))
			continue
		}
		live, err := c.standDownLive(ctx, ws.ID)
		switch {
		case err != nil:
			c.log.Error(opHandover, "an untransferred workspace's shim would not stand down; it will outlive this daemon and hold the workspace lock",
				dlog.WithCause(fields, err))
		case !live:
			c.log.Debug(opHandover, "the untransferred workspace has no live shim to stand down", fields)
		default:
			c.log.Info(opHandover, "stood down the shim of a workspace this handover does not transfer", fields)
		}
	}
}

// detachUntransferred lets go of the shim of WS, which another daemon serves,
// leaving it running for that daemon.
func (c *controller) detachUntransferred(ws ids.WorkspaceID, fields dlog.Context) {
	handed, err := c.deps.Shims.HandOver(ws)
	switch {
	case err != nil:
		c.log.Error(opHandover, "could not let go of the shim of an untransferred workspace another daemon serves", dlog.WithCause(fields, err))
	case handed:
		c.log.Info(opHandover, "detached from the shim of an untransferred workspace another daemon serves, leaving it running", fields)
	default:
		c.log.Debug(opHandover, "another daemon serves the untransferred workspace, which has no live shim here", fields)
	}
}

// standDownLive stands WS's shim down when this daemon holds a live one, and
// answers whether it did hold one. The caller records a failure, whose meaning
// is its own.
//
// IT IS BOUNDED (Deps.StandDownCallBound). A shim whose vendor is unreachable can
// hold its session's end forever, and no transfer after it, takeover or exit
// would run. The bound contains the shim's teardown and the kill behind it
// (shimclient.DefaultStandBound), and a bound that runs out still sends the SIGKILL
// (shimclient.Client.Kill).
func (c *controller) standDownLive(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	if _, live := c.deps.Shims.Client(ws); !live {
		return false, nil
	}
	bounded, end := clock.System{}.WithTimeout(ctx, c.deps.StandDownCallBound)
	defer end()
	return true, c.deps.Shims.StandDown(bounded, ws)
}

// manifest builds the stand-down record for every workspace being handed over.
// A handover kills nothing, so every workspace with a live shim is
// IntentPreserve; a workspace with NO SHIM PID is IntentNoSession, because
// there is no process whose survival the successor could judge and calling it
// "preserve" makes its free lock read as a session that silently died.
func (c *controller) manifest(ctx context.Context, successor string, workspaces []workspacestate.Workspace, snapshot map[ids.WorkspaceID]Participants) Manifest {
	m := Manifest{
		Daemon:    c.deps.Instance,
		Successor: successor,
		WrittenAt: c.deps.Clock.Now(),
		Sessions:  make([]ManifestSession, 0, len(workspaces)),
	}
	// EVERY SESSION IN ONE READ: the manifest is written at the handover's
	// busiest instant, and a read per workspace queued each behind every
	// other reader on the one connection the store then had. A failed read is recorded
	// once and leaves every entry without its session, as a failed read per
	// workspace always left that workspace's.
	recorded, err := c.deps.DB.Sessions(ctx)
	if err != nil {
		c.log.Error(opManifest, "could not read the sessions for the intent manifest",
			dlog.WithCause(dlog.Context{"workspaces": len(workspaces)}, err))
	}
	sessions := sessionstate.ByWorkspace(recorded)
	for _, ws := range workspaces {
		record := ManifestSession{
			Workspace:    ws.ID,
			Dir:          ws.Dir,
			Intent:       IntentNoSession,
			ExpectedHost: snapshot[ws.ID].Host,
			ExpectedWeb:  snapshot[ws.ID].Web,
			Viewed:       ws.Current,
			WorkInFlight: c.workInFlight(ws.ID),
		}
		if session, found := sessions[ws.ID]; found {
			record.VendorSessionID = session.VendorSessionID
		}
		// THE PID IS WHAT MAKES IT A PRESERVE, and it is read off the shim
		// the fleet holds live, never off the session row. A row keeps the
		// pid of a shim that left by any path but the park, so every
		// handover re-read the same long-dead pids as preserved sessions and
		// the successor reconciled each as one that died: the same ten pids
		// in 26 handovers in 72h (2026-10-30), 29 in 72h (2026-11-14). A
		// handover leaves a running shim running, and this is the entry whose
		// free lock on the other side genuinely means the session died.
		if pid, live := c.livePID(ws.ID); live {
			record.ShimPID = pid
			record.Intent = IntentPreserve
		}
		m.Sessions = append(m.Sessions, record)
	}
	return m
}

// livePID answers the pid of the shim the fleet holds for WS, and whether one
// is held and not dying (shimclient.Client.Died reads the process's own state).
func (c *controller) livePID(ws ids.WorkspaceID) (int, bool) {
	client, held := c.deps.Shims.Client(ws)
	if !held {
		return 0, false
	}
	if _, died := client.Died(); died {
		return 0, false
	}
	return client.PID(), true
}

// transferTarget answers the daemon WS moves to (docs/investigations/
// 2026-11-16-several-daemons-plan.md, phase 3): this handover's successor,
// or, once a newer daemon has taken over since, the NEWEST, read from
// daemon.addr at this move, so a holdout freed long after its handover
// never goes through every generation in turn. The newest was told of WS in
// no manifest, so it is told here (AcceptHandedWorkspace) before anything of
// WS is touched. A move it cannot be told of is an error, and WS stays
// served here and is offered again.
func (c *controller) transferTarget(ctx context.Context, ws workspacestate.Workspace, plan *handoverPlan) (string, error) {
	if plan.restart || c.deps.NewestDaemon == nil {
		return plan.successor, nil
	}
	fields := dlog.Merge(plan.fields, dlog.Context{dlog.KeyWorkspaceID: string(ws.ID), "successor": plan.successor})
	newest, err := c.deps.NewestDaemon()
	if err != nil {
		c.log.Error(opTransfer, "could not read which daemon is the newest; the workspace stays served here and is offered again", dlog.WithCause(fields, err))
		return "", fmt.Errorf("read the newest daemon: %w", err)
	}
	// THE ADVERTISEMENT NAMES THIS DAEMON until it yields, and the successor
	// once it has taken over: either way the move is the handover's own.
	if newest == "" || newest == plan.successor || newest == c.deps.SelfAddress {
		return plan.successor, nil
	}
	fields["newest"] = newest
	expected := plan.snapshot[ws.ID]
	if err := c.deps.AnnounceHanded(ctx, newest, ws, c.deps.Instance, expected); err != nil {
		c.log.Error(opTransfer, "the newest daemon could not be told of the move; the workspace stays served here and is offered again", dlog.WithCause(fields, err))
		return "", fmt.Errorf("announce the move to the newest daemon %s: %w", newest, err)
	}
	c.log.Info(opTransfer, "a newer daemon took over since this handover began, so the freed workspace moves straight to the newest", fields)
	return newest, nil
}

// AcceptHanded implements Controller (docs/investigations/
// 2026-11-16-several-daemons-plan.md, phase 3). It arms the rendezvous for
// WS as a manifest session would, so the adoption that follows the older
// daemon's transfer is the one every handover runs. A workspace already
// armed keeps its rendezvous, which takes it from the announcing daemon from
// now on: the carry that daemon seals next is the one the adoption reads. While this daemon hands over itself it is no
// longer the newest, and the workspace goes to the daemon that is.
func (c *controller) AcceptHanded(ctx context.Context, ws ids.WorkspaceID, outgoing ids.InstanceID, expected Participants) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "outgoing_daemon": string(outgoing),
		"expected_host": expected.Host, "expected_web": expected.Web}
	c.mu.Lock()
	handingOver := c.handover != nil
	c.unlock()
	if handingOver {
		c.log.Info(opJoin, "an older daemon would move a workspace here while this daemon hands over itself; it is pointed to the newest", fields)
		return ErrNotNewest
	}
	record, err := c.deps.DB.Workspace(ctx, ws)
	if err != nil {
		c.log.Error(opJoin, "could not read the workspace an older daemon would move here", dlog.WithCause(fields, err))
		return fmt.Errorf("rollout: accept the handed workspace %q: %w", ws, err)
	}
	added := c.armSessions(outgoing, c.deps.Clock.Now(), []ManifestSession{{
		Workspace: ws, Dir: record.Dir, Intent: IntentPreserve,
		ExpectedHost: expected.Host, ExpectedWeb: expected.Web,
	}})
	c.takeFrom(ws, outgoing)
	c.log.Info(opJoin, "an older daemon announced it is moving a workspace here; its rendezvous is armed",
		dlog.Merge(fields, dlog.Context{"newly_armed": added == 1}))
	return nil
}
