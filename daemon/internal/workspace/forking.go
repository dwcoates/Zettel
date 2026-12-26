package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/clock"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/followserving"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/shimclient"
)

// A FORK IS MADE AT ITS FIRST BRING-UP (docs/protobuf-design/fork-lineage.md).
//
// The create records a pending fork and nothing else. The bring-up spawns the
// child's shim, then — while the PARENT's turn sequence is held, so the parent
// starts no turn — asks the parent's running shim where the fork ends
// (shim.v1 GetForkPoint) and the child's shim to make the vendor's fork there
// (shim.v1 ForkSession). The fork's vendor id and lineage are recorded in one
// step before the session is resumed, so a resume refused as cold, or a start
// that fails and is retried, resumes the SAME fork rather than forking twice.
//
// The vendor's fork leaves the conversation's content exactly as the parent
// sent it, so the fork's first request reads the parent's whole prefix from the
// prompt cache; its feed reads the inherited past from the parent's book.

// DeliveryExclusion holds a workspace's turn sequence while work runs: the
// prompt queue's Exclusively.
type DeliveryExclusion interface {
	// Exclusively runs PERFORM while no prompt is delivered to WS.
	Exclusively(ctx context.Context, ws ids.WorkspaceID, what string, perform func(context.Context) error) error
}

// THE PARENT MAY BE SERVED BY ANOTHER DAEMON. Only the daemon serving it has
// its shim, its delivery hold and its turn ends, so that daemon holds it and
// names the point (zettel.v1 HoldForkPoint, ForkPeers). This daemon holding no
// client of the parent's shim says nothing about whether one runs: a parent is
// read as driven by nothing only on the daemon serving it, and only when the
// kernel lock its shim holds is free.

// ForkPeers reaches the daemon that serves a fork's parent when it is not this
// one (forkpeer.Peers).
type ForkPeers interface {
	// ServedBy answers the private address of the other daemon that serves WS,
	// empty when this daemon does.
	ServedBy(ctx context.Context, ws ids.WorkspaceID) (string, error)
	// Probe asks the daemon at ADDRESS whether a fork of PARENT could be made.
	Probe(ctx context.Context, address string, parent ids.WorkspaceID) error
	// Hold runs USE with the fork's point while the daemon at ADDRESS holds
	// PARENT, and answers nil only when the hold stood until USE returned.
	Hold(ctx context.Context, address string, parent ids.WorkspaceID, use ForkUse) error
	// Await returns once the daemon at ADDRESS has seen PARENT's conversation
	// get a finished turn.
	Await(ctx context.Context, address string, parent ids.WorkspaceID) error
}

// ForkUse makes use of a fork's point while its parent is held.
type ForkUse func(ctx context.Context, cut *conversationv1.ForkCut) error

// forkCall names the held work in the prompt queue's record.
const forkCall = "fork"

// ErrForkRefused wraps every reason a pending fork could not be made: the
// parent has no conversation, its shim cannot name a point, or the child's
// shim refused the fork. The pending fork stands, and the next bring-up tries
// again.
var ErrForkRefused = errors.New("workspace: the fork could not be made")

// ErrForkNothingFinished is the parent's shim answering that its conversation
// holds no finished turn (shim.v1.GetForkPointNothingFinished):
// a fork carries only finished turns, so this one would carry nothing. The
// create asks first (ProbeForkPoint) and refuses on it, before anything is
// made; at a bring-up it wraps ErrForkRefused as every other reason does.
var ErrForkNothingFinished = errors.New("workspace: the fork's parent has no finished turn")

// ErrForkParentMoved is a daemon answering that it does not serve the fork's
// parent: nothing was held or read, and the daemon that does is asked.
var ErrForkParentMoved = errors.New("workspace: the fork's parent is served by another daemon")

// ErrForkPointPassed is a held fork point that no longer bounds the parent's
// finished turns: a fork made through it is not used.
var ErrForkPointPassed = errors.New("workspace: the fork's point no longer stands")

// errForkParentUnconnected is a parent this daemon serves whose shim runs and
// is not connected here: it is being adopted, handed on, or stopped.
var errForkParentUnconnected = errors.New("workspace: a shim runs the fork's parent and this daemon is not connected to it")

// DefaultForkConnectBound bounds a fork's wait for this daemon to connect to its
// parent's running shim, or to see it gone. Two things put a held lock beside no
// connection: a survivor being adopted, and a shim being stopped; the bound is
// one of each at its own bound. A shim this daemon let go for another to adopt is
// waited out within the same bound. A shim being spawned is not one of them: it
// takes the lock in StartSession, which this daemon calls connected.
const DefaultForkConnectBound = shimclient.DefaultAdoptBound + shimclient.GracefulKillBound

