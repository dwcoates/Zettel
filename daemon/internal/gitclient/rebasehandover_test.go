package gitclient

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/shellword"
)

// standingRebase is a worktree's top with a rebase standing in it whose todo
// list is TODO, and the list's path.
func standingRebase(t *testing.T, todo string) (dir, path string) {
	t.Helper()
	dir = repositoryDir(t)
	state := filepath.Join(dir, ".git", "rebase-merge")
	if err := os.Mkdir(state, 0o755); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(state, rebaseTodoFile)
	if err := os.WriteFile(path, []byte(todo), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func TestContinueCommandIsTheDaemonsOwnContinue(t *testing.T) {
	// Assert: every binding of the daemon's own rebase commands is in it.
	for _, want := range []string{rebaseEnv[0], "rerere.enabled=true", "rerere.autoUpdate=false", "rebase --continue"} {
		if !strings.Contains(ContinueCommand, want) {
			t.Fatalf("ContinueCommand = %q, want %q in it", ContinueCommand, want)
		}
	}
}

func TestRestartCommandReplaysExactlyTheCommitsNamedOntoTheTip(t *testing.T) {
	// Arrange: git runs the sequence editor as a shell command with the list's path
	// after it, so running it that way writes the list git would replay.
	list := filepath.Join(t.TempDir(), "git-rebase-todo")
	if err := os.WriteFile(list, []byte("pick other\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act.
	got := RestartCommand("tip-sha", []string{"one", "two"})

	// Assert.
	editor, rebase, ok := strings.Cut(strings.TrimPrefix(got, `GIT_SEQUENCE_EDITOR="`), `" git `)
	if !ok || !strings.HasSuffix(rebase, "rebase -i --empty=drop tip-sha") {
		t.Fatalf("RestartCommand = %q, want an interactive rebase onto the tip", got)
	}
	if out, err := exec.Command("sh", "-c", `sh -c "`+editor+` \"\$@\"" editor `+shellword.Quote(list)).CombinedOutput(); err != nil {
		t.Fatalf("the sequence editor failed: %v\n%s", err, out)
	}
	if todo, err := os.ReadFile(list); err != nil || string(todo) != "pick one\npick two\n" {
		t.Fatalf("the list git replays is %q, %v; want exactly the commits named, in order", todo, err)
	}
}

func TestHandOverRebaseTakesOutEveryBreakAndNothingElse(t *testing.T) {
	tests := []struct {
		name, todo, want string
	}{
		{name: "breaks between commits", todo: "break\npick aaa one\nbreak\npick bbb two\n", want: "pick aaa one\npick bbb two\n"},
		{name: "a break by its short name", todo: "b\npick aaa one\n", want: "pick aaa one\n"},
		{name: "a list with no break", todo: "pick aaa one\n\n# a comment\n", want: "pick aaa one\n\n# a comment\n"},
		{name: "a commit whose subject says break", todo: "pick aaa break\n", want: "pick aaa break\n"},
		{name: "nothing left", todo: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			dir, path := standingRebase(t, tt.todo)
			fake := newFakeGit(t)

			// Act.
			err := git.HandOverRebase(context.Background(), dir)

			// Assert.
			got, readErr := os.ReadFile(path)
			if err != nil || readErr != nil || string(got) != tt.want {
				t.Fatalf("HandOverRebase = %v, leaving %q (%v); want %q", err, got, readErr, tt.want)
			}
			if calls := fake.calls(); len(calls) != 0 {
				t.Fatalf("git was started: %v", subjects(calls))
			}
		})
	}
}

func TestHandOverRebaseWithNoRebaseStandingFailsLoudly(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)

	// Act.
	err := git.HandOverRebase(context.Background(), repositoryDir(t))

	// Assert.
	if err == nil {
		t.Fatal("HandOverRebase = nil, want the failure")
	}
	if rec, ok := dlog.FindRecord(surfaces.records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.gitclient.hand_over_rebase"}); !ok || rec.Context["cause"] == nil {
		t.Fatalf("record = %+v (found %v), want the failure at ERROR with its cause", rec, ok)
	}
}

func TestRebasePendingCountsTheCommitsNotReached(t *testing.T) {
	tests := []struct {
		name, todo string
		want       int
	}{
		{name: "breaks are no commits", todo: "break\npick aaa one\nbreak\npick bbb two\n", want: 2},
		{name: "every command that takes a commit", todo: "p a\nreword b\nedit c\nsquash d\nfixup e\n", want: 5},
		{name: "comments, blank lines and other commands", todo: "# pick a\n\nexec make\npick b\n", want: 1},
		{name: "the last commit reached", todo: "", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			dir, _ := standingRebase(t, tt.todo)

			// Act.
			pending, standing, err := git.RebasePending(context.Background(), dir)

			// Assert.
			if err != nil || !standing || pending != tt.want {
				t.Fatalf("RebasePending = (%d, %v, %v), want (%d, true, nil)", pending, standing, err, tt.want)
			}
		})
	}
}

func TestRebasePendingWithNoRebaseStanding(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)

	// Act.
	pending, standing, err := git.RebasePending(context.Background(), repositoryDir(t))

	// Assert.
	if err != nil || standing || pending != 0 {
		t.Fatalf("RebasePending = (%d, %v, %v), want (0, false, nil)", pending, standing, err)
	}
}

func TestRebasePendingThatCannotReadTheListFailsLoudly(t *testing.T) {
	// Arrange: a directory where git keeps the list.
	git, surfaces := newTestClient(t)
	dir, path := standingRebase(t, "")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}

	// Act.
	_, standing, err := git.RebasePending(context.Background(), dir)

	// Assert.
	if err == nil || standing {
		t.Fatalf("RebasePending = (%v, %v), want the failure", standing, err)
	}
	if _, ok := dlog.FindRecord(surfaces.records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.gitclient.rebase_pending"}); !ok {
		t.Fatal("the failure must be logged at ERROR")
	}
}

func TestFollowRebaseReportsItsMovesAndItsEnd(t *testing.T) {
	tests := []struct {
		name string
		move func(path string) error
	}{
		{name: "the next commit", move: func(path string) error {
			if err := os.WriteFile(path+".lock", []byte("pick bbb two\n"), 0o644); err != nil {
				return err
			}
			return os.Rename(path+".lock", path)
		}},
		{name: "the end", move: func(path string) error { return os.RemoveAll(filepath.Dir(path)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			dir, path := standingRebase(t, "pick aaa one\npick bbb two\n")
			changes, stop, err := git.FollowRebase(t.Context(), dir)
			if err != nil {
				t.Fatalf("FollowRebase: %v", err)
			}
			defer stop()

			// Act.
			if err := tt.move(path); err != nil {
				t.Fatal(err)
			}

			// Assert.
			if err := <-changes; err != nil {
				t.Fatalf("the follow ended: %v, want the move", err)
			}
		})
	}
}
