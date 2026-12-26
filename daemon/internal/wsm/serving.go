package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/lastdaemon"
	"zettel/logging/logsite"
)

// servingColumn is the column naming the daemon instance that serves a
// workspace.
const servingColumn = "serving_instance"

// errEmptyInstance is the refusal of a serving write that names no daemon
// instance.
var errEmptyInstance = errors.New("wsm: empty daemon instance id")

// requireInstance refuses a serving write naming no daemon instance, recording
// the refusal at ERROR under op as refused says it.
func (s *store) requireInstance(op string, fields dlog.Context, daemon InstanceID, refused logsite.Message) error {
	if daemon != "" {
		return nil
	}
	s.log.Log(dlog.LevelError, op, refused, withError(fields, errEmptyInstance))
	return errEmptyInstance
}

// ClaimServing records this daemon instance as the workspace's serving owner —
// the handover's per-workspace transfer. The claim is unconditional by design:
// the kernel lock is the arbitration, this row is who serves it now.
//
// A FINISHED WORKSPACE IS SERVED BY NOBODY, so its claim is refused with
// ErrFinished, in the transaction that would write it. MarkFinished frees the
// row before the finish has stopped the session and removed the worktree, and
// a claim after it named a daemon on a workspace being torn down.
func (s *store) ClaimServing(ctx context.Context, id WorkspaceID, daemon InstanceID) error {
	const op = "daemon.wsm.claim_serving"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(id), "instance": string(daemon)}
	if err := s.requireInstance(op, fields, daemon, logsite.Msg("refused a serving claim with no instance")); err != nil {
		return err
	}
	var previous sql.NullString
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		if err := requireOpenWorkspaceRow(ctx, tx, id); err != nil {
			return err
		}
		if err := scanWorkspaceRow(ctx, tx, id, "serving_instance", &previous); err != nil {
			return err
		}
		if err := updateWorkspaceColumns(ctx, tx, id, workspaceColumn{name: servingColumn, value: string(daemon)}); err != nil {
			return err
		}
		noteServingClaimedFrom(ctx, id, previous, daemon)
		return nil
	})
	if err != nil {
		return err
	}
	// A CLAIM THAT TAKES THE ROW FROM ANOTHER INSTANCE IS RECORDED AT INFO.
	// Silent, it hid the 2026-10-31 split: an incumbent's registrations
	// re-took workspaces its successor had adopted, and no log said who held
	// the row when the take-back ran.
	if previous.Valid && previous.String != "" && InstanceID(previous.String) != daemon {
		s.log.Info(op, "took the workspace's serving ownership from another instance",
			dlog.Merge(fields, dlog.Context{"previous_instance": previous.String}))
	}
	return nil
}

// ServingClaim is the answer of ClaimUnownedServing and of
// ClaimUnownedServingEvenFinished.
type ServingClaim struct {
	// Claimed reports that the claim stands: the row names the claimant.
	Claimed bool
	// Holder is the other instance that serves the workspace, empty when none
	// does.
	Holder InstanceID
	// Finished reports that the workspace is finished. ClaimUnownedServing
	// claims no such workspace, whose finish freed the row.
	Finished bool
}

// ClaimUnownedServing records daemon as the workspace's serving owner ONLY
// when the workspace is open and no instance serves it or daemon already
// does, in one immediate transaction. It answers whether the claim stands
// and, when it does not, why: which instance holds the workspace, or that it
// is finished.
//
// IT IS THE ARBITRATION BETWEEN AN INCUMBENT AND ITS SUCCESSOR over a
// workspace the incumbent released. The successor's adoption and the
// incumbent's reclaim of an adoption whose window expired both race for the
// same released row, and only the side this answers Claimed may go on to dial
// the shim. ClaimServing is unconditional and cannot arbitrate that race,
// which is why neither side uses it there.
//
// A FINISHED WORKSPACE IS NEVER CLAIMED. Its finish frees the row before it
// has stopped the session and removed the worktree, so a free row alone let
// the other daemon claim it and dial the shim in the middle of the teardown.
//
// A LOST CLAIM IS AN ANSWER, NOT A FAILURE: it is recorded at DEBUG and
// returned, never as an error.
func (s *store) ClaimUnownedServing(ctx context.Context, id WorkspaceID, daemon InstanceID) (ServingClaim, error) {
	return s.claimUnowned(ctx, "daemon.wsm.claim_unowned_serving", id, daemon, false)
}

// ClaimUnownedServingEvenFinished is ClaimUnownedServing that claims the free
// row of a finished workspace too, answering Finished beside Claimed.
//
// IT IS FOR A SUCCESSOR WHOSE INCUMBENT IS OF AN OLDER BUILD, which reads the
// serving row alone to learn that a workspace it handed over was taken up. A
// workspace that finished on the way was claimed by nobody, so that incumbent
// waited its whole window, took the workspace back, and never exited. THE CLAIM
// SERVES NOTHING: the claimant dials no shim of the workspace, and gives the
// row up once no older daemon runs (ReleaseFinishedServing).
func (s *store) ClaimUnownedServingEvenFinished(ctx context.Context, id WorkspaceID, daemon InstanceID) (ServingClaim, error) {
	return s.claimUnowned(ctx, "daemon.wsm.claim_unowned_serving_even_finished", id, daemon, true)
}

