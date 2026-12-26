package merge

import (
	"context"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

func TestABatchIsTestedOnceLandsAtOnceAndDeploysOnce(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	b.chooses(t, "beta alpha")

	// Act
	b.settle(t)

	// Assert
	if b.gates() != 1 || b.runner.ran(b.dirs["ws-alpha"]) != 1 {
		t.Fatalf("%d test runs, want one, in the last merge's worktree", b.gates())
	}
	if len(b.git.landings) != 1 || b.git.tree("master") != "alpha1+base+beta1" {
		t.Fatalf("the main branch moved %d times to hold %s; want once, to hold both", len(b.git.landings), b.git.tree("master"))
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) || b.h.rollout.fired > 1 || len(b.h.hooks.runs) != 1 {
		t.Fatalf("landings %v with %d deploys, want each merge's own landing and one deploy", got, len(b.h.hooks.runs))
	}
	if got := b.line(); !slices.Equal(got, []string{"gamma"}) {
		t.Fatalf("queue %v, want the landed merges closed and gamma waiting for the lead", got)
	}
}

func TestEachMergeOfABatchLandsAsAMergeOfItsOwn(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert: one merge commit each on the main branch's own line, tagged in order.
	head := b.git.ref("master")
	first := b.git.commits[head].parents[0]
	if own := b.git.commits[first].parents; len(own) != 2 || own[0] != "c001-base" || own[1] == "" {
		t.Fatalf("the main branch's first parent %s has parents %v, want alpha's own merge onto the old tip", first, own)
	}
	if got := b.git.createdTags; len(got) != 2 || got[0] != "0.4.8@"+first+": adds alpha." || got[1] != "0.4.9@"+head+": adds beta." {
		t.Fatalf("tags %v, want one version for each merge commit, in landing order", got)
	}
}

func TestTheRosterIsToldABatchsMergesLandedAsItLands(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert
	told := b.h.sidebar.lastQueueTold().Landed
	var got []ids.WorkspaceID
	for _, l := range told {
		got = append(got, l.Workspace)
	}
	if !slices.Equal(got, []ids.WorkspaceID{"ws-alpha", "ws-beta"}) || told[0].At.IsZero() || !told[0].At.Equal(told[1].At) {
		t.Fatalf("the roster was told %v landed, want both at one instant", told)
	}
}

func TestTheRosterIsToldTheQueuesMediators(t *testing.T) {
	// Arrange
	b := batching(t, "alpha")
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Mediators = []ids.WorkspaceID{"mediator-landed", "mediator-next"} })

	// Act
	b.h.o.publishRosterQueue(context.Background(), scopedKey(b.h))

	// Assert
	if got := b.h.sidebar.lastQueueTold().Mediators; !slices.Equal(got, []ids.WorkspaceID{"mediator-landed", "mediator-next"}) {
		t.Fatalf("the roster was told the mediators %v, want every one the queue still holds", got)
	}
}

func TestAConflictInABatchIsItsOwnWorkspacesToResolve(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	b.git.conflict("beta1", "alpha1", "lisp/a.el")
	b.git.conflict("gamma1", "beta1", "lisp/b.el")
	b.chooses(t, "alpha beta gamma")

	// Act
	b.settle(t)

	// Assert: each conflict went to its own merge's workspace, one after another.
	var asked []ids.WorkspaceID
	for _, sub := range b.h.queue.submissions {
		if sub.Origin.String() == conflictRepairOrigin {
			asked = append(asked, sub.WS)
			if !strings.HasPrefix(submittedText(sub), BriefConflictResolve) {
				t.Fatalf("%s was prompted %q, want the ordinary conflict brief", sub.WS, submittedText(sub))
			}
		}
	}
	if !slices.Equal(asked, []ids.WorkspaceID{"ws-beta", "ws-gamma"}) {
		t.Fatalf("the conflicts went to %v, want beta's then gamma's own workspace", asked)
	}
	if got := b.briefs(); !slices.Equal(got, []string{BriefBatchChoose}) {
		t.Fatalf("the lead and the mediator were briefed %v, want no repair", got)
	}
	if values := b.lastBrief(t, BriefConflictResolve); values["worktree_dir"] != b.dirs["ws-gamma"] {
		t.Fatalf("brief values %v, want gamma's worktree", values)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("landed %v, want all once resolved", got)
	}
}