// DefaultForkHoldBound bounds how long a parent stays held for another daemon's
// fork. The hold covers that daemon's ForkSession and two local calls: over the
// 19 forks of the 14 days to 2026-12-24, a hold took 0.38s at the median and
// 1.31s at the worst, so the bound is about 3 times the worst.
const DefaultForkHoldBound = 4 * time.Second

// madeFork is what one fork answered: the vendor id to resume, and its lineage.
type madeFork struct {
	vendorSessionID string
	lineage         sessionstate.ForkLineage
}

// makeFork makes WS's pending fork through CLIENT (the child's held shim) and
// records it, answering the vendor session id the bring-up resumes.
func (f *Fleet) makeFork(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, client shimclient.Client, pending sessionstate.PendingFork) (string, error) {
	log = log.With(dlog.Context{"parent": string(pending.Parent)})
	if pending.Own() {
		return f.makeOwnFork(ctx, log, ws, client, pending)
	}
	settled := context.WithoutCancel(ctx) // see start
	var made madeFork
	err := f.withParentHeld(ctx, log, pending.Parent, func(ctx context.Context, cut *conversationv1.ForkCut) error {
		// READ UNDER THE HOLD: the point is of the conversation the parent holds
		// now, which a clear before the hold may have replaced.
		source, err := f.forkSource(settled, log, pending.Parent)
		if err != nil {
			return err
		}
		made, err = forkThrough(ctx, log, client, ws, pending.Parent, source, cut)
		return err
	})
	if err != nil {
		return "", err
	}
	if err := f.deps.DB.ResolveFork(settled, made.vendorSessionID, made.lineage); err != nil {
		log.Error(opBringUp, "the fork was made but could not be recorded; the next bring-up forks again", dlog.Context{
			"vendor_session_id": made.vendorSessionID, "cause": err.Error(),
		})
		return "", fmt.Errorf("record the fork of %q: %w", pending.Parent, err)
	}
	log.Info(opBringUp, "the fork was made and recorded; the session resumes it", dlog.Context{
		"vendor_session_id": made.vendorSessionID, "parent_book": made.lineage.ParentBook,
		"through_ms": made.lineage.ThroughMs, "uninherited_turns": len(made.lineage.Uninherited),
	})
	return made.vendorSessionID, nil
}

// forkSource is the conversation a fork copies: the vendor's id for it, the
// directory it ran in, the account root it is filed under, and every turn of the
// workspace that held it that this daemon's record says was rolled back.
type forkSource struct {
	vendorSessionID, dir, root string
	rolledBack                 []ids.TurnID
}

// forkSource answers PARENT's conversation as its record names it now.
func (f *Fleet) forkSource(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) (forkSource, error) {
	record, err := f.deps.DB.Workspace(ctx, parent)
	if err != nil {
		log.Error(opBringUp, "the fork's parent workspace could not be read", dlog.Context{"cause": err.Error()})
		return forkSource{}, fmt.Errorf("%w: read the parent %q: %w", ErrForkRefused, parent, err)
	}
	conv, err := readRecordedSession(ctx, f.deps.DB, parent)
	if err != nil {
		log.Error(opBringUp, "the fork's parent session could not be read", dlog.Context{"cause": err.Error()})
		return forkSource{}, fmt.Errorf("%w: read the parent's session: %w", ErrForkRefused, err)
	}
	if !conv.hasConversation() {
		log.Error(opBringUp, "the fork's parent has no conversation to fork", dlog.Context{"parent_session_recorded": conv.recorded})
		return forkSource{}, fmt.Errorf("%w: workspace %q has no conversation to fork", ErrForkRefused, parent)
	}
	// THE PARENT'S TRANSCRIPT IS WHERE ITS SESSION WAS SPAWNED: the recorded
	// ConfigDir, never the routing or the reader's selection, which can name a
	// root the parent has not been restarted into. The child's shim imports
	// the transcript from it when the child spends from another account.
	if conv.session.ConfigDir == "" {
		log.Error(opBringUp, "the fork's parent conversation records no account root", dlog.Context{
			"parent_vendor_session_id": conv.session.VendorSessionID,
		})
		return forkSource{}, fmt.Errorf("%w: workspace %q records no account root for its conversation", ErrForkRefused, parent)
	}
	rolledBack, err := f.forkRolledBack(ctx, log, parent)
	if err != nil {
		return forkSource{}, err
	}
	return forkSource{vendorSessionID: conv.session.VendorSessionID, dir: record.Dir, root: conv.session.ConfigDir, rolledBack: rolledBack}, nil
}

