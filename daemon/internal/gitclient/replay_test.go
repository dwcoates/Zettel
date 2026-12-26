package gitclient

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/shellword"
)

// oid is a SHA-1 object id a test names by number.
func oid(n int) string { return fmt.Sprintf("%040x", n) }

// The text every scripted commit carries.
const (
	testAuthor    = "author Some One <one@example.invalid> 1700000001 +0100"
	testCommitter = "Zettel <zettel@example.invalid> 1700000009 +0000"
)

// storedCommit is a commit's stored bytes.
func storedCommit(tree, parent, author, committer, message string) string {
	return "tree " + tree + "\nparent " + parent + "\n" + author + "\ncommitter " + committer + "\n\n" + message
}

// replayScript is a branch of commits to replay onto a tip, and what git
// answers of it. Commit k, counted from 1, has the tree tree(k), and the tree
// replayed(k) once replayed; commit 0 is the first one's parent.
type replayScript struct {
	n int
	// hooks is the repository's hooks directory, which does not exist unless a
	// test makes it.
	hooks string
	// raw overrides the stored bytes of a commit, by its number.
	raw map[int]string
}

func (s replayScript) commit(k int) string   { return oid(0x1000 + k) }
func (s replayScript) tree(k int) string     { return oid(0x2000 + k) }
func (s replayScript) replayed(k int) string { return oid(0x3000 + k) }
func (s replayScript) onto() string          { return oid(0x4000) }
func (s replayScript) ontoTree() string      { return oid(0x4001) }
func (s replayScript) message(k int) string  { return fmt.Sprintf("subject %d\n\nthe body\n", k) }

// commits are the commits to replay, oldest first.
func (s replayScript) commits() []string {
	var out []string
	for k := 1; k <= s.n; k++ {
		out = append(out, s.commit(k))
	}
	return out
}

// branchHead is the commit the branch stands at: the last to replay.
func (s replayScript) branchHead() string { return s.commit(s.n) }

// stored is commit k as git stores it.
func (s replayScript) stored(k int) string {
	if raw, scripted := s.raw[k]; scripted {
		return raw
	}
	parent := oid(0x9999)
	if k > 0 {
		parent = s.commit(k - 1)
	}
	return storedCommit(s.tree(k), parent, testAuthor, "Else <else@example.invalid> 1700000002 +0000", s.message(k))
}

// object is one answer of `cat-file --batch`.
func object(id, kind, raw string) string {
	return fmt.Sprintf("%s %s %d\n%s\n", id, kind, len(raw), raw)
}

// objects is what `cat-file --batch` answers to the whole read.
func (s replayScript) objects() string {
	out := object(s.commit(s.n), "commit", s.stored(s.n))
	out += object(s.onto(), "commit", storedCommit(s.ontoTree(), oid(0x9998), testAuthor, testCommitter, "the tip\n"))
	for k := 1; k <= s.n; k++ {
		out += object(s.commit(k), "commit", s.stored(k)) + object(s.commit(k-1), "commit", s.stored(k-1))
	}
	return out
}

// guess and own are the standard input of the two batches of merges when every
// guess holds.
func (s replayScript) guess() string {
	var in strings.Builder
	for k := 1; k < s.n; k++ {
		fmt.Fprintf(&in, "%s -- %s %s\n", s.tree(0), s.ontoTree(), s.commit(k))
	}
	return in.String()
}

func (s replayScript) own() string {
	if s.n == 1 {
		return fmt.Sprintf("%s -- %s %s\n", s.tree(0), s.ontoTree(), s.commit(1))
	}
	var in strings.Builder
	for k := 2; k <= s.n; k++ {
		fmt.Fprintf(&in, "%s -- %s %s\n", s.tree(k-1), s.replayed(k-1), s.commit(k))
	}
	return in.String()
}

// clean is what `merge-tree --stdin` answers for clean merges to TREES.
func clean(trees ...string) string {
	var out strings.Builder
	for _, tree := range trees {
		out.WriteString("1\x00" + tree + "\x00\x00")
	}
	return out.String()
}

// fixtures script git's side of a clean replay and its move, each answering
// only what it is asked. OVERRIDES come first, so one stands in for the
// fixture it matches.
func (s replayScript) fixtures(overrides ...gitFixture) []gitFixture {
	var guessed, own []string
	for k := 1; k <= s.n; k++ {
		if k < s.n {
			guessed = append(guessed, s.replayed(k))
		}
		if k > 1 || s.n == 1 {
			own = append(own, s.replayed(k))
		}
	}
	asked := "HEAD\n" + s.onto() + "^{commit}\n"
	compared := s.tree(s.n) + " " + s.ontoTree() + "\n"
	for k := 1; k <= s.n; k++ {
		asked += s.commit(k) + "\n" + s.commit(k) + "^\n"
		compared += s.commit(k) + "\n"
	}
	script := append(overrides,
		ok("git version 2.45.1\n", "version"),
		fails(1, "", "config", "-z", "--get-regexp"),
		ok(s.hooks+"\n", "rev-parse", "--git-path", "hooks"),
		gitFixture{Match: []string{"cat-file", "--batch"}, Input: asked, Stdout: s.objects()},
		gitFixture{Match: []string{"diff-tree", "--stdin", "-r", "--name-only"}, Input: compared, Stdout: ""},
		gitFixture{Match: mergeTreeCommand, Input: s.own(), Stdout: clean(own...)},
		ok(testCommitter+"\n", "var", "GIT_COMMITTER_IDENT"),
		gitFixture{Match: []string{"hash-object", "-t", "commit", "-w", "--no-filters", "--stdin-paths"}, StoreCommits: true},
		ok("", "rebase"),
	)
	if s.n > 1 {
		// One commit is merged straight onto the tip, with no guess.
		script = append(script, gitFixture{Match: mergeTreeCommand, Input: s.guess(), Stdout: clean(guessed...)})
	}
	return script
}

