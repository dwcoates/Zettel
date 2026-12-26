package sidebarapi

import (
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
)

// FoldedBy is which collapse folds a tab off the tab bar.
type FoldedBy int

const (
	// FoldedByRepository: the tab's repository section is collapsed.
	FoldedByRepository FoldedBy = iota + 1
	// FoldedBySubsection: the named subsection the tab sits in is collapsed.
	FoldedBySubsection
	// FoldedByParent: an ancestor's children are folded (SetChildrenFolded).
	FoldedByParent
)

// String names the collapse for a record.
func (b FoldedBy) String() string {
	switch b {
	case FoldedByRepository:
		return "repository"
	case FoldedBySubsection:
		return "subsection"
	case FoldedByParent:
		return "parent"
	default:
		return fmt.Sprintf("FoldedBy(%d)", int(b))
	}
}

// Fold names the collapse that folds a tab off the tab bar, so a record of
// what the fold did can say which section, subsection or parent it was.
type Fold struct {
	By FoldedBy
	// Repository is the collapsed repository's name, or the one the
	// collapsed subsection sits in.
	Repository string
	// Subsection is the collapsed subsection's name.
	Subsection string
	// Parent is the workspace whose children are folded, and ParentName its
	// name.
	Parent     ids.WorkspaceID
	ParentName string
}

// Fields is the fold as a record's context.
func (f Fold) Fields() dlog.Context {
	fields := dlog.Context{"fold": f.By.String()}
	switch f.By {
	case FoldedByRepository:
		fields["fold_repository"] = f.Repository
	case FoldedBySubsection:
		fields["fold_repository"], fields["fold_subsection"] = f.Repository, f.Subsection
	case FoldedByParent:
		fields["fold_parent"], fields["fold_parent_name"] = string(f.Parent), f.ParentName
	default:
		panic(fmt.Sprintf("sidebar: Fold.Fields of a fold that names no collapse: %d", int(f.By)))
	}
	return fields
}

// Tab is one tab of the editor's tab bar: an open workspace, and whether a
// fold keeps it from being drawn.
type Tab struct {
	Workspace workspacestate.Workspace
	Withheld  visibilitystate.Withholding
	// Fold names the collapse that withholds the tab, nil for a drawn one.
	Fold *Fold
}
