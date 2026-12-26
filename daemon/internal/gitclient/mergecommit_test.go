package gitclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"zettel/daemon/internal/dlog"
)

const commitMergeOp = "daemon.gitclient.commit_merge"

// aMerge is a merge commit of a branch checked out at DIR.
func aMerge(dir string) MergeCommit {
	return MergeCommit{Dir: dir, Base: "thebase", Head: "thehead", Message: "merge(master): feature"}
}

// mergeHookPaths is `rev-parse --git-path` naming each merge hook under
// HOOKS, a line each.
func mergeHookPaths(hooks string) gitFixture {
	var b strings.Builder
	for _, name := range []string{hookPreMergeCommit, hookPrepareCommitMsg, hookCommitMsg} {
		b.WriteString(filepath.Join(hooks, name) + "\n")
	}
	return ok(b.String(), "rev-parse")
}

// installHooks writes an executable file for each of NAMES and answers their
// directory.
func installHooks(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// plainRepo is a repository with no merge setting and no hook, whose head
// descends from its base.
func plainRepo(t *testing.T) []gitFixture {
	return []gitFixture{
		ok("", "merge-base"), fails(1, "", "config"), mergeHookPaths(t.TempDir()), ok("0f0f0f\n", "commit-tree"),
	}
}

// TestCommitMergeMakesTheCommitOfTheHeadsTree pins every git of one merge
// commit: four processes that read and write objects, none of which checks a
// tree out, moves a ref or touches an index.
func TestCommitMergeMakesTheCommitOfTheHeadsTree(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	fake := newFakeGit(t, plainRepo(t)...)

	// Act.
	sha, err := git.CommitMerge(context.Background(), aMerge("/repo"))

	// Assert.
	if err != nil || sha != "0f0f0f" {
		t.Fatalf("CommitMerge = %q, %v; want the commit git printed", sha, err)
	}
	if calls := fake.calls(); len(calls) != 4 {
		t.Fatalf("git ran %d times, want 4: %v", len(calls), subjects(calls))
	}
	fake.assertSubject(0, "merge-base", "--is-ancestor", "thebase", "thehead")
	fake.assertSubject(1, "config", "--type=bool", "--get-regexp", `^(commit\.gpgsign|merge\.verifysignatures)$`)
	fake.assertSubject(2, "rev-parse", "--git-path", "hooks/pre-merge-commit", "--git-path", "hooks/prepare-commit-msg", "--git-path", "hooks/commit-msg")
	fake.assertSubject(3, "commit-tree", "-p", "thebase", "-p", "thehead", "-m", "merge(master): feature", "thehead^{tree}")
	if rec, found := dlog.FindRecord(surfaces.records(), dlog.RecordQuery{Level: "debug", Operation: commitMergeOp, Message: "the merge commit was made of the head's own tree"}); !found || rec.Context["sha"] != "0f0f0f" {
		t.Fatalf("records = %+v, want the commit made", surfaces.records())
	}
}

// TestCommitMergeRefusesAHeadThatDoesNotDescendFromItsBase covers the
// invariant the head's tree rests on: nothing is made, and nothing else is
// tried.
func TestCommitMergeRefusesAHeadThatDoesNotDescendFromItsBase(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	fake := newFakeGit(t, fails(1, "", "merge-base"))

	// Act.
	sha, err := git.CommitMerge(context.Background(), aMerge("/repo"))

	// Assert.
	var refused *NotDescendedError
	if !errors.As(err, &refused) || *refused != (NotDescendedError{Base: "thebase", Head: "thehead"}) || sha != "" {
		t.Fatalf("CommitMerge = %q, %v; want a *NotDescendedError naming both commits", sha, err)
	}
	fake.only()
	rec, found := recordFor(surfaces.records(), "error", commitMergeOp)
	if !found || rec.Context["base"] != "thebase" || rec.Context["head"] != "thehead" || rec.Context["dir"] != "/repo" {
		t.Fatalf("records = %+v, want the refusal at ERROR naming both commits", surfaces.records())
	}
}

func TestCommitMergePropagatesEachGitFailure(t *testing.T) {
	tests := []struct {
		name     string
		fixtures func(t *testing.T) []gitFixture
	}{
		{name: "the ancestry read", fixtures: func(*testing.T) []gitFixture {
			return []gitFixture{fails(128, "fatal: broken\n", "merge-base")}
		}},
		{name: "the settings read", fixtures: func(*testing.T) []gitFixture {
			return []gitFixture{ok("", "merge-base"), fails(3, "fatal: broken\n", "config")}
		}},
		{name: "the hooks' paths", fixtures: func(*testing.T) []gitFixture {
			return []gitFixture{ok("", "merge-base"), fails(1, "", "config"), fails(128, "fatal: broken\n", "rev-parse")}
		}},
		{name: "a head with no good signature", fixtures: func(*testing.T) []gitFixture {
			return []gitFixture{ok("", "merge-base"), ok("merge.verifysignatures true\n", "config", "--type=bool"), fails(1, "", "config", "--get"), fails(1, "fatal: broken\n", "verify-commit")}
		}},
		{name: "the trust level read", fixtures: func(*testing.T) []gitFixture {
			return []gitFixture{ok("", "merge-base"), ok("merge.verifysignatures true\n", "config", "--type=bool"), fails(3, "fatal: broken\n", "config", "--get")}
		}},
		{name: "a hook that refuses the merge", fixtures: func(t *testing.T) []gitFixture {
			return []gitFixture{ok("", "merge-base"), fails(1, "", "config"),
				mergeHookPaths(installHooks(t, hookPreMergeCommit)), fails(1, "fatal: broken\n", "hook")}
		}},
		{name: "the commit itself", fixtures: func(t *testing.T) []gitFixture {
			return []gitFixture{ok("", "merge-base"), fails(1, "", "config"), mergeHookPaths(t.TempDir()), fails(128, "fatal: broken\n", "commit-tree")}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			fake := newFakeGit(t, tt.fixtures(t)...)

			// Act.
			sha, err := git.CommitMerge(context.Background(), aMerge("/repo"))

			// Assert.
			var failure *Error
			if !errors.As(err, &failure) || !strings.Contains(failure.Stderr, "broken") || sha != "" {
				t.Fatalf("CommitMerge = %q, %v; want git's own failure", sha, err)
			}
			if _, found := dlog.FindRecord(surfaces.records(), dlog.RecordQuery{Level: dlog.LevelError}); !found {
				t.Fatalf("records = %+v, want the failure at ERROR", surfaces.records())
			}
			if calls := fake.calls(); tt.name != "the commit itself" && slices.ContainsFunc(calls, func(c gitCall) bool { return c.subject()[0] == "commit-tree" }) {
				t.Fatalf("a commit was made after the failure: %v", subjects(calls))
			}
		})
	}
}

func TestCommitMergeKeepsTheRepositorysSettings(t *testing.T) {
	tests := []struct {
		name   string
		config string
		// trust answers gpg.minTrustLevel's read, which only a check makes.
		trust      gitFixture
		wantSigned bool
		// wantVerify is the whole signature check, nil for none, and
		// wantTrust the settings it is given for itself.
		wantVerify []string
		wantTrust  []string
	}{
		{name: "neither set", config: "commit.gpgsign false\n"},
		{name: "commits are signed", config: "commit.gpgsign true\n", wantSigned: true},
		{name: "merged heads are verified", config: "merge.verifysignatures true\n", trust: fails(1, "", "config", "--get"),
			wantVerify: []string{"verify-commit", "thehead"}, wantTrust: []string{"gpg.minTrustLevel=marginal"}},
		{name: "merged heads are verified at the trust the repository names", config: "merge.verifysignatures true\n", trust: ok("fully\n", "config", "--get"),
			wantVerify: []string{"verify-commit", "thehead"}},
		{name: "the last file that sets a key counts", config: "commit.gpgsign true\ncommit.gpgsign false\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			fake := newFakeGit(t, ok("", "merge-base"), ok(tt.config, "config", "--type=bool"), ok("", "verify-commit"),
				mergeHookPaths(t.TempDir()), ok("0f0f0f\n", "commit-tree"), tt.trust)

			// Act.
			if _, err := git.CommitMerge(context.Background(), aMerge("/repo")); err != nil {
				t.Fatalf("CommitMerge: %v", err)
			}

			// Assert.
			if _, signed := fake.find("commit-tree", "-S"); signed != tt.wantSigned {
				t.Errorf("signed = %v, want %v: %v", signed, tt.wantSigned, subjects(fake.calls()))
			}
			var verified, trust []string
			for _, call := range fake.calls() {
				if slices.Contains(call.subject(), "verify-commit") {
					verified, trust = call.subject(), call.settings()
				}
			}
			if !slices.Equal(verified, tt.wantVerify) || !slices.Equal(trust, tt.wantTrust) {
				t.Errorf("verified by %v with the settings %v, want %v with %v", verified, trust, tt.wantVerify, tt.wantTrust)
			}
		})
	}
}

