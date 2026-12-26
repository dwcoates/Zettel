package viewapi

import (
	"time"

	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
)

// THE ⇄ CHIP AND ITS PANEL ARE THE WORKSPACE'S OPEN CHILDREN
// (frontend.v1.FooterExpandedChildren). The children tracker (internal/children)
// is the one reader of which workspaces are a parent's children and how each
// stands; it hands the footer each parent's OPEN children WHOLE on every
// change (SetOpenChildren), so the panel draws exactly the children the
// tracker holds and never derives one of its own. A child that is not open is
// the topbar summary's menu's (frontend.v1.TopbarTitleChildMenu), so a child is
// drawn in exactly one of the two.

// OpenChild is one open child of a parent, as the footer draws it.
type OpenChild struct {
	// Ref is the child, echoed on a click that selects it.
	Ref *workspacev1.WorkspaceRef
	// Name is the child's workspace name.
	Name string
	// Mark is the facts the child's sidebar row draws its status mark from,
	// so the footer row's icon and name color are the sidebar row's. Nil
	// exactly when Settled.
	Mark *frontendv1.FeedChildMark
	// Settled marks a followed workspace that is no longer open (merged or
	// closed): a subscription row with no arm, so no Mark.
	Settled bool
	// WaitingOnUser reports that the child has a permission or a question
	// open for the user.
	WaitingOnUser bool
	// Columns are the strings the child's own topbar draws in the cells
	// its row repeats (the title, the context chip and the model button),
	// copied verbatim onto the row: the zero value while its topbar has
	// stated none.
	Columns SharedColumns
	// OpenedAt is when the child was created, the instant its row's clock
	// ticks from.
	OpenedAt time.Time
}
