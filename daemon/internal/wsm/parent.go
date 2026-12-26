package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// SetParent applies RETARGET to the workspace in one transaction: its recorded
// parent and the checkout its merge lands in. A new parent must be a registered
// workspace of any repository, and neither the workspace nor one of its
// descendants; a workspace with no creation job has no merge to retarget. A
// parent of ANOTHER repository nests and owns the workspace, but its merge can
// only land in the workspace's own repository. A workspace to land into must be
// registered in the workspace's own repository, and neither the workspace nor
// one landing into it (ParentUnknownLandingTarget). A new parent, or a workspace
// to land into, that is backlogged, closed or closing is refused with
// ParentNotOpenError (family.go). Every check runs inside the transaction, so a
// retarget racing another cannot close a cycle the check did not see. An
// unknown workspace is ErrNotFound.
func (s *store) SetParent(ctx context.Context, id WorkspaceID, retarget Retarget) (ParentChange, error) {
	const op = "daemon.wsm.set_parent"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(id), "retarget": retarget.String()}
	var change ParentChange
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		change, err = setParent(ctx, tx, id, retarget)
		return err
	})
	if err != nil {
		return ParentChange{}, err
	}
	return change, nil
}

// RestoreParent puts change.Before back, but ONLY while the workspace still
// stands exactly as change.After left it: a retarget that has since been
// superseded is not overwritten. stale reports that it was superseded and
// nothing was written.
func (s *store) RestoreParent(ctx context.Context, change ParentChange) (stale bool, err error) {
	const op = "daemon.wsm.restore_parent"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(change.Workspace),
		"from_parent": ids.Optional(change.After.Parent), "to_parent": ids.Optional(change.Before.Parent)}
	err = s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		current, err := readTarget(ctx, tx, change.Workspace)
		if err != nil {
			return err
		}
		if ids.Optional(current.parent) != ids.Optional(change.After.Parent) || current.targetDir != change.After.Dir {
			stale = true
			return nil
		}
		// A RETARGET THAT RECORDED THE FIRST JOB IS UNDONE BY REMOVING IT:
		// the workspace goes back to having no geometry, never to an empty
		// target.
		if change.Before.Unrecorded {
			if err := writeParent(ctx, tx, change.Workspace, change.Before.Edge()); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM creation_jobs WHERE workspace_id = ?`, change.Workspace)
			if err != nil {
				return err
			}
			return requireOneRow(res, fmt.Sprintf("wsm: creation job of %s", change.Workspace))
		}
		return writeTarget(ctx, tx, change.Workspace, change.Before.Edge(), change.Before.Dir)
	})
	return stale, err
}

// storedTarget is a workspace's two stored target facts, as one transaction
// reads them.
type storedTarget struct {
	repo      RepoID
	parent    *WorkspaceID
	follows   bool
	targetDir string
}

// setParent is SetParent's body, inside its transaction.
func setParent(ctx context.Context, tx *sql.Tx, id WorkspaceID, retarget Retarget) (ParentChange, error) {
	current, err := readTarget(ctx, tx, id)
	if err != nil {
		return ParentChange{}, err
	}
	refused := func(r ParentRefusal) error {
		return &ParentRefusedError{Refusal: r, Workspace: id, Asked: retarget}
	}
	unrecorded := current.targetDir == ""
	if unrecorded && retarget.Landing == nil {
		return ParentChange{}, refused(ParentNoMergeLayout)
	}
	repoDir, defaultBranch, err := repositoryTarget(ctx, tx, current.repo)
	if err != nil {
		return ParentChange{}, err
	}
	var before MergeTarget
	var source restatedSource
	if unrecorded {
		source, err = readRestatedSource(ctx, tx, id)
		if err != nil {
			return ParentChange{}, err
		}
		if !source.landable {
			return ParentChange{}, refused(ParentNoMergeLayout)
		}
		before, err = describeTarget(ctx, tx, current.repo, current.parent, repoDir, repoDir, defaultBranch)
		if err != nil {
			return ParentChange{}, err
		}
		before.Dir, before.Unrecorded = "", true
	} else {
		before, err = describeTarget(ctx, tx, current.repo, current.parent, current.targetDir, repoDir, defaultBranch)
		if err != nil {
			return ParentChange{}, err
		}
	}
	before.ParentFollows = current.follows
	edge := movedEdge(retarget.Parent, retarget.Asker)
	if retarget.KeepParent {
		edge = ParentEdge{Parent: current.parent, Follows: current.follows}
	}
	parent := edge.Parent
	after := MergeTarget{Dir: before.Dir, LandsInto: before.LandsInto, LandsIntoName: before.LandsIntoName, DefaultBranch: defaultBranch}
	if retarget.Landing != nil {
		after.Dir, after.LandsInto, after.LandsIntoName = repoDir, nil, ""
	}
	if parent != nil {
		var (
			name, dir string
			repo      RepoID
		)
		err := tx.QueryRowContext(ctx, `SELECT name, dir, repo_id FROM workspaces WHERE id = ?`, *parent).Scan(&name, &dir, &repo)
		if errors.Is(err, sql.ErrNoRows) {
			return ParentChange{}, refused(ParentUnknown)
		}
		if err != nil {
			return ParentChange{}, err
		}
		// A WORKSPACE IS NEVER MOVED UNDER A PARENT THAT IS NOT OPEN
		// (family.go). A kept parent is not asked again: the workspace is not
		// moved.
		if !retarget.KeepParent {
			if err := requireOpenParent(ctx, tx, *parent); err != nil {
				return ParentChange{}, err
			}
			cycle, err := descendsFrom(ctx, tx, *parent, id)
			if err != nil {
				return ParentChange{}, err
			}
			if cycle {
				return ParentChange{}, refused(ParentCycle)
			}
		}
		chosen := *parent
		after.Parent, after.ParentFollows, after.ParentName = &chosen, edge.Follows, name
		after.CrossRepository = repo != current.repo
	}
	if retarget.Landing != nil && retarget.Landing.Into != nil {
		into := *retarget.Landing.Into
		var (
			name, dir string
			repo      RepoID
		)
		err := scanWorkspaceRow(ctx, tx, into, "name, dir, repo_id", &name, &dir, &repo)
		if errors.Is(err, ErrNotFound) || (err == nil && repo != current.repo) {
			return ParentChange{}, refused(ParentUnknownLandingTarget)
		}
		if err != nil {
			return ParentChange{}, err
		}
		// THE REPOSITORY'S LEAD IS NO LANDING TARGET: a workspace that lands
		// on the main branch names no workspace.
		leads, err := workspaceLeads(ctx, tx, into)
		if err != nil {
			return ParentChange{}, err
		}
		if leads == SpaceRepository {
			return ParentChange{}, refused(ParentUnknownLandingTarget)
		}
		landsBack, err := landsInto(ctx, tx, into, id)
		if err != nil {
			return ParentChange{}, err
		}
		if landsBack {
			return ParentChange{}, refused(ParentUnknownLandingTarget)
		}
		// A MERGE NEVER LANDS INTO A WORKSPACE THAT IS NOT OPEN (family.go):
		// its branch is where the work goes.
		if err := requireOpenParent(ctx, tx, into); err != nil {
			return ParentChange{}, err
		}
		after.Dir, after.LandsInto, after.LandsIntoName = dir, &into, name
	}
	if unrecorded {
		if err := insertRestatedJob(ctx, tx, id, source, after.Dir); err != nil {
			return ParentChange{}, err
		}
	}
	if err := writeTarget(ctx, tx, id, after.Edge(), after.Dir); err != nil {
		return ParentChange{}, err
	}
	return ParentChange{Workspace: id, Before: before, After: after}, nil
}

// landsInto reports whether START is TARGET or its merge lands into TARGET,
// directly or through the workspaces it lands into. The chain is bounded by the
// number of workspaces: a longer walk means the stored targets already cycle,
// which no write admits, so it is corruption and is returned as an error.
func landsInto(ctx context.Context, tx *sql.Tx, start, target WorkspaceID) (bool, error) {
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspaces`).Scan(&total); err != nil {
		return false, err
	}
	at := start
	for step := 0; step <= total; step++ {
		if at == target {
			return true, nil
		}
		var next sql.NullString
		if err := scanWorkspaceRow(ctx, tx, at, landsIntoColumn, &next); err != nil {
			return false, fmt.Errorf("wsm: walk the landing targets of %s at %s: %w", start, at, err)
		}
		if !next.Valid {
			return false, nil
		}
		at = WorkspaceID(next.String)
	}
	return false, fmt.Errorf("wsm: the recorded landing targets beyond %s cycle", start)
}

