package merge

import (
	"context"
	"fmt"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/logging/logsite"
)

// This file is A MERGE WAITING FOR THE WORKSPACES IT TOUCHES TO BE SERVED
// HERE (daemon/AGENTS.md, "A workspace's files are its serving daemon's").
//
// A MERGE TOUCHES ITS OWN WORKSPACE, WHOSE BRANCH IT REBASES, AND EVERY
// WORKSPACE ITS LANDING CLOSES, WHOSE SESSION IT ENDS AND WHOSE WORKTREE IT
// REMOVES (mergestate.MergeQueueEntry.Touches). While several daemons run, any of
// them may be served by another one, with a turn running there that this daemon
// cannot see. awayOf asks the one question about all of them, and every
// admission asks it: such a merge keeps its place and is passed over.
//
// THE CLOSE IS GUARDED AGAIN AT THE LANDING, because a merge runs for minutes
// and the workspace it closes may move meanwhile. claimClosing guards it in
// one step with what keeps the workspace here: under o.mu, either the
// workspace's transfer already took it (takenAway, set under the same lock),
// and the landing leaves it open; or the landing's claim stands on its
// terminal, and a transfer asked later waits for that terminal to end
// (awaitClosingLandings). No interleaving removes the worktree of an open
// workspace another daemon serves.
//
// WHAT THE CLAIM DOES NOT COVER is a workspace the landing has FINISHED: that
// clears its serving owner before its session is stopped and its worktree
// removed, so a successor whose handover names it may take the finished record
// meanwhile, as it may a merge's own workspace. Nobody opens it again there
// before its worktree is gone: the landing holds its directory from before the
// finish (holdClosing).

// movingAway stands for the daemon a workspace is moving to while its transfer
// has not recorded where to yet.
const movingAway = "the daemon it is moving to"

// untakenHere stands for the suspension of a merge whose workspace this daemon
// serves already and whose merges it has not taken yet (holds).
const untakenHere = "this daemon's taking of its merges"

// away is why this daemon may not act on a workspace a merge touches.
type away struct {
	// ws is that workspace: the merge's own, or one its landing closes.
	ws ids.WorkspaceID
	// daemon names the daemon serving it (Standing.WhoServes), "" while a
	// suspension of this daemon's own holds its merges.
	daemon string
	// suspendedBy names that suspension, or untakenHere, "" for a workspace
	// served elsewhere.
	suspendedBy string
}

// awayOf answers the first workspace ENTRY's merge touches that this daemon
// may not act on now, and false when it may act on them all: one another daemon
// serves or its transfer took, and the merge's own while a suspension of this
// daemon's own (a restart's, a repair's) holds its merges, or while its merges
// are still to be taken here.
//
// SERVED HERE IS NOT TAKEN HERE. An adoption makes the workspace this daemon's
// before it takes the workspace's merges (AdoptWorkspace), and a pump that ran
// in between admitted the merge under its ledger's lease; the take then found an
// admitted merge with no progress record, read this daemon's own live run as a
// dead process's, and deleted its lease (2026-12-26, deploy-tests-to-units). So
// a merge is admitted only once it is held here, and the take that holds it
// offers its queue again.
func (o *orchestrator) awayOf(entry mergestate.MergeQueueEntry) (away, bool) {
	for _, ws := range entry.Touches() {
		if at, gone := o.servedAway(ws); gone {
			return at, true
		}
		o.mu.Lock()
		why, taken := o.takenAway[ws]
		o.mu.Unlock()
		if ws != entry.Workspace {
			continue
		}
		if taken {
			return away{ws: ws, suspendedBy: why.by}, true
		}
		if !o.holds(ws) {
			return away{ws: ws, suspendedBy: untakenHere}, true
		}
	}
	return away{}, false
}

// servedAway answers where WS is served when that is not here: by another daemon,
// or on its way to one.
func (o *orchestrator) servedAway(ws ids.WorkspaceID) (away, bool) {
	o.mu.Lock()
	why, taken := o.takenAway[ws]
	o.mu.Unlock()
	daemon, here := o.deps.Standing.WhoServes(ws)
	switch {
	case !here:
		return away{ws: ws, daemon: daemon}, true
	case taken && !why.takenBack():
		return away{ws: ws, daemon: movingAway}, true
	}
	return away{}, false
}

// claimClosing claims workspace WS, not the merge's own, which R's landing closes,
// for the length of R's terminal, and reports whether the landing may end its
// session and remove its worktree. A workspace another daemon serves, or is
// being handed to, is left open with its worktree, recorded: the landing
// stands, and nothing finishes that workspace later but its own agent or the
// user.
//
// A merge waits in line for the workspace (awayOf), so only one that moved
// during the merge is met here, or one a merge resumed after a restart closes:
// an admitted merge is resumed without asking, since it holds its queue's slot.
//
// THE CLAIM IS MADE BEFORE WHO SERVES WS IS ASKED. A transfer marks the
// workspace taken before it reads the claims, so one that began after the claim
// waits for it, and one that began before is seen here.
func (r *run) claimClosing(log dlog.Logger, ws ids.WorkspaceID) bool {
	o := r.o
	o.mu.Lock()
	mark := o.terminals[r.ws]
	if mark == nil {
		o.mu.Unlock()
		panic(fmt.Sprintf("merge: the landing of %s closes %s outside its terminal", r.ws, ws))
	}
	o.mu.Unlock()
	daemon, claimed := o.claimFor(mark, ws)
	if claimed {
		return true
	}
	log.Info("daemon.merge.teardown", "the workspace a one-shot closes once it lands is served by another daemon, or moving to one; it is kept open with its worktree", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "close_after": string(ws), "serving_daemon": daemon})
	return false
}