// claimUnowned is the one arbitrated claim, of a finished workspace's row only
// when EVENFINISHED.
func (s *store) claimUnowned(ctx context.Context, op string, id WorkspaceID, daemon InstanceID, evenFinished bool) (ServingClaim, error) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(id), "instance": string(daemon)}
	if err := s.requireInstance(op, fields, daemon, logsite.Msg("refused a serving claim with no instance")); err != nil {
		return ServingClaim{}, err
	}
	var claim ServingClaim
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		claim = ServingClaim{}
		var (
			instance sql.NullString
			finished bool
		)
		if err := scanWorkspaceRow(ctx, tx, id, "serving_instance, closed", &instance, &finished); err != nil {
			return err
		}
		claim.Finished = finished
		if finished && !evenFinished {
			noteServing(ctx, id, false)
			return nil
		}
		if instance.Valid && instance.String != "" && InstanceID(instance.String) != daemon {
			claim.Holder = InstanceID(instance.String)
			noteServing(ctx, id, false)
			return nil
		}
		if err := updateWorkspaceColumns(ctx, tx, id, workspaceColumn{name: servingColumn, value: string(daemon)}); err != nil {
			return err
		}
		noteServingClaimedFrom(ctx, id, instance, daemon)
		claim.Claimed = true
		return nil
	})
	if err != nil {
		return ServingClaim{}, err
	}
	switch {
	case claim.Claimed:
	case claim.Finished && claim.Holder == "":
		s.log.Debug(op, "the workspace is finished and served by nobody; the claim did not stand", fields)
	default:
		s.log.Debug(op, "another instance already serves the workspace; the claim did not stand",
			dlog.Merge(fields, dlog.Context{"holder": string(claim.Holder)}))
	}
	return claim, nil
}

// Serving reports which daemon instance serves a workspace, nil when none does.
func (s *store) Serving(ctx context.Context, id WorkspaceID) (*InstanceID, error) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(id)}
	owners, err := s.servingOf(ctx, "daemon.wsm.serving", fields, []WorkspaceID{id})
	if err != nil {
		return nil, err
	}
	owner, held := owners[id]
	if !held {
		err := fmt.Errorf("wsm: workspace %s: %w", id, ErrNotFound)
		s.log.Debug("daemon.wsm.serving", "the read found no such record", withError(fields, err))
		return nil, err
	}
	return owner, nil
}

// ServingOf reports which daemon instance serves each of IDS, nil for one no
// daemon serves, in ONE read of the state database: what a watch over many
// workspaces asks on every commit, where a read per workspace queued every other
// operation of the daemon behind it (2026-11-17).
// A workspace the record does not hold is absent from the answer: each
// caller judges its own, so one gone workspace refuses no other's read.
func (s *store) ServingOf(ctx context.Context, ids []WorkspaceID) (map[WorkspaceID]*InstanceID, error) {
	return s.servingOf(ctx, "daemon.wsm.serving_of", dlog.Context{"workspaces": len(ids)}, ids)
}

