package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

// parseVisibility reads a stored visibility; any other text is a corrupt
// record.
func parseVisibility(text string) (Visibility, error) {
	switch text {
	case "not_visible":
		return NotVisible, nil
	case "unselected_visible":
		return UnselectedVisible, nil
	case "selected":
		return Selected, nil
	default:
		return NotVisible, fmt.Errorf("a stored visibility is one of not_visible, unselected_visible and selected, not %q", text)
	}
}

// visibilityDDL is the layout-192 addition: workspaces.visibility, the
// persisted visibility, as its String names it. A row the previous build
// writes keeps its column's value; a fresh row is not_visible until the
// roster derives it. The fresh-file schema appends this same text
// (schemareplay_test.go), and seedVisibility fills every existing row.
const visibilityDDL = `
ALTER TABLE workspaces ADD COLUMN visibility TEXT NOT NULL DEFAULT 'not_visible'
  CHECK (visibility IN ('not_visible', 'unselected_visible', 'selected'));
`

// seedVisibility fills the visibility of every workspace a file migrated to
// layout 192 already holds, by the one derivation (Visibilities) over what
// the file records: the open rows, their folds, their parents, their
// priorities and the selection. Whether a workspace works, starts, or its
// result is unread, is the roster's live fact and no part of the file, so
// the seed reads all three as false;
// the roster's first render after the boot writes them in. The boot that
// migrates therefore starts nothing for a workspace only those facts made
// visible, which the roster then opens.
func seedVisibility(ctx context.Context, tx *sql.Tx, log dlog.Logger) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, parent_id, closed, hidden, merge_of IS NOT NULL AND merge_revealed = 0 AND merged_at IS NULL, kind, is_current, priority FROM workspaces`)
	if err != nil {
		return fmt.Errorf("wsm: read the workspaces to seed their visibility: %w", err)
	}
	var inputs []VisibilityInput
	for rows.Next() {
		var (
			id                               WorkspaceID
			parent                           sql.NullString
			closed, hidden, mergeHidden, cur bool
			kind                             string
			priority                         sql.NullInt64
		)
		if err := rows.Scan(&id, &parent, &closed, &hidden, &mergeHidden, &kind, &cur, &priority); err != nil {
			rows.Close()
			return fmt.Errorf("wsm: scan a workspace to seed its visibility: %w", err)
		}
		in := VisibilityInput{
			ID: id, Open: !closed && !hidden && !mergeHidden && kind != string(WorkspaceKindThread), Selected: cur,
			TopPriority: priority.Valid && isTopPriority(Priority(priority.Int64)),
		}
		if parent.Valid {
			p := WorkspaceID(parent.String)
			in.Parent = &p
		}
		inputs = append(inputs, in)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("wsm: read the workspaces to seed their visibility: %w", err)
	}
	rows.Close()
	for i := range inputs {
		var covered bool
		if err := tx.QueryRowContext(ctx, hiddenByFoldQuery, inputs[i].ID, inputs[i].ID).Scan(&covered); err != nil {
			return fmt.Errorf("wsm: read whether a fold covers %s: %w", inputs[i].ID, err)
		}
		inputs[i].Covered = covered
	}
	for id, v := range Visibilities(inputs) {
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET visibility = ? WHERE id = ?`, v.String(), string(id)); err != nil {
			return fmt.Errorf("wsm: seed the visibility of %s: %w", id, err)
		}
	}
	log.Info("daemon.wsm.migrate", "seeded every workspace's visibility from its record", dlog.Context{"workspaces": len(inputs)})
	return nil
}