// forkRolledBack answers every turn rolled back in WS, whose conversation is
// being forked: the vendor never rewrites its transcript, so without them a fork
// would carry the turns a rollback dropped, and its feed would show them.
func (f *Fleet) forkRolledBack(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID) ([]ids.TurnID, error) {
	rolledBack, err := f.deps.DB.RolledBackTurns(ctx, ws)
	if err != nil {
		log.Error(opBringUp, "the rolled-back turns of the conversation being forked could not be read", dlog.Context{"cause": err.Error()})
		return nil, fmt.Errorf("%w: read the rolled-back turns of %q: %w", ErrForkRefused, ws, err)
	}
	return rolledBack, nil
}

// makeOwnFork makes WS's fork of one of its own conversations, the one
// PENDING names, through CLIENT (WS's held shim), and records it.
//
// THE WHOLE CONVERSATION IS FORKED, UNDER NO HOLD. The conversation copied is
// the one the bind just stepped the workspace out of: its session was stopped
// before the bind, and the shim being brought up is the only one the
// workspace has, so nothing drives the copied conversation and no turn of it
// can be in flight. Its transcript sits under the account root the
// workspace's session records, which the bind kept.
//
// A TRANSCRIPT FILE IS FORKED THE SAME WAY (pending.Transcript): no workspace
// drives the conversation it holds, so it too is forked whole, under no hold,
// and only where it is filed differs: the directory it ran in and the root it
// is filed under, which the create read from the file. What was rolled back in
// it no record here says, so a file whose end a rollback dropped, with nothing
// sent since, is forked with that end.
func (f *Fleet) makeOwnFork(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, client shimclient.Client, pending sessionstate.PendingFork) (string, error) {
	log = log.With(dlog.Context{"parent_vendor_session_id": pending.ParentVendorSessionID})
	settled := context.WithoutCancel(ctx) // see start
	dir, root, err := f.ownForkLocation(settled, log, ws, pending)
	if err != nil {
		return "", err
	}
	rolledBack, err := f.forkRolledBack(settled, log, ws)
	if err != nil {
		return "", err
	}
	source := forkSource{vendorSessionID: pending.ParentVendorSessionID, dir: dir, root: root, rolledBack: rolledBack}
	made, err := forkThrough(ctx, log, client, ws, ws, source, wholeForkPoint(f.now().UnixMilli()))
	if err != nil {
		return "", err
	}
	if err := f.deps.DB.ResolveFork(settled, made.vendorSessionID, made.lineage); err != nil {
		log.Error(opBringUp, "the own fork was made but could not be recorded; the next bring-up forks again", dlog.Context{
			"vendor_session_id": made.vendorSessionID, "cause": err.Error(),
		})
		return "", fmt.Errorf("record the own fork of %q: %w", pending.ParentVendorSessionID, err)
	}
	log.Info(opBringUp, "the workspace's own conversation was forked and recorded; the session resumes the fork", dlog.Context{
		"vendor_session_id": made.vendorSessionID, "parent_book": made.lineage.ParentBook, "through_ms": made.lineage.ThroughMs,
	})
	return made.vendorSessionID, nil
}

// ownForkLocation answers where the conversation an own fork copies is
// filed: the transcript's directory and root for a fork of a transcript file,
// else WS's own directory and the account root its session records.
func (f *Fleet) ownForkLocation(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, pending sessionstate.PendingFork) (string, string, error) {
	if !pending.Transcript.IsZero() {
		log.Info(opBringUp, "the own fork copies a transcript file's conversation", dlog.Context{
			"parent_dir": pending.Transcript.Dir, "parent_account_root": pending.Transcript.AccountRoot,
		})
		return pending.Transcript.Dir, pending.Transcript.AccountRoot, nil
	}
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		log.Error(opBringUp, "the workspace whose own conversation is forked could not be read", dlog.Context{"cause": err.Error()})
		return "", "", fmt.Errorf("%w: read the workspace %q: %w", ErrForkRefused, ws, err)
	}
	conv, err := readRecordedSession(ctx, f.deps.DB, ws)
	if err != nil {
		log.Error(opBringUp, "the session of the workspace whose own conversation is forked could not be read", dlog.Context{"cause": err.Error()})
		return "", "", fmt.Errorf("%w: read the workspace's session: %w", ErrForkRefused, err)
	}
	if conv.session.ConfigDir == "" {
		log.Error(opBringUp, "the workspace whose own conversation is forked records no account root", nil)
		return "", "", fmt.Errorf("%w: workspace %q records no account root for its conversation", ErrForkRefused, ws)
	}
	return record.Dir, conv.session.ConfigDir, nil
}