var mergeTreeCommand = []string{"merge-tree", "--write-tree", "--stdin", "--no-messages", "--name-only"}

// head is the id of the last commit once all are replayed.
func (s replayScript) head() string {
	parent := s.onto()
	for k := 1; k <= s.n; k++ {
		parent = storedID(storedCommit(s.replayed(k), parent, testAuthor, testCommitter, s.message(k)))
	}
	return parent
}

// newReplayScript scripts N commits to replay in a repository with no hooks.
func newReplayScript(t *testing.T, n int) replayScript {
	t.Helper()
	return replayScript{n: n, hooks: filepath.Join(t.TempDir(), "hooks")}
}

// commands are the first word of every recorded call.
func commands(fake *fakeGit) []string {
	var out []string
	for _, call := range fake.calls() {
		out = append(out, call.subject()[0])
	}
	return out
}

func TestReplayCommitsWorksOutTheReplayedBranchAndMovesNothing(t *testing.T) {
	tests := []struct {
		n    int
		want Replay
		// commands is every git started, in order: `git version` is the
		// daemon's first read alone.
		commands []string
	}{
		{n: 1, commands: []string{"version", "config", "rev-parse", "cat-file", "diff-tree", "merge-tree", "var", "hash-object"}, want: Replay{Batches: 1}},
		{n: 3, commands: []string{"version", "config", "rev-parse", "cat-file", "diff-tree", "merge-tree", "merge-tree", "var", "hash-object"}, want: Replay{Batches: 2}},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d commits", tt.n), func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			script := newReplayScript(t, tt.n)
			fake := newFakeGit(t, script.fixtures()...)
			tt.want.Head, tt.want.Replayed = script.commit(tt.n), script.head()

			// Act.
			got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

			// Assert.
			if err != nil || got != tt.want {
				t.Fatalf("ReplayCommits = (%+v, %v), want %+v", got, err, tt.want)
			}
			if ran := commands(fake); !reflect.DeepEqual(ran, tt.commands) {
				t.Fatalf("git ran %v, want %v", ran, tt.commands)
			}
		})
	}
}

// TestACleanRebaseStartsTheSameGitProcessesHoweverManyCommits holds the point
// of the replay: 9 processes for a rebase of any length, and one more for the
// daemon's first. A rebase of 10 commits in the worktree is 10 `git rebase`
// commands, and cost 20 processes while each one asked git where its state
// directory was (measured from the code, 2026-12-23).
func TestACleanRebaseStartsTheSameGitProcessesHoweverManyCommits(t *testing.T) {
	for _, n := range []int{2, 10} {
		t.Run(fmt.Sprintf("%d commits", n), func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			dir := repositoryDir(t)
			script := newReplayScript(t, n)
			fake := newFakeGit(t, script.fixtures()...)
			rebase := func() {
				t.Helper()
				replay, err := git.ReplayCommits(context.Background(), dir, script.onto(), script.commits(), script.branchHead())
				if err == nil {
					replay, err = git.MoveToReplay(context.Background(), dir, replay)
				}
				if err != nil || replay.Refused != "" {
					t.Fatalf("the rebase = (%+v, %v), want it finished", replay, err)
				}
			}

			// Act.
			rebase()
			first := len(fake.calls())
			rebase()
			second := len(fake.calls()) - first

			// Assert.
			if first != 10 || second != 9 {
				t.Fatalf("the daemon's first rebase started %d git processes and its second %d, want 10 and 9: %v", first, second, commands(fake))
			}
			if len(surfaces.processes) != first+second {
				t.Fatalf("%d git processes were counted, want all %d", len(surfaces.processes), first+second)
			}
		})
	}
}

func TestARebaseInTheWorktreeStartsOneGitProcessPerCommit(t *testing.T) {
	// Arrange: ten commits, the rebase standing until the last one.
	git, _ := newTestClient(t)
	dir := repositoryDir(t)
	standing := filepath.Join(dir, ".git", "rebase-merge")
	fake := newFakeGit(t, gitFixture{Match: []string{"rebase"}, MakeDir: standing})
	commits := make([]string, 10)
	for i := range commits {
		commits[i] = oid(i)
	}

	// Act.
	if _, err := git.StartRebase(context.Background(), dir, "tip", commits, oid(9)); err != nil {
		t.Fatalf("StartRebase: %v", err)
	}
	for range commits[1:] {
		if _, err := git.ContinueRebase(context.Background(), dir); err != nil {
			t.Fatalf("ContinueRebase: %v", err)
		}
	}

	// Assert.
	if calls := fake.calls(); len(calls) != 10 {
		t.Fatalf("%d git processes, want 10: %v", len(calls), subjects(calls))
	}
}