// servingOf is Serving and ServingOf's one read: the rows the record holds of
// IDS.
func (s *store) servingOf(ctx context.Context, op string, fields dlog.Context, ids []WorkspaceID) (map[WorkspaceID]*InstanceID, error) {
	out := make(map[WorkspaceID]*InstanceID, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := s.read(ctx, op, fields, func(ctx context.Context) error {
		list, args := inList(ids)
		rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, serving_instance FROM workspaces WHERE id IN `+list, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id WorkspaceID
			var instance sql.NullString
			if err := rows.Scan(&id, &instance); err != nil {
				return err
			}
			out[id] = nil
			if instance.Valid && instance.String != "" {
				owner := InstanceID(instance.String)
				out[id] = &owner
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReleaseServing gives up serving ownership, REFUSING when this instance does
// not hold it: a bystander can never give away another daemon's workspace.
func (s *store) ReleaseServing(ctx context.Context, id WorkspaceID, daemon InstanceID) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(id), "instance": string(daemon)}
	return s.write(ctx, "daemon.wsm.release_serving", fields, func(ctx context.Context, tx *sql.Tx) error {
		// Said first, so a refusal gives the claim up too: a refused release
		// means another daemon's row.
		noteServing(ctx, id, false)
		var instance sql.NullString
		err := scanWorkspaceRow(ctx, tx, id, "serving_instance", &instance)
		if err != nil {
			return err
		}
		holder := InstanceID("")
		if instance.Valid {
			holder = InstanceID(instance.String)
		}
		if holder != daemon {
			return &ServingError{Workspace: id, Holder: holder, Claimant: daemon}
		}
		return updateWorkspaceColumns(ctx, tx, id, workspaceColumn{name: servingColumn})
	})
}

// ServingRelease is one serving row ReleaseOthersServing or ReleaseEndedServing
// cleared: the workspace, and the instance its row named.
type ServingRelease struct {
	Workspace WorkspaceID
	Instance  InstanceID
}

// ReleaseOthersServing clears every serving row naming an instance other
// than the daemon LAST names, in one transaction, and answers the rows it
// cleared.
//
// IT IS FOR THE LAST DAEMON, as LAST proves: every other instance a row names
// is gone and serves nothing. A row left naming one made the next handover's
// successor refuse the workspace's page calls (2026-12-22, fb8cff6ef3444e8b:
// its row named a9ed572f9cb44eb9, which had died with the host).
func (s *store) ReleaseOthersServing(ctx context.Context, last lastdaemon.Last) ([]ServingRelease, error) {
	const op = "daemon.wsm.release_others_serving"
	if err := s.requireProof(op, last); err != nil {
		return nil, err
	}
	return s.releaseServingWhere(ctx, op, dlog.Context{"instance": last.Instance()}, servedByOther, InstanceID(last.Instance()))
}

// ReleaseEndedServing clears every serving row naming the daemon ENDED proves
// gone, in one transaction, and answers the rows it cleared.
//
// IT IS FOR A DAEMON THAT DOES NOT RUN ALONE: ReleaseOthersServing would clear
// the rows of the other daemons still running, so each ended one's are cleared
// by its name.
func (s *store) ReleaseEndedServing(ctx context.Context, ended lastdaemon.Ended) ([]ServingRelease, error) {
	const op = "daemon.wsm.release_ended_serving"
	if err := s.requireProof(op, ended); err != nil {
		return nil, err
	}
	return s.releaseServingWhere(ctx, op, dlog.Context{"instance": ended.Instance()}, servedByNamed, InstanceID(ended.Instance()))
}

// ReleaseFinishedServing clears every finished workspace's serving row naming
// DAEMON, in one transaction, and answers the rows it cleared: the end of
// every claim ClaimUnownedServingEvenFinished made, once no older daemon reads
// it.
func (s *store) ReleaseFinishedServing(ctx context.Context, daemon InstanceID) ([]ServingRelease, error) {
	const op = "daemon.wsm.release_finished_serving"
	fields := dlog.Context{"instance": string(daemon)}
	if err := s.requireInstance(op, fields, daemon, logsite.Msg("refused a release of the finished workspaces' serving rows with no instance")); err != nil {
		return nil, err
	}
	return s.releaseServingWhere(ctx, op, fields, finishedServedByNamed, daemon)
}

// The sets of serving rows a release clears, each a condition taking one
// instance.
const (
	// servedByOther is every row naming an instance other than the one given.
	servedByOther = `serving_instance IS NOT NULL AND serving_instance != '' AND serving_instance != ?`
	// servedByNamed is every row naming the instance given.
	servedByNamed = `serving_instance = ?`
	// finishedServedByNamed is every finished workspace's row naming the
	// instance given.
	finishedServedByNamed = `closed != 0 AND serving_instance = ?`
)

// releaseServingWhere clears the serving rows WHERE selects for INSTANCE, in
// one transaction, answering them.
func (s *store) releaseServingWhere(ctx context.Context, op string, fields dlog.Context, where string, instance InstanceID) ([]ServingRelease, error) {
	var released []ServingRelease
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if released, err = servingWhere(ctx, tx, where, instance); err != nil {
			return err
		}
		for _, release := range released {
			noteServing(ctx, release.Workspace, false)
		}
		_, err = tx.ExecContext(ctx, `UPDATE workspaces SET serving_instance = NULL WHERE `+where, string(instance))
		return err
	})
	if err != nil {
		return nil, err
	}
	return released, nil
}

// ReleasedServingContext is the log context of a release of other instances'
// serving rows: how many rows, their workspaces, and the distinct instances
// they named. The cold boot's release and the takeover's record it alike.
func ReleasedServingContext(released []ServingRelease) dlog.Context {
	workspaces := make([]string, 0, len(released))
	instances := make([]string, 0, len(released))
	for _, r := range released {
		workspaces = append(workspaces, string(r.Workspace))
		if !slices.Contains(instances, string(r.Instance)) {
			instances = append(instances, string(r.Instance))
		}
	}
	return dlog.Context{"released": len(released), "workspaces": workspaces, "gone_instances": instances}
}

// ServedByOthers lists every serving row naming an instance other than
// daemon, in workspace order: what ReleaseOthersServing would clear.
func (s *store) ServedByOthers(ctx context.Context, daemon InstanceID) ([]ServingRelease, error) {
	var out []ServingRelease
	err := s.read(ctx, "daemon.wsm.served_by_others", dlog.Context{"instance": string(daemon)}, func(ctx context.Context) error {
		var err error
		out, err = servingWhere(ctx, s.q(ctx), servedByOther, daemon)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// servingWhere is the one read of the serving rows WHERE selects for
// INSTANCE, in workspace order.
func servingWhere(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, where string, instance InstanceID) ([]ServingRelease, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, serving_instance FROM workspaces WHERE `+where+` ORDER BY id`, string(instance))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ServingRelease
	for rows.Next() {
		var r ServingRelease
		if err := rows.Scan(&r.Workspace, &r.Instance); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
