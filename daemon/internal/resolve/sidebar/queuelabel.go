package sidebar

import (
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// A MERGE QUEUE MEMBER'S TIMER COUNTS ITS LABEL (owner ruling, 2026-12-25):
// while the row draws a word of active work ("testing", "fixing tests"), its
// when-column counts from when the workspace was last given that word; with no
// such word it counts the merge's whole time in the queue. When a workspace was
// given its word is kept here and made durable (QueueLabelSink), so a restart
// does not reset it.

// QueueLabelSink is told every change of a workspace's merge queue label, nil
// when it holds none. The daemon keeps it durable (wsm.SetQueueLabel). It is
// called off the resolver's lock, in the report every caller of a combined
// commit waits for, and returns at once just as the ResultSink does.
type QueueLabelSink func(ws ids.WorkspaceID, label *workspacestate.QueueLabel)

// WithQueueLabelSink installs the sink the resolver tells its label changes.
func WithQueueLabelSink(sink QueueLabelSink) Option {
	return func(r *resolver) { r.queueLabels = sink }
}

// queueLabelChange is one workspace's changed merge queue label.
type queueLabelChange struct {
	ws    ids.WorkspaceID
	label *workspacestate.QueueLabel
}

// label is the word of active work the standing draws, empty for any other
// standing: a place in line, "waiting" for a repair, "evicted".
func (s queueStanding) label() string {
	return s.row.GetActive().GetWord().GetText()
}

// noteQueueLabels keeps when each merge in QUEUE was given the label it draws,
// and queues each change for the queue label sink.
//
// A WORKSPACE IN NO QUEUE KEEPS ITS LABEL: a daemon renders before it is told
// any queue, so absence says nothing. The label goes when the workspace next
// stands in a queue without one, which every merge does before it is given
// another: it waits in line, or is evicted.
func (r *resolver) noteQueueLabels(queue queueSpace) {
	for ws, standing := range queue.standings {
		rec, ok := r.state.record(ws)
		if !ok || standing.tier == tierGithub {
			continue
		}
		s := r.state.workspace(ws)
		s.restoreQueueLabel(*rec)
		word := standing.label()
		// A STEP NOT TOLD YET IS DRAWN AS THE FIRST ONE, which is no news of a
		// merge whose label is known: a restarted daemon hears the queue before
		// its merges' steps.
		if standing.stepUntold && s.queueLabel != nil {
			continue
		}
		switch {
		case word == "" && s.queueLabel == nil:
			continue
		case word == "":
			s.queueLabel = nil
		case s.queueLabel != nil && s.queueLabel.Word == word:
			continue
		default:
			s.queueLabel = &workspacestate.QueueLabel{Word: word, Since: r.clock.Now()}
		}
		r.state.touch(ws)
		r.logFor(ws).Debug("daemon.sidebar.queue_label", "the merge's label in its queue changed; the row's timer counts from it", dlog.Context{"label": word})
		if r.queueLabels != nil {
			r.pendingQueueLabels = append(r.pendingQueueLabels, queueLabelChange{ws: ws, label: s.queueLabel})
		}
	}
}

// restoreQueueLabel seeds the label ONCE from the workspace's durable record.
func (s *wsState) restoreQueueLabel(rec workspacestate.Workspace) {
	if s.queueLabelSettled {
		return
	}
	s.queueLabelSettled = true
	s.queueLabel = rec.QueueLabel
}

// labelledSince is when WS was given the label its row draws in QUEUE, nil for
// a row drawing none.
func (q queueSpace) labelledSince(ws workspacestate.Workspace, s *wsState) *time.Time {
	if q.rowOf(ws).GetActive() == nil || s.queueLabel == nil {
		return nil
	}
	return &s.queueLabel.Since
}
