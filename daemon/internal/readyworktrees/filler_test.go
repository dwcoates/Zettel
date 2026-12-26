package readyworktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/wsedges"
	"zettel/logging/logsite"
)

// fill runs one whole pass.
func (h *harness) fill() { h.p.keepAll(context.Background()) }

func TestFillingMakesTheReadyWorktreesAtThePrimaryBranchsTip(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.fill()

	// Assert
	ready := h.ids(stateReady)
	if len(ready) != DefaultCount || len(h.leftovers()) != 0 {
		t.Fatalf("ready = %v, left %v; want %d ready trees and nothing else", ready, h.leftovers(), DefaultCount)
	}
	for _, id := range ready {
		if !slices.Contains(h.git.calls, "add "+h.repo+" "+filepath.Join(h.home, id)+" "+tip) {
			t.Fatalf("calls = %v, want %s added at the tip", h.git.calls, id)
		}
	}
	if !slices.Contains(h.git.calls, "facts "+h.repo+" refs/heads/main") {
		t.Fatalf("calls = %v, want the primary branch's own tip read", h.git.calls)
	}
	h.requireCount(EventFilled, DefaultCount)
	if record, ok := h.logged("info", opFill, "made a ready worktree"); !ok || record.Context["duration_ms"] == nil {
		t.Fatalf("record = %+v, want the filling with its duration", record)
	}
}

func TestAFillingWithNothingToDoTouchesNoTree(t *testing.T) {
	// Arrange
	h := filled(t)
	standing := h.ids(stateReady)

	// Act
	h.fill()

	// Assert
	if got := h.ids(stateReady); !slices.Equal(got, standing) || !slices.Equal(h.git.calls, []string{"facts " + h.repo + " refs/heads/main"}) {
		t.Fatalf("ready = %v (was %v), calls %v; want the two trees untouched", got, standing, h.git.calls)
	}
}

func TestARepositorysUseDecidesWhetherItKeepsReadyWorktrees(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		want    int
	}{
		{"a workspace made within the day", func(*testing.T, *harness) {}, DefaultCount},
		{"no workspace made within the day", func(_ *testing.T, h *harness) { h.db.workspaces[0].CreatedAt = now.Add(-RecentFor) }, 0},
		{"no workspace at all", func(_ *testing.T, h *harness) { h.db.workspaces = nil }, 0},
		{"another repository's workspace", func(_ *testing.T, h *harness) { h.db.workspaces[0].Repo = "r2" }, 0},
		{"a workspace only reopened within the day", func(t *testing.T, h *harness) {
			h.db.workspaces[0].CreatedAt = now.Add(-10 * RecentFor)
			if _, err := h.p.Restore(context.Background(), h.repo, h.dir("old"), "old"); err != nil {
				t.Fatal(err)
			}
		}, DefaultCount},
		{"the pool turned off", func(_ *testing.T, h *harness) { h.p.deps.Count = 0 }, 0},
		{"no primary branch known", func(_ *testing.T, h *harness) { h.db.repos[0].DefaultBranch = "" }, 0},
		{"a post-checkout hook", func(_ *testing.T, h *harness) { h.git.facts.PostCheckoutHook = "/h" }, 0},
	}
	for _, tc := range tests {
		for _, start := range []struct {
			name string
			make func(*testing.T) *harness
		}{{"from none", newHarness}, {"from two standing", filled}} {
			t.Run(tc.name+"/"+start.name, func(t *testing.T) {
				// Arrange
				h := start.make(t)
				tc.arrange(t, h)

				// Act
				h.fill()

				// Assert
				if got := h.ids(stateReady); len(got) != tc.want || (exists(t, h.home) && len(h.leftovers()) != 0) {
					t.Fatalf("ready = %v, want %d and nothing else", got, tc.want)
				}
			})
		}
	}
}

func TestAnIneligibleRepositoryIsRecordedWithItsReason(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.facts.Submodules = true

	// Act
	h.fill()

	// Assert
	if record, ok := h.logged("info", opFill, "cannot keep ready worktrees"); !ok || record.Context["why"] != string(WhySubmodules) {
		t.Fatalf("record = %+v, want why %s", record, WhySubmodules)
	}
}