// wholeForkPoint is the point of a fork that carries a whole conversation
// nothing drives, bounded at AT.
func wholeForkPoint(at int64) *conversationv1.ForkCut {
	return &conversationv1.ForkCut{
		Point:   &conversationv1.ForkPoint{Extent: &conversationv1.ForkPoint_Whole{Whole: &conversationv1.ForkPointWhole{}}},
		Through: &conversationv1.ConversationThrough{AtMs: at},
	}
}

// withParentHeld runs USE with the point a fork of PARENT ends at, while the
// daemon serving PARENT holds its turn sequence.
func (f *Fleet) withParentHeld(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, use ForkUse) error {
	return f.askForkParent(ctx, log, parent,
		func() error { return f.HoldForkPoint(ctx, log, parent, f.whileStanding(log, parent, use)) },
		func(address string) error {
			log.Info(opBringUp, "another daemon serves the fork's parent; it holds the parent and names the fork point", dlog.Context{"address": address})
			return f.deps.ForkPeers.Hold(ctx, address, parent, use)
		})
}

// whileStanding is USE, refusing what it made when the point did not stand until
// USE returned.
func (f *Fleet) whileStanding(log dlog.Logger, parent ids.WorkspaceID, use ForkUse) ForkUse {
	return func(ctx context.Context, cut *conversationv1.ForkCut) error {
		if err := use(ctx, cut); err != nil {
			return err
		}
		err := f.ForkPointStands(ctx, log, parent, cut)
		if errors.Is(err, ErrForkPointPassed) {
			log.Error(opBringUp, "the fork's point stopped standing while the fork was made; the fork is not used", dlog.Context{"cause": err.Error()})
			return fmt.Errorf("%w: %w", ErrForkRefused, err)
		}
		return err
	}
}

// ForkPointStands tells, while PARENT is still held, whether CUT, the point named
// when the hold began, still ends on a finished turn: ErrForkPointPassed when it
// does not. The hold keeps every prompt out but not two other things, so both are
// looked at again:
//   - A handover that gave up on offering the workspace whole hands it over
//     without waiting for the hold, and the daemon that has it then delivers its
//     prompts.
//   - A `whole` cut names no record to end at, so a turn that began since would be
//     copied with the rest. No shim ran the conversation, or it held no
//     record when its shim took it up.
func (f *Fleet) ForkPointStands(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, cut *conversationv1.ForkCut) error {
	err := f.servesForkParent(ctx, log, parent)
	if errors.Is(err, ErrForkParentMoved) {
		// NOT ErrForkParentMoved, which says nothing was made.
		return fmt.Errorf("%w: the parent %q was handed to another daemon while it was held: %s", ErrForkPointPassed, parent, err)
	}
	if err != nil || cut.GetPoint().GetWhole() == nil {
		return err
	}
	now, err := f.forkPointHere(ctx, log, parent)
	switch {
	case errors.Is(err, errForkParentUnconnected), errors.Is(err, ErrForkNothingFinished):
		return fmt.Errorf("%w: the whole conversation of %q was being copied when a session of it started: %s", ErrForkPointPassed, parent, err)
	case err != nil:
		return err
	case now.GetPoint().GetWhole() == nil:
		return fmt.Errorf("%w: the whole conversation of %q was being copied when a session of it started, or a turn of it began", ErrForkPointPassed, parent)
	}
	return nil
}

// askForkParent asks the daemon serving PARENT: HERE when this one does, and
// THERE, with its address, when another does.
//
// A PARENT MAY MOVE WHILE IT IS BEING ASKED FOR. A daemon that answers it does
// not serve the parent, or that is gone, held nothing and ran nothing, so where
// the parent went is read again; each daemon is asked at most once.
func (f *Fleet) askForkParent(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, here func() error, there func(address string) error) error {
	var trail followserving.Trail
	for {
		address, err := f.forkParentDaemon(ctx, log, parent)
		if err != nil {
			return err
		}
		if first, moved := trail.Ask(address); !first {
			log.Error(opBringUp, "no daemon asked serves the fork's parent", dlog.Context{"address": address, "cause": moved.Error()})
			return fmt.Errorf("%w: no daemon asked serves the parent %q: %w", ErrForkRefused, parent, moved)
		}
		if address == "" {
			err = here()
		} else {
			err = there(address)
		}
		if !errors.Is(err, ErrForkParentMoved) && !errors.Is(err, bounce.ErrMovedAway) {
			return err
		}
		log.Info(opBringUp, "the daemon asked no longer serves the fork's parent; where it went is read again", dlog.Context{"address": address, "cause": err.Error()})
		trail.Moved(err)
	}
}