func TestReplayCommitsRefusesNoCommits(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	fake := newFakeGit(t)

	// Act.
	got, err := git.ReplayCommits(context.Background(), "/wt", "tip", nil, oid(1))

	// Assert.
	if err == nil || got != (Replay{}) || len(fake.calls()) != 0 {
		t.Fatalf("ReplayCommits(no commits) = (%+v, %v) after %v, want a refusal and nothing run", got, err, subjects(fake.calls()))
	}
	if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay"); !logged {
		t.Fatalf("the refusal was not logged at ERROR: %+v", surfaces.records())
	}
}

// TestReplayCommitsLeavesToARebaseWhatOnlyARebaseDoes holds every reason a
// replay gives a rebase up, that it names what it gave it up over, and that
// nothing after that reason was run.
func TestReplayCommitsLeavesToARebaseWhatOnlyARebaseDoes(t *testing.T) {
	raw := func(author, message string) string {
		return storedCommit(oid(0x2002), oid(0x1001), author, testCommitter, message)
	}
	second := oid(0x1002) + ": "
	tests := []struct {
		name string
		// raw is the stored form of the second commit, when it is the reason.
		raw      string
		override func(s replayScript) []gitFixture
		// hook is a hook the repository has.
		hook   string
		reason ReplayReason
		detail string
		// last is the last git command run.
		last string
	}{
		{name: "a git too old", reason: ReplayGitTooOld, detail: "git 2.39", last: "version",
			override: func(replayScript) []gitFixture {
				return []gitFixture{ok("git version 2.39.5 (Apple Git-154)\n", "version")}
			}},
		{name: "a git whose version is unreadable", reason: ReplayGitUnread, detail: `gitclient: git states no version: "no git"`, last: "version",
			override: func(replayScript) []gitFixture { return []gitFixture{ok("no git\n", "version")} }},
		{name: "a setting a rebase obeys", reason: ReplaySetting, detail: "commit.gpgsign=true", last: "config",
			override: func(replayScript) []gitFixture { return []gitFixture{ok("commit.gpgsign\ntrue\x00", "config")} }},
		{name: "a hook a rebase runs", reason: ReplayHook, detail: "post-commit", last: "rev-parse", hook: "post-commit"},
		{name: "a merge commit", reason: ReplayUnusualCommit, detail: second + "it has 2 parents", last: "cat-file",
			raw: strings.Replace(raw(testAuthor, "a merge\n"), "\nauthor", "\nparent "+oid(0x77)+"\nauthor", 1)},
		{name: "a commit in another encoding", reason: ReplayUnusualCommit, detail: second + "its message is in another encoding, which a rebase converts", last: "cat-file",
			raw: strings.Replace(raw(testAuthor, "latin\n"), "\n\n", "\nencoding ISO-8859-1\n\n", 1)},
		{name: "an author line git would not store", reason: ReplayUnusualCommit, detail: second + "git would refuse to store its author line again", last: "cat-file",
			raw: raw("author Some One 1700000001 +0100", "bad author\n")},
		{name: "an empty message", reason: ReplayUnusualCommit, detail: second + "its message opens on a blank line", last: "cat-file",
			raw: raw(testAuthor, "")},
		{name: "a message that opens on blank lines", reason: ReplayUnusualCommit, detail: second + "its message opens on a blank line", last: "cat-file",
			raw: raw(testAuthor, " \n\nsubject\n")},
		{name: "attributes that move", reason: ReplayAttributes, detail: ".gitattributes", last: "diff-tree",
			override: func(s replayScript) []gitFixture {
				return []gitFixture{ok(s.commit(2)+"\nsub/.GitAttributes\n", "diff-tree")}
			}},
		{name: "a conflict", reason: ReplayConflict, detail: second + "f.go, g.go", last: "merge-tree",
			override: func(s replayScript) []gitFixture {
				return []gitFixture{{Match: mergeTreeCommand, Input: s.own(), Stdout: "0\x00" + oid(1) + "\x00f.go\x00g.go\x00\x00" + clean(oid(2))}}
			}},
		{name: "a conflict that names no path", reason: ReplayConflict, detail: second + "git named no path", last: "merge-tree",
			override: func(s replayScript) []gitFixture {
				return []gitFixture{{Match: mergeTreeCommand, Input: s.own(), Stdout: "0\x00" + oid(1) + "\x00\x00" + clean(oid(2))}}
			}},
		{name: "a message holding a NUL", reason: ReplayUnusualCommit, detail: second + "it holds a NUL byte", last: "var",
			raw: raw(testAuthor, "nul \x00\n")},
		{name: "a message that is not UTF-8", reason: ReplayUnusualCommit, detail: second + "it is not UTF-8 by git's own test", last: "var",
			raw: raw(testAuthor, "bad \xff\n")},
		{name: "a message holding a noncharacter", reason: ReplayUnusualCommit, detail: second + "it is not UTF-8 by git's own test", last: "var",
			raw: raw(testAuthor, "non \ufdd0\n")},
	}
	covered := map[ReplayReason]bool{ReplayMoveRefused: true} // MoveToReplay's own.
	for _, tt := range tests {
		covered[tt.reason] = true
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			script := newReplayScript(t, 3)
			if tt.raw != "" {
				script.raw = map[int]string{2: tt.raw}
			}
			if tt.hook != "" {
				script.hooks = existingDir(t, "hooks")
				if err := os.WriteFile(filepath.Join(script.hooks, tt.hook), nil, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var overrides []gitFixture
			if tt.override != nil {
				overrides = tt.override(script)
			}
			fake := newFakeGit(t, script.fixtures(overrides...)...)

			// Act.
			got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

			// Assert.
			if err != nil || got.Refused != tt.reason || got.Detail != tt.detail || got.Replayed != "" {
				t.Fatalf("ReplayCommits = (%+v, %v), want it refused for %s over %q", got, err, tt.reason, tt.detail)
			}
			if ran := commands(fake); ran[len(ran)-1] != tt.last {
				t.Fatalf("git ran %v, want nothing after %s", ran, tt.last)
			}
		})
	}
	for _, reason := range ReplayReasons {
		if !covered[reason] {
			t.Errorf("no case is refused for %q", reason)
		}
	}
}

