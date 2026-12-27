package wsm

import (
	"context"
	"fmt"
)

// oneShotsSubsectionDDL is the layout-203 addition: the mark of the
// repository's one-shots subsection, at most one per repository. IT IS
// ADDITIVE: the previous build's INSERT names no such column, so a subsection
// it creates takes 0, which is all that build can create.
const oneShotsSubsectionDDL = `
ALTER TABLE subsections ADD COLUMN one_shots INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX subsections_one_shots ON subsections(repo_id) WHERE one_shots;
`

// oneShotsSubsection answers repository REPO's one-shots space, read through
// Q, standing or not.
func oneShotsSubsection(ctx context.Context, q spaceQuerier, repo RepoID) (Subsection, error) {
	subs, err := leadSubsections(ctx, q, `w.repo_id = ? AND w.leads = 'one_shots' AND NOT w.closed`, repo)
	if err != nil {
		return Subsection{}, err
	}
	if len(subs) == 0 {
		return Subsection{}, fmt.Errorf("wsm: repository %s: %w", repo, ErrNoOneShotsSpace)
	}
	return subs[0], nil
}
