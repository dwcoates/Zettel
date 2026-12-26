package merge

import (
	"cmp"
	"context"
	"fmt"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// A BATCH IS RUN BY THE QUEUE'S ORDINARY ADMISSION, one merge after another:
// each merge but the last is rebased in its own worktree onto the merge before
// it and gets its merge commit there, and the last then runs the tests, on
// everything the batch holds, and lands it all by one fast-forward. The WALK says
// how far that has come, and is worked out anew each time from what git and the
// queue hold: a merge that left, a branch that moved and a target that moved each
// make the merges after it be brought in again.

// batchWalk is how far a batch has come.
type batchWalk struct {
	// members are the merges the batch still holds, in landing order.
	members []mergestate.BatchMember
	// next is the member that runs next, and last whether it is the one that
	// tests and lands the batch.
	next mergestate.BatchMember
	last bool
	// ready is whether next, the last, is rebased where it stands already: only its
	// tests are left.
	ready bool
	// base is the target's tip, and onto the commit next is rebased onto.
	base, onto string
}

// walkBatch answers how far MEMBERS have come on the target's tip BASE, the
// branch of each standing at its HEADS. MEMBERS is not empty.
func walkBatch(members []mergestate.BatchMember, base string, heads map[ids.WorkspaceID]string) batchWalk {
	out := batchWalk{members: members, base: base, onto: base}
	for i, m := range members {
		out.next, out.last = m, i == len(members)-1
		if out.last || !broughtIn(m, out.onto, heads[m.Workspace]) {
			out.ready = out.last && m.Base == out.onto && m.Head == heads[m.Workspace]
			break
		}
		out.onto = m.MergeCommit
	}
	return out
}

// broughtIn reports whether M is in its batch on ONTO, its branch at HEAD.
func broughtIn(m mergestate.BatchMember, onto, head string) bool {
	return m.MergeCommit != "" && m.Base == onto && m.Head == head
}

// batchMembersIn answers the merges BATCH still holds, given the queue's stored
// ENTRIES: those in line. A merge that cannot run (parked at its cold gate, or
// disabled) stays only while it needs no run of its own, brought in already with
// another after it.
func batchMembersIn(batch mergestate.QueueBatch, entries []mergestate.MergeQueueEntry) []mergestate.BatchMember {
	line := map[ids.WorkspaceID]mergestate.MergeQueueEntry{}
	for _, entry := range inLine(entries) {
		line[entry.Workspace] = entry
	}
	var out []mergestate.BatchMember
	for _, m := range batch.Members {
		// A MERGE THAT LEFT THE LINE AND JOINED IT AGAIN is a new one to choose.
		if entry, found := line[m.Workspace]; found && entry.EnqueuedAt.Equal(m.EnqueuedAt) && (!entry.Skipped() || m.MergeCommit != "") {
			out = append(out, m)
		}
	}
	for len(out) > 0 && line[out[len(out)-1].Workspace].Skipped() {
		out = out[:len(out)-1]
	}
	return out
}

// batchDir is the checkout BATCH of REPO lands in.
func batchDir(repo mergestate.RepoKey, batch mergestate.QueueBatch) string {
	return cmp.Or(batch.Target, string(repo))
}

// walkOf walks BATCH of REPO, given the queue's stored ENTRIES. It answers false
// for a batch that holds no merge any more.
func (o *orchestrator) walkOf(ctx context.Context, repo mergestate.RepoKey, batch mergestate.QueueBatch, entries []mergestate.MergeQueueEntry) (batchWalk, bool, error) {
	members := batchMembersIn(batch, entries)
	if len(members) == 0 {
		return batchWalk{}, false, nil
	}
	dir := batchDir(repo, batch)
	base, err := o.deps.Git.ResolveRef(ctx, dir, "HEAD")
	if err != nil {
		return batchWalk{}, false, fmt.Errorf("merge: resolving the tip %s lands its batch on: %w", dir, err)
	}
	heads := map[ids.WorkspaceID]string{}
	for _, m := range members {
		// A MERGE NEVER REBASED HERE needs no head: it is next whatever it is.
		if m.Base == "" {
			continue
		}
		if heads[m.Workspace], err = o.deps.Git.ResolveRef(ctx, dir, m.Branch); err != nil {
			return batchWalk{}, false, fmt.Errorf("merge: resolving %s, a merge of a batch: %w", m.Branch, err)
		}
	}
	return walkBatch(members, base, heads), true, nil
}
