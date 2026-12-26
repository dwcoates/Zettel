package gitclient

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakePgrep stands a shell script in for pgrep.
func fakePgrep(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pgrep")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("writing the fake pgrep: %v", err)
	}
	previousBinary, previousBound := pgrepBinary, pgrepBound
	pgrepBinary = path
	// The bound is production's subject only in the test that says so: a shell
	// script under a loaded test host is not pgrep.
	pgrepBound = 30 * time.Second
	t.Cleanup(func() { pgrepBinary, pgrepBound = previousBinary, previousBound })
}

// refusal is git's words for a lock another process holds.
func refusal(lock string) string {
	return "error: Unable to create '" + lock + "': File exists.\n\nerror: could not remove CHERRY_PICK_HEAD\n"
}

func TestARefusedLocksRecordNamesWhatHelpsFindItsHolder(t *testing.T) {
	tests := []struct {
		name    string
		present bool
	}{
		{name: "the lock still stands", present: true},
		{name: "the lock is gone"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			lock := filepath.Join(t.TempDir(), "packed-refs.lock")
			if test.present {
				if err := os.WriteFile(lock, nil, 0o600); err != nil {
					t.Fatalf("writing the lock: %v", err)
				}
			}
			fakePgrep(t, "echo '42 git gc'")
			newFakeGit(t, fails(1, refusal(lock), "rebase", "--continue"), ok("", "diff"))

			// Act.
			_, err := git.ContinueRebase(context.Background(), "/wt")

			// Assert.
			if err == nil {
				t.Fatalf("ContinueRebase = nil, want git's failure")
			}
			record, found := recordFor(surfaces.records(), "error", "daemon.gitclient.continue_rebase")
			if !found {
				t.Fatalf("no ERROR record: %+v", surfaces.records())
			}
			if got := record.Context["lock"]; got != lock {
				t.Fatalf("lock = %v, want %s", got, lock)
			}
			if got := record.Context["lock_present"]; got != test.present {
				t.Fatalf("lock_present = %v, want %v", got, test.present)
			}
			if _, aged := record.Context["lock_age_ms"]; aged != test.present {
				t.Fatalf("lock_age_ms present = %v, want %v", aged, test.present)
			}
			if got, _ := record.Context["host_gits"].([]string); !slices.Equal(got, []string{"42 git gc"}) {
				t.Fatalf("host_gits = %v, want the listed git", record.Context["host_gits"])
			}
			if _, named := record.Context["daemon_gits"]; !named {
				t.Fatalf("the record names no daemon_gits: %+v", record.Context)
			}
		})
	}
}

func TestARefusedBranchRenamesRecordNamesTheLock(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	fakePgrep(t, "exit 1")
	newFakeGit(t,
		ok("", "show-ref", "--verify", "--quiet", "refs/heads/old"),
		fails(1, "", "show-ref", "--verify", "--quiet", "refs/heads/new"),
		fails(128, refusal("/gone/packed-refs.lock"), "branch", "-m"))

	// Act.
	err := git.RenameBranch(context.Background(), "/repo", "old", "new")

	// Assert.
	if err == nil {
		t.Fatalf("RenameBranch = nil, want git's failure")
	}
	record, found := recordFor(surfaces.records(), "error", "daemon.gitclient.rename_branch")
	if !found || record.Context["lock"] != "/gone/packed-refs.lock" {
		t.Fatalf("the ERROR record does not name the lock: %+v", surfaces.records())
	}
}

func TestLockEvidenceIsReadOnlyForARefusedLock(t *testing.T) {
	// Arrange.
	c := &client{}

	// Act.
	got := c.lockEvidence(context.Background(), "fatal: bad revision\n")

	// Assert.
	if got != nil {
		t.Fatalf("lockEvidence = %v, want nil", got)
	}
}