// readTarget reads a workspace's repository, recorded parent and merge target
// directory. A workspace with no creation job answers an empty target
// directory; an unknown workspace is ErrNotFound.
func readTarget(ctx context.Context, tx *sql.Tx, id WorkspaceID) (storedTarget, error) {
	var (
		out    storedTarget
		parent sql.NullString
		target sql.NullString
	)
	err := tx.QueryRowContext(ctx,
		`SELECT w.repo_id, CASE WHEN `+memberOfSpaceW+` THEN NULL ELSE w.parent_id END, w.parent_follows, c.target_dir
		 FROM workspaces w LEFT JOIN creation_jobs c ON c.workspace_id = w.id
		 WHERE w.id = ?`, id).Scan(&out.repo, &parent, &out.follows, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return storedTarget{}, fmt.Errorf("wsm: workspace %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return storedTarget{}, err
	}
	if parent.Valid {
		p := WorkspaceID(parent.String)
		out.parent = &p
	}
	out.targetDir = target.String
	return out, nil
}

// writeTarget writes both stored target facts. Each statement must touch
// exactly one row: the caller read both rows inside this transaction.
//
// THE FAMILY'S SUBSECTION FOLLOWS THE PARENT (arrange.go): a workspace given a
// parent stops storing a subsection and sits wherever the parent does; one
// left with no parent stores the subsection it sat in until now, so it stays
// where it was drawn.
//
// All in the same statement as the parent, evaluated against the row as it
// stood.
func writeTarget(ctx context.Context, tx *sql.Tx, id WorkspaceID, edge ParentEdge, targetDir string) error {
	if err := writeParent(ctx, tx, id, edge); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE creation_jobs SET target_dir = ? WHERE workspace_id = ?`, targetDir, id)
	if err != nil {
		return err
	}
	return requireOneRow(res, fmt.Sprintf("wsm: creation job of %s", id))
}

// writeParent is writeTarget's parent half: the recorded parent and whether
// it follows the workspace, in one statement (parentfollows.go).
//
// A WORKSPACE THAT GOES TOP-LEVEL IS FILED IN THE SPACE ITS FAMILY SAT IN
// (spacetree.go): its stored parent becomes, as that space's quiet member,
// the lead of the subsection its family's root sat in, or its repository's
// lead. It stays in a subsection only of its own repository: a child of
// another repository's parent nests in that family, whose subsection is the
// other repository's, so it goes to its own repository's space instead
// (ownRepoRootSubsectionColumn). A repository's lead has no parent at all.
func writeParent(ctx context.Context, tx *sql.Tx, id WorkspaceID, edge ParentEdge) error {
	if err := edge.Check(id); err != nil {
		return err
	}
	owner := nullWorkspace(edge.Parent)
	var parent sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT
		CASE WHEN ? IS NOT NULL THEN ? WHEN leads = 'repository' THEN NULL
		  ELSE COALESCE(`+ownRepoRootSubsectionColumn+`, (SELECT own.id FROM workspaces AS own WHERE own.repo_id = workspaces.repo_id AND own.leads = 'repository')) END
		FROM workspaces WHERE id = ?`, owner, owner, id).Scan(&parent)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("wsm: workspace %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return err
	}
	return writeFamilyEdge(ctx, tx, id, parent, edge.Follows)
}

