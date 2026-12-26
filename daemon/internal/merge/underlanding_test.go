package merge

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
	frontendv1 "zettel/proto/frontend/v1"
)

// The instants lookingForLandings looks at beside the tabs' own: a gate's script
// at work, and a landing's rollout asked for.
const (
	atGate    = "gate"
	atRollout = "rollout"
)

// lookingForLandings has H ask whether a merge lands as each of its tabs is first
// drawn, at each run of its gate and as its rollout is asked for, and answers what
// it heard. Of several gates, one that heard yes is what is answered.
func lookingForLandings(h *harness) func() map[string]bool {
	var mu sync.Mutex
	heard := map[string]bool{}
	look := func(at string) {
		landing := h.o.AnyLanding()
		mu.Lock()
		defer mu.Unlock()
		if _, looked := heard[at]; !looked || at == atGate {
			heard[at] = heard[at] || landing
		}
	}
	h.feed.onUpsert = func(row *frontendv1.FeedRow) {
		if tab := row.GetMergeTab(); tab != nil {
			look(tabKindOf(tab))
		}
	}
	h.runner.before = func() { look(atGate) }
	h.rollout.onLanded = func() { look(atRollout) }
	return func() map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(heard)
	}
}

func TestARunLandsFromItsCommitUntilItsRolloutIsAskedFor(t *testing.T) {
	const landed = "abc123def4567"
	fresh := func(gate func(h *harness)) func(t *testing.T, h *harness) {
		return func(_ *testing.T, h *harness) {
			h.ownCheckout()
			h.git.changed = []string{"daemon/x.go"}
			h.landsCleanly(landed)
			gate(h)
		}
	}
	passes := func(h *harness) { h.gatePasses("daemon") }
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		act     func(t *testing.T, h *harness)
		// want is what each named instant heard.
		want map[string]bool
		// fails is whether the merge ends failed rather than merged.
		fails bool
	}{
		{name: "at its rebase and its gate it does not", arrange: fresh(passes), act: admitted,
			want: map[string]bool{TabRebasing: false, atGate: false}},
		{name: "in a fixing turn it does not", arrange: fresh(func(h *harness) { h.gateFails("daemon"); passes(h) }), act: admitted,
			want: map[string]bool{TabFixes: false, atGate: false}},
		{name: "from its commit to its rollout it does", arrange: fresh(passes), act: admitted,
			want: map[string]bool{TabCommitting: true, TabDeploy: true, atRollout: true}},
		{name: "a landing that fails is over", arrange: fresh(func(h *harness) {
			passes(h)
			h.git.fastForwardErr = errors.New("not a fast-forward")
		}), act: admitted, fails: true, want: map[string]bool{TabCommitting: true}},
		{name: "a deploy that fails is over", arrange: fresh(func(h *harness) {
			passes(h)
			h.hooks.exits[h.scriptAt(deployScript)] = 1
		}), act: admitted, fails: true, want: map[string]bool{TabCommitting: true, TabDeploy: true}},
		{name: "resumed with its target moved already it does", arrange: func(t *testing.T, h *harness) {
			interruptedAt(t, h, atCommit)
			h.git.refs["HEAD"] = mergeSHA
		}, act: resume, want: map[string]bool{TabCommitting: true}},
		{name: "resumed before its target moved it does", arrange: func(t *testing.T, h *harness) {
			interruptedAt(t, h, atCommit)
			h.git.refs["HEAD"], h.git.refs["feature"] = resumeTip, gatedHead
			h.landsCleanly("merge0000000002")
		}, act: resume, want: map[string]bool{TabCommitting: true}},
		{name: "resumed at its deploy it does", arrange: func(t *testing.T, h *harness) {
			interruptedAt(t, h, func(d *progressDoc) {
				atStep(TabDeploy, 1)(d)
				d.MergeCommit, d.Outcome = mergeSHA, landingRecordedForDeploy()
			})
			h.config.Deploy = forUsers(anyTarget(scriptHookOf(deployScript)))
		}, act: resume, want: map[string]bool{atRollout: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)
			heard := lookingForLandings(h)

			// Act
			tt.act(t, h)

			// Assert
			got := heard()
			for at, want := range tt.want {
				if landing, looked := got[at]; !looked || landing != want {
					t.Errorf("a landing at %q: %v (looked %v), want %v", at, landing, looked, want)
				}
			}
			if h.o.AnyLanding() {
				t.Error("a landing still stands once the run ended")
			}
			wantState := StateMerged
			if tt.fails {
				wantState = StateFailed
			}
			if facts := h.footer.last(); facts.State != wantState {
				t.Errorf("the merge ended %q, want %q", facts.State, wantState)
			}
		})
	}
}

