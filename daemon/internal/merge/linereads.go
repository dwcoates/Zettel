package merge

import (
	"context"
	"fmt"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
)

// sourceReads is what resolving where a merge lands reads of the workspaces it
// names: the store itself (wsm.DB) for one merge, or lineReads for a whole
// line at once.
type sourceReads interface {
	CreationJob(ctx context.Context, id ids.WorkspaceID) (workspacestate.CreationJob, bool, error)
	WorkspaceDir(ctx context.Context, id ids.WorkspaceID) (string, error)
}

// lineReads is every row a drawing of one queue reads of the workspaces in it,
// read ONCE for the whole line: read merge by merge, a redraw of a long line
// held the store's one connection for several reads per merge.
type lineReads struct {
	heads map[ids.WorkspaceID]workspacestate.WorkspaceHead
	jobs  map[ids.WorkspaceID]workspacestate.CreationJob
	links map[ids.WorkspaceID][]linkstate.WorkspaceLink
	// linksErr is why links could not be read. It fails no drawing: a head
	// whose links cannot be read opens no pull request (headPullRequest).
	linksErr error
}

// readLine reads what drawing ENTRIES, and the merge still DEPLOYING ahead of
// them (nil for none), needs.
func (o *orchestrator) readLine(ctx context.Context, entries []mergestate.MergeQueueEntry, deploying *deploystate.DeployingMerge) (lineReads, error) {
	inLine := make([]ids.WorkspaceID, 0, len(entries))
	var layouts []ids.WorkspaceID
	for _, entry := range entries {
		inLine = append(inLine, entry.Workspace)
		if owner, recorded := layoutOwner(entry.Workspace, entry.Source); recorded {
			layouts = append(layouts, owner)
		}
	}
	named := inLine
	if deploying != nil {
		named = append(append([]ids.WorkspaceID(nil), inLine...), deploying.Workspace)
	}
	heads, err := o.deps.DB.WorkspaceHeadsOf(ctx, named)
	if err != nil {
		return lineReads{}, fmt.Errorf("merge: read the workspaces of the merges in line: %w", err)
	}
	jobs, err := o.deps.DB.CreationJobsOf(ctx, layouts)
	if err != nil {
		return lineReads{}, fmt.Errorf("merge: read the merge geometry of the merges in line: %w", err)
	}
	links, linksErr := o.deps.DB.WorkspaceLinksOf(ctx, inLine)
	return lineReads{heads: heads, jobs: jobs, links: links, linksErr: linksErr}, nil
}

// headOf answers ID's row, refusing one the store does not hold as reading it
// alone does.
func (r lineReads) headOf(id ids.WorkspaceID) (workspacestate.WorkspaceHead, error) {
	head, ok := r.heads[id]
	if !ok {
		return workspacestate.WorkspaceHead{}, fmt.Errorf("merge: read the workspace %s of a merge in line: %w", id, state.ErrNotFound)
	}
	return head, nil
}

// WorkspaceDir implements sourceReads.
func (r lineReads) WorkspaceDir(_ context.Context, id ids.WorkspaceID) (string, error) {
	head, err := r.headOf(id)
	return head.Dir, err
}

// CreationJob implements sourceReads.
func (r lineReads) CreationJob(_ context.Context, id ids.WorkspaceID) (workspacestate.CreationJob, bool, error) {
	job, ok := r.jobs[id]
	return job, ok, nil
}

// WorkspaceLinks answers ID's links, as wsm.DB does.
func (r lineReads) WorkspaceLinks(_ context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	return r.links[id], r.linksErr
}

// layoutOwner answers the workspace whose recorded geometry says where WS's
// merge of SOURCE lands, false for a branch, which has none.
func layoutOwner(ws ids.WorkspaceID, source mergestate.MergeSource) (ids.WorkspaceID, bool) {
	switch source.Kind {
	case mergestate.MergeSourceOwnBranch:
		return ws, true
	case mergestate.MergeSourceWorkspace:
		return source.Workspace, true
	default:
		return "", false
	}
}
