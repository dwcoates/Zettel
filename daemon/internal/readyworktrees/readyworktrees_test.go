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
	"zettel/daemon/internal/recordlock"
	"zettel/logging/clock"
)

func TestNewRefusesAMissingCollaborator(t *testing.T) {
	full := func() Deps {
		return Deps{DB: &fakeDB{}, Git: newFakeGit(), Begin: func() <-chan struct{} { return begun }, Bound: time.Second,
			Clock: clock.System{}, Metrics: &fakeMetrics{}, Log: dlog.NewTestSurfaces()}
	}
	tests := []struct {
		name  string
		strip func(*Deps)
	}{
		{"no store", func(d *Deps) { d.DB = nil }},
		{"no git", func(d *Deps) { d.Git = nil }},
		{"no begin latch", func(d *Deps) { d.Begin = nil }},
		{"no clock", func(d *Deps) { d.Clock = nil }},
		{"no metrics", func(d *Deps) { d.Metrics = nil }},
		{"no log", func(d *Deps) { d.Log = nil }},
		{"no bound", func(d *Deps) { d.Bound = 0 }},
		{"a negative count", func(d *Deps) { d.Count = -1 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			deps := full()
			tc.strip(&deps)

			// Act and assert
			if _, err := New(deps); err == nil {
				t.Fatal("New answered no error")
			}
		})
	}
}

func TestCreateTakesAReadyWorktreeOntoANewBranch(t *testing.T) {
	// Arrange
	h := filled(t)
	first := h.ids(stateReady)[0]

	// Act
	origin, err := h.create("fix")

	// Assert
	if err != nil || origin != Taken {
		t.Fatalf("Create = %q, %v; want a ready worktree taken", origin, err)
	}
	if held, readErr := os.ReadFile(filepath.Join(h.dir("fix"), ".git")); readErr != nil || string(held) != first {
		t.Fatalf("the workspace's tree = %q, %v; want the ready one %s", held, readErr, first)
	}
	if h.git.locked[first] || !h.git.branches["fix"] || h.git.made("create") != 0 {
		t.Fatalf("locked %v, branches %v, calls %v; want the tree handed over on its new branch", h.git.locked, h.git.branches, h.git.calls)
	}
	if left := h.leftovers(); len(left) != 0 || len(h.ids(stateReady)) != 1 {
		t.Fatalf("the ready directory holds %v and %v ready, want one ready tree alone", left, h.ids(stateReady))
	}
	h.requireCount(EventTaken, 1)
	record, ok := h.logged("info", opMake, "a workspace took a ready worktree")
	if !ok {
		t.Fatal("the take was not recorded")
	}
	for _, field := range []string{"claim_ms", "check_ms", "switch_ms", "move_ms", "duration_ms", "ready_worktree", "ready_commit", "commit"} {
		if _, ok := record.Context[field]; !ok {
			t.Errorf("the take's record has no %s: %v", field, record.Context)
		}
	}
}

func TestATakeMovesTheTreeOnlyOnceItIsOnItsBranch(t *testing.T) {
	// Arrange
	h := filled(t)

	// Act
	_, err := h.create("fix")

	// Assert: a tree seen at the workspace's directory is always on its branch.
	at := func(method string) int {
		return slices.IndexFunc(h.git.calls, func(c string) bool { return strings.HasPrefix(c, method+" ") })
	}
	if err != nil || at("switch-new") < 0 || at("switch-new") > at("move") || at("move") > at("hand-over") {
		t.Fatalf("calls = %v, %v; want the switch, the move, the hand-over", h.git.calls, err)
	}
}

func TestRestoreTakesAReadyWorktreeOntoTheExistingBranch(t *testing.T) {
	// Arrange
	h := filled(t)

	// Act
	origin, err := h.p.Restore(context.Background(), h.repo, h.dir("old"), "old")

	// Assert
	if err != nil || origin != Taken || h.git.made("switch") != 1 || h.git.made("switch-new") != 0 || h.git.made("restore") != 0 {
		t.Fatalf("Restore = %q, %v, calls %v; want a take onto the branch as it stands", origin, err, h.git.calls)
	}
}

