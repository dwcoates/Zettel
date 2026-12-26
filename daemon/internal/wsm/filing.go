package wsm

import (
	"context"
	"database/sql"
	"fmt"

	"zettel/daemon/internal/dlog"
)

// FileIntoSpace files workspace WS as FILING says, in one write, and answers
// the lead of the space it now sits in. Refusals, each writing nothing: WS
// leading a space (ErrLeadsASpace); the merge queue's space
// (ErrMergeQueueSpace); a space of another repository (ErrOtherRepository); a
// space whose lead is backlogged or closed (ParentNotOpenError); a new
// subsection's blank name (ErrBlankSubsectionName) or one an open subsection
// carries (SubsectionExistsError); an unknown workspace (ErrNotFound).
func (s *store) FileIntoSpace(ctx context.Context, ws WorkspaceID, filing Filing) (WorkspaceID, error) {
	const op = "daemon.wsm.file_into_space"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "filing": filing.String()}
	if filing.Space == nil {
		if _, err := subsectionName(filing.NewSubsection); err != nil {
			s.log.Debug(op, "refused a blank subsection name", withError(fields, err))
			return "", err
		}
	}
	var lead WorkspaceID
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		var (
			repo  RepoID
			leads string
		)
		if err := scanWorkspaceRow(ctx, tx, ws, "repo_id, leads", &repo, &leads); err != nil {
			return err
		}
		if SpaceKind(leads) != LeadsNothing {
			return fmt.Errorf("wsm: workspace %s leads its %s space: %w", ws, leads, ErrLeadsASpace)
		}
		if filing.Space == nil {
			name, err := subsectionName(filing.NewSubsection)
			if err != nil {
				return err
			}
			standing, err := optionalWorkspaceID(ctx, tx, `SELECT id FROM workspaces AS w WHERE w.repo_id = ? AND lower(w.name) = lower(?) AND `+openSubsectionLeadsWhere, repo, name)
			if err != nil {
				return err
			}
			if standing != nil {
				return &SubsectionExistsError{Lead: *standing, Name: name}
			}
			if err := detachIntoSpace(ctx, tx, ws, repo); err != nil {
				return err
			}
			var sub Subsection
			if filing.Creator != nil {
				sub, err = fileIntoNewAgentSubsection(ctx, tx, repo, name, *filing.Creator, []WorkspaceID{ws})
			} else {
				if sub, err = insertSubsection(ctx, tx, repo, SpaceSubsection, name, nil); err == nil {
					err = placeFamilies(ctx, tx, []WorkspaceID{ws}, &sub.ID, AtEnd{})
				}
			}
			lead = WorkspaceID(sub.ID)
			return err
		}
		lead = *filing.Space
		var (
			spaceRepo  RepoID
			spaceLeads string
		)
		if err := scanWorkspaceRow(ctx, tx, lead, "repo_id, leads", &spaceRepo, &spaceLeads); err != nil {
			return err
		}
		switch SpaceKind(spaceLeads) {
		case LeadsNothing:
			return fmt.Errorf("wsm: workspace %s: %w", lead, ErrNotASpace)
		case SpaceMergeQueue:
			return ErrMergeQueueSpace
		}
		if spaceRepo != repo {
			return ErrOtherRepository
		}
		if err := requireOpenParent(ctx, tx, lead); err != nil {
			return err
		}
		if err := detachIntoSpace(ctx, tx, ws, repo); err != nil {
			return err
		}
		var into *SubsectionID
		if SpaceKind(spaceLeads) != SpaceRepository {
			sub := SubsectionID(lead)
			into = &sub
		}
		return placeFamilies(ctx, tx, []WorkspaceID{ws}, into, AtEnd{})
	})
	if err != nil {
		return "", err
	}
	return lead, nil
}

// detachIntoSpace makes WS, of REPO, a member of its repository's own space
// inside TX, its lead not following it, leaving any family it was in, so a
// placement then files WS and its own children alone (placeFamilies files a
// family's root).
func detachIntoSpace(ctx context.Context, tx *sql.Tx, ws WorkspaceID, repo RepoID) error {
	lead, err := repositoryLead(ctx, tx, repo)
	if err != nil {
		return err
	}
	return writeParent(ctx, tx, ws, ParentEdge{Parent: &lead})
}
