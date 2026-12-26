package workspace

import (
	"context"
	"fmt"

	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

// A DISABLED WORKSPACE SPENDS NO TOKENS (zettel.v1.SetWorkspaceDisabled). Its
// one durable fact is workspacestate.Workspace.DisabledAt, and two doors read it:
//
//   - every session start refuses (Fleet.start, heldForAnswer), so no shim
//     runs for it, and nothing of it can reach the vendor;
//   - every prompt's submission refuses (promptapi.ErrWorkspaceDisabled).
//
// Its root feed carries one row saying so, drawn from the record.

// opSetDisabled names a disable's and an enable's records.
const opSetDisabled = "daemon.workspace.set_disabled"

// DisabledNotice is the sentence a disabled workspace's feed row carries.
const DisabledNotice = "This workspace is disabled. It accepts no prompts and runs no session until it is enabled with the topbar's power button or `zettel workspace enable`."

// refuseDisabled is every start's refusal of disabled workspace WS at DIR.
func (f *Fleet) refuseDisabled(ws ids.WorkspaceID, dir string) error {
	err := fmt.Errorf("start session for %q: %w", ws, sessionapi.ErrWorkspaceDisabled)
	f.deps.Log.Global().Info(opBringUp, "refused to start a session in a disabled workspace", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "dir": dir, "cause": err.Error(),
	})
	return err
}

// SetDisabled implements Verbs.
//
// A DISABLE WRITES ITS MARK FIRST, then fences the workspace's starts and
// ends the session it holds, so no start can slip between the two: one under
// way is ended by the fence, and one asked after it reads the mark. It is run
// whole on a workspace already disabled, so a disable whose stop failed is
// finished by asking again.
//
// AN ENABLE STARTS NOTHING of its own: prompts still held are what brings the
// session back (promptqueue.Queue.DriveWaiting).
func (v *verbs) SetDisabled(ctx context.Context, ws ids.WorkspaceID, disabled bool) error {
	_, log, err := v.owned(ctx, "SetWorkspaceDisabled", ws)
	if err != nil {
		return err
	}
	// THE WHOLE CHANGE OUTLIVES ITS CALLER: the asker may be the very session
	// this ends, and a mark written without its stop would leave a turn
	// spending in a workspace that says it is disabled.
	ctx = context.WithoutCancel(ctx)
	if err := v.deps.DB.SetDisabled(ctx, ws, disabled, v.now()); err != nil {
		log.Error(opSetDisabled, "could not record whether the workspace is disabled", dlog.Context{"disabled": disabled, "cause": err.Error()})
		return fmt.Errorf("set %q disabled %v: %w", ws, disabled, err)
	}
	log.Info(opSetDisabled, "recorded whether the workspace is disabled", dlog.Context{"disabled": disabled})
	v.drawDisabled(ws, disabled)
	v.deps.Topbar.SetDisabled(ws, disabled)
	// The queue is told before the session ends, so the turn that ends with it
	// is never read as the merge's failure.
	v.deps.Merge.DisabledChanged(ws, disabled)
	if disabled {
		err = v.standDownDisabled(ctx, log, ws)
	} else if err = v.deps.Queue.DriveWaiting(ctx, ws); err != nil {
		log.Error(opSetDisabled, "could not drive the enabled workspace's waiting prompts", dlog.Context{"cause": err.Error()})
	}
	// Reconciled whatever became of the stop: the mark alone settles whether a
	// keep-alive is owed.
	v.deps.CacheLapses.DisabledChanged(ws)
	v.republishRegistry(ctx, log, opSetDisabled)
	if err != nil {
		return fmt.Errorf("set %q disabled %v: %w", ws, disabled, err)
	}
	return nil
}