// forkParentDaemon answers the address of the other daemon that serves PARENT,
// empty for this one. A fleet that cannot tell makes no fork.
func (f *Fleet) forkParentDaemon(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) (string, error) {
	if f.deps.ForkPeers == nil {
		err := errors.New("workspace: the fleet cannot tell which daemon serves a fork's parent")
		log.Error(opBringUp, "the fleet was built without fork peers; no fork can be made", dlog.Context{"cause": err.Error()})
		return "", err
	}
	address, err := f.deps.ForkPeers.ServedBy(ctx, parent)
	if err != nil {
		if cut := startCut(ctx, log, "the read of which daemon serves the fork's parent", err); cut != nil {
			return "", fmt.Errorf("%w: %w", ErrForkRefused, cut)
		}
		log.Error(opBringUp, "could not tell which daemon serves the fork's parent", dlog.Context{"parent": string(parent), "cause": err.Error()})
		return "", fmt.Errorf("%w: tell which daemon serves the parent %q: %w", ErrForkRefused, parent, err)
	}
	return address, nil
}

// servesForkParent refuses, with ErrForkParentMoved, a parent another daemon
// serves.
func (f *Fleet) servesForkParent(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) error {
	address, err := f.forkParentDaemon(ctx, log, parent)
	if err != nil {
		return err
	}
	if address != "" {
		return fmt.Errorf("%w: %q is served at %s", ErrForkParentMoved, parent, address)
	}
	return nil
}

// HoldForkPoint runs USE with the point a fork of PARENT ends at, while this
// daemon, which serves PARENT, holds its turn sequence. It answers
// ErrForkParentMoved, with nothing run, when this daemon does not serve it.
func (f *Fleet) HoldForkPoint(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, use ForkUse) error {
	if f.deps.Deliveries == nil {
		// Every production fleet is wired with the queue; a fleet without it
		// could fork a parent mid-turn, so it fails rather than forking.
		err := errors.New("workspace: the fleet holds no delivery exclusion to fork under")
		log.Error(opBringUp, "the fleet was built without a delivery exclusion; no fork can be made", dlog.Context{"cause": err.Error()})
		return err
	}
	// ASKED BEFORE THE HOLD TOO: an adoption under way is waited out while the
	// parent's deliveries, which that adoption may bring, are free to run.
	if err := f.servesForkParent(ctx, log, parent); err != nil {
		return err
	}
	return f.onceConnected(ctx, log, parent, func() error {
		return f.deps.Deliveries.Exclusively(ctx, parent, forkCall, func(ctx context.Context) error {
			// ASKED UNDER THE HOLD: a move waits until no call stands on the
			// workspace, so none is under way from here on.
			if err := f.servesForkParent(ctx, log, parent); err != nil {
				return err
			}
			cut, err := f.forkPointHere(ctx, log, parent)
			if err != nil {
				return err
			}
			return use(ctx, cut)
		})
	})
}

// onceConnected runs ASK, and runs it again at each session change while it
// answers that PARENT's shim runs unconnected. PARENT is held by nothing in
// between, so its bring-up or adoption can finish. A shim still unconnected at
// the bound refuses the fork.
func (f *Fleet) onceConnected(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, ask func() error) error {
	bound := clock.System{}.NewTimer(f.forkConnectBound)
	defer bound.Stop()
	for waited, expired := false, false; ; {
		// TAKEN BEFORE THE LOOK, so a connection made after it is not missed.
		moved := f.sessionsMoved.Changed()
		err := ask()
		if !errors.Is(err, errForkParentUnconnected) {
			return err
		}
		if expired {
			log.Error(opBringUp, "this daemon did not connect to the shim running the fork's parent within the bound; no fork is made", dlog.Context{
				"parent": string(parent), "bound": f.forkConnectBound.String(), "cause": err.Error(),
			})
			return fmt.Errorf("%w: waited %s for the parent %q: %w", ErrForkRefused, f.forkConnectBound, parent, err)
		}
		if !waited {
			waited = true
			log.Info(opBringUp, "a shim runs the fork's parent and this daemon is not connected to it yet; the fork waits for the connection", dlog.Context{
				"parent": string(parent), "bound": f.forkConnectBound.String(),
			})
		}
		select {
		case <-moved:
		case <-bound.C:
			expired = true
		case <-ctx.Done():
			err := context.Cause(ctx)
			if cut := startCut(ctx, log, "the connection to the shim running the fork's parent", err); cut != nil {
				return fmt.Errorf("%w: %w", ErrForkRefused, cut)
			}
			log.Error(opBringUp, "the fork's caller ran out of time while the parent's shim was not connected", dlog.Context{"parent": string(parent), "cause": err.Error()})
			return fmt.Errorf("%w: wait for the parent %q: %w", ErrForkRefused, parent, err)
		}
	}
}

