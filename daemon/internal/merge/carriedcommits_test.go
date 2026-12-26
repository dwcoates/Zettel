package merge

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// replayedLast answers the patches the last rebase started of merge NAME replays.
func (b *batched) replayedLast(name string) []string {
	starts := b.git.starts[b.dirs[ids.WorkspaceID("ws-"+name)]]
	if len(starts) == 0 {
		return nil
	}
	var out []string
	for _, sha := range starts[len(starts)-1] {
		out = append(out, b.git.commits[sha].patch)
	}
	return out
}

// conflictsAsked answers whose sessions were handed a conflict, in order.
func (b *batched) conflictsAsked() []ids.WorkspaceID {
	var asked []ids.WorkspaceID
	for _, sub := range b.h.queue.submissions {
		if sub.Origin.String() == conflictRepairOrigin {
			asked = append(asked, sub.WS)
		}
	}
	return asked
}

func TestAConflictInACommitABatchBroughtAlreadyIsMetOnce(t *testing.T) {
	// Arrange: beta was cut from alpha, whose commit conflicts with zero's.
	b := batching(t, "zero", "alpha", "beta")
	b.git.stack("beta", "alpha", "beta1")
	b.git.conflict("alpha1", "zero1", "x.go")
	b.chooses(t, "zero alpha beta")

	// Act
	b.settle(t)

	// Assert
	if asked := b.conflictsAsked(); !slices.Equal(asked, []ids.WorkspaceID{"ws-alpha"}) {
		t.Fatalf("the conflict went to %v, want alpha's workspace alone", asked)
	}
	if got := b.replayedLast("beta"); !slices.Equal(got, []string{"beta1"}) {
		t.Fatalf("beta's rebase replayed %v, want its own commit alone", got)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "zero"}) || b.git.tree("master") != "alpha1+base+beta1+zero1" {
		t.Fatalf("landed %v, the main branch holds %s; want all three", got, b.git.tree("master"))
	}
}

func TestACommitLeftOutComesBackWhenTheMergeThatBroughtItLeaves(t *testing.T) {
	// Arrange: beta left out alpha's commit, and alpha leaves the batch.
	b := batching(t, "alpha", "beta")
	b.git.commitOn("master", "moved")
	b.git.stack("beta", "alpha", "beta1")
	b.chooses(t, "alpha beta")
	entered, release := b.runner.hold(b.dirs["ws-beta"])
	b.round()
	b.promote(t)
	done := admitAsync(b.h, context.Background())
	receiveWithin(t, entered, "the batch's tests starting")
	if got := b.replayedLast("beta"); !slices.Equal(got, []string{"beta1"}) {
		t.Fatalf("beta's first rebase replayed %v, want its own commit alone", got)
	}

	// Act
	if err := b.h.o.dequeue(context.Background(), "ws-alpha", CauseUserDequeue); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := receiveWithin(t, done, "beta ending its pass"); err != nil {
		t.Fatal(err)
	}
	b.settle(t)

	// Assert: beta's branch was built on alpha's commit, and brings it itself.
	if got := b.replayedLast("beta"); !slices.Equal(got, []string{"alpha1", "beta1"}) {
		t.Fatalf("beta's last rebase replayed %v, want what was left out, then its own", got)
	}
	if got := b.git.tree("master"); got != "alpha1+base+beta1+moved" {
		t.Fatalf("the main branch holds %s, want beta whole", got)
	}
}

func TestABranchCutFromAMergeThatLandedLeavesItsCommitsOut(t *testing.T) {
	// Arrange: beta stays in line while alpha, which it was cut from, lands.
	b := batching(t, "alpha", "beta")
	b.git.commitOn("master", "moved")
	b.git.stack("beta", "alpha", "beta1")
	b.chooses(t, "alpha", "beta")

	// Act
	b.settle(t)

	// Assert
	if got := b.replayedLast("beta"); !slices.Equal(got, []string{"beta1"}) {
		t.Fatalf("beta's rebase replayed %v, want its own commit alone", got)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("landed %v, want both", got)
	}
}

