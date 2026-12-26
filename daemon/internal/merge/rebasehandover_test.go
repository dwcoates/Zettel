package merge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
)

// handedOver is a run of the harness's queued merge whose session was handed
// the rebase of COMMITS onto "tip-sha", and left it finished there.
func handedOver(t *testing.T, between []gitclient.Commit) (*harness, *run, *replay) {
	t.Helper()
	h := newHarness(t)
	enqueue(t, h)
	h.db.carryResolved(t, h.repoKey(), theWorkspace, &mergestate.ResolvedRebase{Tip: "tip-sha", BranchHead: "head-sha", Turn: "turn-1"})
	r := ledgeredRun(t, h)
	r.subject = subject{dir: h.sourceD, branch: "feature", targetDir: h.targetD}
	r.handedOver = true
	h.git.branches[h.sourceD] = "feature"
	h.git.between, h.git.finishedOnto = between, "tip-sha"
	r.rebasing.beginReplay(between, 1)
	r.rebasing.reachCommit(0, 1)
	return h, r, &replay{commits: between, head: "head-sha", tip: "tip-sha"}
}

func TestRebaseShortfallSaysWhatAHandedOverRebaseLacks(t *testing.T) {
	tests := []struct {
		name         string
		arrange      func(h *harness)
		want         []string
		wantStanding bool
	}{
		{name: "nothing, once it is finished", arrange: func(*harness) {}},
		{name: "a commit that still conflicts", wantStanding: true,
			arrange: func(h *harness) { h.git.handed, h.git.conflicted = true, [][]string{{"a.go", "b.go"}} },
			want:    []string{"CONFLICTED in: a.go, b.go", "commit 1 of 3"}},
		{name: "its continue", wantStanding: true,
			arrange: func(h *harness) { h.git.handed, h.git.notContinued = true, 1 },
			want:    []string{"nothing conflicted: it was not continued"}},
		{name: "its branch checked out", arrange: func(h *harness) { h.git.branches[h.sourceD] = "other" },
			want: []string{`"other" checked out, not feature`, "rebase -i --empty=drop tip-sha"}},
		{name: "the tip, when it was abandoned", arrange: func(h *harness) { h.git.finishedOnto = "" },
			want: []string{"abandoned", "git reset --keep head-sha", "rebase -i --empty=drop tip-sha"}},
		{name: "a clean worktree", arrange: func(h *harness) { h.git.cleanByDir = map[string]bool{h.sourceD: false} },
			want: []string{"uncommitted changes"}},
		{name: "a commit nobody declared dropped", arrange: func(h *harness) { h.git.losesCommits = map[string]bool{"commit 2": true} },
			want: []string{"1 commit(s) of feature are gone", "commit 2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h, r, p := handedOver(t, commits(3))
			tt.arrange(h)

			// Act.
			left, err := r.rebaseShortfall(context.Background(), p, "master")

			// Assert.
			if err != nil {
				t.Fatalf("rebaseShortfall: %v", err)
			}
			if (left != nil) != (len(tt.want) > 0) || left != nil && left.standing != tt.wantStanding {
				t.Fatalf("rebaseShortfall = %+v, want one saying %q, standing %v", left, tt.want, tt.wantStanding)
			}
			for _, want := range tt.want {
				if !strings.Contains(left.what, want) {
					t.Fatalf("rebaseShortfall says %q, want %q in it", left.what, want)
				}
			}
		})
	}
}

func TestRebaseShortfallThatCannotReadTheRebaseFails(t *testing.T) {
	// Arrange.
	h, r, p := handedOver(t, commits(1))
	h.git.pendingErr = errors.New("unreadable")

	// Act.
	left, err := r.rebaseShortfall(context.Background(), p, "master")

	// Assert.
	if left != nil || !errors.Is(err, h.git.pendingErr) {
		t.Fatalf("rebaseShortfall = (%+v, %v), want the failure", left, err)
	}
}

