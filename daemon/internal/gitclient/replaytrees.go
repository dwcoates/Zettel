package gitclient

import (
	"context"
	"fmt"
	"strings"

	"zettel/daemon/internal/outputtext"
)

// quotedBytes is how much of the end of git's output an error quotes.
const quotedBytes = 200

// This file works out the tree of every commit of a replay (replay.go) with as
// few git processes as the installed git allows.
//
// WHY BATCHES. Each replayed commit's tree is a merge that takes the tree
// before it, so the merges form a chain. `git merge-tree --stdin` runs many
// merges in one process, but it never flushes between them (2.45.1,
// builtin/merge-tree.c), so asking for one merge, reading its tree and asking
// for the next would hang. The chain is guessed instead: a first batch merges
// each commit, with everything before it, straight onto the tip, and the next
// batch runs every commit's own merge onto the tree guessed before it.
//
// A GUESS NEVER REACHES THE RESULT. An answer counts only when its merge took
// the true tree before it: the tip's tree for the first commit, and for every
// later one the tree the commit before it settled on. A conflict counts by the
// same rule, so one found on a guessed tree is a wrong guess and that commit is
// merged again on the true tree.

// treeMerge asks for one merge, by trees or commits: COMMIT merged onto INPUT,
// against BASE.
type treeMerge struct {
	base, input, commit string
}

// mergedTree is one merge's answer: the tree it wrote, whether it conflicted,
// and the paths it left conflicted. A CONFLICT MAY NAME NO PATH: two
// directories a rename splits between is one git reports in its messages
// alone (2.45.1, merge-ort.c, "CONFLICT (directory rename split)").
type mergedTree struct {
	tree       string
	conflict   bool
	conflicted []string
}

// replayedTrees is what a replay's merges came to.
type replayedTrees struct {
	// trees holds each commit's tree, in order: every commit's when none
	// conflicted, else those of the commits before the one that did.
	trees []string
	// conflict reports that a commit conflicted, the first after trees', and
	// conflicted lists the paths it left, if git named any.
	conflict   bool
	conflicted []string
	// batches is how many batches it took, the guess included.
	batches int
}

// settleTrees works out the tree of each of PICKS replayed in order onto the
// tree ONTO, running each batch of merges through MERGE. It stops at the first
// commit that truly conflicts.
//
// EVERY BATCH AFTER THE GUESS SETTLES AT LEAST ONE COMMIT, because the first
// commit still unsettled is always merged onto the true tree, so N commits
// never take more than N batches after the guess. A batch that settles none is
// a broken invariant and an error.
func settleTrees(onto string, picks []replayPick, merge func([]treeMerge) ([]mergedTree, error)) (replayedTrees, error) {
	var out replayedTrees
	// asked is the input tree each commit was last merged onto, empty while it
	// was only guessed at or never merged, and answers is that merge's answer.
	asked, answers := make([]string, len(picks)), make([]mergedTree, len(picks))
	batch := func(at []int, merges []treeMerge) error {
		got, err := merge(merges)
		if err != nil {
			return err
		}
		if len(got) != len(merges) {
			return fmt.Errorf("gitclient: git answered %d of %d merges", len(got), len(merges))
		}
		for i, k := range at {
			answers[k] = got[i]
		}
		out.batches++
		return nil
	}
	if len(picks) > 1 {
		// THE GUESS: every commit but the last, whose tree is nobody's input.
		// The first commit's merge is its own real one.
		var at []int
		var merges []treeMerge
		for k := range picks[:len(picks)-1] {
			at = append(at, k)
			merges = append(merges, treeMerge{base: picks[0].parentTree, input: onto, commit: picks[k].commit})
		}
		if err := batch(at, merges); err != nil {
			return replayedTrees{}, err
		}
		asked[0] = onto
	}
	for {
		// SETTLE every commit whose merge took the true tree before it.
		before := len(out.trees)
		for k := before; k < len(picks) && asked[k] == trueInput(onto, out.trees); k++ {
			if answers[k].conflict {
				out.conflict, out.conflicted = true, answers[k].conflicted
				return out, nil
			}
			out.trees = append(out.trees, answers[k].tree)
		}
		if len(out.trees) == len(picks) {
			return out, nil
		}
		if err := settledMore(out.batches, before, len(out.trees), len(picks)); err != nil {
			return replayedTrees{}, err
		}
		// MERGE AGAIN every commit whose input is no longer the one it was
		// merged onto: the first unsettled commit onto the true tree, each
		// later one onto the newest guess at the tree before it.
		var at []int
		var merges []treeMerge
		for k := len(out.trees); k < len(picks); k++ {
			input := trueInput(onto, out.trees)
			if k > len(out.trees) {
				input = answers[k-1].tree
			}
			if asked[k] == input {
				continue
			}
			asked[k] = input
			at = append(at, k)
			merges = append(merges, treeMerge{base: picks[k].parentTree, input: input, commit: picks[k].commit})
		}
		if err := batch(at, merges); err != nil {
			return replayedTrees{}, err
		}
	}
}

