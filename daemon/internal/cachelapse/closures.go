package cachelapse

import (
	"context"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// ClosureSink is told of every close and reopen once it is recorded. The
// Keeper is the production one.
type ClosureSink interface {
	ClosureChanged(ws ids.WorkspaceID)
}

// ClosureStore is the state client's writes that close and reopen a workspace.
type ClosureStore interface {
	MarkFinished(ctx context.Context, id ids.WorkspaceID, closure workspacestate.Finish) error
	Reopen(ctx context.Context, id ids.WorkspaceID, serving ids.InstanceID) error
}

// ObserveClosures answers the writes that close and reopen a workspace, each
// made through DB and then told to SINK. The composition puts them in front of
// the whole state client's own (wsm.Beneath).
//
// EVERY CLOSE REACHES THE KEEPER, NOT ONLY THE ONES A CALLER REMEMBERS TO
// REPORT. A workspace closes from the user's close, an agent's command file, a
// landed merge, a kill and a boot, and each of them leaves the session as it
// finds it; wrapping the one state client they all write through makes a
// close that skips its last keep-alive round unrepresentable. A write that
// failed recorded nothing, so the sink is not told.
func ObserveClosures(db ClosureStore, sink ClosureSink) *ClosureObserver {
	return &ClosureObserver{db: db, sink: sink}
}

// ClosureObserver is a ClosureStore that tells its sink (ObserveClosures).
type ClosureObserver struct {
	db   ClosureStore
	sink ClosureSink
}

// MarkFinished records the close, then tells the sink.
func (o *ClosureObserver) MarkFinished(ctx context.Context, id ids.WorkspaceID, closure workspacestate.Finish) error {
	if err := o.db.MarkFinished(ctx, id, closure); err != nil {
		return err
	}
	o.sink.ClosureChanged(id)
	return nil
}

// Reopen records the reopen, then tells the sink.
func (o *ClosureObserver) Reopen(ctx context.Context, id ids.WorkspaceID, serving ids.InstanceID) error {
	if err := o.db.Reopen(ctx, id, serving); err != nil {
		return err
	}
	o.sink.ClosureChanged(id)
	return nil
}