func TestAReadyWorktreeFollowsThePrimaryBranch(t *testing.T) {
	// Arrange
	h := filled(t)
	standing := h.ids(stateReady)
	h.git.facts.Commit = "commit-2"

	// Act
	h.fill()

	// Assert
	if got := h.ids(stateReady); !slices.Equal(got, standing) || h.git.made("refresh") != DefaultCount || h.git.made("add") != 0 {
		t.Fatalf("ready = %v, calls %v; want the same trees refreshed", got, h.git.calls)
	}
	taken, err := claimAny(h.home, stateTaken)
	if err != nil || taken.Commit != "commit-2" {
		t.Fatalf("the refreshed tree = %+v, %v; want it recorded at the new tip", taken, err)
	}
	if err := taken.release(); err != nil {
		t.Fatal(err)
	}
	h.requireCount(EventRefreshed, DefaultCount)
}

func TestAReadyWorktreeNobodyShouldTakeIsReplaced(t *testing.T) {
	tests := []struct {
		name  string
		spoil func(t *testing.T, h *harness, id string)
	}{
		{"checked out under other settings", func(_ *testing.T, h *harness, _ string) { h.git.facts.Settings = "new" }},
		{"a state file that does not read", func(t *testing.T, h *harness, id string) {
			if err := os.WriteFile(filepath.Join(h.home, id+stateReady), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a refresh git refused", func(_ *testing.T, h *harness, _ string) {
			h.git.facts.Commit = "commit-2"
			h.git.fail["refresh"] = errors.New("git exploded")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := filled(t)
			spoiled := h.ids(stateReady)[0]
			tc.spoil(t, h, spoiled)

			// Act: a refused refresh ends the pass, and the next one fills.
			h.fill()
			delete(h.git.fail, "refresh")
			h.fill()

			// Assert
			if got := h.ids(stateReady); len(got) != DefaultCount || slices.Contains(got, spoiled) || len(h.leftovers()) != 0 {
				t.Fatalf("ready = %v, left %v; want %s replaced", got, h.leftovers(), spoiled)
			}
		})
	}
}

func TestMoreReadyWorktreesThanAreKeptAreRemoved(t *testing.T) {
	// Arrange
	h := filled(t)
	h.p.deps.Count = 1

	// Act
	h.fill()

	// Assert
	if got := h.ids(stateReady); len(got) != 1 || len(h.leftovers()) != 0 {
		t.Fatalf("ready = %v, left %v; want one", got, h.leftovers())
	}
	h.requireCount(EventDiscarded, 1)
}

func TestFillingClearsWhatDeadWorkLeft(t *testing.T) {
	tests := []struct {
		name string
		// leave leaves the dead work's tree ID.
		leave func(t *testing.T, tr *tree)
	}{
		{"a filling that died", func(t *testing.T, tr *tree) {
			if err := tr.become(stateFilling); err != nil {
				t.Fatal(err)
			}
		}},
		{"a take that died before its move", func(*testing.T, *tree) {}},
		{"a take that died before it did anything", func(t *testing.T, tr *tree) {
			tr.To = ""
			if err := tr.write(); err != nil {
				t.Fatal(err)
			}
		}},
		{"a tree with no state file", func(t *testing.T, tr *tree) {
			if err := os.Remove(tr.file()); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := filled(t)
			dead := h.liveTake("fix")
			tc.leave(t, dead)
			if err := dead.release(); err != nil {
				t.Fatal(err)
			}

			// Act
			h.fill()

			// Assert
			if got := h.ids(stateReady); len(got) != DefaultCount || slices.Contains(got, dead.id) || len(h.leftovers()) != 0 {
				t.Fatalf("ready = %v, left %v; want %s gone and two ready", got, h.leftovers(), dead.id)
			}
			if _, ok := h.logged("info", opFill, "removed a ready worktree"); !ok {
				t.Fatal("the removal was not recorded")
			}
		})
	}
}

func TestATakeThatDiedAfterItsMoveKeepsTheWorkspacesTree(t *testing.T) {
	// Arrange: the daemon died between the move and the hand-over, and the
	// workspace may be open in the tree by now.
	h := filled(t)
	dead := h.deadTake("fix")
	if err := errors.Join(os.Rename(dead.dir(), h.dir("fix")), os.WriteFile(filepath.Join(h.dir("fix"), "work"), nil, 0o644)); err != nil {
		t.Fatal(err)
	}

	// Act
	h.fill()

	// Assert
	if !exists(t, filepath.Join(h.dir("fix"), "work")) || h.git.locked[dead.id] || h.git.made("remove") != 0 || len(h.leftovers()) != 0 {
		t.Fatalf("work kept %v, locked %v, calls %v, left %v; want the hand-over finished and nothing removed",
			exists(t, filepath.Join(h.dir("fix"), "work")), h.git.locked[dead.id], h.git.calls, h.leftovers())
	}
	if _, ok := h.logged("info", opFill, "finished handing over"); !ok {
		t.Fatal("the finished hand-over was not recorded")
	}
}

func TestFillingLeavesALiveTakeAlone(t *testing.T) {
	// Arrange: another daemon's take, whose state file is locked.
	h := filled(t)
	live := h.liveTake("fix")

	// Act
	h.fill()

	// Assert
	if !exists(t, live.dir()) || !exists(t, live.file()) || len(h.ids(stateReady)) != DefaultCount {
		t.Fatalf("the live take's tree stands %v; ready %v", exists(t, live.dir()), h.ids(stateReady))
	}
	if err := live.release(); err != nil {
		t.Fatal(err)
	}
}

func TestAWorkspacesWorktreeStopsTheFillingAndStartsItAgain(t *testing.T) {
	// Arrange: a create arrives while git writes the first ready tree, and ends
	// only once that git has seen its context end.
	h := newHarness(t)
	stopped := make(chan struct{})
	h.git.during["add"] = func(ctx context.Context) {
		done := h.p.enter(h.repo)
		<-ctx.Done()
		close(stopped)
		done()
	}

	// Act
	h.fill()

	// Assert
	<-stopped
	if len(h.ids(stateReady)) != 0 || h.git.made("remove") != 0 || len(h.ids(stateFilling)) != 1 {
		t.Fatalf("ready %v, filling %v, calls %v; want the filling cut short and its tree left for the next", h.ids(stateReady), h.ids(stateFilling), h.git.calls)
	}
	if _, ok := h.logged("info", opFill, "was cut short"); !ok {
		t.Fatal("the cut was not recorded at INFO")
	}
	select {
	case <-h.p.wake:
	default:
		t.Fatal("the create's end did not wake the filler")
	}
	delete(h.git.during, "add")
	h.fill()
	if len(h.ids(stateReady)) != DefaultCount || len(h.leftovers()) != 0 {
		t.Fatalf("ready %v, left %v after the next filling; want two and nothing else", h.ids(stateReady), h.leftovers())
	}
}

func TestARefreshCutShortIsLeftForTheNextFilling(t *testing.T) {
	// Arrange
	h := filled(t)
	h.git.facts.Commit = "commit-2"
	h.git.during["refresh"] = func(ctx context.Context) {
		done := h.p.enter(h.repo)
		<-ctx.Done()
		done()
	}

	// Act
	h.fill()

	// Assert
	if len(h.ids(stateReady)) != 1 || len(h.ids(stateFilling)) != 1 || h.git.made("remove") != 0 {
		t.Fatalf("ready %v, filling %v; want one untouched, one left unlocked", h.ids(stateReady), h.ids(stateFilling))
	}
}

func TestNoFillingBeginsWhileAWorktreeIsBeingMade(t *testing.T) {
	// Arrange
	h := newHarness(t)
	done := h.p.enter(filepath.Join(h.repo, ".git"))

	// Act
	h.fill()

	// Assert
	if len(h.git.calls) != 0 {
		t.Fatalf("calls = %v, want none beside a create", h.git.calls)
	}
	done()
}

func TestAFillingStoppedWhileItClearsRemovesNoMore(t *testing.T) {
	// Arrange: a create arrives while the first of two dead trees is removed.
	h := filled(t)
	h.deadTake("fix")
	h.deadTake("other")
	h.git.during["remove"] = func(ctx context.Context) {
		done := h.p.enter(h.repo)
		<-ctx.Done()
		done()
	}

	// Act
	h.fill()

	// Assert
	if h.git.made("remove") != 1 || len(h.ids(stateTaken)) != 2 {
		t.Fatalf("removals %d, taken %v; want one, cut short, and both states left for the next filling", h.git.made("remove"), h.ids(stateTaken))
	}
	if _, failed := h.logged("error", opFill, ""); failed {
		t.Fatalf("records = %+v, want no ERROR", h.logs.Records())
	}
}

func TestAStepThatOverranItsBoundIsAFailure(t *testing.T) {
	// Arrange: the git the bound stopped was cancelled, and the filling was not.
	h := newHarness(t)

	// Act
	h.p.unreadable(context.Background(), logsite.Msg("could not make a ready worktree"), dlog.Context{"repo_dir": h.repo}, &gitclient.Cancelled{})

	// Assert
	record, ok := h.logged("error", opFill, "could not make a ready worktree")
	if !ok || record.Context["bound_ms"] != time.Minute.Milliseconds() || record.Context["repo_dir"] != h.repo {
		t.Fatalf("records = %+v, want an ERROR with the bound and the repository", h.logs.Records())
	}
}

func TestVacateRemovesEveryReadyWorktreeAndKeepsOthersFromBeingMade(t *testing.T) {
	// Arrange: one tree ready, and one a dead take left.
	h := filled(t)
	h.deadTake("fix")

	// Act
	release, err := h.p.Vacate(context.Background(), h.repo)
	if err != nil {
		t.Fatalf("Vacate: %v", err)
	}
	h.fill()

	// Assert
	if len(h.ids(stateReady)) != 0 || len(h.leftovers()) != 0 {
		t.Fatalf("ready %v, left %v; want none until the release", h.ids(stateReady), h.leftovers())
	}
	release()
	h.fill()
	if len(h.ids(stateReady)) != DefaultCount {
		t.Fatalf("ready %v; want a repository still registered filled again", h.ids(stateReady))
	}
}

func TestVacateEndsTheFillingUnderWayFirst(t *testing.T) {
	// Arrange: the repository is forgotten while git writes a ready tree.
	h := newHarness(t)
	vacated := make(chan error, 1)
	var once sync.Once
	h.git.during["add"] = func(ctx context.Context) {
		once.Do(func() {
			go func() {
				_, err := h.p.Vacate(context.Background(), h.repo)
				vacated <- err
			}()
			<-ctx.Done()
		})
	}

	// Act
	h.fill()

	// Assert
	if err := <-vacated; err != nil || len(h.leftovers()) != 0 || len(h.ids(stateReady)) != 0 {
		t.Fatalf("Vacate = %v, left %v; want the filling's own tree gone too", err, h.leftovers())
	}
}

func TestVacateThatFailsLetsTheFillerGoOn(t *testing.T) {
	exploded := errors.New("git exploded")
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
	}{
		{"a ready tree cannot be removed", func(_ *testing.T, h *harness) { h.git.fail["remove"] = exploded }},
		{"a dead tree cannot be read", func(_ *testing.T, h *harness) {
			h.deadTake("fix")
			h.git.fail["at"] = exploded
		}},
		{"the repository cannot be read", func(t *testing.T, h *harness) {
			if err := errors.Join(os.RemoveAll(h.repo), os.WriteFile(h.repo, nil, 0o644)); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := filled(t)
			tc.arrange(t, h)

			// Act
			release, err := h.p.Vacate(context.Background(), h.repo)

			// Assert
			if err == nil || release != nil || h.p.activityOf(repoKey(h.repo)).making != 0 {
				t.Fatalf("Vacate = %v, making %d; want the failure and the repository let go", err, h.p.activityOf(repoKey(h.repo)).making)
			}
		})
	}
}