// TestACommitMadeSinceTheCommitsWereListedIsNeverDropped holds the time
// between a caller's list of the commits and the replay's read of the branch.
func TestACommitMadeSinceTheCommitsWereListedIsNeverDropped(t *testing.T) {
	// Arrange: the branch stands at its second commit, and only the first was
	// listed, when the branch still stood at it.
	git, surfaces := newTestClient(t)
	script := newReplayScript(t, 1)
	moved := object(script.commit(2), "commit", script.stored(2)) +
		object(script.onto(), "commit", storedCommit(script.ontoTree(), oid(0x9998), testAuthor, testCommitter, "the tip\n")) +
		object(script.commit(1), "commit", script.stored(1)) + object(script.commit(0), "commit", script.stored(0))
	fake := newFakeGit(t, script.fixtures(ok(moved, "cat-file"))...)

	// Act.
	got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

	// Assert.
	if got != (Replay{}) || !errors.Is(err, ErrBranchMoved) || !strings.Contains(err.Error(), "it stands at "+script.commit(2)+", not at "+script.commit(1)) {
		t.Fatalf("ReplayCommits = (%+v, %v), want the moved branch named", got, err)
	}
	if ran := commands(fake); ran[len(ran)-1] != "cat-file" {
		t.Fatalf("git ran %v, want nothing after the read", ran)
	}
	record, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay")
	if !logged || record.Context["head"] != script.commit(2) || record.Context["listed_from"] != script.commit(1) || record.Context["dir"] != "/wt" {
		t.Fatalf("record = %+v (logged %v), want where the branch stands and stood", record, logged)
	}
}

func TestARootCommitIsLeftToARebase(t *testing.T) {
	// Arrange: the one commit has no parent, which cat-file answers as missing.
	git, _ := newTestClient(t)
	script := newReplayScript(t, 1)
	root := "tree " + script.tree(1) + "\n" + testAuthor + "\ncommitter " + testCommitter + "\n\nroot\n"
	objects := object(script.commit(1), "commit", root) +
		object(script.onto(), "commit", storedCommit(script.ontoTree(), oid(0x9998), testAuthor, testCommitter, "the tip\n")) +
		object(script.commit(1), "commit", root) + script.commit(1) + "^ missing\n"
	newFakeGit(t, script.fixtures(ok(objects, "cat-file"))...)

	// Act.
	got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

	// Assert.
	if err != nil || got.Refused != ReplayUnusualCommit || got.Detail != script.commit(1)+": it has 0 parents" {
		t.Fatalf("ReplayCommits = (%+v, %v), want it refused over the root commit", got, err)
	}
}

func TestAFailureOfAnyGitOfAReplayIsItsFailure(t *testing.T) {
	tests := []struct {
		command   []string
		operation string
	}{
		{command: []string{"config"}, operation: "daemon.gitclient.replay_settings"},
		{command: []string{"rev-parse", "--git-path", "hooks"}, operation: "daemon.gitclient.replay_hooks"},
		{command: []string{"cat-file"}, operation: "daemon.gitclient.replay_read_commits"},
		{command: []string{"diff-tree"}, operation: "daemon.gitclient.replay_attributes"},
		{command: []string{"merge-tree"}, operation: "daemon.gitclient.replay_merge_trees"},
		{command: []string{"var"}, operation: "daemon.gitclient.replay_committer"},
		{command: []string{"hash-object"}, operation: "daemon.gitclient.replay_write_commits"},
	}
	for _, tt := range tests {
		t.Run(tt.command[0], func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			script := newReplayScript(t, 3)
			fake := newFakeGit(t, script.fixtures(fails(128, "fatal: broken\n", tt.command...))...)

			// Act.
			got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

			// Assert.
			var failure *Error
			if got != (Replay{}) || !errors.As(err, &failure) || failure.ExitCode != 128 {
				t.Fatalf("ReplayCommits = (%+v, %v), want git's failure alone", got, err)
			}
			if ran := commands(fake); ran[len(ran)-1] != tt.command[0] {
				t.Fatalf("git ran %v, want nothing after the failure", ran)
			}
			var logged []string
			for _, record := range surfaces.records() {
				if record.Level == dlog.LevelError {
					logged = append(logged, record.Operation)
				}
			}
			if !reflect.DeepEqual(logged, []string{tt.operation}) {
				t.Fatalf("ERROR records = %v, want the one of %s", logged, tt.operation)
			}
		})
	}
}