// settledMore holds settleTrees to its bound: BATCH, unless it was the guess,
// took the commits settled from BEFORE to more, of COMMITS in all.
func settledMore(batch, before, after, commits int) error {
	if batch > 1 && after <= before {
		return fmt.Errorf("gitclient: batch %d of a replay of %d commits settled none beyond the first %d", batch, commits, before)
	}
	return nil
}

// trueInput is the tree the first unsettled commit is replayed onto: the last
// settled commit's, or ONTO when none is settled.
func trueInput(onto string, settled []string) string {
	if len(settled) == 0 {
		return onto
	}
	return settled[len(settled)-1]
}

// mergeTrees runs MERGES in one git process, touching no worktree, index or
// ref. An answer it cannot read is its caller's to record (ReplayCommits);
// git's own failure is recorded already. `--stdin` separates and ends
// everything with NULs, and exits 0 whether or not a merge conflicted.
func (c *client) mergeTrees(ctx context.Context, dir string, merges []treeMerge) ([]mergedTree, error) {
	const operation = "daemon.gitclient.replay_merge_trees"
	var input strings.Builder
	for _, m := range merges {
		input.WriteString(m.base + " -- " + m.input + " " + m.commit + "\n")
	}
	out, err := c.runWithInput(ctx, operation, dir, nil, input.String(),
		"merge-tree", "--write-tree", "--stdin", "--no-messages", "--name-only")
	if err != nil {
		return nil, err
	}
	return parseMergedTrees(out)
}

// parseMergedTrees reads `merge-tree --stdin --no-messages --name-only`: for
// each merge its status (1 clean, 0 conflicted), its tree, and each conflicted
// path git names, every one ended by a NUL, and one more NUL after the last.
func parseMergedTrees(out string) ([]mergedTree, error) {
	if out == "" {
		return nil, nil
	}
	if !strings.HasSuffix(out, "\x00\x00") {
		return nil, fmt.Errorf("gitclient: merge-tree's answer is cut short: %q", outputtext.End(out, quotedBytes))
	}
	fields := strings.Split(out, "\x00")
	// The split leaves one empty field after the final NUL.
	fields = fields[:len(fields)-1]
	var merged []mergedTree
	for len(fields) > 0 {
		if len(fields) < 3 {
			return nil, fmt.Errorf("gitclient: merge-tree's answer is cut short: %q", fields)
		}
		status, answer := fields[0], mergedTree{tree: fields[1], conflict: fields[0] == "0"}
		fields = fields[2:]
		for fields[0] != "" {
			answer.conflicted = append(answer.conflicted, fields[0])
			fields = fields[1:]
		}
		fields = fields[1:]
		if !isObjectID(answer.tree) {
			return nil, fmt.Errorf("gitclient: merge-tree answered %q where a tree belongs", answer.tree)
		}
		if status != "0" && (status != "1" || len(answer.conflicted) > 0) {
			return nil, fmt.Errorf("gitclient: merge-tree answered status %q with %d conflicted paths", status, len(answer.conflicted))
		}
		merged = append(merged, answer)
	}
	return merged, nil
}