func TestCommitMergeRefusesASettingThatIsNoYesOrNo(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	newFakeGit(t, ok("", "merge-base"), ok("commit.gpgsign maybe\n", "config"))

	// Act.
	_, err := git.CommitMerge(context.Background(), aMerge("/repo"))

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "commit.gpgsign maybe") {
		t.Fatalf("CommitMerge = %v, want the setting named", err)
	}
	if _, found := recordFor(surfaces.records(), "error", commitMergeOp); !found {
		t.Fatalf("records = %+v, want the setting at ERROR", surfaces.records())
	}
}

// TestCommitMergeRunsTheHooksGitMergeRuns pins each hook's own arguments, its
// order and its environment.
func TestCommitMergeRunsTheHooksGitMergeRuns(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	hooks := installHooks(t, hookPreMergeCommit, hookPrepareCommitMsg, hookCommitMsg)
	fake := newFakeGit(t, ok("", "merge-base"), fails(1, "", "config"), mergeHookPaths(hooks), ok("", "hook"), ok("0f0f0f\n", "commit-tree"))

	// Act.
	if _, err := git.CommitMerge(context.Background(), aMerge("/repo")); err != nil {
		t.Fatalf("CommitMerge: %v", err)
	}

	// Assert.
	fake.assertSubject(3, "hook", "run", "--ignore-missing", "pre-merge-commit")
	message := fake.call(5).subject()[5]
	if filepath.Base(message) != "MERGE_MSG" {
		t.Fatalf("the message file is %q, want a MERGE_MSG", message)
	}
	fake.assertSubject(4, "hook", "run", "--ignore-missing", "prepare-commit-msg", "--", message, "merge")
	fake.assertSubject(5, "hook", "run", "--ignore-missing", "commit-msg", "--", message)
	fake.assertSubject(6, "commit-tree", "-p", "thebase", "-p", "thehead", "-m", "merge(master): feature", "thehead^{tree}")
	for n := 3; n <= 5; n++ {
		if got := envValues(fake.call(n).Env, "GIT_EDITOR"); !slices.Equal(got, []string{"GIT_EDITOR=:"}) {
			t.Errorf("hook %d ran with %v, want no editor", n, got)
		}
	}
	if _, err := os.Stat(filepath.Dir(message)); !os.IsNotExist(err) {
		t.Errorf("the message's directory outlived the merge: %v", err)
	}
}