// writeRepositorySpaceEdge files ID in its repository's own space as a quiet
// member: its stored parent becomes its repository's lead (repositoryLead),
// followed by nobody, never the subsection its family sat in (writeParent).
// It is how a finish that de-parents its children leaves each
// (deparentOpenChildren): exactly as a peer created in the repository stands.
// A repository with no lead fails the write (ErrNoRepositoryLead): every
// registered repository has one.
func writeRepositorySpaceEdge(ctx context.Context, tx *sql.Tx, id WorkspaceID) error {
	var repo RepoID
	if err := scanWorkspaceRow(ctx, tx, id, "repo_id", &repo); err != nil {
		return err
	}
	lead, err := repositoryLead(ctx, tx, repo)
	if err != nil {
		return err
	}
	return writeFamilyEdge(ctx, tx, id, sql.NullString{String: string(lead), Valid: true}, false)
}

// restatedSource is the source half of the geometry a restated landing
// records: the workspace's own branch and worktree, as the registry holds
// them. landable is false for a workspace no geometry can ever describe: its
// repository's main workspace (which lands nothing), a workspace of a kind git
// does not describe, or one with no branch.
type restatedSource struct {
	branch, dir string
	landable    bool
}

// readRestatedSource reads the workspace's source facts for a restated
// landing.
func readRestatedSource(ctx context.Context, tx *sql.Tx, id WorkspaceID) (restatedSource, error) {
	var (
		out  restatedSource
		kind string
	)
	if err := scanWorkspaceRow(ctx, tx, id, "branch, dir, kind", &out.branch, &out.dir, &kind); err != nil {
		return restatedSource{}, err
	}
	leads, err := workspaceLeads(ctx, tx, id)
	if err != nil {
		return restatedSource{}, err
	}
	out.landable = WorkspaceKind(kind) == WorkspaceKindRepository && out.branch != "" && leads != SpaceRepository
	return out, nil
}