func TestLostCommits(t *testing.T) {
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	twice := []gitclient.Commit{{SHA: "aaaaaaa1", Author: "x", Subject: "same", At: at}, {SHA: "aaaaaaa2", Author: "x", Subject: "same", At: at}}
	tests := []struct {
		name    string
		commits []gitclient.Commit
		now     []gitclient.Commit
		arrange func(h *harness, r *run)
		want    []int
	}{
		{name: "none, all replayed under new ids", commits: twice, now: []gitclient.Commit{{SHA: "b1", Author: "x", Subject: "same", At: at.In(time.FixedZone("z", 3600))}, {SHA: "b2", Author: "x", Subject: "same", At: at}}},
		{name: "one of two alike", commits: twice, now: []gitclient.Commit{{SHA: "b1", Author: "x", Subject: "same", At: at}}, want: []int{1}},
		{name: "one the queue itself replayed", commits: twice, now: []gitclient.Commit{{SHA: "b1", Author: "y", Subject: "else", At: at}}, want: []int{1},
			arrange: func(_ *harness, r *run) { r.handedFrom = 1 }},
		{name: "one declared dropped", commits: twice, now: []gitclient.Commit{{SHA: "b1", Author: "x", Subject: "same", At: at}},
			arrange: func(h *harness, _ *run) {
				if err := h.db.DeclareDroppedCommit(context.Background(), h.repoKey(), theWorkspace, "aaaaaaa2", "a repeat"); err != nil {
					panic(err)
				}
			}},
		{name: "a branch declared already landed whole", commits: twice, now: []gitclient.Commit{{SHA: "b1", Subject: "else"}},
			arrange: func(h *harness, _ *run) { h.db.queues[h.repoKey()][0].Resolved.AlreadyLanded = "under other commits" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h, r, p := handedOver(t, tt.commits)
			h.git.between = tt.now
			if tt.arrange != nil {
				tt.arrange(h, r)
			}

			// Act.
			got, err := r.lostCommits(context.Background(), p)

			// Assert.
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("lostCommits = (%v, %v), want %v", got, err, tt.want)
			}
		})
	}
}

func TestAnUnfinishedRebaseIsToldToItsSessionThenFailsTheMerge(t *testing.T) {
	tests := []struct {
		name         string
		arrange      func(h *harness)
		wantTold     string
		wantRestored bool
	}{
		{name: "never continued", arrange: func(h *harness) { h.git.notContinued = MaxConflictAttempts }, wantTold: "it was not continued"},
		{name: "abandoned every time", arrange: func(h *harness) { h.git.abandoned = true }, wantTold: "The rebase was abandoned", wantRestored: true},
		{name: "always missing a commit", arrange: func(h *harness) { h.git.losesCommits = map[string]bool{"commit 2": true} }, wantTold: "are gone from it", wantRestored: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			landing(h, 2)
			h.git.between = commits(2)
			h.git.rebaseConflicts[1] = []string{"a.go"}
			tt.arrange(h)

			// Act.
			admitted(t, h)

			// Assert.
			if got := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR); got != MaxConflictAttempts {
				t.Fatalf("conflict briefs = %d, want %d in all", got, MaxConflictAttempts)
			}
			var told []string
			for i, name := range h.briefNames {
				if name == BriefConflictResolve {
					told = append(told, h.briefValues[i]["state"])
				}
			}
			if !strings.Contains(told[0], "CONFLICTED in: a.go") || !strings.Contains(told[1], tt.wantTold) || !strings.Contains(told[2], "attempt 3 of 3") {
				t.Fatalf("the briefs said %q, want the conflict, then %q, then the last attempt", told, tt.wantTold)
			}
			if got := h.footer.last(); got.State != StateFailed || got.FailedArea != "conflicts" {
				t.Fatalf("facts = %+v, want the merge failed in conflicts", got)
			}
			if restored := len(h.git.restoredHeads) > 0; restored != tt.wantRestored {
				t.Fatalf("restored %v, want the branch put back %v", h.git.restoredHeads, tt.wantRestored)
			}
		})
	}
}