// SetVisibilities persists each workspace's visibility in CHANGES, in one
// write. An unknown workspace is refused rather than silently affecting no
// rows. One that another daemon than DAEMON serves is left as it stands and
// refused (writeServed), the others written.
//
// A VISIBILITY THE ROW ALREADY HOLDS CHANGES NOTHING, not the registry's
// revision either: a roster hands one over again whenever it cannot know what
// the row holds (sidebar's SettleFacts).
//
// A READ-ONLY HANDLE HOLDS THEM, as it holds a status change instant: a
// joining successor's roster derives visibilities while the incumbent is still
// the writer, and the latest per workspace is written at the promotion
// (writeHeldVisibilitiesLocked), so none is lost; one of a workspace another
// daemon serves then is that daemon's to keep.
func (s *store) SetVisibilities(ctx context.Context, daemon InstanceID, changes map[WorkspaceID]Visibility) error {
	const op = "daemon.wsm.set_visibilities"
	fields := dlog.Context{"workspaces": len(changes)}
	if err := s.requireInstance(op, fields, daemon, logsite.Msg("refused visibilities with no instance")); err != nil {
		return err
	}
	if len(changes) == 0 {
		return nil
	}
	s.mu.RLock()
	if s.ReadOnly() {
		s.holdVisibilitiesLocked(changes)
		s.mu.RUnlock()
		s.log.Debug(op, "held the workspaces' visibilities until this handle writes; the incumbent is still the writer", fields)
		return nil
	}
	s.mu.RUnlock()
	return s.writeVisibilities(ctx, op, fields, daemon, changes)
}

// writeVisibilities is the visibilities' one write, in the workspaces' order.
func (s *store) writeVisibilities(ctx context.Context, op string, fields dlog.Context, daemon InstanceID, changes map[WorkspaceID]Visibility) error {
	return s.writeServed(ctx, op, fields, daemon, slices.Sorted(maps.Keys(changes)), func(ctx context.Context, tx *sql.Tx, id WorkspaceID) error {
		v := changes[id].String()
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET visibility = ? WHERE id = ? AND visibility IS NOT ?`, v, string(id), v); err != nil {
			return fmt.Errorf("wsm: set the visibility of %s: %w", id, err)
		}
		return nil
	})
}

// holdVisibilitiesLocked keeps CHANGES as the latest held visibilities. The
// caller holds mu's read side.
func (s *store) holdVisibilitiesLocked(changes map[WorkspaceID]Visibility) {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if s.heldVisibilities == nil {
		s.heldVisibilities = make(map[WorkspaceID]Visibility)
	}
	for id, v := range changes {
		s.heldVisibilities[id] = v
	}
}

// writeHeldVisibilitiesLocked writes every held visibility and forgets them.
// The caller holds mu EXCLUSIVELY and the handle already writes. A failed
// write is recorded at ERROR by the write itself and is not held again: the
// roster's next render writes afresh. The handle has claimed no workspace yet,
// so each is written only where no daemon serves.
func (s *store) writeHeldVisibilitiesLocked(ctx context.Context) {
	const op = "daemon.wsm.set_visibilities"
	s.heldMu.Lock()
	held := s.heldVisibilities
	s.heldVisibilities = nil
	s.heldMu.Unlock()
	if len(held) == 0 {
		return
	}
	fields := dlog.Context{"workspaces": len(held), "held": true}
	err := s.writeVisibilities(ctx, op, fields, "", held)
	var elsewhere *ServingError
	if refused := errors.As(err, &elsewhere); err == nil || refused {
		// THE OTHERS WERE WRITTEN beside a refused one, whose own record says so.
		fields["refused"] = refused
		s.log.Debug(op, "wrote the visibilities held while this handle was read-only", fields)
	}
}

// hiddenByFoldQuery answers, for the workspace its one argument names (twice,
// the second for the subsection), whether a fold covers it: the repository
// section its family's root sits in, the subsection the family sits in
// (storedRootSubsectionColumn), or the children fold of any ancestor. It is
// the store's reading of what resolve/sidebar's openTree draws as a folded
// tab, which the visibility seed reads (seedVisibility). It is layout 192's,
// so it reads the subsection as that layout stored it.
const hiddenByFoldQuery = `
WITH RECURSIVE up(id, parent_id, repo_id, children_folded, depth) AS (
  SELECT id, parent_id, repo_id, children_folded, 0 FROM workspaces WHERE id = ?
  UNION
  SELECT anc.id, anc.parent_id, anc.repo_id, anc.children_folded, up.depth + 1
  FROM workspaces AS anc JOIN up ON anc.id = up.parent_id
)
SELECT EXISTS (SELECT 1 FROM up WHERE depth > 0 AND children_folded = 1)
    OR EXISTS (SELECT 1 FROM repositories WHERE folded = 1
               AND id = (SELECT repo_id FROM up ORDER BY depth DESC LIMIT 1))
    OR EXISTS (SELECT 1 FROM subsections WHERE folded = 1
               AND id = (SELECT ` + storedRootSubsectionColumn + ` FROM workspaces WHERE id = ?))`
