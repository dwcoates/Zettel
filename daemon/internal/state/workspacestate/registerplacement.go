package workspacestate

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
)

// RegisterPlacement is where a workspace is FILED by the insert that mints it
// (RegisterFacts.Placement): the creator decided, so the row is never drawn
// unsectioned for an instant and never asks to file itself. Exactly one of
// Into, New and OneShots is set.
type RegisterPlacement struct {
	// Into is the NAME of an existing subsection of the workspace's
	// repository the workspace joins.
	Into string
	// New is a subsection created with the workspace in it.
	New *NewSubsectionPlacement
	// CreatedBy is the workspace whose agent files the new workspace, the
	// creator of New. Required beside New.
	CreatedBy ids.WorkspaceID
	// OneShots files the workspace, a one-shot the user dispatched, into its
	// repository's one-shots subsection, created with it when the repository
	// has none (oneshotssubsection.go). It names no creator: the daemon files
	// it.
	OneShots bool
}

// Targets is how many of Into, New and OneShots the placement sets.
func (p RegisterPlacement) Targets() int {
	n := 0
	for _, set := range []bool{p.Into != "", p.New != nil, p.OneShots} {
		if set {
			n++
		}
	}
	return n
}

// NewSubsectionPlacement is a subsection created by a register: its NAME and
// the workspaces gathered into it, by name, beside the registered one.
type NewSubsectionPlacement struct {
	Name   string
	Gather []string
}

// ErrPlacementOnChild refuses a placement on a workspace with a parent: a
// child sits wherever its root does (arrange.go). Nothing is written.
var ErrPlacementOnChild = errors.New("wsm: a child workspace is never placed; it sits wherever its owner does")

// UnknownPlacementSubsectionError names the subsection NAME the repository
// does not carry. Nothing is written.
type UnknownPlacementSubsectionError struct{ Name string }

func (e *UnknownPlacementSubsectionError) Error() string {
	return fmt.Sprintf("wsm: the repository has no subsection named %q", e.Name)
}

// GatherUnknownError names the gathered workspace NAME the repository does
// not carry. Nothing is written.
type GatherUnknownError struct{ Name string }

func (e *GatherUnknownError) Error() string {
	return fmt.Sprintf("wsm: the repository has no workspace named %q to gather", e.Name)
}

// GatherRefusedError names the gathered workspace that cannot be gathered
// and WHY. Nothing is written.
type GatherRefusedError struct {
	Workspace ids.WorkspaceID
	Name      string
	Why       string
}

func (e *GatherRefusedError) Error() string {
	return fmt.Sprintf("wsm: workspace %q (%s) cannot be gathered: %s", e.Name, e.Workspace, e.Why)
}

// IsPlacementRefusal reports whether err is one of the placement's own
// answers rather than the store failing.
func IsPlacementRefusal(err error) bool {
	var unknown *UnknownPlacementSubsectionError
	var gatherUnknown *GatherUnknownError
	var gatherRefused *GatherRefusedError
	return errors.Is(err, ErrPlacementOnChild) || errors.Is(err, ErrBlankSubsectionName) ||
		errors.As(err, &unknown) || errors.As(err, &gatherUnknown) || errors.As(err, &gatherRefused)
}