func TestAnAnswerAReplayCannotReadIsAFailureLoggedOnce(t *testing.T) {
	script := newReplayScript(t, 2)
	tip := object(script.onto(), "commit", script.stored(0))
	head := object(script.commit(2), "commit", script.stored(2))
	tests := []struct {
		name      string
		command   string
		answer    string
		operation string
		want      string
	}{
		{name: "a read that ends early", command: "cat-file", answer: head, operation: "daemon.gitclient.replay_read_commits", want: "cat-file's answer ends before"},
		{name: "a branch git does not hold", command: "cat-file", operation: "daemon.gitclient.replay_read_commits", want: "git holds no commit HEAD",
			answer: "HEAD missing\n" + tip + strings.Repeat(head, 4)},
		{name: "a commit git does not hold", command: "cat-file", operation: "daemon.gitclient.replay_read_commits", want: "git holds no commit " + script.commit(1),
			answer: head + tip + script.commit(1) + " missing\n" + script.commit(1) + "^ missing\n" + head + head},
		{name: "an object that is no commit", command: "cat-file", answer: object(script.commit(2), "blob", "x"), operation: "daemon.gitclient.replay_read_commits", want: "for the commit HEAD"},
		{name: "merges that are none", command: "merge-tree", answer: "nonsense", operation: "daemon.gitclient.replay", want: "cut short"},
		{name: "a merge short", command: "merge-tree", answer: "", operation: "daemon.gitclient.replay", want: "answered 0 of 1 merges"},
		{name: "commits stored under other ids", command: "hash-object", answer: oid(1) + "\n" + oid(2) + "\n", operation: "daemon.gitclient.replay_write_commits", want: "git stored the replayed commits as"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			newFakeGit(t, script.fixtures(ok(tt.answer, tt.command))...)

			// Act.
			got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

			// Assert.
			if got != (Replay{}) || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ReplayCommits = (%+v, %v), want an error naming %q", got, err, tt.want)
			}
			errorsLogged := 0
			for _, record := range surfaces.records() {
				if record.Level != dlog.LevelError {
					continue
				}
				errorsLogged++
				if cause, _ := record.Context["cause"].(string); record.Operation != tt.operation || !strings.Contains(cause, tt.want) || record.Context["dir"] != "/wt" {
					t.Fatalf("ERROR record = %+v, want one of %s naming the directory and the cause", record, tt.operation)
				}
			}
			if errorsLogged != 1 {
				t.Fatalf("%d ERROR records, want one: %+v", errorsLogged, surfaces.records())
			}
		})
	}
}

func TestAReplayStoppedByItsContextIsCancelledNotRefused(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	script := newReplayScript(t, 2)
	newFakeGit(t, script.fixtures()...)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	got, err := git.ReplayCommits(ctx, "/wt", script.onto(), script.commits(), script.branchHead())

	// Assert.
	if got != (Replay{}) || !IsCancelled(err) {
		t.Fatalf("ReplayCommits = (%+v, %v), want the cancellation", got, err)
	}
}

func TestReplayedCommitsThatCannotBeWrittenFailBeforeGitStoresAny(t *testing.T) {
	tests := []struct {
		name string
		// arrange breaks the temporary directory the commits are written to.
		arrange func(t *testing.T)
		want    string
	}{
		{name: "no directory can be made", want: "no such file or directory",
			arrange: func(t *testing.T) { t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent")) }},
		{name: "no file can be made in it", want: "permission denied",
			arrange: func(t *testing.T) {
				t.Setenv("TMPDIR", t.TempDir())
				// The directory is made without its write bit.
				previous := syscall.Umask(0o200)
				t.Cleanup(func() { syscall.Umask(previous) })
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			script := newReplayScript(t, 2)
			fake := newFakeGit(t, script.fixtures()...)
			tt.arrange(t)

			// Act.
			got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

			// Assert.
			if got != (Replay{}) || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ReplayCommits = (%+v, %v), want an error naming %q", got, err, tt.want)
			}
			fake.assertNever("hash-object")
			record, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay_write_commits")
			if cause, _ := record.Context["cause"].(string); !logged || !strings.Contains(cause, tt.want) {
				t.Fatalf("record = %+v (logged %v), want the cause at ERROR", record, logged)
			}
		})
	}
}

func TestReplayedCommitsFilesAreRemovedAndOneThatStaysIsLogged(t *testing.T) {
	tests := []struct {
		name string
		// lock takes the write bit off the files' directory, so none in it can
		// be removed.
		lock bool
	}{
		{name: "removed"},
		{name: "not removable", lock: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			script := newReplayScript(t, 2)
			fake := newFakeGit(t, script.fixtures()...)
			temp := t.TempDir()
			t.Setenv("TMPDIR", temp)
			var files string
			git.(*client).runChild = func(ctx context.Context, spec childSpec) childEnd {
				end := fake.runChild(ctx, spec)
				if spec.args[2] == "hash-object" {
					first, _, _ := strings.Cut(spec.input, "\n")
					files = filepath.Dir(first)
					if tt.lock {
						if err := os.Chmod(files, 0o500); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							if err := os.Chmod(files, 0o700); err != nil {
								t.Error(err)
							}
						})
					}
				}
				return end
			}

			// Act.
			got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

			// Assert: the commits are stored either way.
			if err != nil || got.Replayed != script.head() || files == "" {
				t.Fatalf("ReplayCommits = (%+v, %v) through the files %q, want the replay", got, err, files)
			}
			_, statErr := os.Stat(files)
			record, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay_write_commits")
			if tt.lock != (statErr == nil) || tt.lock != logged {
				t.Fatalf("the files' stat = %v and the record = %+v (logged %v), want both only when they stay", statErr, record, logged)
			}
			if tt.lock && record.Context["files"] != files {
				t.Fatalf("record = %+v, want the files named", record)
			}
		})
	}
}