// forkPointHere answers where a fork of PARENT, served by this daemon, ends:
// its running shim's answer, or the whole transcript bounded at now when no
// shim runs it — a conversation nothing drives has no turn in flight.
//
// NO CLIENT IS NOT NO SHIM. A shim this daemon has not connected to (one coming
// up, or a survivor not yet adopted) may be mid-turn, so the whole transcript is
// forked only when the kernel lock a shim holds for its session's life is free,
// and one that is held answers errForkParentUnconnected.
func (f *Fleet) forkPointHere(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) (*conversationv1.ForkCut, error) {
	if client, live := f.Client(parent); live {
		return shimForkPoint(ctx, log, client)
	}
	return f.unconnectedForkPoint(ctx, log, parent)
}

// shimForkPoint answers where the shim behind CLIENT says a fork of its
// conversation ends.
func shimForkPoint(ctx context.Context, log dlog.Logger, client shimclient.Client) (*conversationv1.ForkCut, error) {
	resp, err := client.GetForkPoint(ctx, &shimv1.GetForkPointRequest{})
	if err != nil {
		if cut := startCut(ctx, log, "the parent shim's fork point", err); cut != nil {
			return nil, fmt.Errorf("%w: ask the parent's shim for the fork point: %w", ErrForkRefused, cut)
		}
		if errors.Is(err, shimclient.ErrDetached) || errors.Is(err, shimclient.ErrStandDownOrdered) {
			// THIS DAEMON LET THE SHIM GO WHILE IT WAS ASKED, to hand the parent on
			// or to stop it: neither says anything of the conversation.
			log.Info(opBringUp, "this daemon let the fork's parent's shim go while it was asked for the fork point", dlog.Context{"cause": err.Error()})
			return nil, fmt.Errorf("%w: %w", errForkParentUnconnected, err)
		}
		log.Error(opBringUp, "the fork's parent shim could not be asked for the fork point", dlog.Context{"cause": err.Error()})
		return nil, fmt.Errorf("%w: ask the parent's shim for the fork point: %w", ErrForkRefused, err)
	}
	switch result := resp.GetResult().(type) {
	case *shimv1.GetForkPointResponse_Success:
		return result.Success, nil
	case *shimv1.GetForkPointResponse_Failure:
		if result.Failure.GetNothingFinished() != nil {
			log.Info(opBringUp, "the fork's parent's conversation holds no finished turn to fork", dlog.Context{
				"cause": result.Failure.GetDetail(),
			})
			return nil, fmt.Errorf("%w: %w: %s", ErrForkRefused, ErrForkNothingFinished, result.Failure.GetDetail())
		}
		log.Error(opBringUp, "the fork's parent shim could name no fork point", dlog.Context{
			"cause": result.Failure.GetDetail(), "arm": fmt.Sprintf("%T", result.Failure.GetCause()),
		})
		return nil, fmt.Errorf("%w: the parent's shim named no fork point: %s", ErrForkRefused, result.Failure.GetDetail())
	default:
		log.Error(opBringUp, "the fork's parent shim answered no outcome", nil)
		return nil, fmt.Errorf("%w: the parent's shim answered GetForkPoint with no outcome", ErrForkRefused)
	}
}

// unconnectedForkPoint answers the fork point of a parent this daemon serves
// and holds no client for: the whole transcript when its lock is free, and
// errForkParentUnconnected, which its callers wait out, when it is held.
func (f *Fleet) unconnectedForkPoint(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) (*conversationv1.ForkCut, error) {
	record, err := f.deps.DB.Workspace(context.WithoutCancel(ctx), parent)
	if err != nil {
		log.Error(opBringUp, "the fork's parent workspace could not be read", dlog.Context{"parent": string(parent), "cause": err.Error()})
		return nil, fmt.Errorf("%w: read the parent %q: %w", ErrForkRefused, parent, err)
	}
	state, err := f.probe(f.deps.LockDir, record.Dir)
	if err == nil && state == sessionlock.StateUnknown {
		err = errors.New("the probe could not tell whether the lock is held")
	}
	if err != nil {
		log.Error(opBringUp, "could not tell whether a shim runs the fork's parent; no fork is made", dlog.Context{"parent_dir": record.Dir, "cause": err.Error()})
		return nil, fmt.Errorf("%w: tell whether a shim runs the parent %q: %w", ErrForkRefused, parent, err)
	}
	if state == sessionlock.StateHeld {
		return nil, errForkParentUnconnected
	}
	log.Info(opBringUp, "no shim holds the fork's parent's lock; the whole transcript is forked", dlog.Context{"parent_dir": record.Dir})
	return wholeForkPoint(f.now().UnixMilli()), nil
}

