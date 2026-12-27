package sidebarapi

import (
	"errors"
	"fmt"

	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
)

// MergedOrder is the order merged workspaces are paged in
// (zettel.v1.ListMergedWorkspacesOrder).
type MergedOrder int

const (
	// MergedByMerge is most recently merged first: the band's order.
	MergedByMerge MergedOrder = iota + 1
	// MergedByCreation is most recently created first.
	MergedByCreation
)

// String names the order for a record.
func (o MergedOrder) String() string {
	switch o {
	case MergedByMerge:
		return "most_recently_merged"
	case MergedByCreation:
		return "most_recently_created"
	default:
		return fmt.Sprintf("merged_order(%d)", int(o))
	}
}

// MergedPageQuery is one ListMergedWorkspaces request, as the resolver
// answers it.
type MergedPageQuery struct {
	// Repository narrows the page to one repository's merged workspaces;
	// nil pages every repository's.
	Repository *workspacev1.RepositoryRef
	// Order is the order the pages walk.
	Order MergedOrder
	// Page is the 0-based page: places Page*MergedPageSize onward.
	Page uint32
	// Pages is how many pages from Page the answer holds, every row of them
	// resolved from one merged set (zettel.v1.ListMergedWorkspacesReach):
	// 0 is the one page Page names. ToLast reaches every page to the last,
	// and Pages is then 0.
	Pages  uint32
	ToLast bool
}

// MergedPage is one page of merged rows, or the pages the query reached, and
// the merged set they were resolved from.
type MergedPage struct {
	// Revision is the merged set's token
	// (frontend.v1.RosterMergedSection.merged_revision).
	Revision uint64
	// Rows are at most MergedPageSize rows for each page reached, in the
	// order asked for.
	Rows []*frontendv1.RosterMergedRow
	// More reports whether merged workspaces follow this page, and Omitted
	// how many.
	More    bool
	Omitted uint32
}

// ErrMergedNotReady is MergedPage's answer before any registry was installed
// and published: the roster holds no merged set to page yet.
var ErrMergedNotReady = errors.New("sidebar: the roster has published no registry yet, so it holds no merged set")

// UnknownRepositoryError is MergedPage's answer for a repository the
// registry does not hold.
type UnknownRepositoryError struct {
	Ref *workspacev1.RepositoryRef
}

func (e *UnknownRepositoryError) Error() string {
	return fmt.Sprintf("sidebar: no registered repository is named by id %q dir %q", e.Ref.GetId(), e.Ref.GetDir())
}