// TestCommitMergeFindsAHookGitNamesRelatively covers git's own answer in a
// main worktree, `.git/hooks/<name>`, which is relative to the directory git
// was run on, never to the daemon's.
func TestCommitMergeFindsAHookGitNamesRelatively(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", hookCommitMsg), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGit(t, ok("", "merge-base"), fails(1, "", "config"), mergeHookPaths(".git/hooks"), ok("", "hook"), ok("0f0f0f\n", "commit-tree"))

	// Act.
	if _, err := git.CommitMerge(context.Background(), aMerge(repo)); err != nil {
		t.Fatalf("CommitMerge: %v", err)
	}

	// Assert.
	if _, found := fake.find("hook", "run", "--ignore-missing", hookCommitMsg); !found {
		t.Fatalf("git ran %v, want the repository's commit-msg hook run", subjects(fake.calls()))
	}
}

// TestAHooksPathThroughAFileHasNoHooks covers core.hooksPath=/dev/null, the
// usual way hooks are turned off.
func TestAHooksPathThroughAFileHasNoHooks(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	fake := newFakeGit(t, ok("", "merge-base"), fails(1, "", "config"), mergeHookPaths("/dev/null"), ok("0f0f0f\n", "commit-tree"))

	// Act.
	sha, err := git.CommitMerge(context.Background(), aMerge("/repo"))

	// Assert.
	if err != nil || sha != "0f0f0f" {
		t.Fatalf("CommitMerge = %q, %v; want the commit made with no hook", sha, err)
	}
	fake.assertNever("hook")
}