// insertRestatedJob records the creation job a restated landing states: the
// workspace's branch and worktree merging into TARGETDIR, its repository's
// own hooks (none recorded), no base (nobody stated where the branch was cut
// from, and it is not guessed), and not a one-shot until it is marked one.
func insertRestatedJob(ctx context.Context, tx *sql.Tx, id WorkspaceID, source restatedSource, targetDir string) error {
	none, err := encodeHooks(nil)
	if err != nil {
		return err
	}
	return writeCreationJob(ctx, tx, CreationJob{
		Workspace:    id,
		Layout:       MergeLayout{SourceBranch: source.branch, SourceDir: source.dir, TargetDir: targetDir, Origin: LayoutOriginRestatedLanding},
		Materialized: true,
		CreatedAt:    time.Now().UTC(),
	}, none, none)
}

// repositoryTarget reads a repository's main checkout and default branch. A
// workspace's repository row is a foreign key, so its absence is corruption,
// never an answer.
func repositoryTarget(ctx context.Context, tx *sql.Tx, repo RepoID) (dir, defaultBranch string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT dir, default_branch FROM repositories WHERE id = ?`, repo).Scan(&dir, &defaultBranch)
	if err != nil {
		return "", "", fmt.Errorf("wsm: repository %s: %w", repo, err)
	}
	return dir, defaultBranch, nil
}

// describeTarget names a stored target of a workspace of REPO for the change
// record: the parent's display name when there is a parent, whether it is of
// another repository, and the workspace DIR is the worktree of unless it is the
// repository's main checkout, REPODIR.
func describeTarget(ctx context.Context, tx *sql.Tx, repo RepoID, parent *WorkspaceID, dir, repoDir, defaultBranch string) (MergeTarget, error) {
	out := MergeTarget{Parent: parent, Dir: dir, DefaultBranch: defaultBranch}
	if !IsMainWorktree(dir, repoDir) {
		var into WorkspaceID
		err := tx.QueryRowContext(ctx, `SELECT id, name FROM workspaces WHERE dir = ?`, dir).Scan(&into, &out.LandsIntoName)
		switch {
		case err == nil:
			out.LandsInto = &into
		case !errors.Is(err, sql.ErrNoRows):
			return MergeTarget{}, fmt.Errorf("wsm: the workspace at the target %s: %w", dir, err)
		}
	}
	if parent == nil {
		return out, nil
	}
	var parentRepo RepoID
	err := tx.QueryRowContext(ctx, `SELECT name, repo_id FROM workspaces WHERE id = ?`, *parent).Scan(&out.ParentName, &parentRepo)
	if err != nil {
		return MergeTarget{}, fmt.Errorf("wsm: recorded parent %s: %w", *parent, err)
	}
	out.CrossRepository = parentRepo != repo
	return out, nil
}

// descendsFrom reports whether start is ancestor itself or lies beneath it,
// following recorded parents upward from start. The chain is bounded by the
// number of workspaces: a longer walk means the stored parents already cycle,
// which no write admits, so it is corruption and is returned as an error.
func descendsFrom(ctx context.Context, q rowQuerier, start, ancestor WorkspaceID) (bool, error) {
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspaces`).Scan(&total); err != nil {
		return false, err
	}
	at := start
	for step := 0; step <= total; step++ {
		if at == ancestor {
			return true, nil
		}
		var parent sql.NullString
		if err := scanWorkspaceRow(ctx, q, at, "parent_id", &parent); err != nil {
			return false, fmt.Errorf("wsm: walk the parents of %s at %s: %w", start, at, err)
		}
		if !parent.Valid {
			return false, nil
		}
		at = WorkspaceID(parent.String)
	}
	return false, fmt.Errorf("wsm: the recorded parents above %s cycle", start)
}