// claimFor claims WS for the length of the terminal MARK, or answers the daemon
// it is served by, or moving to, instead.
func (o *orchestrator) claimFor(mark *terminal, ws ids.WorkspaceID) (daemon string, claimed bool) {
	o.mu.Lock()
	why, taken := o.takenAway[ws]
	handedOn := taken && !why.takenBack()
	if !handedOn {
		mark.closing = append(mark.closing, ws)
	}
	o.mu.Unlock()
	daemon, here := o.deps.Standing.WhoServes(ws)
	if here && !handedOn {
		return "", true
	}
	if here {
		daemon = movingAway
	}
	o.mu.Lock()
	mark.closing = slices.DeleteFunc(mark.closing, func(closing ids.WorkspaceID) bool { return closing == ws })
	o.mu.Unlock()
	return daemon, false
}

// claimRemediationClose claims WS, whose remediation landed directly and with no
// run of the queue's (closeRemediation), as a landing claims what it closes: a
// terminal of its own stands until the answered release, which a transfer of WS
// and the daemon's exit wait for as for a landing's. It answers false for a
// workspace another daemon serves, or is being handed to, which is left open
// with its worktree, recorded.
func (o *orchestrator) claimRemediationClose(ws ids.WorkspaceID, fields dlog.Context) (release func(), claimed bool, err error) {
	mark := &terminal{ws: ws, done: make(chan struct{}), owed: terminalOwedLanded}
	o.mu.Lock()
	switch {
	case o.draining:
		o.mu.Unlock()
		return nil, false, fmt.Errorf("merge: close the landed remediation of %s: the daemon is stopping; the next one closes it", ws)
	case o.terminals[ws] != nil:
		o.mu.Unlock()
		return nil, false, fmt.Errorf("merge: close the landed remediation of %s: a merge of it is ending", ws)
	case o.terminals == nil:
		o.terminals = map[ids.WorkspaceID]*terminal{}
	}
	o.terminals[ws] = mark
	o.mu.Unlock()
	release = func() {
		o.mu.Lock()
		delete(o.terminals, ws)
		o.mu.Unlock()
		close(mark.done)
	}
	daemon, claimed := o.claimFor(mark, ws)
	if !claimed {
		release()
		o.deps.Log.Global().Info(opRemediationFinish, "the landed remediation's workspace is served by another daemon, or moving to one; it is kept open with its worktree",
			withField(fields, "serving_daemon", daemon))
		return nil, false, nil
	}
	return release, true, nil
}

// awaitClosingLandings waits, until UNTIL for them all, for every
// landing that claimed WS to close (claimClosing) to end its terminal, WS's
// transfer having marked it taken. A landing that outlives the bound refuses
// the transfer, recorded at ERROR, so WS never leaves while its worktree is
// being removed.
func (o *orchestrator) awaitClosingLandings(ctx context.Context, ws ids.WorkspaceID, op string, until deadline) error {
	o.mu.Lock()
	var closing []*terminal
	for _, mark := range o.terminals {
		if slices.Contains(mark.closing, ws) {
			closing = append(closing, mark)
		}
	}
	o.mu.Unlock()
	for _, mark := range closing {
		fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "closed_by": string(mark.ws), "lease": string(mark.lease)}
		if err := o.awaitEnd(ctx, o.deps.Log.Global(), op, ws, fields, mark.done, until, ownEnd{
			refusal: "merge: the landing that closes %s did not finish its terminal within %s",
			late:    logsite.Msg("a landing that closes the workspace did not finish before the transfer's bound; the transfer is refused"),
			ended:   logsite.Msg("a landing that closes the workspace finished before the workspace moved"),
		}); err != nil {
			return err
		}
	}
	return nil
}

// WaitElsewhere is why a merge in line waits though its place would admit it:
// another daemon serves a workspace it touches.
type WaitElsewhere struct {
	// Workspace is that workspace, the merge's own or one its landing closes.
	Workspace ids.WorkspaceID
	// Name is its name, "" when the queue's read found none: no record of it is
	// left.
	Name string
	// Daemon names the daemon serving it, as Standing.WhoServes does.
	Daemon string
}

// waitElsewhereOf answers the WaitElsewhere of ENTRY, whose own workspace is
// named NAME, nil for a merge that waits for no other daemon.
func (o *orchestrator) waitElsewhereOf(entry mergestate.MergeQueueEntry, name string) *WaitElsewhere {
	if entry.State != mergestate.MergeQueued {
		return nil
	}
	a, waits := o.awayOf(entry)
	if !waits || a.suspendedBy != "" {
		return nil
	}
	if a.ws != entry.Workspace {
		name = entry.CloseAfterName
	}
	return &WaitElsewhere{Workspace: a.ws, Name: name, Daemon: a.daemon}
}