func TestAWorktreeIsMadeTheOrdinaryWayWhenNoneCanBeTaken(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		why     Why
		event   Event
	}{
		{"none is ready", func(_ *testing.T, h *harness) { h.empty() }, WhyNoneReady, EventMissed},
		{"none is ready and a post-checkout hook", func(_ *testing.T, h *harness) {
			h.empty()
			h.git.facts.PostCheckoutHook = "/hooks/post-checkout"
		}, WhyPostCheckoutHook, EventIneligible},
		{"worktrees linked by relative paths", func(_ *testing.T, h *harness) { h.git.facts.RelativeLinks = true }, WhyRelativeLinks, EventIneligible},
		{"a worktree git still holds at the destination", func(_ *testing.T, h *harness) { h.git.registered[h.dir("fix")] = true }, WhyDestinationStands, EventIneligible},
		{"a post-checkout hook", func(_ *testing.T, h *harness) { h.git.facts.PostCheckoutHook = "/hooks/post-checkout" }, WhyPostCheckoutHook, EventIneligible},
		{"submodules", func(_ *testing.T, h *harness) { h.git.facts.Submodules = true }, WhySubmodules, EventIneligible},
		{"per-worktree config", func(_ *testing.T, h *harness) { h.git.facts.WorktreeConfig = true }, WhyWorktreeConfig, EventIneligible},
		{"a sparse checkout", func(_ *testing.T, h *harness) { h.git.facts.SparseCheckout = true }, WhySparseCheckout, EventIneligible},
		{"something at the destination", func(t *testing.T, h *harness) {
			if err := os.MkdirAll(h.dir("fix"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, WhyDestinationStands, EventIneligible},
		{"a repository whose git directory is elsewhere", func(t *testing.T, h *harness) {
			git := filepath.Join(h.repo, ".git")
			if err := errors.Join(os.Remove(git), os.WriteFile(git, []byte("gitdir: /elsewhere\n"), 0o644)); err != nil {
				t.Fatal(err)
			}
		}, WhySharedParent, EventIneligible},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := filled(t)
			tc.arrange(t, h)
			h.git.calls = nil

			// Act
			origin, err := h.create("fix")

			// Assert
			if err != nil || origin != Made || h.git.made("create") != 1 {
				t.Fatalf("Create = %q, %v, calls %v; want one ordinary add", origin, err, h.git.calls)
			}
			for _, id := range h.ids(stateTaken) {
				given, err := hold(h.home, id, stateTaken)
				if err != nil || given == nil {
					t.Fatalf("hold = %v, %v; want a tree given up let go, for the next filling to remove", given, err)
				}
				if err := given.release(); err != nil {
					t.Fatal(err)
				}
			}
			h.requireCount(tc.event, 1)
			if record, ok := h.logged("info", opMake, "the ordinary way"); !ok || record.Context["why"] != string(tc.why) {
				t.Fatalf("record = %+v, want why %s", record, tc.why)
			}
		})
	}
}

func TestTheFirstWorktreeOfARepositoryIsMadeTheOrdinaryWay(t *testing.T) {
	// Arrange: nothing has made the directory its worktrees go in.
	h := newHarness(t)
	if err := os.Remove(h.parent); err != nil {
		t.Fatal(err)
	}

	// Act
	origin, err := h.create("fix")

	// Assert
	if err != nil || origin != Made || h.git.made("create") != 1 {
		t.Fatalf("Create = %v, %v, calls %v; want the ordinary make", origin, err, h.git.calls)
	}
}

func TestAWorktreeElsewhereIsNeverTaken(t *testing.T) {
	// Arrange: a directory that may lie on another volume.
	h := filled(t)
	elsewhere := filepath.Join(t.TempDir(), "fix")

	// Act
	origin, err := h.p.Create(context.Background(), h.repo, "fix", "main", elsewhere)

	// Assert
	if err != nil || origin != Made || len(h.ids(stateReady)) != DefaultCount {
		t.Fatalf("Create = %q, %v; want the ordinary way", origin, err)
	}
	if record, ok := h.logged("info", opMake, "the ordinary way"); !ok || record.Context["why"] != string(WhyElsewhere) {
		t.Fatalf("record = %+v, want why %s", record, WhyElsewhere)
	}
}