// --- the commits a replay makes ------------------------------------------

func TestBuildReplayMakesTheCommitsARebaseWould(t *testing.T) {
	onto := commitObject{id: oid(1), tree: oid(2)}
	pick := func(name string, n, parent int, tree, parentTree int) replayPick {
		return replayPick{commit: oid(n), tree: oid(tree), parent: oid(parent), parentTree: oid(parentTree), author: testAuthor, message: name + "\n"}
	}
	body := func(name string, tree int, parent string) string {
		return storedCommit(oid(tree), parent, testAuthor, testCommitter, name+"\n")
	}
	a := body("a", 0x31, onto.id)
	b := body("b", 0x32, storedID(a))
	bAlone := body("b", 0x32, onto.id)
	emptyFromTheStart := body("e", 0x31, storedID(a))
	afterKept := body("b", 0x32, oid(0x11))
	tests := []struct {
		name  string
		picks []replayPick
		trees []string
		head  string
		want  []string
	}{
		{name: "every commit on the one before it", head: storedID(b), want: []string{a, b},
			picks: []replayPick{pick("a", 0x11, 0x10, 0x21, 0x20), pick("b", 0x12, 0x11, 0x22, 0x21)}, trees: []string{oid(0x31), oid(0x32)}},
		{name: "a commit that became empty is dropped", head: storedID(bAlone), want: []string{bAlone},
			picks: []replayPick{pick("a", 0x11, 0x10, 0x21, 0x20), pick("b", 0x12, 0x11, 0x22, 0x21)}, trees: []string{onto.tree, oid(0x32)}},
		{name: "every commit became empty", head: onto.id,
			picks: []replayPick{pick("a", 0x11, 0x10, 0x21, 0x20)}, trees: []string{onto.tree}},
		{name: "a commit empty from the start is kept", head: storedID(emptyFromTheStart), want: []string{a, emptyFromTheStart},
			picks: []replayPick{pick("a", 0x11, 0x10, 0x21, 0x20), pick("e", 0x12, 0x11, 0x21, 0x21)}, trees: []string{oid(0x31), oid(0x31)}},
		{name: "a commit already where it belongs is kept as it is", head: oid(0x11),
			picks: []replayPick{pick("a", 0x11, 1, 0x21, 2)}, trees: []string{oid(0x21)}},
		{name: "a commit after one kept as it is", head: storedID(afterKept), want: []string{afterKept},
			// b's parent is another commit than a, so b alone is made anew.
			picks: []replayPick{pick("a", 0x11, 1, 0x21, 2), pick("b", 0x12, 0x99, 0x22, 0x98)}, trees: []string{oid(0x21), oid(0x32)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := buildReplay(onto, tt.picks, tt.trees, testCommitter)

			// Assert.
			var bodies []string
			for _, commit := range got.commits {
				if commit.id != storedID(commit.body) {
					t.Fatalf("the commit %q was given the id %s, want %s", commit.body, commit.id, storedID(commit.body))
				}
				bodies = append(bodies, commit.body)
			}
			if got.unusual != "" || got.head != tt.head || !reflect.DeepEqual(bodies, tt.want) {
				t.Fatalf("buildReplay = %+v, want the head %s and the commits %q", got, tt.head, tt.want)
			}
		})
	}
}

func TestARebaseOfNoNewCommitsStoresNone(t *testing.T) {
	// Arrange: the one commit is on the tip already.
	git, _ := newTestClient(t)
	script := newReplayScript(t, 1)
	fake := newFakeGit(t, script.fixtures(ok(clean(script.ontoTree()), "merge-tree"))...)

	// Act.
	got, err := git.ReplayCommits(context.Background(), "/wt", script.onto(), script.commits(), script.branchHead())

	// Assert.
	if err != nil || got.Replayed != script.onto() || got.Refused != "" {
		t.Fatalf("ReplayCommits = (%+v, %v), want the branch at the tip", got, err)
	}
	fake.assertNever("hash-object")
}

func TestAReplayedCommitCarriesNoneOfTheOriginalsOtherHeaders(t *testing.T) {
	// Arrange: a signed commit, whose signature holds a line like a header.
	raw := "tree " + oid(1) + "\nparent " + oid(2) + "\n" + testAuthor + "\ncommitter Else <e@example.invalid> 1 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n tree " + oid(9) + "\n -----END PGP SIGNATURE-----\n\nsubject\n\nbody\n\n"

	// Act.
	got, err := parseCommitObject(oid(3), raw)

	// Assert: the message is kept to its last byte.
	want := commitObject{id: oid(3), tree: oid(1), parents: []string{oid(2)}, author: testAuthor, message: "subject\n\nbody\n\n"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("parseCommitObject = (%+v, %v), want %+v", got, err, want)
	}
}