func TestVacateGivesUpOnAFillingThatDoesNotEnd(t *testing.T) {
	// Arrange
	h := filled(t)
	_, end, ok := h.p.beginFilling(context.Background(), repoKey(h.repo))
	if !ok {
		t.Fatal("no filling began")
	}
	defer end()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	_, err := h.p.Vacate(ctx, h.repo)

	// Assert
	if !errors.Is(err, context.Canceled) || len(h.ids(stateReady)) != DefaultCount {
		t.Fatalf("Vacate = %v, ready %v; want its context's end and nothing removed", err, h.ids(stateReady))
	}
}

func TestVacateOfARepositoryGoneFromTheDiskRemovesItsTreesWithoutGit(t *testing.T) {
	for _, tc := range []struct {
		name string
		gone func(h *harness) string
	}{
		{"its directory is gone", func(h *harness) string { return h.repo }},
		{"only its git directory is gone", func(h *harness) string { return filepath.Join(h.repo, ".git") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a workspace's worktree stands beside the ready ones.
			h := filled(t)
			kept := h.dir("fix")
			if err := errors.Join(os.Mkdir(kept, 0o755), os.RemoveAll(tc.gone(h))); err != nil {
				t.Fatal(err)
			}

			// Act
			release, err := h.p.Vacate(context.Background(), h.repo)

			// Assert
			if err != nil || exists(t, h.home) || !exists(t, kept) || len(h.git.calls) != 0 {
				t.Fatalf("Vacate = %v, ready directory stands %v, calls %v; want it gone, and git not asked", err, exists(t, h.home), h.git.calls)
			}
			release()
		})
	}
}