func TestABatchWithNoMergeBehindItFixesItsTestsAtTheHead(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.repairs = "beta"
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert
	if got := b.briefs(); !slices.Equal(got, []string{BriefBatchChoose, BriefBatchRepair}) {
		t.Fatalf("briefs %v, want the failing tests handed over", got)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) || b.gates() != 2 || b.git.tree("master") != "alpha1+base+beta1+fix" {
		t.Fatalf("landed %v holding %s after %d test runs, want both with the fix after two", got, b.git.tree("master"), b.gates())
	}
	b.promptedOwn(t)
}

func TestTheNextBatchRunsWhileAFailedOnesTestsAreFixed(t *testing.T) {
	// Arrange: alpha and beta fail their tests with gamma and delta behind them.
	b := batching(t, "alpha", "beta", "gamma", "delta")
	b.repairs = "beta"
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	b.chooses(t, "alpha beta", "gamma")

	// Act: the batch the lead chooses next lands before the failed one is fixed.
	b.settle(t)
	between := b.mode(t)
	landedFirst := b.landed(t)
	b.fixed(t, "beta")
	b.settle(t)

	// Assert
	if len(between.Repairing) != 1 || between.Repairing[0].Mediator != "mediator-batch-1" || !slices.Equal(landedFirst, []string{"gamma"}) {
		t.Fatalf("landed %v with mode %+v, want gamma landed while the first batch's mediator repairs it", landedFirst, between)
	}
	if len(b.git.landings) != 2 || b.git.tree(b.git.landings[0]) != "base+gamma1" {
		t.Fatalf("landings %v, the first holding %s; want the batch that ran meanwhile first, and the fixed one", b.git.landings, b.git.tree(b.git.landings[0]))
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "gamma"}) || b.git.tree("master") != "alpha1+base+beta1+fix+gamma1" {
		t.Fatalf("landed %v holding %s, want the fixed batch next, ahead of any new one", got, b.git.tree("master"))
	}
	if n := b.prompts("mediator-batch-1", fixOrigin); n != 1 {
		t.Fatalf("the failed batch's mediator was handed %d repairs, want one", n)
	}
	b.promptedOwn(t)
}

func TestAFixedBatchTakesTheHeadFromOneThatHasNotBegunItsTests(t *testing.T) {
	tests := []struct {
		name string
		// fixedAt returns the fixed batch to the line once gamma and delta, the
		// batch chosen meanwhile, stand where the case says.
		fixedAt func(t *testing.T, b *batched)
	}{
		{name: "before its first merge is brought in", fixedAt: func(t *testing.T, b *batched) {
			b.acts[BriefBatchRepair] = []func(){b.choose(t, "gamma delta")}
			b.fixed(t, "beta")
		}},
		{name: "as its last merge is about to be tested", fixedAt: func(t *testing.T, b *batched) {
			// beta's repair ends while delta's workspace resolves its conflict with gamma.
			b.git.conflict("delta1", "gamma1", "x.go")
			b.acts[BriefConflictResolve] = []func(){func() { b.fixed(t, "beta") }, func() {}}
			b.choose(t, "gamma delta")()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta", "gamma", "delta")
			b.repairs = "beta"
			b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
			b.chooses(t, "alpha beta")
			b.settle(t)

			// Act
			tt.fixedAt(t, b)
			b.settle(t)

			// Assert
			if len(b.git.landings) != 2 || b.git.tree(b.git.landings[0]) != "alpha1+base+beta1+fix" {
				t.Fatalf("landings %v, the first holding %s; want the fixed batch first", b.git.landings, b.git.tree(b.git.landings[0]))
			}
			if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "delta", "gamma"}) {
				t.Fatalf("landed %v, want the batch that gave way next", got)
			}
			if b.gates() != 3 {
				t.Fatalf("%d test runs, want the failed one, the fixed batch's and one of the batch that gave way", b.gates())
			}
			if got := b.briefs(); got[len(got)-1] == BriefBatchChoose {
				t.Fatalf("briefs %v, want no batch chosen anew", got)
			}
			b.promptedOwn(t)
		})
	}
}