func TestADestinationNamedThroughALinkIsStillTheWorktreesDirectory(t *testing.T) {
	// Arrange
	h := filled(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(h.parent, link); err != nil {
		t.Fatal(err)
	}

	// Act
	origin, err := h.p.Create(context.Background(), h.repo, "fix", "main", filepath.Join(link, "fix"))

	// Assert
	if err != nil || origin != Taken {
		t.Fatalf("Create = %q, %v; want a take: the link names the same directory", origin, err)
	}
}

func TestAPoolTurnedOffStillEndsADeadTakeOfTheDirectory(t *testing.T) {
	// Arrange: a take of the same directory died holding its branch.
	h := filled(t)
	dead := h.deadTake("fix")
	h.p.deps.Count = 0

	// Act
	origin, err := h.p.Restore(context.Background(), h.repo, h.dir("fix"), "fix")

	// Assert
	if err != nil || origin != Made || exists(t, dead.dir()) || len(h.ids(stateTaken)) != 0 {
		t.Fatalf("Restore = %q, %v, the dead take's tree stands %v; want it gone before the ordinary way", origin, err, exists(t, dead.dir()))
	}
}

func TestAPoolTurnedOffMakesEveryWorktreeAndCountsNothing(t *testing.T) {
	// Arrange
	h := filled(t)
	h.p.deps.Count = 0
	h.metrics.counts = map[Event]int{}

	// Act
	origin, err := h.create("fix")

	// Assert
	if err != nil || origin != Made || len(h.metrics.counts) != 0 {
		t.Fatalf("Create = %q, %v, counts %v; want the ordinary way, uncounted", origin, err, h.metrics.counts)
	}
}

func TestAnUnfitReadyWorktreeIsRemovedAndTheNextOneTaken(t *testing.T) {
	tests := []struct {
		name  string
		spoil func(t *testing.T, h *harness, id string)
	}{
		{"somebody wrote in it", func(_ *testing.T, h *harness, id string) { h.git.dirty[id] = true }},
		{"its tree is gone", func(t *testing.T, h *harness, id string) {
			if err := os.RemoveAll(filepath.Join(h.home, id)); err != nil {
				t.Fatal(err)
			}
		}},
		{"its state file does not read", func(t *testing.T, h *harness, id string) {
			if err := os.WriteFile(filepath.Join(h.home, id+stateReady), []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"it was checked out under other settings", func(t *testing.T, h *harness, id string) {
			if err := os.WriteFile(filepath.Join(h.home, id+stateReady), []byte(`{"commit":"commit-1","settings":"old"}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := filled(t)
			ids := h.ids(stateReady)
			tc.spoil(t, h, ids[0])

			// Act
			origin, err := h.create("fix")

			// Assert
			held, _ := os.ReadFile(filepath.Join(h.dir("fix"), ".git"))
			if err != nil || origin != Taken || string(held) != ids[1] {
				t.Fatalf("Create = %q, %v, tree %q; want the second one %s", origin, err, held, ids[1])
			}
			if left := h.leftovers(); len(left) != 0 || len(h.ids(stateReady)) != 0 {
				t.Fatalf("the ready directory holds %v, want nothing: the unfit one is removed", left)
			}
			h.requireCount(EventDiscarded, 1)
			if _, ok := h.logged("info", opTake, "removed a ready worktree nobody should take"); !ok {
				t.Fatal("the removal was not recorded")
			}
		})
	}
}

func TestATakeThatFailsLeavesNothingAndFailsTheCreate(t *testing.T) {
	tests := []struct {
		name string
		// step is the git call that fails.
		step string
		// deleted says whether the take had made the branch.
		deleted bool
	}{
		{"the switch", "switch-new", false},
		{"the move, after its rename", "move", true},
		{"the hand-over", "hand-over", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := filled(t)
			h.git.fail[tc.step] = errors.New("git exploded")

			// Act
			_, err := h.create("fix")

			// Assert
			if err == nil || !strings.Contains(err.Error(), "git exploded") {
				t.Fatalf("Create = %v, want the step's failure", err)
			}
			if h.git.made("create") != 0 {
				t.Fatalf("calls = %v, want no ordinary add behind a failed take", h.git.calls)
			}
			if left := h.leftovers(); exists(t, h.dir("fix")) || len(left) != 0 || h.git.branches["fix"] {
				t.Fatalf("left: dir %v, ready directory %v, branches %v; want nothing", exists(t, h.dir("fix")), left, h.git.branches)
			}
			if got := h.git.made("delete-branch") == 1; got != tc.deleted {
				t.Fatalf("the branch was removed = %v, want %v", got, tc.deleted)
			}
			if _, ok := h.logged("info", opMake, "could not be taken"); !ok {
				t.Fatal("the failed take was not recorded")
			}
		})
	}
}

func TestATakeOntoABranchThatExistsNeverDeletesIt(t *testing.T) {
	// Arrange: git refuses to make the branch, which is somebody's.
	h := filled(t)
	h.git.branches["fix"] = true

	// Act
	_, err := h.create("fix")

	// Assert
	if err == nil || !h.git.branches["fix"] || h.git.made("delete-branch") != 0 {
		t.Fatalf("Create = %v, branches %v; want git's refusal and the branch kept", err, h.git.branches)
	}
}

func TestAFailedRestoreNeverDeletesTheWorkspacesBranch(t *testing.T) {
	for _, step := range []string{"switch", "move", "hand-over"} {
		t.Run(step, func(t *testing.T) {
			// Arrange: the branch stood before the take, with the user's work.
			h := filled(t)
			h.git.branches["fix"] = true
			h.git.fail[step] = errors.New("git exploded")

			// Act
			_, err := h.p.Restore(context.Background(), h.repo, h.dir("fix"), "fix")

			// Assert
			if err == nil || !h.git.branches["fix"] || h.git.made("delete-branch") != 0 {
				t.Fatalf("Restore = %v, branches %v; want the failure and the branch kept", err, h.git.branches)
			}
			if left := h.leftovers(); exists(t, h.dir("fix")) || len(left) != 0 {
				t.Fatalf("left: dir %v, ready directory %v; want the take's own tree gone", exists(t, h.dir("fix")), left)
			}
		})
	}
}

func TestAFailedTakeNeverRemovesSomebodyElsesDirectory(t *testing.T) {
	// Arrange: another workspace's worktree, with work in it, comes to stand at
	// the same directory while the tree is switched, so the move refuses it.
	h := filled(t)
	h.git.during["switch-new"] = func(context.Context) {
		if err := errors.Join(os.MkdirAll(filepath.Join(h.dir("fix"), "theirs"), 0o755), os.WriteFile(filepath.Join(h.dir("fix"), ".git"), []byte("another"), 0o644)); err != nil {
			t.Error(err)
		}
	}

	// Act
	_, err := h.create("fix")

	// Assert
	if err == nil || !exists(t, filepath.Join(h.dir("fix"), "theirs")) || len(h.leftovers()) != 0 || h.git.branches["fix"] {
		t.Fatalf("Create = %v, theirs stands %v, left %v, branches %v; want theirs kept, and the tree and its branch gone", err, exists(t, filepath.Join(h.dir("fix"), "theirs")), h.leftovers(), h.git.branches)
	}
}

func TestACancelledTakeIsUndone(t *testing.T) {
	// Arrange: the create ends while git switches the tree.
	h := filled(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.git.during["switch-new"] = func(context.Context) { cancel() }

	// Act
	_, err := h.p.Create(ctx, h.repo, "fix", "main", h.dir("fix"))

	// Assert
	if !errors.Is(err, context.Canceled) || len(h.leftovers()) != 0 || exists(t, h.dir("fix")) {
		t.Fatalf("Create = %v, left %v; want the take undone past its context's end", err, h.leftovers())
	}
}

func TestASwitchKilledOnceItMadeTheBranchLeavesNoBranch(t *testing.T) {
	// Arrange: the create ends after git made the branch and before it answered.
	h := filled(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.git.during["switch-new"] = func(context.Context) {
		id, _, _ := strings.Cut(h.ids(stateTaken)[0], ".")
		h.git.mu.Lock()
		h.git.branches["fix"], h.git.on[id] = true, "fix"
		h.git.mu.Unlock()
		cancel()
	}

	// Act
	_, err := h.p.Create(ctx, h.repo, "fix", "main", h.dir("fix"))

	// Assert
	if !errors.Is(err, context.Canceled) || h.git.branches["fix"] || len(h.leftovers()) != 0 {
		t.Fatalf("Create = %v, branches %v, left %v; want nothing of the take left", err, h.git.branches, h.leftovers())
	}
}

func TestATakeWhoseBranchCannotBeToldLeavesTheBranch(t *testing.T) {
	// Arrange
	h := filled(t)
	h.git.fail["move"], h.git.fail["on-branch"] = errors.New("git exploded"), errors.New("no HEAD")

	// Act
	_, err := h.create("fix")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no HEAD") || h.git.made("delete-branch") != 0 || len(h.leftovers()) != 0 {
		t.Fatalf("Create = %v, calls %v; want both failures and no branch deleted on a guess", err, h.git.calls)
	}
}

func TestATakeThatCannotReadTheRepositoryFailsAndLeavesItsTreeToTheFiller(t *testing.T) {
	for _, read := range []string{"facts", "registered"} {
		t.Run(read, func(t *testing.T) {
			// Arrange
			h := filled(t)
			h.git.fail[read] = errors.New("git exploded")

			// Act
			_, err := h.create("fix")
			delete(h.git.fail, read)
			h.fill()

			// Assert
			if err == nil || len(h.ids(stateReady)) != DefaultCount || len(h.leftovers()) != 0 {
				t.Fatalf("Create = %v, ready %v, left %v; want the failure, and two ready after the next filling", err, h.ids(stateReady), h.leftovers())
			}
		})
	}
}

func TestATakeThatCannotTellWhetherItsTreeIsCleanRemovesIt(t *testing.T) {
	// Arrange
	h := filled(t)
	h.git.fail["clean"] = errors.New("git exploded")

	// Act
	_, err := h.create("fix")

	// Assert
	if err == nil || len(h.ids(stateReady)) != DefaultCount-1 || len(h.leftovers()) != 0 {
		t.Fatalf("Create = %v, ready %v; want the failure and that tree gone", err, h.ids(stateReady))
	}
}

func TestATreeThatCannotBeRemovedKeepsItsStateForTheNextFilling(t *testing.T) {
	// Arrange
	h := filled(t)
	h.git.fail["switch-new"], h.git.fail["remove"] = errors.New("git exploded"), errors.New("disk refused")

	// Act
	_, err := h.create("fix")

	// Assert: the state stands, unlocked, so the next filling finds the tree.
	if err == nil || !strings.Contains(err.Error(), "disk refused") {
		t.Fatalf("Create = %v, want both failures", err)
	}
	taken := h.ids(stateTaken)
	if len(taken) != 1 {
		t.Fatalf("taken = %v, want the tree's state kept", taken)
	}
	if held, err := hold(h.home, taken[0], stateTaken); err != nil || held == nil {
		t.Fatalf("hold = %v, %v; want it unlocked", held, err)
	}
}

func TestTwoTakesNeverGetOneTree(t *testing.T) {
	// Arrange: two pools, as the two daemons of a handover have, and more
	// creates than ready trees.
	h := filled(t)
	pools := []*Pool{h.p, h.pool()}
	const creates = 6
	origins := make([]Origin, creates)
	errs := make([]error, creates)
	var wg sync.WaitGroup

	// Act
	for i := range creates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := "w" + string(rune('a'+i))
			origins[i], errs[i] = pools[i%2].Create(context.Background(), h.repo, name, "main", h.dir(name))
		}()
	}
	wg.Wait()

	// Assert
	taken := map[string]bool{}
	for i := range creates {
		if errs[i] != nil {
			t.Fatalf("create %d: %v", i, errs[i])
		}
		if origins[i] == Taken {
			held, err := os.ReadFile(filepath.Join(h.dir("w"+string(rune('a'+i))), ".git"))
			if err != nil || taken[string(held)] {
				t.Fatalf("create %d holds %q (%v), already another's: %v", i, held, err, taken)
			}
			taken[string(held)] = true
		}
	}
	if len(taken) != DefaultCount {
		t.Fatalf("taken = %v, want each of the %d ready trees once", taken, DefaultCount)
	}
}

func TestAnOrdinaryAddThatFailsIsReturned(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.fail["create"], h.git.fail["restore"] = errors.New("git exploded"), errors.New("git exploded")

	// Act
	_, createErr := h.create("fix")
	_, restoreErr := h.p.Restore(context.Background(), h.repo, h.dir("fix"), "fix")

	// Assert
	if createErr == nil || restoreErr == nil {
		t.Fatalf("Create = %v, Restore = %v; want git's failure of each", createErr, restoreErr)
	}
	if exists(t, filepath.Join(h.home, usedFile)) {
		t.Fatal("a worktree that was not made dated the repository's use")
	}
}

func TestATakeInAnUnreadableRepositoryFailsLoudly(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.p.Create(context.Background(), filepath.Join(h.repo, "absent"), "fix", "main", h.dir("fix"))

	// Assert
	if _, ok := h.logged("error", opTake, "could not clear what a take that died left"); err == nil || !ok {
		t.Fatalf("Create = %v, logged %v; want the unreadable repository on record", err, ok)
	}
}

func TestAReadyDirectoryThatCannotBeListedFailsTheTake(t *testing.T) {
	// Arrange: a file stands where the ready directory belongs.
	h := newHarness(t)
	if err := os.WriteFile(h.home, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := h.create("fix")

	// Assert
	if _, ok := h.logged("error", opTake, "could not clear"); err == nil || !ok {
		t.Fatalf("Create = %v, logged %v; want the failure on record", err, ok)
	}
}

func TestCreateWithNoBaseIsADefect(t *testing.T) {
	h := newHarness(t)
	defer func() {
		if recover() == nil {
			t.Fatal("Create of a new branch at no commit did not panic")
		}
	}()
	_, _ = h.p.Create(context.Background(), h.repo, "fix", "", h.dir("fix"))
}

func TestAStateFileThatWillNotGoFailsNoCreate(t *testing.T) {
	// Arrange: the state file is gone by the time the take would remove it.
	h := filled(t)
	h.git.during["hand-over"] = func(context.Context) {
		if err := os.Remove(filepath.Join(h.home, h.ids(stateTaken)[0]+stateTaken)); err != nil {
			t.Error(err)
		}
	}

	// Act
	origin, err := h.create("fix")

	// Assert
	if _, ok := h.logged("error", opTake, "state file could not be removed"); err != nil || origin != Taken || !ok {
		t.Fatalf("Create = %q, %v, logged %v; want the workspace its tree and an ERROR record", origin, err, ok)
	}
}

func TestSettleEndsOnlyTheDeadTakesOfOneDirectory(t *testing.T) {
	// Arrange: a take of another directory died too, and one is still at work.
	h := filled(t)
	h.deadTake("fix")
	live := h.liveTake("other")

	// Act
	err := h.p.Settle(context.Background(), h.repo, h.dir("fix"))

	// Assert
	if left := h.ids(stateTaken); err != nil || len(left) != 1 || !exists(t, live.dir()) {
		t.Fatalf("Settle = %v, taken %v; want the other directory's take alone", err, left)
	}
	if err := live.release(); err != nil {
		t.Fatal(err)
	}
}

func TestSettleTakesADeadTakeOverFromTheFillerClearingIt(t *testing.T) {
	// Arrange: the filler is removing the dead take's tree when a lead's cut
	// settles it. The filler's git ends only once the settling stopped it.
	h := filled(t)
	dead := h.deadTake("fix")
	type answer struct {
		err    error
		stands bool
	}
	settled := make(chan answer, 1)
	var once sync.Once
	h.git.during["remove"] = func(ctx context.Context) {
		once.Do(func() {
			go func() {
				err := h.p.Settle(context.Background(), h.repo, h.dir("fix"))
				settled <- answer{err, exists(t, dead.dir())}
			}()
			<-ctx.Done()
		})
	}

	// Act
	h.fill()

	// Assert: nothing of the take is left when Settle answers.
	if got := <-settled; got.err != nil || got.stands || len(h.ids(stateTaken)) != 0 {
		t.Fatalf("Settle = %v with the tree standing %v, taken %v; want it gone", got.err, got.stands, h.ids(stateTaken))
	}
}

func TestSettleWaitsForALiveTakeOfItsDirectoryUntilItsContextEnds(t *testing.T) {
	// Arrange
	h := filled(t)
	live := h.liveTake("fix")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := h.p.Settle(ctx, h.repo, h.dir("fix"))

	// Assert
	if !errors.Is(err, context.Canceled) || !exists(t, live.dir()) {
		t.Fatalf("Settle = %v; want its context's end, and the live take's tree left standing", err)
	}
	if err := live.release(); err != nil {
		t.Fatal(err)
	}
}

func TestCreateFirstEndsADeadTakeOfItsOwnDirectory(t *testing.T) {
	// Arrange: a take of the same directory died holding the branch.
	h := filled(t)
	dead := h.deadTake("fix")

	// Act
	origin, err := h.create("fix")

	// Assert
	if err != nil || origin != Taken || exists(t, dead.dir()) {
		t.Fatalf("Create = %q, %v, the dead take's tree stands %v; want it gone and a take", origin, err, exists(t, dead.dir()))
	}
}

func TestAUseThatCannotBeDatedIsRecordedAndFailsNoCreate(t *testing.T) {
	// Arrange: a directory stands at the use stamp's name.
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Join(h.home, usedFile), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	origin, err := h.create("fix")

	// Assert
	if _, ok := h.logged("error", opMake, "could not date a repository's last use"); err != nil || origin != Made || !ok {
		t.Fatalf("Create = %q, %v, logged %v; want the worktree and an ERROR record", origin, err, ok)
	}
}

func TestTakeableOnlyInTheRepositorysOwnWorktreesDirectory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      func(t *testing.T, h *harness) string
		why     Why
		wantErr bool
	}{
		{name: "its own spelling", in: func(_ *testing.T, h *harness) string { return h.parent }},
		{name: "a link to it", in: func(t *testing.T, h *harness) string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(h.parent, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{name: "another directory", in: func(t *testing.T, _ *harness) string { return t.TempDir() }, why: WhyElsewhere},
		{name: "one that does not exist", in: func(_ *testing.T, h *harness) string { return filepath.Join(h.parent, "absent") }, why: WhyElsewhere},
		{name: "one that cannot be read", in: func(t *testing.T, h *harness) string {
			file := filepath.Join(h.parent, "file")
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(file, "x")
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			dir := filepath.Join(tc.in(t, h), "fix")

			// Act
			ready, why, err := takeable(request{repoDir: h.repo, dir: dir})

			// Assert
			want := ""
			if tc.why == "" && !tc.wantErr {
				want = h.home
			}
			if (err != nil) != tc.wantErr || why != tc.why || ready != want {
				t.Fatalf("takeable = %q, %q, %v; want %q, %q, an error %v", ready, why, err, want, tc.why, tc.wantErr)
			}
		})
	}
}

func TestIneligibleOfAnOrdinaryRepositoryIsNothing(t *testing.T) {
	if why := ineligible(gitclient.CheckoutFacts{Commit: tip, Settings: "core.autocrlf\ninput\x00"}); why != "" {
		t.Fatalf("ineligible = %q, want eligible", why)
	}
}

func TestAClaimedTreesStateIsLockedAgainstEveryOther(t *testing.T) {
	// Arrange
	h := filled(t)
	claimed := h.liveTake("fix")

	// Act
	_, _, lockErr := recordlock.TryExistingExclusive(claimed.file())

	// Assert
	if !errors.Is(lockErr, recordlock.ErrWouldBlock) {
		t.Fatalf("a second lock = %v, want it refused while the claim is held", lockErr)
	}
	if err := claimed.release(); err != nil {
		t.Fatal(err)
	}
}
