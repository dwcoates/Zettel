package wsm

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// queueLabelDDL is the layout-269 addition: the word the sidebar draws a
// workspace's merge at work with ("testing", "fixing tests") and when it was
// last given that word, both NULL while its merge is at no work. IT IS
// ADDITIVE: the previous build neither reads nor writes the columns.
const queueLabelDDL = `
ALTER TABLE workspaces ADD COLUMN queue_label TEXT;
ALTER TABLE workspaces ADD COLUMN queue_label_since INTEGER;
`

// QueueLabel is the word the sidebar draws a workspace's merge at work with.
type QueueLabel struct {
	Word string
	// Since is when the workspace was last given the word: what its row's
	// timer counts from.
	Since time.Time
}

// ErrIncompleteQueueLabel refuses a label missing its word or its instant.
var ErrIncompleteQueueLabel = errors.New("wsm: a merge queue label names its word and when it was given")

// SetQueueLabel records the workspace's merge queue label, or clears it with
// nil, so a daemon that did not see the workspace take the label counts from
// the same instant. The roster is its one writer. An unknown workspace is
// refused (ErrNotFound).
//
// A READ-ONLY HANDLE HOLDS IT, as SetStatusChangedAt does: a joining
// successor's roster labels rows while the incumbent is still the writer, and
// the latest label per workspace is written at the promotion.
func (s *store) SetQueueLabel(ctx context.Context, id WorkspaceID, label *QueueLabel) error {
	const op = "daemon.wsm.set_queue_label"
	fields := queueLabelFields(id, label)
	if label != nil && (label.Word == "" || label.Since.IsZero()) {
		s.log.Error(op, "refused an incomplete merge queue label", withError(fields, ErrIncompleteQueueLabel))
		return ErrIncompleteQueueLabel
	}
	s.mu.RLock()
	if s.ReadOnly() {
		s.holdQueueLabelLocked(id, label)
		s.mu.RUnlock()
		s.log.Debug(op, "held the workspace's merge queue label until this handle writes; the incumbent is still the writer", fields)
		return nil
	}
	s.mu.RUnlock()
	return s.writeQueueLabel(ctx, op, fields, id, label)
}

// queueLabelFields names a label's write in its records.
func queueLabelFields(id WorkspaceID, label *QueueLabel) dlog.Context {
	if label == nil {
		return dlog.Context{dlog.KeyWorkspaceID: string(id), "queue_label": ""}
	}
	return dlog.Context{dlog.KeyWorkspaceID: string(id), "queue_label": label.Word, "queue_label_since": label.Since}
}

// writeQueueLabel is the label's one write.
func (s *store) writeQueueLabel(ctx context.Context, op string, fields dlog.Context, id WorkspaceID, label *QueueLabel) error {
	var word, since any
	if label != nil {
		word, since = label.Word, sqlrows.Nanos(label.Since)
	}
	return s.setWorkspaceColumns(ctx, op, id, fields, workspaceColumn{name: "queue_label", value: word}, workspaceColumn{name: "queue_label_since", value: since})
}

// holdQueueLabelLocked keeps LABEL as ID's latest held label. The caller holds
// mu's read side.
func (s *store) holdQueueLabelLocked(id WorkspaceID, label *QueueLabel) {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if s.heldQueueLabels == nil {
		s.heldQueueLabels = make(map[WorkspaceID]*QueueLabel)
	}
	s.heldQueueLabels[id] = label
}

// writeHeldQueueLabelsLocked writes every held label and forgets it. The
// caller holds mu EXCLUSIVELY and the handle already writes. A failed write is
// recorded at ERROR by the write itself and is not held again: the workspace's
// next label writes afresh.
func (s *store) writeHeldQueueLabelsLocked(ctx context.Context) {
	const op = "daemon.wsm.set_queue_label"
	s.heldMu.Lock()
	held := s.heldQueueLabels
	s.heldQueueLabels = nil
	s.heldMu.Unlock()
	for id, label := range held {
		fields := queueLabelFields(id, label)
		fields["held"] = true
		if err := s.writeQueueLabel(ctx, op, fields, id, label); err == nil {
			s.log.Debug(op, "wrote the merge queue label held while this handle was read-only", fields)
		}
	}
}

// decodeQueueLabel reads workspace ID's label from its two columns, nil when
// it holds none. One column without the other is a corrupt row.
func decodeQueueLabel(id WorkspaceID, word sql.NullString, since sql.NullInt64) (*QueueLabel, error) {
	if !word.Valid && !since.Valid {
		return nil, nil
	}
	if word.String == "" || !since.Valid {
		return nil, &DecodeError{Table: "workspaces", Row: string(id), Field: "queue_label", Err: ErrIncompleteQueueLabel}
	}
	return &QueueLabel{Word: word.String, Since: sqlrows.FromNanos(since.Int64)}, nil
}