func TestAMessageDirectoryThatCannotBeRemovedIsRecordedAtError(t *testing.T) {
	// Arrange: the hook makes the directory's parent unwritable, so the
	// directory cannot be taken out of it.
	git, surfaces := newTestClient(t)
	newFakeGitProcess(t)
	parent := existingDir(t, "tmp")
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	t.Setenv("TMPDIR", parent)
	if err := os.WriteFile(gitBinary, []byte("#!/bin/sh\n/bin/chmod 500 \"$TMPDIR\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act.
	message, err := git.(*client).runMergeHooks(context.Background(), commitMergeOp, aMerge("/repo"), []string{hookCommitMsg})

	// Assert: the message stands, and the leftover is recorded.
	if err != nil || message != "merge(master): feature" {
		t.Fatalf("runMergeHooks = %q, %v; want the message kept", message, err)
	}
	if rec, found := recordFor(surfaces.records(), "error", commitMergeOp); !found || filepath.Dir(fmt.Sprint(rec.Context["scratch"])) != parent {
		t.Fatalf("records = %+v, want the directory left at ERROR", surfaces.records())
	}
}

func TestRunMergeHooksFailsWhenTheMessageCannotBeWritten(t *testing.T) {
	// Arrange: a umask that leaves the new directory unwritable by its owner.
	git, surfaces := newTestClient(t)
	fake := newFakeGit(t)
	t.Setenv("TMPDIR", t.TempDir())
	previous := syscall.Umask(0o300)
	defer syscall.Umask(previous)

	// Act.
	_, err := git.(*client).runMergeHooks(context.Background(), commitMergeOp, aMerge("/repo"), []string{hookCommitMsg})

	// Assert.
	if err == nil || len(fake.calls()) != 0 {
		t.Fatalf("runMergeHooks = %v after %v, want a refusal and no hook run", err, subjects(fake.calls()))
	}
	if rec, found := recordFor(surfaces.records(), "error", commitMergeOp); !found || rec.Context["step"] != "write the message" {
		t.Fatalf("records = %+v, want the step at ERROR", surfaces.records())
	}
}

func TestRunMergeHooksAnswersTheMessageTheHooksLeave(t *testing.T) {
	tests := []struct {
		name    string
		hook    string
		want    string
		wantErr string
	}{
		{name: "a hook that rewrites the message", hook: `printf 'rewritten\n\nTrailer: x\n' > "$6"`, want: "rewritten\n\nTrailer: x"},
		{name: "a hook that empties the message", hook: `: > "$6"`, wantErr: "left the message empty"},
		{name: "a hook that removes the message", hook: `/bin/rm "$6"`, wantErr: "read the message back"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a git that acts the hook out on the message file, which
			// is `-C DIR hook run --ignore-missing commit-msg -- FILE`.
			git, surfaces := newTestClient(t)
			newFakeGitProcess(t)
			script := "#!/bin/sh\nshift 2\n" + tt.hook + "\n"
			if err := os.WriteFile(gitBinary, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			// Act.
			got, err := git.(*client).runMergeHooks(context.Background(), commitMergeOp, aMerge("/repo"), []string{hookCommitMsg})

			// Assert.
			if tt.wantErr == "" {
				if err != nil || got != tt.want {
					t.Fatalf("message = %q, %v; want %q", got, err, tt.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("runMergeHooks = %q, %v; want %q", got, err, tt.wantErr)
			}
			if _, found := recordFor(surfaces.records(), "error", commitMergeOp); !found {
				t.Fatalf("records = %+v, want the failure at ERROR", surfaces.records())
			}
		})
	}
}

func TestRunMergeHooksFailsWithNowhereToWriteTheMessage(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	fake := newFakeGit(t)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))

	// Act.
	_, err := git.(*client).runMergeHooks(context.Background(), commitMergeOp, aMerge("/repo"), []string{hookCommitMsg})

	// Assert.
	if err == nil || len(fake.calls()) != 0 {
		t.Fatalf("runMergeHooks = %v after %v, want a refusal and no hook run", err, subjects(fake.calls()))
	}
	if rec, found := recordFor(surfaces.records(), "error", commitMergeOp); !found || rec.Context["step"] != "make a directory" {
		t.Fatalf("records = %+v, want the step at ERROR", surfaces.records())
	}
}

func TestMergeHooksRefusesWhatItCannotRead(t *testing.T) {
	tests := []struct {
		name   string
		answer func(t *testing.T) gitFixture
	}{
		{name: "git names too few paths", answer: func(*testing.T) gitFixture { return ok(".git/hooks/pre-merge-commit\n", "rev-parse") }},
		{name: "a hooks directory that cannot be entered", answer: func(t *testing.T) gitFixture {
			dir := existingDir(t, "hooks")
			chmodUntilCleanup(t, dir, 0)
			return mergeHookPaths(dir)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			newFakeGit(t, tt.answer(t))

			// Act.
			hooks, err := git.(*client).mergeHooks(context.Background(), commitMergeOp, "/repo")

			// Assert.
			if err == nil || hooks != nil {
				t.Fatalf("mergeHooks = %v, %v; want a refusal", hooks, err)
			}
			if _, found := recordFor(surfaces.records(), "error", commitMergeOp); !found {
				t.Fatalf("records = %+v, want the failure at ERROR", surfaces.records())
			}
		})
	}
}