// ProbeForkPoint asks whether a fork of PARENT taken now could be made,
// answering the error the fork's own point would: ErrForkNothingFinished for a
// parent whose conversation holds no finished turn. The create asks it before anything is
// named, recorded or materialized, and the bring-up still names the point it
// forks at under the parent's hold.
func (f *Fleet) ProbeForkPoint(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) error {
	return f.askForkParent(ctx, log, parent,
		func() error { return f.LocalProbeForkPoint(ctx, log, parent) },
		func(address string) error { return f.deps.ForkPeers.Probe(ctx, address, parent) })
}

// LocalProbeForkPoint is ProbeForkPoint for a parent this daemon serves:
// ErrForkParentMoved when it does not.
//
// IT HOLDS NOTHING WHEN THE PARENT'S SHIM IS CONNECTED and answers. A move detaches the shim
// before this daemon's standing changes, and only the hold, which waits a move
// out, tells that from a parent no shim runs.
func (f *Fleet) LocalProbeForkPoint(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) error {
	if err := f.servesForkParent(ctx, log, parent); err != nil {
		return err
	}
	if client, live := f.Client(parent); live {
		_, err := shimForkPoint(ctx, log, client)
		if !errors.Is(err, errForkParentUnconnected) {
			return err
		}
	}
	return f.HoldForkPoint(ctx, log, parent, func(context.Context, *conversationv1.ForkCut) error { return nil })
}

// ForkableLatch answers a channel closed once a fork of PARENT, met in its
// first turn, is worth asking for again: that turn ended, or whether it did can
// no longer be told and the next attempt says why. LIFETIME bounds the wait, and
// its end closes nothing: the held create is the next daemon's then.
func (f *Fleet) ForkableLatch(lifetime context.Context, log dlog.Logger, parent ids.WorkspaceID, ends TurnEnds) <-chan struct{} {
	done := make(chan struct{})
	// A wait, not work: it stands for as long as the parent's turn runs.
	inflight.Standing(func() { f.awaitForkable(lifetime, log, parent, ends, done) })
	return done
}

// awaitForkable closes DONE once PARENT has finished a turn, or can no longer be
// waited on, and never when LIFETIME ended the wait. A parent that moves is
// waited on where it went.
func (f *Fleet) awaitForkable(lifetime context.Context, log dlog.Logger, parent ids.WorkspaceID, ends TurnEnds, done chan<- struct{}) {
	err := f.askForkParent(lifetime, log, parent,
		func() error { return f.LocalAwaitForkable(lifetime, log, parent, ends) },
		func(address string) error { return f.deps.ForkPeers.Await(lifetime, address, parent) })
	if lifetime.Err() != nil {
		return
	}
	if err != nil {
		log.Info(opBringUp, "the wait for the fork's parent to finish a turn ended without one; the create is tried again at once", dlog.Context{
			"parent": string(parent), "cause": err.Error(),
		})
	}
	close(done)
}