func TestVacateOfAGoneRepositoryWhoseTreesWillNotGoIsAnError(t *testing.T) {
	// Arrange
	h := filled(t)
	if err := errors.Join(os.RemoveAll(h.repo), os.Chmod(h.home, 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.home, 0o755) })

	// Act
	release, err := h.p.Vacate(context.Background(), h.repo)

	// Assert
	if err == nil || release != nil {
		t.Fatalf("Vacate = %v, want the failed removal", err)
	}
}

func TestTheReleaseRemovesWhatAnotherDaemonOfferedMeanwhile(t *testing.T) {
	// Arrange: another daemon's filler offers trees between this one's look and
	// the record's deletion.
	h := filled(t)
	release, err := h.p.Vacate(context.Background(), h.repo)
	if err != nil {
		t.Fatalf("Vacate: %v", err)
	}
	h.pool().keepAll(context.Background())
	if len(h.ids(stateReady)) != DefaultCount {
		t.Fatalf("ready %v; want the other daemon's", h.ids(stateReady))
	}
	h.db.forget()

	// Act
	release()

	// Assert
	if len(h.ids(stateReady)) != 0 || len(h.leftovers()) != 0 {
		t.Fatalf("ready %v, left %v; want none past the release", h.ids(stateReady), h.leftovers())
	}
}