// carriedRun is a run of beta, cut from alpha's one commit, whose queue remembers that
// alpha was rebased onto master's new tip, where "carrying" stands; "without" is that
// tip before alpha.
func carriedRun(t *testing.T) (*batched, *run) {
	t.Helper()
	b := batching(t, "alpha", "beta")
	b.git.commitOn("master", "moved")
	b.git.stack("beta", "alpha", "beta1")
	b.git.stack("without", "master")
	b.git.stack("carrying", "master", "alpha1")
	r := ledgeredRun(t, b.h)
	r.ws, r.subject.dir, r.subject.branch = "ws-beta", b.dirs["ws-beta"], "beta"
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Rebased = []mergestate.RebasedMerge{{Workspace: "ws-alpha", Heads: []string{b.git.ref("alpha")}, Now: b.git.ref("carrying")}}
	})
	return b, r
}

// patches names the commits of OWN by the patches they carry.
func (own ownCommits) patches() string {
	var out []string
	for _, c := range own.commits {
		out = append(out, c.Subject)
	}
	return strings.Join(out, " ")
}

func TestCommitsToReplay(t *testing.T) {
	left := func(b *batched) mergestate.LeftOut {
		return mergestate.LeftOut{Of: b.git.ref("alpha"), From: b.git.ref("beta")}
	}
	// moved puts beta where a rebase that left alpha's commit out put it.
	moved := func(b *batched) { b.git.stack("beta", "carrying", "beta1") }
	base := func(t *testing.T, b *batched, base mergestate.BatchBase) {
		b.setMode(t, func(m *mergestate.QueueBatching) { m.Bases = map[ids.WorkspaceID]mergestate.BatchBase{"ws-beta": base} })
	}
	for name, tc := range map[string]struct {
		onto    string
		arrange func(t *testing.T, b *batched, r *run)
		want    string
		planned bool
	}{
		"onto a tip carrying the rebased merge": {onto: "carrying", want: "beta1", planned: true},
		"onto a tip without it":                 {onto: "without", want: "alpha1 beta1"},
		"the head it stood at is gone from the repository": {onto: "carrying", want: "alpha1 beta1", arrange: func(t *testing.T, b *batched, _ *run) {
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Rebased[0].Heads = []string{"gone"} })
		}},
		"its rebased commits are gone from the repository": {onto: "carrying", want: "alpha1 beta1", arrange: func(t *testing.T, b *batched, _ *run) {
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Rebased[0].Now = "gone" })
		}},
		"the record is the branch's own": {onto: "carrying", want: "alpha1 beta1", arrange: func(t *testing.T, b *batched, _ *run) {
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Rebased[0].Workspace = "ws-beta" })
		}},
		"every commit is brought already": {onto: "carrying", want: "alpha1", arrange: func(_ *testing.T, b *batched, _ *run) {
			b.git.stack("beta", "alpha")
		}},
		"left out before, onto a tip without the merge": {onto: "without", want: "alpha1 beta1", planned: true, arrange: func(t *testing.T, b *batched, r *run) {
			base(t, b, mergestate.BatchBase{Next: b.git.ref("carrying"), LeftOut: []mergestate.LeftOut{left(b)}})
			moved(b)
			r.settledOn(b.git.ref("carrying"))
		}},
		"left out by a rebase cut after it moved the branch": {onto: "without", want: "alpha1 beta1", planned: true, arrange: func(t *testing.T, b *batched, r *run) {
			base(t, b, mergestate.BatchBase{Next: b.git.ref("carrying"), Plan: &mergestate.RebasePlan{Head: b.git.ref("beta"), LeftOut: []mergestate.LeftOut{left(b)}}})
			moved(b)
			r.settledOn(b.git.ref("carrying"))
		}},
		"planned by a rebase cut before it moved the branch": {onto: "without", want: "alpha1 beta1", arrange: func(t *testing.T, b *batched, _ *run) {
			base(t, b, mergestate.BatchBase{Next: b.git.ref("carrying"), Plan: &mergestate.RebasePlan{Head: b.git.ref("beta"), LeftOut: []mergestate.LeftOut{left(b)}}})
		}},
		"left out before, onto a tip that still carries the merge": {onto: "carrying", want: "beta1", planned: true, arrange: func(t *testing.T, b *batched, _ *run) {
			base(t, b, mergestate.BatchBase{LeftOut: []mergestate.LeftOut{left(b)}})
			b.git.stack("beta", "without", "beta1")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			b, r := carriedRun(t)
			if tc.arrange != nil {
				tc.arrange(t, b, r)
			}

			// Act
			own, err := r.commitsToReplay(context.Background(), b.git.ref(tc.onto), b.git.ref("beta"))

			// Assert
			if err != nil {
				t.Fatalf("commitsToReplay: %v", err)
			}
			if got := own.patches(); got != tc.want || (own.plan != nil) != tc.planned {
				t.Fatalf("replays %q, plan %+v; want %q, planned %v", got, own.plan, tc.want, tc.planned)
			}
			if own.plan != nil && !slices.Equal(own.plan.Commits, shasOf(own.commits)) {
				t.Fatalf("plan %v, want the commits replayed %v", own.plan.Commits, shasOf(own.commits))
			}
		})
	}
}

