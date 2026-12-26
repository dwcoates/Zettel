package workspacestate

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
)

// FILING A WORKSPACE INTO A SPACE (stage 3 of the spaces plan, rulings B18
// and B35). A space's members are its lead's children, so filing is the one
// move that makes a workspace a member of a space: of its repository's own
// space, of a subsection, or of the one-shots. It is what `zettel
// workspace set WS -parent SPACE` asks (zettel.v1.SetWorkspaceParent with
// a space's lead as the new parent, or a new subsection).
//
//   - The workspace leaves any family it was in and joins the space's
//     members last; its own children come with it, as a family always does.
//   - The lead never follows it, whoever asked: a workspace moved into a
//     space is never its lead's to be told of (B35).
//   - Where its merge lands is kept: filing never changes a landing.
//   - A lead is never filed, being the root of its space, and the merge
//     queue's space is joined only by joining the queue.

// ErrLeadsASpace refuses filing a workspace that leads a space.
var ErrLeadsASpace = errors.New("wsm: a lead is never filed into a space")

// ErrMergeQueueSpace refuses filing a workspace into its repository's merge
// queue space, which a merge joins.
var ErrMergeQueueSpace = errors.New("wsm: a workspace joins the merge queue space only by joining the queue")

// ErrNotASpace is a filing whose target leads no space: its caller files only
// into a space's lead, so it is a defect.
var ErrNotASpace = errors.New("wsm: the filing's target leads no space")

// SubsectionExistsError refuses making a subsection whose name an open
// subsection of the repository already carries.
type SubsectionExistsError struct {
	// Lead is the open subsection's lead.
	Lead ids.WorkspaceID
	// Name is the name asked for, trimmed.
	Name string
}

// Error implements error.
func (e *SubsectionExistsError) Error() string {
	return fmt.Sprintf("wsm: an open subsection %q (%s) already stands", e.Name, e.Lead)
}

// Filing is where a filing puts a workspace: into an existing space, by its
// lead, or into a new subsection made with it. Exactly one is set.
type Filing struct {
	// Space is the lead of the space filed into.
	Space *ids.WorkspaceID
	// NewSubsection is the name of a subsection made with the workspace as
	// its first member.
	NewSubsection string
	// Creator is the workspace whose agent asked, nil for the user. An
	// agent's new subsection is removed once it holds no open workspace; the
	// user's stands until the user removes it.
	Creator *ids.WorkspaceID
}

// String spells the filing for records.
func (f Filing) String() string {
	if f.Space != nil {
		return "into the space led by " + string(*f.Space)
	}
	return "into the new subsection " + f.NewSubsection
}