func TestAReleaseThatCannotRemoveATreeIsRecorded(t *testing.T) {
	// Arrange
	h := filled(t)
	release, err := h.p.Vacate(context.Background(), h.repo)
	if err != nil {
		t.Fatalf("Vacate: %v", err)
	}
	h.pool().keepAll(context.Background())
	h.git.fail["remove"] = errors.New("git exploded")

	// Act
	release()

	// Assert
	if _, ok := h.logged("error", opFill, "while their repository was being forgotten"); !ok || h.p.activityOf(repoKey(h.repo)).making != 0 {
		t.Fatalf("records = %+v, want the failure at ERROR and the repository let go", h.logs.Records())
	}
}

func TestARepositoryForgottenSinceThePassBeganGetsNoTree(t *testing.T) {
	// Arrange: the pass read the repository before it was forgotten.
	h := newHarness(t)
	repo := h.db.repos[0]
	h.db.forget()

	// Act
	h.p.keep(context.Background(), repo, now)

	// Assert
	if len(h.git.calls) != 0 || exists(t, h.home) {
		t.Fatalf("calls = %v, want nothing made", h.git.calls)
	}
}

func TestARepositoryForgottenDuringItsFillingKeepsNoTree(t *testing.T) {
	// Arrange: another daemon deletes the record while git writes a tree.
	h := newHarness(t)
	h.git.during["add"] = func(context.Context) { h.db.forget() }

	// Act
	h.fill()

	// Assert
	if h.git.made("add") == 0 || len(h.ids(stateReady)) != 0 || len(h.leftovers()) != 0 {
		t.Fatalf("calls %v, ready %v, left %v; want what was made removed", h.git.calls, h.ids(stateReady), h.leftovers())
	}
}

func TestAFillingCutShortInAForgottenRepositoryLeavesNoTree(t *testing.T) {
	// Arrange: the daemon ends while git writes a tree of a repository another
	// daemon has just forgotten.
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.git.during["add"] = func(context.Context) {
		h.db.forget()
		cancel()
	}

	// Act
	h.p.keepAll(ctx)

	// Assert
	if h.git.made("add") != 1 || len(h.ids(stateFilling)) != 0 || len(h.leftovers()) != 0 {
		t.Fatalf("calls %v, filling %v, left %v; want the half-written tree removed", h.git.calls, h.ids(stateFilling), h.leftovers())
	}
}

func TestAForgottenRepositorysTreeThatWillNotGoIsAnErrorThoughTheDaemonEnds(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.git.during["add"] = func(context.Context) {
		h.db.forget()
		cancel()
	}
	h.git.fail["remove"] = errors.New("git exploded")

	// Act
	h.p.keepAll(ctx)

	// Assert
	if _, ok := h.logged("error", opFill, "could not make sure that a forgotten repository keeps no ready worktree"); !ok {
		t.Fatalf("records = %+v, want the tree left behind at ERROR", h.logs.Records())
	}
}

