package main

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/logsite"
)

// queueLabelWriter is the one write the roster's queue label sink makes.
type queueLabelWriter interface {
	SetQueueLabel(ctx context.Context, id ids.WorkspaceID, label *workspacestate.QueueLabel) error
}

// rosterQueueLabels is the roster's queue label sink: it keeps each
// workspace's merge queue label, and when it was given, durable, so a daemon
// that did not see it given -- a successor after a handover, a restart --
// counts the row's timer from the same instant. A write that fails is recorded
// at ERROR; the roster already counts from the instant it reported, and only
// the next daemon's restore misses it.
func rosterQueueLabels(db queueLabelWriter, log dlog.Logger) func(ws ids.WorkspaceID, label *workspacestate.QueueLabel) error {
	return rosterWrite(log, "daemon.cmd.roster_queue_labels", logsite.Msg("could not keep the workspace's merge queue label durable"),
		db.SetQueueLabel,
		func(label *workspacestate.QueueLabel) dlog.Context {
			if label == nil {
				return dlog.Context{"queue_label": ""}
			}
			return dlog.Context{"queue_label": label.Word, "queue_label_since": label.Since}
		})
}
