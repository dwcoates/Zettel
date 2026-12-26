package gitclient

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/logging/childgroup"
)

const addHead = "abc123"

// newAddGit scripts an add in a repository with no registration and no branch
// yet, whose `worktree add` answers as add says. more is matched first. An add only
// a real child can act out (processOnly) gets one.
func newAddGit(t *testing.T, add gitFixture, more ...gitFixture) *fakeGit {
	t.Helper()
	harness := newFakeGit
	if add.processOnly() != "" {
		harness = newFakeGitProcess
	}
	return harness(t, append(more,
		add,
		ok("", "worktree", "list"),
		fails(1, "", "show-ref"),
		ok(addHead+"\n", "rev-parse"),
		fails(128, "fatal: '/wt' is not a working tree\n", "worktree", "remove"),
		ok("", "worktree", "prune"),
	)...)
}

// registers is the `worktree list` that holds dir once made stands.
func registers(dir, made string) gitFixture {
	listed := ok("worktree "+resolvedPath(dir)+"\x00HEAD "+addHead+"\x00detached\x00\x00", "worktree", "list")
	listed.IfPresent = made
	return listed
}

// assertAdded fails unless the one `worktree add` issued is exactly want.
func assertAdded(t *testing.T, fake *fakeGit, want ...string) {
	t.Helper()
	call, found := fake.find("worktree", "add")
	if !found || strings.Join(call.subject(), " ") != strings.Join(want, " ") {
		t.Fatalf("calls = %v, want the add %v", subjects(fake.calls()), want)
	}
}

// scriptedWatcher replaces the checkout watcher with one that looks exactly
// looks times, each a half quiet bound after the last, at what cpu answers for
// that look. It takes no look before start is closed. done is closed on the
// last look.
func scriptedWatcher(t *testing.T, start <-chan struct{}, looks int, cpu func(look, pgid int) (map[int]time.Duration, error)) (done chan struct{}) {
	t.Helper()
	ticks := make(chan time.Time, looks)
	for range looks {
		ticks <- time.Time{}
	}
	done = make(chan struct{})
	now, n := time.Unix(0, 0), 0
	previous := checkoutWatcher
	checkoutWatcher = watcher{
		ticks: func() (<-chan time.Time, func()) {
			<-start
			return ticks, func() {}
		},
		now: func() time.Time { return now },
		cpu: func(pgid int) (map[int]time.Duration, error) {
			n++
			now = now.Add(checkoutQuietBound / 2)
			if n == looks {
				defer close(done)
			}
			return cpu(n, pgid)
		},
	}
	t.Cleanup(func() { checkoutWatcher = previous })
	return done
}

func idle(_, pgid int) (map[int]time.Duration, error) { return map[int]time.Duration{pgid: 0}, nil }

// started is a start that has already happened.
func started() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