func TestARegistryThatCannotBeReadAgainIsRecorded(t *testing.T) {
	exploded := errors.New("store exploded")
	for _, tc := range []struct {
		name    string
		arrange func(h *harness)
		message string
	}{
		{"as the filling begins", func(h *harness) { h.db.failRepos(exploded) }, "could not tell whether a repository is still registered"},
		{"as it ends", func(h *harness) { h.git.during["add"] = func(context.Context) { h.db.failRepos(exploded) } }, "could not make sure that a forgotten repository keeps no ready worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			repo := h.db.repos[0]
			tc.arrange(h)

			// Act
			h.p.keep(context.Background(), repo, now)

			// Assert
			if _, ok := h.logged("error", opFill, tc.message); !ok {
				t.Fatalf("records = %+v, want an ERROR saying %q", h.logs.Records(), tc.message)
			}
		})
	}
}

func TestARepositoryThatCannotBeReadIsRecordedAndGetsNoTree(t *testing.T) {
	// Arrange
	h := newHarness(t)
	if err := errors.Join(os.RemoveAll(h.repo), os.WriteFile(h.repo, nil, 0o644)); err != nil {
		t.Fatal(err)
	}

	// Act
	h.fill()

	// Assert
	if _, ok := h.logged("error", opFill, "could not tell whether a repository stands"); !ok || len(h.git.calls) != 0 {
		t.Fatalf("records = %+v, calls %v; want an ERROR and nothing asked", h.logs.Records(), h.git.calls)
	}
}

func TestVacateOfARepositoryThatKeepsNoneIsNothing(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness) error
	}{
		{"it is gone from the disk", func(h *harness) error { return os.RemoveAll(h.repo) }},
		{"its git directory is elsewhere", func(h *harness) error {
			git := filepath.Join(h.repo, ".git")
			return errors.Join(os.Remove(git), os.WriteFile(git, []byte("gitdir: /elsewhere\n"), 0o644))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if err := tc.arrange(h); err != nil {
				t.Fatal(err)
			}

			// Act
			release, err := h.p.Vacate(context.Background(), h.repo)

			// Assert
			if err != nil || release == nil || len(h.git.calls) != 0 {
				t.Fatalf("Vacate = %v, calls %v; want nothing asked", err, h.git.calls)
			}
			release()
		})
	}
}

func TestATreeInAnyStateIsNoOrphan(t *testing.T) {
	// Arrange
	h := filled(t)
	h.deadTake("fix")
	if err := os.MkdirAll(filepath.Join(h.home, "0123456789abcdef"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	orphans, err := orphansIn(h.home)

	// Assert
	if err != nil || !slices.Equal(orphans, []string{"0123456789abcdef"}) {
		t.Fatalf("orphansIn = %v, %v; want the one no state file names", orphans, err)
	}
}

func TestARepositoryGoneFromTheDiskIsPassedOver(t *testing.T) {
	// Arrange
	h := newHarness(t)
	if err := os.RemoveAll(h.repo); err != nil {
		t.Fatal(err)
	}

	// Act
	h.fill()

	// Assert
	if _, ok := h.logged("error", opFill, ""); ok || len(h.git.calls) != 0 {
		t.Fatalf("records %+v, calls %v; want nothing asked and nothing wrong", h.logs.Records(), h.git.calls)
	}
}

func TestARepositoryWithItsGitDirectoryElsewhereKeepsNone(t *testing.T) {
	// Arrange
	h := newHarness(t)
	git := filepath.Join(h.repo, ".git")
	if err := errors.Join(os.Remove(git), os.WriteFile(git, []byte("gitdir: /elsewhere\n"), 0o644)); err != nil {
		t.Fatal(err)
	}

	// Act
	h.fill()

	// Assert
	if len(h.git.calls) != 0 {
		t.Fatalf("calls = %v, want none", h.git.calls)
	}
}

func TestAFillingThatFailsIsRecordedAndLeavesNothing(t *testing.T) {
	exploded := errors.New("git exploded")
	tests := []struct {
		name    string
		arrange func(h *harness)
		message string
	}{
		{"the repositories", func(h *harness) { h.db.reposErr = exploded }, "could not read the repositories"},
		{"the workspaces", func(h *harness) { h.db.spacesErr = exploded }, "could not read the workspaces"},
		{"the repository's facts", func(h *harness) { h.git.fail["facts"] = exploded }, "could not read what a repository's checkout depends on"},
		{"the add", func(h *harness) { h.git.fail["add"] = exploded }, "could not make a ready worktree"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tc.arrange(h)

			// Act
			h.fill()

			// Assert
			record, ok := h.logged("error", opFill, tc.message)
			if !ok || !strings.Contains(record.Context["cause"].(string), "git exploded") {
				t.Fatalf("records = %+v, want an ERROR saying %q with its cause", h.logs.Records(), tc.message)
			}
			if exists(t, h.home) && len(h.leftovers()) != 0 {
				t.Fatalf("left %v, want nothing", h.leftovers())
			}
		})
	}
}

func TestDeadWorkThatCannotBeClearedIsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
		moved      bool
	}{
		{"its tree cannot be removed", "remove", false},
		{"its tree cannot be read", "at", false},
		{"its hand-over cannot be finished", "finish", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := filled(t)
			dead := h.deadTake("fix")
			if tc.moved {
				if err := os.Rename(dead.dir(), h.dir("fix")); err != nil {
					t.Fatal(err)
				}
			}
			h.git.fail[tc.fail] = errors.New("git exploded")

			// Act
			h.fill()

			// Assert: its state stands for the next filling.
			if _, ok := h.logged("error", opFill, "could not remove what an unfinished ready worktree left"); !ok || len(h.ids(stateTaken)) != 1 {
				t.Fatalf("logged %v, taken %v; want an ERROR and the state kept", ok, h.ids(stateTaken))
			}
		})
	}
}

