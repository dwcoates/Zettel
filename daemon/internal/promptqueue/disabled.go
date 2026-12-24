package promptqueue

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/logging/logsite"
)

// A DISABLED WORKSPACE TAKES NO PROMPT AND DELIVERS NONE
// (zettel.v1.SetWorkspaceDisabled): a submission is refused
// (ErrWorkspaceDisabled), and what was held before the disable stays held
// until the workspace is enabled (DriveWaiting).

// disabled reads whether WS is disabled. A record that cannot be read is
// answered as the error it is, never as enabled.
func (q *queue) disabled(ctx context.Context, ws ids.WorkspaceID, log dlog.Logger) (bool, error) {
	record, err := q.deps.DB.Workspace(ctx, ws)
	if err != nil {
		log.Error(opSubmit, "could not read whether the workspace is disabled", dlog.Context{"cause": err.Error()})
		return false, fmt.Errorf("read whether %q is disabled: %w", ws, err)
	}
	return record.Disabled(), nil
}

// refuseDisabled answers ErrWorkspaceDisabled when WS is disabled. The caller
// holds the delivery lock.
func (q *queue) refuseDisabled(ctx context.Context, ws ids.WorkspaceID, log dlog.Logger) error {
	disabled, err := q.disabled(ctx, ws, log)
	if err != nil {
		return err
	}
	if disabled {
		log.Log(refusalLevel(ctx, dlog.LevelInfo), opSubmit, logsite.Msg("the workspace is disabled; the submission is refused"), nil)
		return ErrWorkspaceDisabled
	}
	return nil
}

// DriveWaiting implements Queue.
func (q *queue) DriveWaiting(ctx context.Context, ws ids.WorkspaceID) error {
	log, err := q.logger(ctx, ws)
	if err != nil {
		return err
	}
	held, err := q.deps.DB.HeldPrompts(ctx, ws)
	if err != nil {
		return fmt.Errorf("read the prompts held for %q: %w", ws, err)
	}
	waits, err := q.deps.DB.ArrivalWaits(ctx, ws)
	if err != nil {
		return fmt.Errorf("read the arrival waits of %q: %w", ws, err)
	}
	waiting := len(waits)
	for _, h := range held {
		if h.Tombstone == nil {
			waiting++
		}
	}
	if _, shim := q.deps.Client(ws); shim || waiting == 0 {
		log.Debug(opSubmit, "no waiting prompt needs the workspace's session brought up", dlog.Context{"waiting": waiting, "shim": shim})
		return nil
	}
	log.Info(opSubmit, "bringing the workspace's session up for its waiting prompts", dlog.Context{"waiting": waiting})
	q.reviveInBackground(context.WithoutCancel(ctx), ws, revivalLoad, log)
	return nil
}