func TestProgressedIsAnySignOfLife(t *testing.T) {
	before := look{output: 10, cpu: map[int]time.Duration{7: time.Second}}
	tests := []struct {
		name  string
		after look
		want  bool
	}{
		{name: "nothing moved", after: look{output: 10, cpu: map[int]time.Duration{7: time.Second}}},
		{name: "more output", after: look{output: 11, cpu: map[int]time.Duration{7: time.Second}}, want: true},
		{name: "a new process", after: look{output: 10, cpu: map[int]time.Duration{7: time.Second, 8: 0}}, want: true},
		{name: "CPU spent", after: look{output: 10, cpu: map[int]time.Duration{7: time.Second + minCPUProgress}}, want: true},
		{name: "a wake's worth of CPU", after: look{output: 10, cpu: map[int]time.Duration{7: time.Second + minCPUProgress - 1}}},
		{name: "a process gone", after: look{output: 10, cpu: map[int]time.Duration{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := progressed(before, tt.after)

			// Assert
			if got != tt.want {
				t.Fatalf("progressed = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAQuietAddIsKilledWithEverythingItStarted(t *testing.T) {
	// Arrange: an add that starts a process of its own and then hangs, never
	// moving again after the first look.
	git, surfaces := newTestClient(t)
	holder, hang := newFifo(t), newFifo(t)
	add := blocks(hang, "worktree", "add")
	add.HolderFifo = holder
	fake := newAddGit(t, add)
	running := make(chan struct{})
	scriptedWatcher(t, running, 3, idle)
	done := make(chan error, 1)

	// Act: the looks begin once the add is running.
	go func() {
		done <- git.CreateWorktree(context.Background(), "/repo", "feature", "master", filepath.Join(t.TempDir(), "wt"))
	}()
	awaitOpen(t, hang)
	close(running)
	err := <-done

	// Assert
	var stalled *Stalled
	if !errors.As(err, &stalled) || stalled.Quiet != checkoutQuietBound {
		t.Fatalf("CreateWorktree = %v, want a stall of %s", err, checkoutQuietBound)
	}
	if IsCancelled(err) {
		t.Fatal("a stall reads as a cancellation, which callers take for the daemon standing down")
	}
	call, _ := fake.find("worktree", "add")
	if live, listErr := childgroup.LiveMembers(call.Pid); listErr != nil || len(live) != 0 {
		t.Fatalf("the add's process group holds %v (%v), want none", live, listErr)
	}
	record, found := recordFor(surfaces.records(), "info", "daemon.gitclient.create_worktree")
	if !found || record.Context["quiet_ms"] != checkoutQuietBound.Milliseconds() {
		t.Fatalf("records = %+v, want the kill naming its quiet spell", surfaces.records())
	}
}

func TestAnAddThatKeepsMovingOutlivesTheQuietBound(t *testing.T) {
	// Arrange: ten looks, five times the quiet bound, each seeing CPU spent.
	git, _ := newTestClient(t)
	fifo := newFifo(t)
	newAddGit(t, blocks(fifo, "worktree", "add"))
	seen := scriptedWatcher(t, started(), 10, func(n, pgid int) (map[int]time.Duration, error) {
		return map[int]time.Duration{pgid: time.Duration(n) * time.Second}, nil
	})
	done := make(chan error, 1)
	go func() {
		done <- git.CreateWorktree(context.Background(), "/repo", "feature", "master", filepath.Join(t.TempDir(), "wt"))
	}()
	release, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("meet the fake git: %v", err)
	}
	t.Cleanup(func() { release.Close() })

	// Act: after every look, the add is let finish.
	<-seen
	if _, err := release.Write([]byte{1}); err != nil {
		t.Fatalf("release the add: %v (%v)", err, <-done)
	}

	// Assert
	if err := <-done; err != nil {
		t.Fatalf("CreateWorktree = %v, want success", err)
	}
}

func TestALookThatFailsIsRecordedAndShowsNoMovement(t *testing.T) {
	// Arrange
	git, surfaces := newTestClient(t)
	newAddGit(t, blocks(newFifo(t), "worktree", "add"))
	scriptedWatcher(t, started(), 2, func(int, int) (map[int]time.Duration, error) { return nil, errors.New("no process table") })

	// Act
	err := git.CreateWorktree(context.Background(), "/repo", "feature", "master", filepath.Join(t.TempDir(), "wt"))

	// Assert
	var stalled *Stalled
	if !errors.As(err, &stalled) {
		t.Fatalf("CreateWorktree = %v, want a stall", err)
	}
	record, found := recordFor(surfaces.records(), "error", "daemon.gitclient.create_worktree")
	if !found || record.Context["cause"] != "no process table" {
		t.Fatalf("records = %+v, want the failed look at ERROR", surfaces.records())
	}
}

func TestGroupCPUReadsTheMembersOfTheGroup(t *testing.T) {
	// Act: this test's own process group.
	spent, err := groupCPU(syscall.Getpgrp())

	// Assert
	if err != nil || spent[os.Getpid()] <= 0 {
		t.Fatalf("groupCPU = %v, %v; want this process's CPU among its group's", spent, err)
	}
}

// failedAdd is one arrangement of a failing add and what it must leave.
type failedAdd struct {
	name string
	// before arranges what stands at the worktree's directory.
	before func(t *testing.T, dir string)
	// registered and branchStood say git already held them.
	registered, branchStood bool
	// spelled is the name git lists the worktree under, "wt" when empty.
	spelled          string
	wantDir          string // "gone", "empty" or "kept"
	wantUnregister   bool
	wantBranchDelete bool
}

func TestAFailedAddRemovesOnlyWhatItMade(t *testing.T) {
	absent := func(*testing.T, string) {}
	empty := func(t *testing.T, dir string) {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	occupied := func(t *testing.T, dir string) {
		if err := os.MkdirAll(filepath.Join(dir, "theirs"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tests := []failedAdd{
		{name: "a new tree and branch", before: absent, wantDir: "gone", wantUnregister: true, wantBranchDelete: true},
		{name: "an empty directory that stood", before: empty, wantDir: "empty", wantUnregister: true, wantBranchDelete: true},
		{name: "an occupied directory that stood", before: occupied, wantDir: "kept", wantBranchDelete: true},
		{name: "a branch that stood", before: absent, branchStood: true, wantDir: "gone", wantUnregister: true},
		{name: "a registration that stood", before: absent, registered: true, wantDir: "gone", wantBranchDelete: true},
		{name: "a registration that stood under another case", before: absent, registered: true, spelled: "WT", wantDir: "gone", wantBranchDelete: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: an add that makes the branch and a tree, then fails.
			git, surfaces := newTestClient(t)
			root := t.TempDir()
			dir, made := filepath.Join(root, "wt"), filepath.Join(root, "branch-made")
			tt.before(t, dir)
			add := fails(128, "fatal: the hook failed\n", "worktree", "add")
			add.MakeDir, add.MakeAlso = filepath.Join(dir, "half"), made
			listed := registers(filepath.Join(root, cmp.Or(tt.spelled, "wt")), made)
			if tt.registered {
				listed.IfPresent = ""
			}
			stands := ok("", "show-ref")
			if !tt.branchStood {
				stands.IfPresent = made
			}
			fake := newAddGit(t, add,
				listed,
				stands,
				ok("", "worktree", "remove"),
				ok("", "update-ref"),
			)

			// Act
			err := git.CreateWorktree(context.Background(), "/repo", "feature", "master", dir)

			// Assert
			var failure *Error
			if !errors.As(err, &failure) || !strings.Contains(failure.Stderr, "the hook failed") {
				t.Fatalf("CreateWorktree = %v, want the add's own failure", err)
			}
			entries, readErr := os.ReadDir(dir)
			switch tt.wantDir {
			case "gone":
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("directory = %v, %v; want it gone", entries, readErr)
				}
			case "empty":
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("directory = %v, %v; want it standing empty", entries, readErr)
				}
			case "kept":
				if _, err := os.Stat(filepath.Join(dir, "theirs")); err != nil {
					t.Fatalf("what stood in the directory: %v", err)
				}
			}
			removal, unregistered := fake.find("worktree", "remove")
			if unregistered != tt.wantUnregister {
				t.Fatalf("unregistered = %v, want %v", unregistered, tt.wantUnregister)
			}
			if unregistered && strings.Join(removal.subject(), " ") != "worktree remove --force --force "+dir {
				t.Fatalf("removal = %v, want it forced past the add's lock", removal.subject())
			}
			deletion, deleted := fake.find("update-ref")
			if deleted != tt.wantBranchDelete {
				t.Fatalf("branch deleted = %v, want %v", deleted, tt.wantBranchDelete)
			}
			if deleted && strings.Join(deletion.subject(), " ") != "update-ref -d refs/heads/feature "+addHead {
				t.Fatalf("deletion = %v, want only the commit the add cut", deletion.subject())
			}
			if _, found := recordFor(surfaces.records(), "info", "daemon.gitclient.create_worktree"); !found {
				t.Fatalf("records = %+v, want what was removed recorded", surfaces.records())
			}
		})
	}
}

func TestACancelledAddStillRemovesWhatItMade(t *testing.T) {
	// Arrange
	git, surfaces := newTestClient(t)
	fifo := newFifo(t)
	dir := filepath.Join(t.TempDir(), "wt")
	fake := newAddGit(t, blocks(fifo, "worktree", "add"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- git.CreateWorktree(ctx, "/repo", "feature", "master", dir) }()
	awaitOpen(t, fifo)
	if err := os.MkdirAll(filepath.Join(dir, "half"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	cancel()
	err := <-done

	// Assert
	if !IsCancelled(err) {
		t.Fatalf("CreateWorktree = %v, want the cancellation", err)
	}
	if _, statErr := os.Stat(dir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("directory: %v, want it gone", statErr)
	}
	// The add was cut before git registered its tree, so git is asked to
	// remove nothing, and nothing failed.
	fake.assertNever("worktree", "remove")
	for _, r := range surfaces.records() {
		if r.Level == "error" {
			t.Fatalf("record = %+v, want no error for an add cut before it registered anything", r)
		}
	}
}

func TestAFailedRestoreRemovesItsTreeAndNoBranch(t *testing.T) {
	// Arrange
	git, _ := newTestClient(t)
	dir := filepath.Join(t.TempDir(), "wt")
	add := fails(128, "fatal: the hook failed\n", "worktree", "add")
	add.MakeDir = dir
	fake := newAddGit(t, add)

	// Act
	err := git.RestoreWorktree(context.Background(), "/repo", dir, "feature")

	// Assert
	if _, statErr := os.Stat(dir); err == nil || !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("RestoreWorktree = %v, directory %v; want a failure and no directory", err, statErr)
	}
	fake.assertNever("update-ref")
	fake.assertNever("show-ref")
}

func TestACleanupThatFailsIsRecordedAndReturnedBesideTheCause(t *testing.T) {
	tests := []struct {
		name    string
		failing []string
		want    string
	}{
		{name: "the look for the registration", failing: []string{"worktree", "list"}, want: "look for the registration"},
		{name: "the registration", failing: []string{"worktree", "remove"}, want: "remove the registration"},
		{name: "the branch", failing: []string{"update-ref"}, want: "delete the branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			git, surfaces := newTestClient(t)
			root := t.TempDir()
			dir, made := filepath.Join(root, "wt"), filepath.Join(root, "branch-made")
			add := fails(128, "fatal: the hook failed\n", "worktree", "add")
			add.MakeDir = made
			stands := ok("", "show-ref")
			stands.IfPresent = made
			refused := fails(1, "fatal: refused\n", tt.failing...)
			refused.IfPresent = made
			newAddGit(t, add,
				refused,
				registers(dir, made),
				stands,
				ok("", "worktree", "remove"),
				ok("", "update-ref"),
			)

			// Act
			err := git.CreateWorktree(context.Background(), "/repo", "feature", "master", dir)

			// Assert
			if err == nil || !strings.Contains(err.Error(), "worktree add") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("CreateWorktree = %v, want the add's failure joined with %q", err, tt.want)
			}
			var found bool
			for _, r := range surfaces.records() {
				found = found || r.Level == "error" && r.Context["cleanup_cause"] != nil
			}
			if !found {
				t.Fatalf("records = %+v, want the failed cleanup at ERROR", surfaces.records())
			}
		})
	}
}

func TestAnAddIsNotIssuedWhenWhatStandsCannotBeRead(t *testing.T) {
	tests := []struct {
		name    string
		failing string
	}{
		{name: "the worktrees", failing: "worktree"},
		{name: "the base ref", failing: "rev-parse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			git, _ := newTestClient(t)
			fake := newAddGit(t, ok("", "worktree", "add"), fails(128, "fatal: unreadable\n", tt.failing))

			// Act
			err := git.CreateWorktree(context.Background(), "/repo", "feature", "master", filepath.Join(t.TempDir(), "wt"))

			// Assert
			if err == nil {
				t.Fatal("CreateWorktree succeeded, want the read's failure")
			}
			fake.assertNever("worktree", "add")
		})
	}
}

func TestTheWatchedAddIsBuiltAsEveryGitIs(t *testing.T) {
	// Arrange
	git, _ := newTestClient(t)
	t.Setenv("GIT_DIR", "/elsewhere")
	fake := newAddGit(t, ok("", "worktree", "add"))

	// Act
	err := git.CreateWorktree(context.Background(), "/repo", "feature", "master", filepath.Join(t.TempDir(), "wt"))

	// Assert
	call, found := fake.find("worktree", "add")
	if err != nil || !found || call.dashCDir() != "/repo" || len(envValues(call.Env, "GIT_DIR")) != 0 {
		t.Fatalf("add = %+v (%v), want -C /repo in the scrubbed environment", call, err)
	}
}

func TestTheWatchedAddIsCountedAsEveryGitIs(t *testing.T) {
	// Arrange
	git, surfaces := newTestClient(t)
	fake := newAddGit(t, ok("", "worktree", "add"))

	// Act
	err := git.CreateWorktree(context.Background(), "/repo", "feature", "master", filepath.Join(t.TempDir(), "wt"))

	// Assert: every git ran is counted once, the add, which runs last, included.
	counted, calls := surfaces.processes, fake.calls()
	if err != nil || len(calls) == 0 || len(counted) != len(calls) {
		t.Fatalf("counted %+v for the calls %v (%v), want one each", counted, subjects(calls), err)
	}
	last := counted[len(counted)-1]
	if !hasPrefix(calls[len(calls)-1].subject(), []string{"worktree", "add"}) || last.operation != "daemon.gitclient.create_worktree" || last.outcome != ProcessOK {
		t.Fatalf("the last call, %v, is counted as %+v, want the add as %q", calls[len(calls)-1].subject(), last, ProcessOK)
	}
}

// resolvedPath is path with its parent's links resolved, as git prints a
// worktree's directory; the path itself may not exist.
func resolvedPath(path string) string {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Join(parent, filepath.Base(path))
}