func TestADrainThatFailsIsRecorded(t *testing.T) {
	// Arrange
	h := filled(t)
	h.db.workspaces = nil
	h.git.fail["remove"] = errors.New("git exploded")

	// Act
	h.fill()

	// Assert
	if _, ok := h.logged("error", opFill, "could not remove a ready worktree the repository no longer keeps"); !ok {
		t.Fatalf("records = %+v, want the failed removal at ERROR", h.logs.Records())
	}
}

func TestTheDaemonsEndIsNoFailureOfTheFilling(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.git.during["add"] = func(context.Context) { cancel() }

	// Act
	h.p.keepAll(ctx)

	// Assert
	if _, failed := h.logged("error", opFill, ""); failed {
		t.Fatalf("records = %+v, want no ERROR", h.logs.Records())
	}
	if _, ok := h.logged("info", opFill, "was cut short"); !ok {
		t.Fatal("the cut was not recorded at INFO")
	}
}

func TestRunFillsOnlyOnceItMayBegin(t *testing.T) {
	// Arrange
	h := newHarness(t)
	begin := make(chan struct{})
	h.p.deps.Begin = func() <-chan struct{} { return begin }
	filledOne := make(chan struct{}, DefaultCount)
	h.git.during["add"] = func(context.Context) { filledOne <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- h.p.Run(ctx) }()

	// Act: a wake before the latch opens fills nothing.
	h.p.Wake()
	before := h.git.made("add")
	close(begin)
	<-filledOne
	<-filledOne
	cancel()

	// Assert
	if err := <-ended; !errors.Is(err, context.Canceled) || before != 0 {
		t.Fatalf("Run = %v, %d adds before the latch; want none and the context's end", err, before)
	}
}

func TestRunEndsWhileItWaitsToBegin(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.p.deps.Begin = func() <-chan struct{} { return make(chan struct{}) }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := h.p.Run(ctx)

	// Assert
	if !errors.Is(err, context.Canceled) || len(h.git.calls) != 0 {
		t.Fatalf("Run = %v, calls %v; want the context's end alone", err, h.git.calls)
	}
}

func TestALandingWakesTheFillerAndNoOtherEdgeDoes(t *testing.T) {
	// Arrange
	h := newHarness(t)
	var edges wsedges.Observer = h.p.Edges()
	woken := func() bool {
		select {
		case <-h.p.wake:
			return true
		default:
			return false
		}
	}

	// Act and assert
	const ws = ids.WorkspaceID("w1")
	edges.TurnStarted(ws)
	edges.TurnEnded(ws)
	edges.TurnEndedUnobserved(ws)
	edges.NeedsInput(ws)
	edges.Finished(workspacestate.Workspace{}, workspacestate.FinishOutcome(""))
	edges.PullRequestOwned(ws, linkstate.PullRequestKey{})
	edges.Evicted(ws, "")
	edges.ColdGated(ws)
	edges.Retargeted(workspacestate.ParentChange{})
	if woken() {
		t.Fatal("an edge that moves no primary branch woke the filler")
	}
	edges.Landed(ws)
	if !woken() {
		t.Fatal("a landing did not wake the filler")
	}
}

