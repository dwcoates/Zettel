package wssummary

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// The operations a read over many workspaces and its draws are recorded under.
const (
	opStoredOf = "daemon.wssummary.stored_of"
	opDraw     = "daemon.wssummary.draw"
)

// Stored is everything the store holds of one workspace that the keeper draws:
// what Restore reads. The zero Stored is a workspace that has neither.
type Stored struct {
	Summary  workspacestate.WorkspaceSummary
	Activity string
}

// StoredOf reads what the store holds of several workspaces, in one read for
// each kind, by workspace; one that has neither is absent. It draws nothing:
// Draw does. A failed read is recorded and returned.
func (k *Keeper) StoredOf(ctx context.Context, workspaces []ids.WorkspaceID) (map[ids.WorkspaceID]Stored, error) {
	fields := dlog.Context{"workspaces": len(workspaces)}
	summaries, err := k.deps.Store.WorkspaceSummariesOf(ctx, workspaces)
	if err != nil {
		k.deps.Log.Error(opStoredOf, "the workspaces' stored summaries could not be read", dlog.WithCause(fields, err))
		return nil, fmt.Errorf("read the summaries of %d workspaces: %w", len(workspaces), err)
	}
	activities, err := k.deps.Store.WorkspaceActivitiesOf(ctx, workspaces)
	if err != nil {
		k.deps.Log.Error(opStoredOf, "the workspaces' stored activities could not be read", dlog.WithCause(fields, err))
		return nil, fmt.Errorf("read the activities of %d workspaces: %w", len(workspaces), err)
	}
	stored := make(map[ids.WorkspaceID]Stored, len(summaries))
	for ws, summary := range summaries {
		stored[ws] = Stored{Summary: summary}
	}
	for ws, activity := range activities {
		held := stored[ws]
		held.Activity = activity
		stored[ws] = held
	}
	return stored, nil
}

// Draw moves the workspace's views from DRAWN, what the caller last drew of it
// (the zero Stored when it drew nothing), to STORED: it installs each part that
// differs, and a part STORED no longer holds is retracted. Nothing that differs
// is nothing to draw, and nothing to record.
func (k *Keeper) Draw(ws ids.WorkspaceID, drawn, stored Stored) {
	if stored == drawn {
		return
	}
	if stored.Activity != drawn.Activity {
		k.deps.Footer.SetWorkspaceActivity(ws, stored.Activity)
	}
	if stored.Summary != drawn.Summary {
		k.deps.Topbar.SetSummary(ws, stored.Summary)
	}
	k.deps.Log.Debug(opDraw, "drew the workspace's stored summary and activity", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "summary": stored.Summary.Short != "", "complete": stored.Summary.Complete(), "activity": stored.Activity != "",
	})
}