func TestALandingIsSetAsideForTheTurnOfItsOwnPromptHook(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.ownCheckout()
	h.git.changed = []string{"daemon/x.go"}
	h.landsCleanly("abc123def4567")
	h.gatePasses("daemon")
	h.configurePromptHooks(nil, []string{"after"})
	h.briefs["after"] = nil
	heard := lookingForLandings(h)
	started, gate, inTurn := make(chan ids.TurnID, 1), make(chan struct{}), make(chan bool, 1)
	h.awaitStarted, h.awaitGate = started, gate
	go func() {
		<-started
		inTurn <- h.o.AnyLanding()
		close(gate)
	}()

	// Act
	admitted(t, h)

	// Assert
	select {
	case landing := <-inTurn:
		if landing {
			t.Error("a landing stood through its hook's turn")
		}
	default:
		t.Error("the hook's turn never ran")
	}
	if got := heard(); !got[TabCommitting] || !got[atRollout] || h.o.AnyLanding() {
		t.Errorf("landings heard %v and %v after, want one at the commit and at the rollout, none after", got, h.o.AnyLanding())
	}
}

func TestALandingTheDaemonsExitCutsIsOver(t *testing.T) {
	// Arrange
	h := newHarness(t)
	release, done := heldAtTheLanding(t, h)
	during := h.o.AnyLanding()
	h.o.onGitStopWait = func() { close(release) }

	// Act
	h.o.Drain(context.Background())
	<-done

	// Assert
	if after := h.o.AnyLanding(); !during || after {
		t.Fatalf("a landing while git moves the target: %v, after the exit: %v; want true, then false", during, after)
	}
}

func TestAFinishLandsOnlyFromItsGatesPass(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		// wantRollout is whether the finish gets as far as its rollout.
		wantRollout bool
	}{
		{name: "one that lands", wantRollout: true, arrange: func(*harness) {}},
		{name: "one whose landing is refused", arrange: func(h *harness) { h.hooks.exits["feature"] = landDirectRefused }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			tt.arrange(h)
			heard := lookingForLandings(h)
			atScript := make(chan bool, 1)
			entered, release := h.hooks.hold("feature", "")
			go func() {
				<-entered
				atScript <- h.o.AnyLanding()
				close(release)
			}()

			// Act
			if err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch); err != nil {
				t.Fatalf("FinishRemediation: %v", err)
			}

			// Assert
			select {
			case landing := <-atScript:
				if !landing {
					t.Error("no landing stood while its script ran")
				}
			default:
				t.Error("the landing's script never ran")
			}
			got := heard()
			if landing, looked := got[atGate]; landing || !looked || h.o.AnyLanding() {
				t.Errorf("a landing at the gate: %v (looked %v), after: %v; want none at either", landing, looked, h.o.AnyLanding())
			}
			if landing, rolledOut := got[atRollout]; landing != tt.wantRollout || rolledOut != tt.wantRollout {
				t.Fatalf("a landing at the rollout: %v (asked for %v), want %v", landing, rolledOut, tt.wantRollout)
			}
		})
	}
}