func TestListHostGits(t *testing.T) {
	tests := []struct {
		name    string
		script  string
		want    []string
		wantErr string
	}{
		{name: "lists each process", script: "printf '1 git gc\\n2 git rebase\\n'", want: []string{"1 git gc", "2 git rebase"}},
		{name: "no process matching is an empty answer", script: "exit 1", want: []string{}},
		{name: "a failing pgrep is named", script: "echo broken >&2; exit 2", wantErr: "broken"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			fakePgrep(t, test.script)

			// Act.
			got, err := listHostGits(context.Background())

			// Assert.
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("listHostGits error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(got, test.want) {
				t.Fatalf("listHostGits = %v, %v, want %v", got, err, test.want)
			}
		})
	}
}

func TestAHungListingIsCutAtItsBoundAndRecordedAsThatFailure(t *testing.T) {
	// Arrange: the script waits on a pipe nobody writes.
	fifo := filepath.Join(t.TempDir(), "block")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("making the pipe: %v", err)
	}
	fakePgrep(t, "read line < '"+fifo+"'")
	pgrepBound = time.Millisecond
	c := &client{}

	// Act.
	fields := c.lockEvidence(context.Background(), refusal("/gone/packed-refs.lock"))

	// Assert.
	got, _ := fields["host_gits_error"].(string)
	if !strings.Contains(got, "bound") {
		t.Fatalf("host_gits_error = %v, want the bound named", fields["host_gits_error"])
	}
}

func TestDaemonGitsInFlightAreListedOldestFirstUntilTheyLeave(t *testing.T) {
	// Arrange.
	var running flights
	now := time.Unix(100, 0)
	running.enter(flight{pid: 2, dir: "/b", args: []string{"gc"}, started: now.Add(-time.Second)})
	running.enter(flight{pid: 1, dir: "/a", args: []string{"rebase", "--continue"}, started: now.Add(-2 * time.Second)})
	leave := running.enter(flight{pid: 3, dir: "/c", args: []string{"status"}, started: now})

	// Act.
	leave()
	got := running.list(now)

	// Assert.
	want := []string{"pid 1, 2000ms: git -C /a rebase --continue", "pid 2, 1000ms: git -C /b gc"}
	if !slices.Equal(got, want) {
		t.Fatalf("list = %v, want %v", got, want)
	}
}

// TestAGitIsAmongTheDaemonsGitsFromItsStartToItsExit holds every git the client
// runs to the list, one that is watched for progress included.
func TestAGitIsAmongTheDaemonsGitsFromItsStartToItsExit(t *testing.T) {
	for _, watched := range []bool{false, true} {
		t.Run(fmt.Sprintf("watched: %t", watched), func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			c := git.(*client)
			var during []string
			c.runChild = func(_ context.Context, spec childSpec) childEnd {
				finished := spec.watch(7, func() (int64, error) { return 0, nil })
				during = c.flights.list(time.Now())
				finished()
				return childEnd{pid: 7}
			}
			var steps []string
			args := []string{"status"}
			spec := gitSpec(gitBinary, "/repo", nil, args)
			if watched {
				spec.watch = func(int, func() (int64, error)) func() {
					steps = append(steps, "watched")
					return func() { steps = append(steps, "finished") }
				}
			}

			// Act.
			_, err := c.invokeSpec(context.Background(), "test.operation", spec, "/repo", args)

			// Assert.
			if err != nil || len(during) != 1 || !strings.HasPrefix(during[0], "pid 7, ") || !strings.HasSuffix(during[0], ": git -C /repo status") {
				t.Fatalf("the gits running = %v (%v), want the one", during, err)
			}
			if after := c.flights.list(time.Now()); len(after) != 0 {
				t.Fatalf("the gits running after its exit = %v, want none", after)
			}
			if watched != slices.Equal(steps, []string{"watched", "finished"}) {
				t.Fatalf("the spec's own watch ran %v, want it whole when there is one", steps)
			}
		})
	}
}
