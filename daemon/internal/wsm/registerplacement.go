package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// resolvedPlacement is a RegisterPlacement read against the store: the
// existing subsection joined, or the new one to create, and the families
// gathered into it.
type resolvedPlacement struct {
	into *SubsectionID
	// create names the agent's new subsection the placement makes, empty
	// for none; its creator is the placement's CreatedBy.
	create  string
	creator WorkspaceID
	gather  []WorkspaceID
}

// gatherCandidate is one workspace row a placement's gather names.
type gatherCandidate struct {
	id         WorkspaceID
	closed     bool
	kind       WorkspaceKind
	child      bool
	main       bool
	subsection bool
}

// why answers the sentence naming what keeps the candidate from being
// gathered, empty when it can be.
func (c gatherCandidate) why() string {
	switch {
	case c.kind != WorkspaceKindRepository:
		return "it is not a repository workspace"
	case c.closed:
		return "it is closed"
	case c.child:
		return "it is a child, which sits wherever its owner does"
	case c.main:
		return "it is a main workspace, which is never sorted by an agent"
	case c.subsection:
		return "it is already in a subsection"
	}
	return ""
}

func scanGatherCandidate(row interface{ Scan(...any) error }) (gatherCandidate, error) {
	var (
		c                  gatherCandidate
		kind               string
		parent, subsection sql.NullString
	)
	if err := row.Scan(&c.id, &kind, &c.closed, &parent, &subsection, &c.main); err != nil {
		return gatherCandidate{}, err
	}
	c.kind, c.child, c.subsection = WorkspaceKind(kind), parent.Valid, subsection.Valid
	return c, nil
}

// checkPlacement is the ONE judgment of a placement, read through Q: the
// pre-create refusal (RefusePlacement) and the register's own transaction
// both run it, so what the first accepts the second accepts unless the store
// moved between them, and then the second refuses with the same typed error.
// PARENT is the fact of the workspace being placed.
func checkPlacement(ctx context.Context, q spaceQuerier, repo RepoID, p RegisterPlacement, parent *WorkspaceID) (resolvedPlacement, error) {
	if p.Targets() != 1 {
		panic(fmt.Sprintf("wsm: a placement names exactly one of an existing subsection, a new one and the one-shots one: %+v", p))
	}
	if p.New != nil && p.CreatedBy == "" {
		panic("wsm: a placement into a new subsection names the workspace creating it")
	}
	if p.OneShots && p.CreatedBy != "" {
		panic(fmt.Sprintf("wsm: a placement into the one-shots subsection is the daemon's, and names no creator: %+v", p))
	}
	if parent != nil {
		return resolvedPlacement{}, ErrPlacementOnChild
	}
	if p.OneShots {
		sub, err := oneShotsSubsection(ctx, q, repo)
		if err != nil {
			return resolvedPlacement{}, err
		}
		return resolvedPlacement{into: &sub.ID}, nil
	}
	if p.New == nil {
		subs, err := leadSubsections(ctx, q, `w.repo_id = ? AND w.name = ? AND w.leads = 'subsection' AND NOT w.closed`, repo, strings.TrimSpace(p.Into))
		if err != nil {
			return resolvedPlacement{}, err
		}
		if len(subs) == 0 {
			return resolvedPlacement{}, &UnknownPlacementSubsectionError{Name: p.Into}
		}
		return resolvedPlacement{into: &subs[0].ID}, nil
	}
	name, err := subsectionName(p.New.Name)
	if err != nil {
		return resolvedPlacement{}, err
	}
	out := resolvedPlacement{create: name, creator: p.CreatedBy}
	seen := map[WorkspaceID]bool{}
	for _, gathered := range p.New.Gather {
		// An open workspace of the name outranks a closed one.
		rows, err := sqlrows.ListRows(ctx, q, `SELECT workspaces.id, workspaces.kind, workspaces.closed, `+readParentColumn+`, `+rootSubsectionColumn+`, workspaces.leads = 'repository'
			FROM workspaces WHERE workspaces.repo_id = ? AND workspaces.name = ? AND workspaces.leads NOT IN ('subsection', 'one_shots')
			ORDER BY workspaces.closed, workspaces.place`, scanGatherCandidate, repo, gathered)
		if err != nil {
			return resolvedPlacement{}, err
		}
		if len(rows) == 0 {
			return resolvedPlacement{}, &GatherUnknownError{Name: gathered}
		}
		c := rows[0]
		why := c.why()
		if why == "" && seen[c.id] {
			why = "it is named twice"
		}
		if why != "" {
			return resolvedPlacement{}, &GatherRefusedError{Workspace: c.id, Name: gathered, Why: why}
		}
		seen[c.id] = true
		out.gather = append(out.gather, c.id)
	}
	return out, nil
}

// RefusePlacement answers the typed refusal of placing a new workspace
// (child of PARENT or not) in repository REPODIR,
// nil when the placement would be accepted: the create asks before it makes a
// worktree. It writes nothing. A refusal is the answer, recorded at DEBUG;
// only a failed read is an error the store records.
func (s *store) RefusePlacement(ctx context.Context, repoDir string, p RegisterPlacement, parent *WorkspaceID) error {
	const op = "daemon.wsm.refuse_placement"
	normalized, err := normalizeDir(repoDir)
	if err != nil {
		return err
	}
	fields := dlog.Context{"repo_dir": normalized, "placement": fmt.Sprintf("%+v", p)}
	var refusal error
	err = s.read(ctx, op, fields, func(ctx context.Context) error {
		var repo RepoID
		if err := s.q(ctx).QueryRowContext(ctx, `SELECT id FROM repositories WHERE dir = ?`, normalized).Scan(&repo); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("wsm: repository %s: %w", normalized, ErrUnknownRepository)
			}
			return err
		}
		_, refusal = checkPlacement(ctx, s.q(ctx), repo, p, parent)
		if refusal != nil && !IsPlacementRefusal(refusal) {
			return refusal
		}
		return nil
	})
	if err != nil {
		return err
	}
	if refusal != nil {
		s.log.Debug(op, "the placement was refused; nothing was written", withError(fields, refusal))
	}
	return refusal
}

// applyPlacement writes a resolved placement for the freshly inserted
// workspace ID inside TX: the one assignment, or the new subsection with the
// gathered families and the workspace itself in it, through the same helpers
// a drag and an agent's subsection create write through. A new subsection is
// an agent's or the one-shots one, both of which last only while they have a
// constituent.
func applyPlacement(ctx context.Context, tx *sql.Tx, id WorkspaceID, r resolvedPlacement) error {
	if r.create == "" {
		err := placeFamilies(ctx, tx, []WorkspaceID{id}, r.into, AtEnd{})
		return err
	}
	var repo RepoID
	if err := scanWorkspaceRow(ctx, tx, id, "repo_id", &repo); err != nil {
		return err
	}
	_, err := fileIntoNewAgentSubsection(ctx, tx, repo, r.create, r.creator, append(append([]WorkspaceID{}, r.gather...), id))
	return err
}