func TestAnIdleReadyWorktreeIsAsOldAsItsLastUse(t *testing.T) {
	// Arrange: the stamp is dated by the pool's own clock.
	h := newHarness(t)

	// Act
	if _, err := h.create("fix"); err != nil {
		t.Fatal(err)
	}

	// Assert
	info, err := os.Stat(filepath.Join(h.home, usedFile))
	if err != nil || !info.ModTime().Equal(now) {
		t.Fatalf("the use stamp = %v, %v; want %v", info, err, now)
	}
	for _, tc := range []struct {
		name          string
		created, want time.Time
	}{
		{"no workspace made since", time.Time{}, now},
		{"one made before it", now.Add(-time.Hour), now},
		{"one made after it", now.Add(time.Hour), now.Add(time.Hour)},
	} {
		if got, err := h.p.lastUse(h.home, tc.created); err != nil || !got.Equal(tc.want) {
			t.Fatalf("%s: last use = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestARepositoryUnusedForADayLosesItsReadyWorktreesWithNoOtherEdge(t *testing.T) {
	// Arrange: the harness's workspace was made an hour ago.
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	removed := make(chan struct{}, DefaultCount)
	h.metrics.told = func(event Event) {
		if event == EventDiscarded {
			removed <- struct{}{}
		}
	}
	ended := make(chan error, 1)
	go func() { ended <- h.p.Run(ctx) }()
	h.clock.AwaitArmed(RecentFor - time.Hour)
	kept := h.ids(stateReady)

	// Act
	h.clock.Advance(RecentFor - time.Hour)

	// Assert
	<-removed
	<-removed
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want the context's end", err)
	}
	if left := h.ids(stateReady); len(kept) != DefaultCount || len(left) != 0 {
		t.Fatalf("ready = %v before the day was over and %v after it; want %d and none", kept, left, DefaultCount)
	}
}

func TestKeepAllAnswersWhenTheFirstRepositoryInUseGoesUnused(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(h *harness)
		want    time.Time
	}{
		{"one in use", func(*harness) {}, now.Add(RecentFor - time.Hour)},
		{"the sooner of two", func(h *harness) {
			h.addRepo("r2", now.Add(-2*time.Hour))
		}, now.Add(RecentFor - 2*time.Hour)},
		{"one no longer in use beside it", func(h *harness) {
			h.addRepo("r2", now.Add(-2*RecentFor))
		}, now.Add(RecentFor - time.Hour)},
		{"none in use", func(h *harness) { h.db.workspaces = nil }, time.Time{}},
		{"the pool turned off", func(h *harness) { h.p.deps.Count = 0 }, time.Time{}},
		{"repositories that cannot be read", func(h *harness) { h.db.failRepos(errors.New("disk on fire")) }, now.Add(lookAgainAfter)},
		{"workspaces that cannot be read", func(h *harness) { h.db.spacesErr = errors.New("disk on fire") }, now.Add(lookAgainAfter)},
		{"a tree no longer kept that cannot be removed", func(h *harness) {
			h.fill()
			h.db.workspaces = nil
			h.git.fail["remove"] = errors.New("busy")
		}, now.Add(lookAgainAfter)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tc.arrange(h)

			// Act
			got := h.p.keepAll(context.Background())

			// Assert
			if !got.Equal(tc.want) {
				t.Fatalf("keepAll = %v, want %v", got, tc.want)
			}
		})
	}
}

// addRepo registers a second repository ID on the disk, whose one workspace was
// made at CREATED.
func (h *harness) addRepo(id ids.RepoID, created time.Time) {
	h.t.Helper()
	dir := filepath.Join(filepath.Dir(h.repo), string(id))
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.db.repos = append(h.db.repos, workspacestate.Repository{ID: id, Dir: dir, DefaultBranch: "main"})
	h.db.workspaces = append(h.db.workspaces, workspacestate.Workspace{ID: "w-" + ids.WorkspaceID(id), Repo: id, CreatedAt: created})
}