func TestABatchLandsOnceAsItsLastMergeCommits(t *testing.T) {
	// Arrange
	b, release, done := batchLandingHeldAt(t, "fast_forward")
	asItMoves := b.h.o.AnyLanding()

	// Act: the last merge ends, and then the one before it, which only concludes.
	close(release)
	err := receiveWithin(t, done, "the batch's last merge")
	afterIt := b.h.o.AnyLanding()
	heard := lookingForLandings(b.h)
	b.settle(t)

	// Assert
	if err != nil || !asItMoves || afterIt {
		t.Fatalf("a landing as the target moved: %v, after the last merge ended on %v: %v; want true, then false", asItMoves, err, afterIt)
	}
	if got := b.landed(t); len(got) != 2 || len(b.git.landings) != 1 {
		t.Fatalf("landed %v in %d moves, want both in one", got, len(b.git.landings))
	}
	if got := heard(); len(got) == 0 || slices.Contains(slices.Collect(maps.Values(got)), true) {
		t.Fatalf("landings heard %v as the merge before it concluded, want it looked for and never found", got)
	}
}

func TestALandingItsFinishStoppedWaitingForStandsUntilItsScriptEnds(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.o.landBound = time.Millisecond
	_, release := h.hooks.hold("feature", "")
	if err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch); err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	whileItRuns := h.o.AnyLanding()
	h.o.mu.Lock()
	over := h.o.landingsLeft["ws-fixer"]
	h.o.mu.Unlock()
	if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Act
	close(release)

	// Assert: the finish is handed on, so nothing here lands after the script.
	receiveWithin(t, over, "the left landing's end")
	if after := h.o.AnyLanding(); !whileItRuns || after || !logged(h, "info", finishHandedOnRecord) {
		t.Fatalf("a landing while its script runs on: %v, once it ended: %v; want true, then false", whileItRuns, after)
	}
}

// TestAFinishWaitingForTheCheckoutIsALanding covers the lead's last landing left
// by the daemon before this one: it holds the checkout, and moves the target.
func TestAFinishWaitingForTheCheckoutIsALanding(t *testing.T) {
	// Arrange
	h := finishing(t)
	writeCheckout(t, h, deployCheckKey(h))
	done := finishAsync(h)
	awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opMainCheckout, Message: checkoutWaitsRecord})

	// Act
	waiting := h.o.AnyLanding()
	err := receiveWithin(t, suspendAsync(h), "its workspace's transfer")
	receiveWithin(t, done, "the finish request's end")

	// Assert
	if after := h.o.AnyLanding(); err != nil || !waiting || after {
		t.Fatalf("a landing as it waits: %v, once it was handed on (%v): %v; want true, then false", waiting, err, after)
	}
}

func TestLandsFrom(t *testing.T) {
	tests := []struct {
		step deploystate.RemediationStep
		want bool
	}{
		{step: deploystate.RemediationFixing},
		{step: deploystate.RemediationGating},
		{step: deploystate.RemediationLanding, want: true},
		{step: deploystate.RemediationDeploying, want: true},
	}
	for _, tt := range tests {
		t.Run(string(tt.step), func(t *testing.T) {
			// Act and assert
			if got := landsFrom(tt.step); got != tt.want {
				t.Fatalf("landsFrom(%q) = %v, want %v", tt.step, got, tt.want)
			}
		})
	}
}

func TestAFinishTakenUpAtItsDeployLandsUntilItsRolloutIsAskedFor(t *testing.T) {
	// Arrange
	h := finishing(t)
	heard := lookingForLandings(h)
	f := deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), Step: deploystate.RemediationDeploying}

	// Act
	h.o.runRemediationFinish(context.Background(), f)

	// Assert
	if at, after := heard()[atRollout], h.o.AnyLanding(); !at || after {
		t.Fatalf("a landing at the rollout: %v, after it: %v; want true, then false", at, after)
	}
}