func TestAFirstConflictsBriefListsTheCommitsStillToCome(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	landing(h, 3)
	h.git.between = commits(3)
	h.git.rebaseConflicts[2] = []string{"a.go"}

	// Act.
	admitted(t, h)

	// Assert.
	at := slices.Index(h.briefNames, BriefConflictResolve)
	values := h.briefValues[at]
	if !strings.Contains(values["state"], "commit 2 of 3") || !strings.Contains(values["commits_to_come"], "commit 3 of 3") || strings.Contains(values["commits_to_come"], "commit 1 of 3") {
		t.Fatalf("the brief = %+v, want the commit it stopped on and the one after it", values)
	}
	if values["continue_command"] != gitclient.ContinueCommand {
		t.Fatalf("continue_command = %q, want git's own", values["continue_command"])
	}
}

func TestARebaseThatCannotBeHandedOverFailsTheMerge(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	landing(h, 1)
	h.git.rebaseConflicts[1] = []string{"a.go"}
	h.git.handOverErr = errors.New("the todo list is gone")

	// Act.
	admitted(t, h)

	// Assert.
	if got := h.footer.last(); got.State != StateFailed || got.FailedArea != "other" {
		t.Fatalf("facts = %+v, want the merge failed in other", got)
	}
	if n := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR); n != 0 {
		t.Fatalf("conflict briefs = %d, want none", n)
	}
}

func TestUndoRebaseLeavesAWorktreeWithAnotherBranchAlone(t *testing.T) {
	// Arrange.
	h, r, p := handedOver(t, commits(1))
	h.git.branches[h.sourceD] = "other"

	// Act.
	after, err := r.undoRebase(context.Background(), p)

	// Assert.
	if err != nil || !strings.Contains(after, `"other" checked out`) || len(h.git.restoredHeads) != 0 {
		t.Fatalf("undoRebase = (%q, %v) restoring %v, want nothing moved", after, err, h.git.restoredHeads)
	}
}

func TestARebaseIsDrawnAsItsSessionMovesIt(t *testing.T) {
	// Arrange.
	h, r, p := handedOver(t, commits(3))
	h.git.rebaseMoves, h.git.movePending = make(chan error), make(chan int, 2)
	h.git.handed = true
	h.git.movePending <- 1
	h.git.movePending <- 1

	// Act: the second move is taken once the first is drawn.
	_, err := r.followingRebase(context.Background(), p, func() (promptstate.TurnClose, error) {
		h.git.rebaseMoves <- nil
		h.git.rebaseMoves <- nil
		return promptstate.CloseCompleted, nil
	})

	// Assert.
	if err != nil || p.done != 1 {
		t.Fatalf("followingRebase = %v with %d commits replayed, want 1", err, p.done)
	}
	if !r.rebasing.Commits[0].Span.settled() || r.rebasing.Commits[1].Span.settled() {
		t.Fatalf("commits = %+v, want the first alone on the tip", r.rebasing.Commits)
	}
}

func TestAFollowThatFailsIsRecordedAndTheTurnIsStillAwaited(t *testing.T) {
	failure := errors.New("no watch")
	tests := []struct {
		name string
		text string
		act  func(h *harness)
		wait func(h *harness)
	}{
		{name: "it cannot begin", text: "could not follow the rebase", act: func(h *harness) { h.git.followErr = failure }, wait: func(*harness) {}},
		{name: "it ends", text: "could not read how far", act: func(h *harness) { h.git.rebaseMoves = make(chan error) },
			wait: func(h *harness) { h.git.rebaseMoves <- failure }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h, r, p := handedOver(t, commits(1))
			tt.act(h)

			// Act.
			close, err := r.followingRebase(context.Background(), p, func() (promptstate.TurnClose, error) { tt.wait(h); return promptstate.CloseCompleted, nil })

			// Assert.
			if err != nil || close != promptstate.CloseCompleted {
				t.Fatalf("followingRebase = (%v, %v), want the turn's own end", close, err)
			}
			if !loggedLike(h, logLike{level: dlog.LevelError, op: opConflicts, text: tt.text}) {
				t.Fatalf("no ERROR record %q", tt.text)
			}
		})
	}
}