func TestABatchUnderTestIsClosedToMoreMerges(t *testing.T) {
	// Arrange: the batch's tests fail, and its repair waits for the case to run it.
	b := batching(t, "alpha", "beta")
	b.repairs = "alpha"
	b.runner.script(b.dirs["ws-alpha"], failingSuiteRun)
	b.chooses(t, "alpha")

	// Act
	b.settle(t)

	// Assert
	mode := b.mode(t)
	if batch := mode.BatchOf("ws-alpha"); batch == nil || !batch.Tested {
		t.Fatalf("batch %+v, want one whose tests are recorded as begun", batch)
	}
}

func TestTakesOver(t *testing.T) {
	batch := func(name string, repaired bool) mergestate.QueueBatch {
		return mergestate.QueueBatch{Repaired: repaired, Members: []mergestate.BatchMember{{Workspace: ids.WorkspaceID("ws-" + name), Name: name}}}
	}
	fresh, repaired, passed := batch("head", false), batch("head", true), batch("head", false)
	passed.Passed = &mergestate.BatchPass{}
	line := func(state mergestate.MergeQueueState) []mergestate.MergeQueueEntry {
		return []mergestate.MergeQueueEntry{{Workspace: "ws-head"}, {Workspace: "ws-a", State: state}}
	}
	tests := []struct {
		name    string
		mode    mergestate.QueueBatching
		entries []mergestate.MergeQueueEntry
		want    int
	}{
		{name: "a fixed one takes it", mode: mergestate.QueueBatching{Batch: &fresh, Repairing: []mergestate.QueueBatch{batch("a", true)}}, entries: line(mergestate.MergeQueued), want: 0},
		{name: "behind one that gave way", mode: mergestate.QueueBatching{Batch: &fresh, Repairing: []mergestate.QueueBatch{batch("b", false), batch("a", true)}}, entries: line(mergestate.MergeQueued), want: 1},
		{name: "one still repaired does not", mode: mergestate.QueueBatching{Batch: &fresh, Repairing: []mergestate.QueueBatch{batch("a", true)}}, entries: line(mergestate.MergeRemediating), want: -1},
		{name: "one that gave way does not", mode: mergestate.QueueBatching{Batch: &fresh, Repairing: []mergestate.QueueBatch{batch("a", false)}}, entries: line(mergestate.MergeQueued), want: -1},
		{name: "one whose merges all left does not", mode: mergestate.QueueBatching{Batch: &fresh, Repairing: []mergestate.QueueBatch{batch("a", true)}}, entries: nil, want: -1},
		{name: "a repaired head never gives way", mode: mergestate.QueueBatching{Batch: &repaired, Repairing: []mergestate.QueueBatch{batch("a", true)}}, entries: line(mergestate.MergeQueued), want: -1},
		{name: "a head whose tests passed never gives way", mode: mergestate.QueueBatching{Batch: &passed, Repairing: []mergestate.QueueBatch{batch("a", true)}}, entries: line(mergestate.MergeQueued), want: -1},
		{name: "no batch at the head", mode: mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{batch("a", true)}}, entries: line(mergestate.MergeQueued), want: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := takesOver(tt.mode, tt.entries)

			// Assert
			if got != tt.want {
				t.Fatalf("takesOver = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestABatchThatCannotBeRepairedLeavesItsMergesInLineAndIsToldToTheLead(t *testing.T) {
	// Arrange: every test run fails.
	b := batching(t, "alpha", "beta")
	b.repairs = "beta"
	for range MaxFixAttempts + 1 {
		b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	}
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert
	got := b.line()
	slices.Sort(got)
	if !slices.Equal(got, []string{"alpha", "beta"}) || len(b.landed(t)) != 0 {
		t.Fatalf("queue %v with %v landed, want both merges still in line", got, b.landed(t))
	}
	if n := b.prompts("mediator-batch-1", fixOrigin); n != MaxFixAttempts {
		t.Fatalf("%d repairs, want %d", n, MaxFixAttempts)
	}
	if ended := b.lastBrief(t, BriefBatchChoose)["ended"]; !strings.HasPrefix(ended, "alpha, beta: ") {
		t.Fatalf("the next request says %q ended, want the batch and why", ended)
	}
}

func TestABatchOfOneThatCannotBeRepairedFailsAsAnyMergeDoes(t *testing.T) {
	// Arrange
	b := batching(t, "alpha")
	b.repairs = "alpha"
	for range MaxFixAttempts + 1 {
		b.runner.script(b.dirs["ws-alpha"], failingSuiteRun)
	}
	b.chooses(t, "alpha")

	// Act
	b.settle(t)

	// Assert
	if got := b.line(); len(got) != 0 {
		t.Fatalf("queue %v, want the failed merge off it", got)
	}
	if mode := b.mode(t); mode.Batch != nil || mode.Request != nil {
		t.Fatalf("mode %+v, want nothing left of the batch", mode)
	}
}

func TestABatchLandsOnlyWhatItsTestsRanOn(t *testing.T) {
	tests := []struct {
		name   string
		change func(b *batched)
		want   []string
		holds  string
	}{
		{name: "the main branch moved", change: func(b *batched) { b.git.commitOn("master", "m1") },
			want: []string{"alpha", "beta"}, holds: "alpha1+base+beta1+m1"},
		{name: "an earlier merge's branch got a commit", change: func(b *batched) { b.git.commitOn("alpha", "alpha2") },
			want: []string{"alpha", "beta"}, holds: "alpha1+alpha2+base+beta1"},
		{name: "an earlier merge left the queue", want: []string{"beta"}, holds: "base+beta1",
			change: func(b *batched) {
				if err := b.h.o.dequeue(context.Background(), "ws-alpha", CauseUserDequeue); err != nil {
					b.h.t.Errorf("Dequeue: %v", err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: it changes while the tests run.
			b := batching(t, "alpha", "beta")
			b.chooses(t, "alpha beta")
			entered, release := b.runner.hold(b.dirs["ws-beta"])
			b.round()
			b.promote(t)
			done := admitAsync(b.h, context.Background())
			receiveWithin(t, entered, "the batch's tests starting")

			// Act
			tt.change(b)
			close(release)
			if err := receiveWithin(t, done, "the batch's last merge ending its pass"); err != nil {
				t.Fatal(err)
			}
			b.settle(t)

			// Assert
			if got := b.landed(t); !slices.Equal(got, tt.want) || b.git.tree("master") != tt.holds || b.gates() != 2 {
				t.Fatalf("landed %v holding %s after %d test runs, want %v holding %s after two", got, b.git.tree("master"), b.gates(), tt.want, tt.holds)
			}
		})
	}
}

func TestAMergeLeftStandingOnOneThatNeverLandedLandsItsOwnWorkAlone(t *testing.T) {
	// Arrange: beta was rebased onto alpha in a batch, and alpha left.
	b := batching(t, "alpha", "beta")
	b.git.conflict("beta1", "alpha1", "x.go")
	b.chooses(t, "alpha beta")
	entered, release := b.runner.hold(b.dirs["ws-beta"])
	b.round()
	b.promote(t)
	done := admitAsync(b.h, context.Background())
	receiveWithin(t, entered, "the batch's tests starting")

	// Act
	if err := b.h.o.dequeue(context.Background(), "ws-alpha", CauseUserDequeue); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := receiveWithin(t, done, "beta ending its pass"); err != nil {
		t.Fatal(err)
	}
	b.settle(t)

	// Assert
	if got := b.git.tree("master"); got != "base+beta1" {
		t.Fatalf("the main branch holds %s, want none of alpha's work", got)
	}
	if bases := b.mode(t).Bases; len(bases) != 0 {
		t.Fatalf("bases %v kept once beta landed", bases)
	}
}

func TestAPausedQueueHoldsItsBatchAndAResumeLandsIt(t *testing.T) {
	// Arrange: the queue is paused before the last merge runs.
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")
	b.round()
	b.promote(t)
	scope := RepositoryScope{ID: theRepository}
	if err := b.h.db.SetMergeQueuePaused(context.Background(), scopedKey(b.h), &mergestate.MergeQueuePause{}); err != nil {
		t.Fatal(err)
	}
	b.settle(t)
	if len(b.landed(t)) != 0 || b.gates() != 0 {
		t.Fatalf("landed %v after %d test runs under a pause", b.landed(t), b.gates())
	}

	// Act
	err := b.h.o.Unpause(context.Background(), &scope)
	b.settle(t)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := b.landed(t); len(got) != 2 || b.gates() != 1 || len(b.briefs()) != 1 {
		t.Fatalf("landed %v after %d test runs and briefs %v, want the batch gone on with", got, b.gates(), b.briefs())
	}
}

func TestBatchingTurnedOffLeavesABatchsMergesToLandOnTheirOwn(t *testing.T) {
	// Arrange: beta stands rebased on alpha, whose merge is not on main.
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")
	b.round()
	b.promote(t)

	// Act
	err := b.h.o.SetBatching(context.Background(), RepositoryScope{ID: theRepository}, false)
	b.settle(t)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) || b.gates() != 2 || len(b.git.landings) != 2 {
		t.Fatalf("landed %v after %d test runs in %d landings, want each on its own", got, b.gates(), len(b.git.landings))
	}
}

// batchLandingHeldAt is a batch of alpha and beta whose last merge's landing is
// parked in its next git CALL until release closes. DONE answers how that
// merge's pass ended.
func batchLandingHeldAt(t *testing.T, call string) (b *batched, release chan struct{}, done <-chan error) {
	t.Helper()
	b = batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")
	entered, release := b.git.hold(call)
	b.round()
	b.promote(t)
	done = admitAsync(b.h, context.Background())
	receiveWithin(t, entered, "the batch's "+call)
	return b, release, done
}

// batchLandingCalls are the git commands of a batch's landing: the one move of
// the target, and the first of its merges' version tags.
var batchLandingCalls = []string{"fast_forward", "create_annotated_tag"}

func TestABatchCutByTheDaemonsExitIsLandedWholeByTheNext(t *testing.T) {
	tests := []struct {
		name, call string
		// written is another writer holding the checkout through the resume.
		written bool
		tags    []string
	}{
		{name: "cut as the target moves", call: "fast_forward", tags: []string{"0.4.8 alpha", "0.4.9 beta"}},
		{name: "cut at its first tag", call: "create_annotated_tag", tags: []string{"0.4.8 alpha", "0.4.9 beta"}},
		{name: "cut as the target moves, resumed under another writer", call: "fast_forward", written: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the exit waits for the git in flight and refuses the rest.
			b, release, done := batchLandingHeldAt(t, tt.call)
			b.h.o.onGitStopWait = func() { close(release) }
			b.h.o.Drain(context.Background())
			if err := receiveWithin(t, done, "the cut merge's pass"); err != nil {
				t.Logf("the cut merge ended on: %v", err)
			}
			writeCheckout(t, b.h, scopedKey(b.h)).LetGo()
			b.h.restart(t)
			b.wire(b.h.o)
			b.h.outlived(mainCheckoutWait)
			if tt.written {
				writeCheckout(t, b.h, scopedKey(b.h))
			}

			// Act
			if err := b.h.o.Recover(context.Background(), provenLast(t)); err != nil {
				t.Fatalf("Recover: %v", err)
			}
			b.settle(t)

			// Assert: every merge of it has its landing, and its version unless the
			// checkout was held, the target moved once and one deploy ran.
			head := b.git.ref("master")
			first := b.git.commits[head].parents[0]
			if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) || len(b.git.landings) != 1 || b.gates() != 1 || len(b.line()) != 0 || len(b.h.hooks.runs) != 1 {
				t.Fatalf("landed %v in %d moves after %d test runs with %d deploys, leaving %v; want both, in one move, tested and deployed once", got, len(b.git.landings), b.gates(), len(b.h.hooks.runs), b.line())
			}
			made := map[string]string{"0.4.8 alpha": "0.4.8@" + first + ": adds alpha.", "0.4.9 beta": "0.4.9@" + head + ": adds beta."}
			var want []string
			for _, tag := range tt.tags {
				want = append(want, made[tag])
			}
			if got := b.git.createdTags; !slices.Equal(got, want) {
				t.Fatalf("tags %v, want %v: one for each merge commit, in landing order", got, want)
			}
		})
	}
}
