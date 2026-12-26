package mergestate

import (
	"fmt"
	"strings"

	"zettel/daemon/internal/ids"
)

// DroppedCommits are the commits a repairing turn declared its rebase drops on
// purpose, in the order declared: one line each, the commit as it was named, a
// space, and why. "" declares none.
type DroppedCommits string

// With answers D with COMMIT declared for REASON, whose line breaks become
// spaces, in place of any earlier declaration of the same name.
func (d DroppedCommits) With(commit, reason string) DroppedCommits {
	var lines []string
	for line := range strings.Lines(string(d)) {
		if line = strings.TrimSuffix(line, "\n"); !strings.HasPrefix(line, commit+" ") {
			lines = append(lines, line)
		}
	}
	return DroppedCommits(strings.Join(append(lines, commit+" "+strings.Join(strings.Fields(reason), " ")), "\n"))
}

// Why answers why the commit SHA was declared dropped, under its whole id or
// the start of it, and whether it was declared at all.
func (d DroppedCommits) Why(sha string) (string, bool) {
	for line := range strings.Lines(string(d)) {
		commit, reason, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if commit != "" && strings.HasPrefix(sha, commit) {
			return reason, true
		}
	}
	return "", false
}

// ResolvedRebase is the rebase a merge's own conflict repair worked on, left
// standing in its worktree for the merge to continue: Tip is the target's tip
// it replays onto, BranchHead the branch's head before it, and Turn the
// repairing turn that worked on it.
//
// AlreadyLanded is that turn's declaration, empty when it made none, that the
// target already carries all of the branch's work under other commits, saying
// why (DeclareAlreadyLanded): its resolution drops the branch's commits on
// purpose, so a rebase that keeps none of them concludes with nothing to land
// rather than failing as work lost (2026-12-14: purge-unregistered-worktree's
// one commit duplicated a fix already on master, its resolution dropped it,
// and its merge failed at ERROR).
//
// Dropped are the commits those turns declared the rebase drops on purpose
// (DeclareDroppedCommit), when only some of the branch's are.
type ResolvedRebase struct {
	Tip           string
	BranchHead    string
	Turn          ids.TurnID
	AlreadyLanded string
	Dropped       DroppedCommits
}

// Validate refuses a resolved rebase missing any of its facts.
func (r ResolvedRebase) Validate() error {
	if r.Tip == "" || r.BranchHead == "" || r.Turn == "" {
		return fmt.Errorf("wsm: a resolved rebase names its tip, its branch head and its turn (tip %q, branch head %q, turn %q)", r.Tip, r.BranchHead, r.Turn)
	}
	return nil
}

// ResolvesConflicts reports whether an entry in STATE, stepped aside for
// ASIDE, may be resolving its own rebase's conflicts: the merge at work
// (resolving in place, before any step aside), one waiting in line, which is
// rebased with its batch before its turn at the head (owner ruling,
// 2026-12-25), or one stepped aside for its conflicts.
func ResolvesConflicts(state MergeQueueState, aside MergeAside) bool {
	switch {
	case (state == MergeAdmitted || state == MergeQueued) && aside == MergeAsideNone:
		return true
	case state == MergeRemediating:
		return aside == MergeAsideConflicts || aside == MergeAsideWaitingConflicts
	}
	return false
}
