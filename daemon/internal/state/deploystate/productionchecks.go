package deploystate

import (
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// ProductionCheck is one span a repository's lead is owed.
type ProductionCheck struct {
	// Since and Until bound the span: from where the repository's last check
	// read to, to when the next landing began. Until is the check's identity.
	Since, Until time.Time
	// Version is the build the landing installed, empty when unnamed.
	Version string
	// DueAt is when the landing's deploy ended, nil while it has not: the
	// check is told only once due.
	DueAt *time.Time
	// PromptedAt and Turn are when and in which turn the lead was told,
	// nil and empty while it has not been.
	PromptedAt *time.Time
	Turn       ids.TurnID
	// TurnWorkspace is the workspace Turn belongs to, read off the turns
	// table: empty while Turn is unset or was never submitted. A span told
	// to a workspace that no longer leads its repository (a production
	// lead a lead replaced) names it here, and is told afresh rather than
	// reattached (merge.productionRound).
	TurnWorkspace ids.WorkspaceID
	// Resumed reports the lead's turn on it ended once deciding nothing
	// and it was resumed in Turn to decide it.
	Resumed bool
}

// Prompted reports whether the lead was told of the check.
func (c ProductionCheck) Prompted() bool { return c.PromptedAt != nil }

// ProductionDecision is how a production check was decided.
type ProductionDecision string

// The decisions.
const (
	ProductionNothingToDo ProductionDecision = "nothing_to_do"
	ProductionDispatched  ProductionDecision = "dispatched"
	// ProductionUnanswered is a check whose lead ended its turn deciding
	// nothing, again after it was resumed to decide: recorded so the next
	// span is told, and the failure stands at ERROR.
	ProductionUnanswered ProductionDecision = "unanswered"
)

// ProductionChildKind is the work a production child does.
type ProductionChildKind string

// The kinds of child.
const (
	ProductionRemediation   ProductionChildKind = "remediation"
	ProductionInvestigation ProductionChildKind = "investigation"
)

// ProductionChildEnding is how a production child ended.
type ProductionChildEnding string

// The endings.
const (
	ProductionChildLanded ProductionChildEnding = "landed"
	ProductionChildClosed ProductionChildEnding = "closed"
	ProductionChildFolded ProductionChildEnding = "folded"
)

// ProductionChild is one child a production check dispatched.
type ProductionChild struct {
	Workspace ids.WorkspaceID
	Repo      mergestate.RepoKey
	// Check is the Until of the check that dispatched it, or, for a child
	// the user approved from an on-demand run, the instant it was dispatched.
	Check        time.Time
	Kind         ProductionChildKind
	DispatchedAt time.Time
	// Sites are the log sites it owns while open.
	Sites []string
	// Named are every log site it was given, at its dispatch or by a fold,
	// owned or not: what it was asked to fix, kept after it ends.
	Named []string
	// Ending and EndedAt are how and when it ended; empty and nil while open.
	Ending  ProductionChildEnding
	EndedAt *time.Time
	// FoldedInto is the child it was folded into, set only for a fold.
	FoldedInto *ids.WorkspaceID
}

// Open reports whether the child has not ended.
func (c ProductionChild) Open() bool { return c.Ending == "" }

// FixedSite is a site a production child owned when it landed.
type FixedSite struct {
	Site      string
	Workspace ids.WorkspaceID
	LandedAt  time.Time
}

// SiteOwnedError refuses a site an open child already owns, or one named
// twice in one dispatch (Holder empty, Index the second child naming it).
type SiteOwnedError struct {
	Site   string
	Holder ids.WorkspaceID
	Index  int
}

func (e *SiteOwnedError) Error() string {
	if e.Holder != "" {
		return fmt.Sprintf("wsm: the log site %s is owned by the open child %s", e.Site, e.Holder)
	}
	return fmt.Sprintf("wsm: the log site %s is named again by child %d of the dispatch", e.Site, e.Index)
}

// ErrNoProductionCheckOwed refuses a decision on a check that is not the
// one owed, or not told yet.
var ErrNoProductionCheckOwed = errors.New("wsm: no production check is owed")

// ErrNotFoldable refuses a fold of a workspace that is not an open child of
// the lead's repository, or a fold of a child into itself.
var ErrNotFoldable = errors.New("wsm: the workspace is not an open production child of the repository")