func TestARebaseBegunIsContinuedWithTheCommitsItBeganWith(t *testing.T) {
	// Arrange: beta's rebase began without alpha's commit, and alpha was rebased again.
	b, r := carriedRun(t)
	tip, head := b.git.ref("carrying"), b.git.ref("beta")
	began, err := r.commitsToReplay(context.Background(), tip, head)
	if err != nil {
		t.Fatal(err)
	}
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Bases = map[ids.WorkspaceID]mergestate.BatchBase{"ws-beta": {Next: tip, Plan: began.plan}}
		m.Rebased[0].Now = b.git.ref("beta")
	})

	// Act
	own, err := r.commitsReplayed(context.Background(), tip, head)

	// Assert
	if err != nil || own.patches() != "beta1" || !reflect.DeepEqual(own.plan, began.plan) {
		t.Fatalf("replays %q, plan %+v, %v; want what it began with, %+v", own.patches(), own.plan, err, began.plan)
	}
}

func TestARebaseBegunWithNoPlanOfItsOwnReplaysEverythingTheBranchHeld(t *testing.T) {
	for name, plan := range map[string]*mergestate.RebasePlan{
		"no plan":                nil,
		"a plan of another head": {Head: "earlier", Commits: []string{"x"}},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			b, r := carriedRun(t)
			tip := b.git.ref("without")
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Bases = map[ids.WorkspaceID]mergestate.BatchBase{"ws-beta": {Next: tip, Plan: plan}}
			})

			// Act
			own, err := r.commitsReplayed(context.Background(), tip, b.git.ref("beta"))

			// Assert
			if err != nil || own.patches() != "alpha1 beta1" || own.plan != nil {
				t.Fatalf("replays %q, plan %+v, %v; want everything, unplanned", own.patches(), own.plan, err)
			}
		})
	}
}

func TestAPlanNamingACommitNothingHoldsIsRefused(t *testing.T) {
	// Arrange
	b, r := carriedRun(t)
	tip, head := b.git.ref("carrying"), b.git.ref("beta")
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Bases = map[ids.WorkspaceID]mergestate.BatchBase{"ws-beta": {Next: tip, Plan: &mergestate.RebasePlan{Head: head, Commits: []string{"gone"}}}}
	})

	// Act
	_, err := r.commitsReplayed(context.Background(), tip, head)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("commitsReplayed = %v, want the missing commit named", err)
	}
}

func TestLeftOutLine(t *testing.T) {
	for name, tc := range map[string]struct {
		own  ownCommits
		want string
	}{
		"nothing left out or restored": {ownCommits{}, ""},
		"some left out":                {ownCommits{skipped: 3}, "3 commit(s) left out: an earlier merge brings them already. "},
		"some restored":                {ownCommits{restored: 2}, "2 commit(s) left out before are replayed: no merge ahead brings them now."},
		"both": {ownCommits{skipped: 3, restored: 2}, "3 commit(s) left out: an earlier merge brings them already. " +
			"2 commit(s) left out before are replayed: no merge ahead brings them now."},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			r := ledgeredRun(t, newHarness(t))

			// Act and assert
			if got := r.leftOutLine(context.Background(), tc.own, "tip"); got != tc.want {
				t.Fatalf("line %q, want %q", got, tc.want)
			}
		})
	}
}