func TestParseCommitObjectsRefusesWhatItCannotRead(t *testing.T) {
	whole := object(oid(1), "commit", storedCommit(oid(2), oid(3), testAuthor, testCommitter, "s\n"))
	tests := []struct {
		name, out, want string
	}{
		{name: "nothing", want: "ends before HEAD"},
		{name: "a header that is none", out: "what\n", want: `answered "what" for the commit HEAD`},
		{name: "a size that is no number", out: oid(1) + " commit x\nabc\n", want: "is not the x bytes it states"},
		{name: "fewer bytes than stated", out: oid(1) + " commit 9\nabc\n", want: "is not the 9 bytes it states"},
		{name: "more bytes than stated", out: oid(1) + " commit 1\nabc\n", want: "is not the 1 bytes it states"},
		{name: "a commit with no tree", out: object(oid(1), "commit", "author x\n\ns\n"), want: "names no tree"},
		{name: "more than was asked", out: whole + "extra", want: `more than was asked: "extra"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := parseCommitObjects(tt.out, []string{"HEAD"})

			// Assert.
			if got != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("parseCommitObjects = (%v, %v), want an error naming %q", got, err, tt.want)
			}
		})
	}
}

func TestCommitIDUsesTheRepositorysObjectFormat(t *testing.T) {
	const body = "tree x\n"
	tests := []struct {
		name   string
		length int
		want   string
	}{
		{name: "SHA-1", length: 40, want: storedID(body)},
		{name: "SHA-256", length: 64, want: fmt.Sprintf("%x", sha256.Sum256([]byte("commit 7\x00"+body)))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and assert.
			if got := commitID(body, tt.length); got != tt.want {
				t.Fatalf("commitID = %s, want %s", got, tt.want)
			}
		})
	}
}

// --- the one move ---------------------------------------------------------

func TestMoveToReplayIsOneRebaseWithNothingLeftToReplay(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	fake := newFakeGit(t, ok("", "rebase"))
	replay := Replay{Head: oid(1), Replayed: oid(2), Batches: 2}

	// Act.
	got, err := git.MoveToReplay(context.Background(), repositoryDir(t), replay)

	// Assert.
	if err != nil || got != replay {
		t.Fatalf("MoveToReplay = (%+v, %v), want the replay it moved to", got, err)
	}
	call := fake.only()
	if want := []string{"rebase", "-i", "--empty=drop", "--onto", oid(2), oid(1)}; !reflect.DeepEqual(call.subject(), want) {
		t.Fatalf("git ran %v, want %v", call.subject(), want)
	}
	for name, want := range map[string]string{
		"GIT_EDITOR": "true", "GIT_SEQUENCE_EDITOR": unmovedEditor(oid(1)),
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "maintenance.auto", "GIT_CONFIG_VALUE_0": "false",
	} {
		if got := envValues(call.Env, name); !reflect.DeepEqual(got, []string{name + "=" + want}) {
			t.Fatalf("%s bindings = %v, want exactly %q", name, got, want)
		}
	}
}

func TestMoveToReplayRefusesAReplayThatWasNotWorkedOut(t *testing.T) {
	tests := []struct {
		name   string
		replay Replay
	}{
		{name: "a refused one", replay: Replay{Head: oid(1), Refused: ReplayConflict}},
		{name: "one with no head", replay: Replay{Replayed: oid(1)}},
		{name: "a name for an id", replay: Replay{Head: oid(1), Replayed: "--exec=x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			fake := newFakeGit(t)

			// Act.
			got, err := git.MoveToReplay(context.Background(), "/wt", tt.replay)

			// Assert.
			if err == nil || got != (Replay{}) || len(fake.calls()) != 0 {
				t.Fatalf("MoveToReplay = (%+v, %v) after %v, want a refusal and nothing run", got, err, subjects(fake.calls()))
			}
			if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay_move"); !logged {
				t.Fatalf("the refusal was not logged at ERROR: %+v", surfaces.records())
			}
		})
	}
}

// TestAMoveGitRefusedSaysWhereTheBranchStands holds the three ends of a move
// git did not make.
func TestAMoveGitRefusedSaysWhereTheBranchStands(t *testing.T) {
	const refusal = "error: cannot rebase: You have unstaged changes.\n"
	tests := []struct {
		name string
		head gitFixture
		want Replay
		// wantErr is part of the error, and wantMoved that it is ErrBranchMoved.
		wantErr   string
		wantMoved bool
		// logged is the operation of the ERROR record.
		logged string
	}{
		{name: "the branch where it stood", head: ok(oid(1)+"\n", "rev-parse"),
			want: Replay{Head: oid(1), Batches: 2, Refused: ReplayMoveRefused, Detail: strings.TrimSpace(refusal)}},
		{name: "the branch moved meanwhile", head: ok(oid(7)+"\n", "rev-parse"),
			wantErr: "it stands at " + oid(7), wantMoved: true, logged: "daemon.gitclient.replay_move"},
		{name: "the branch cannot be read", head: fails(128, "fatal: no HEAD\n", "rev-parse"),
			wantErr: "no HEAD", logged: "daemon.gitclient.resolve_ref"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			newFakeGit(t, fails(1, refusal, "rebase"), tt.head)

			// Act.
			got, err := git.MoveToReplay(context.Background(), repositoryDir(t), Replay{Head: oid(1), Replayed: oid(2), Batches: 2})

			// Assert.
			if got != tt.want || errors.Is(err, ErrBranchMoved) != tt.wantMoved {
				t.Fatalf("MoveToReplay = (%+v, %v), want %+v and a moved branch: %t", got, err, tt.want, tt.wantMoved)
			}
			if (err != nil) != (tt.wantErr != "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("MoveToReplay error = %v, want one naming %q", err, tt.wantErr)
			}
			var logged string
			if record, found := dlog.FindRecord(surfaces.records(), dlog.RecordQuery{Level: dlog.LevelError}); found {
				logged = record.Operation
			}
			if logged != tt.logged {
				t.Fatalf("the ERROR record is of %q, want %q: %+v", logged, tt.logged, surfaces.records())
			}
		})
	}
}

func TestAMoveThatStoppedHalfwayLeavesItsRebaseStanding(t *testing.T) {
	for _, exit := range []int{0, 1} {
		t.Run(fmt.Sprintf("exit %d", exit), func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			dir := repositoryDir(t)
			fake := newFakeGit(t,
				gitFixture{Match: []string{"rebase"}, Exit: exit, Stderr: "stopped\n", MakeDir: filepath.Join(dir, ".git", "rebase-merge")},
				ok("the evidence\n"))

			// Act.
			got, err := git.MoveToReplay(context.Background(), dir, Replay{Head: oid(1), Replayed: oid(2)})

			// Assert.
			if got != (Replay{}) || err == nil || !strings.Contains(err.Error(), "left a rebase standing in "+dir) {
				t.Fatalf("MoveToReplay = (%+v, %v), want the standing rebase named", got, err)
			}
			fake.assertNever("rebase", "--abort")
			record, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay_move")
			if !logged || record.Context["status"] != "the evidence" {
				t.Fatalf("record = %+v (logged %v), want the worktree at the stop", record, logged)
			}
		})
	}
}

func TestAMoveWhoseEndCannotBeReadIsAFailure(t *testing.T) {
	// Arrange: a directory git itself must answer for, and will not.
	git, surfaces := newTestClient(t)
	newFakeGit(t, ok("", "rebase"), fails(128, "fatal: broken\n", "rev-parse"))

	// Act.
	got, err := git.MoveToReplay(context.Background(), existingDir(t, "plain"), Replay{Head: oid(1), Replayed: oid(2)})

	// Assert.
	var failure *Error
	if got != (Replay{}) || !errors.As(err, &failure) {
		t.Fatalf("MoveToReplay = (%+v, %v), want git's failure", got, err)
	}
	if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.rebase_in_progress"); !logged {
		t.Fatalf("records = %+v, want the failed read at ERROR", surfaces.records())
	}
}

func TestAMoveStoppedByItsContextIsCancelled(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	newFakeGit(t, ok("", "rebase"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	got, err := git.MoveToReplay(ctx, repositoryDir(t), Replay{Head: oid(1), Replayed: oid(2)})

	// Assert.
	if got != (Replay{}) || !IsCancelled(err) {
		t.Fatalf("MoveToReplay = (%+v, %v), want the cancellation", got, err)
	}
}

// TestTheMovesEditorRefusesABranchThatMoved runs the sequence editor as git
// runs one: through the shell, with the todo list's path as its argument.
func TestTheMovesEditorRefusesABranchThatMoved(t *testing.T) {
	tests := []struct {
		name string
		// origHead is what git wrote beside the todo list, nothing when empty.
		origHead string
		wantOK   bool
	}{
		{name: "the branch where the replay began", origHead: oid(1) + "\n", wantOK: true},
		{name: "a branch that moved", origHead: oid(2) + "\n"},
		{name: "no commit written", origHead: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a state directory whose path holds a space.
			state := existingDir(t, "a repo")
			todo := filepath.Join(state, "git-rebase-todo")
			if err := os.WriteFile(todo, []byte("noop\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.origHead != "" {
				if err := os.WriteFile(filepath.Join(state, "orig-head"), []byte(tt.origHead), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			editor := unmovedEditor(oid(1))

			// Act.
			out, err := exec.Command("/bin/sh", "-c", editor+` "$@"`, editor, todo).CombinedOutput()

			// Assert.
			if (err == nil) != tt.wantOK {
				t.Fatalf("the editor answered %v (%s), want it to pass: %t", err, out, tt.wantOK)
			}
			if body, err := os.ReadFile(todo); err != nil || string(body) != "noop\n" {
				t.Fatalf("the todo list = (%q, %v), want it untouched", body, err)
			}

			// Act: the editor of a rebase in the worktree, which copies a list.
			ours := filepath.Join(state, "our list")
			if err := os.WriteFile(ours, []byte("pick aaa\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			copying := editorStartingAt(oid(1), "cp "+shellword.Quote(ours)+` "$1"`)
			out, err = exec.Command("/bin/sh", "-c", copying+` "$@"`, copying, todo).CombinedOutput()

			// Assert: the list is replaced only where the branch stood still.
			want := "noop\n"
			if tt.wantOK {
				want = "pick aaa\n"
			}
			if body, readErr := os.ReadFile(todo); (err == nil) != tt.wantOK || readErr != nil || string(body) != want {
				t.Fatalf("the copying editor answered %v (%s) and left (%q, %v), want %q", err, out, body, readErr, want)
			}
		})
	}
}