// LocalAwaitForkable returns once a fork of PARENT, which this daemon serves,
// could be made, or with why it could not be: ErrForkParentMoved, or the bounce
// registry's own, once the parent is another daemon's.
//
// THE LATCH IS TAKEN, THEN THE TURN IS LOOKED AT, so a turn that ends between the
// two is not missed. A PARENT THAT MOVES MID-TURN ENDS NO TURN HERE, so every
// session change looks again.
func (f *Fleet) LocalAwaitForkable(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, ends TurnEnds) error {
	ended := ends.Next(parent)
	for waited := false; ; waited = true {
		moved := f.sessionsMoved.Changed()
		if err := f.LocalProbeForkPoint(ctx, log, parent); !errors.Is(err, ErrForkNothingFinished) {
			if err == nil && !waited {
				// What held the create was over before anything waited on it.
				log.Info(opBringUp, "the fork's parent had already finished a turn when the wait for it began", dlog.Context{"parent": string(parent)})
			}
			return err
		}
		select {
		case <-ended:
			return nil
		case <-moved:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// forkThrough asks the child's shim for the vendor's fork at POINT of SOURCE,
// PARENT's conversation, and answers what it made.
//
// A ROLLED-BACK TURN IS UNINHERITED: the fork's conversation does not hold it,
// and the parent's book, which the fork's past is read from, still does. The
// point's own account of the turns rolled back is what the conversation is cut
// by, because the record trails it; the record stands in where the point has
// none (conversation.v1.ForkCut.rolled_back). The rows left out are those either
// names: the parent's feed draws neither.
func forkThrough(ctx context.Context, log dlog.Logger, client shimclient.Client, ws, parent ids.WorkspaceID, source forkSource, point *conversationv1.ForkCut) (madeFork, error) {
	rolledBack := turnIDs(source.rolledBack)
	if stated := point.GetRolledBack(); stated != nil {
		rolledBack = stated.GetTurns()
	}
	resp, err := client.ForkSession(ctx, &shimv1.ForkSessionRequest{
		ParentVendorSessionId: source.vendorSessionID,
		ParentWorkspaceDir:    source.dir,
		ParentAccountRoot:     source.root,
		Point:                 point.GetPoint(),
		RolledBackTurns:       rolledBack,
	})
	if err != nil {
		if cut := startCut(ctx, log, "the child shim's fork", err); cut != nil {
			return madeFork{}, fmt.Errorf("%w: ask the child's shim for the fork: %w", ErrForkRefused, cut)
		}
		log.Error(opBringUp, "the child's shim could not be asked for the fork", dlog.Context{"cause": err.Error()})
		return madeFork{}, fmt.Errorf("%w: ask the child's shim for the fork: %w", ErrForkRefused, err)
	}
	switch result := resp.GetResult().(type) {
	case *shimv1.ForkSessionResponse_Success:
		uninherited := make([]ids.TurnID, 0, len(point.GetUninheritedTurns())+len(rolledBack)+len(source.rolledBack))
		for _, turn := range slices.Concat(point.GetUninheritedTurns(), rolledBack, turnIDs(source.rolledBack)) {
			if id := ids.TurnID(turn.GetValue()); !slices.Contains(uninherited, id) {
				uninherited = append(uninherited, id)
			}
		}
		return madeFork{
			vendorSessionID: result.Success.GetVendorSessionId(),
			lineage: sessionstate.ForkLineage{
				Workspace:   ws,
				Parent:      parent,
				ParentBook:  result.Success.GetParentBook().GetValue(),
				ThroughMs:   point.GetThrough().GetAtMs(),
				Uninherited: uninherited,
			},
		}, nil
	case *shimv1.ForkSessionResponse_Failure:
		log.Error(opBringUp, "the child's shim refused the fork", dlog.Context{
			"cause": result.Failure.GetDetail(), "arm": fmt.Sprintf("%T", result.Failure.GetCause()),
			"parent_vendor_session_id": source.vendorSessionID, "parent_dir": source.dir, "parent_account_root": source.root,
		})
		return madeFork{}, fmt.Errorf("%w: the child's shim refused it: %s", ErrForkRefused, result.Failure.GetDetail())
	default:
		log.Error(opBringUp, "the child's shim answered the fork with no outcome", nil)
		return madeFork{}, fmt.Errorf("%w: the child's shim answered ForkSession with no outcome", ErrForkRefused)
	}
}

// turnIDs is TURNS as a shim request names them.
func turnIDs(turns []ids.TurnID) []*conversationv1.TurnId {
	named := make([]*conversationv1.TurnId, 0, len(turns))
	for _, turn := range turns {
		named = append(named, &conversationv1.TurnId{Value: string(turn)})
	}
	return named
}

// noteLineage tells the feed where WS's inherited past is read from, from the
// recorded lineage: nothing for a workspace that is no fork.
func (f *Fleet) noteLineage(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID) error {
	lineage, err := f.deps.DB.Lineage(ctx, ws)
	if err != nil {
		log.Error(opBringUp, "the workspace's fork lineage could not be read", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("read the fork lineage of %q: %w", ws, err)
	}
	f.deps.Feed.NoteLineage(ws, lineageSegments(lineage))
	return nil
}

// inheritedBooks is the recorded lineage as a resume names it: each link's
// parent book, nearest parent first, and nothing for a workspace that is no
// fork.
func inheritedBooks(lineage []sessionstate.ForkLineage) []*conversationv1.AgentId {
	if len(lineage) == 0 {
		return nil
	}
	out := make([]*conversationv1.AgentId, 0, len(lineage))
	for _, link := range lineage {
		out = append(out, &conversationv1.AgentId{Value: link.ParentBook})
	}
	return out
}

// lineageSegments is the recorded lineage as the feed pages it.
func lineageSegments(lineage []sessionstate.ForkLineage) []feed.LineageSegment {
	if len(lineage) == 0 {
		return nil
	}
	out := make([]feed.LineageSegment, 0, len(lineage))
	for _, link := range lineage {
		uninherited := make(map[ids.TurnID]bool, len(link.Uninherited))
		for _, turn := range link.Uninherited {
			uninherited[turn] = true
		}
		out = append(out, feed.LineageSegment{
			Workspace:   link.Parent,
			Book:        &conversationv1.AgentId{Value: link.ParentBook},
			ThroughMs:   link.ThroughMs,
			Uninherited: uninherited,
		})
	}
	return out
}