// standDownDisabled ends the start under way in disabled workspace WS, and
// the session it holds. A workspace that holds none keeps the cold gate it
// stands at.
func (v *verbs) standDownDisabled(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID) error {
	release, err := v.deps.Sessions.FenceStarts(ctx, ws)
	if err != nil {
		if cutByExit(ctx, err) {
			log.Info(opSetDisabled, "the daemon's exit cut the wait for the disabled workspace's start under way short; the next boot's stand-down completes it", dlog.Context{"cause": err.Error()})
		} else {
			log.Error(opSetDisabled, "the disabled workspace's start under way did not end", dlog.Context{"cause": err.Error()})
		}
		return err
	}
	defer release()
	if !v.deps.Sessions.Held(ws) {
		return nil
	}
	report, err := v.endSession(ctx, log, ws, "SetWorkspaceDisabled")
	if err != nil {
		return err
	}
	log.Info(opSetDisabled, "ended the disabled workspace's session", dlog.Context{"orphans_closed": len(report.Turns)})
	return nil
}

// StandDownDisabled implements Verbs: the boot's pass over the sessions it
// adopted. A daemon that died between a disable's mark and its stop left the
// session running, and the daemon that adopts it ends it.
//
// IT RUNS UNDER THE SERVING LIFETIME, so the daemon's exit cuts it short. What
// that leaves running the next boot's own pass ends, so a cut is recorded at
// INFO, and no further workspace is begun after it.
func (v *verbs) StandDownDisabled(ctx context.Context) error {
	workspaces, err := v.deps.DB.ListWorkspaces(ctx)
	if err != nil {
		if cutByExit(ctx, err) {
			v.deps.Log.Global().Info(opSetDisabled, "the daemon's exit cut the list of workspaces to stand down short; the next boot's stand-down completes it", dlog.Context{"cause": err.Error()})
		} else {
			v.deps.Log.Global().Error(opSetDisabled, "could not list the workspaces to stand the disabled ones down", dlog.Context{"cause": err.Error()})
		}
		return fmt.Errorf("stand the disabled workspaces down: %w", err)
	}
	for _, record := range workspaces {
		if !record.Disabled() || !v.deps.Sessions.Held(record.ID) {
			continue
		}
		log := v.deps.Log.WorkspaceOrCentral(record.Dir).With(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)})
		if cut := ctx.Err(); cut != nil {
			log.Info(opSetDisabled, "the daemon's exit left the disabled workspace's session running; the next boot's stand-down ends it", dlog.Context{"cause": cut.Error()})
			if err == nil {
				err = fmt.Errorf("stand disabled %q down: %w", record.ID, cut)
			}
			continue
		}
		// Recorded at ERROR where it failed; the others are still stood down.
		if failed := v.standDownDisabled(ctx, log, record.ID); failed != nil && err == nil {
			err = fmt.Errorf("stand disabled %q down: %w", record.ID, failed)
		}
	}
	return err
}

// cutByExit reports that ERR is CTX's own end. A deadline of the failed call's
// own, under a CTX still live, is a failure.
func cutByExit(ctx context.Context, err error) bool {
	return ctxend.Is(err) && ctx.Err() != nil
}

// disabledRowID is the disabled row's identity, one per workspace.
func disabledRowID(ws ids.WorkspaceID) *frontendv1.FeedId {
	return feedid.Encode(feedid.Ref{WS: ws, Feed: rootFeed(), Row: feedid.RowKey{Kind: feedid.KindWorkspaceDisabled, ID: string(ws)}})
}

// drawDisabled draws WS's disabled row, or retires it.
func (v *verbs) drawDisabled(ws ids.WorkspaceID, disabled bool) {
	if !disabled {
		v.deps.Feed.RetireRow(ws, rootFeed(), disabledRowID(ws))
		return
	}
	v.deps.Feed.UpsertSynthesized(ws, rootFeed(), &frontendv1.FeedRow{
		Id: disabledRowID(ws),
		Row: &frontendv1.FeedRow_WorkspaceDisabled{WorkspaceDisabled: &frontendv1.FeedWorkspaceDisabled{
			Notice: &frontendv1.FeedWorkspaceDisabledNotice{Text: DisabledNotice},
		}},
	})
}

// restoreDisabled draws RECORD's disabled row on a daemon that has not drawn
// it: the row is resolver memory, and the record outlives the daemon.
func (v *verbs) restoreDisabled(record workspacestate.Workspace) {
	if record.Disabled() {
		v.drawDisabled(record.ID, true)
	}
}
