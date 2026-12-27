package fakegit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// replayWorld is branchWorld with main moved on, so the branch has two commits
// to replay onto a tip it does not stand on.
type replayWorld struct {
	s    *State
	repo *Repo
	wt   string
	// tip is main's head, base the commit the branch was cut at, and one and
	// two the branch's commits.
	tip, base, one, two *Commit
}

func newReplayWorld(t *testing.T) *replayWorld {
	t.Helper()
	s, repo, _ := world(t)
	base := s.Commits[repo.BranchHeads["main"]]
	wt := branchWorld(t, s, repo)
	two := s.Commits[repo.BranchHeads["feature"]]
	tip := s.AddCommit(repo, "main", "main moved", []string{base.SHA}, []string{"c.go"})
	return &replayWorld{s: s, repo: repo, wt: wt, tip: tip, base: base, one: s.Commits[two.Parents[0]], two: two}
}

// ask runs one command in the branch's worktree with STDIN.
func (w *replayWorld) ask(stdin string, args ...string) Result {
	return RunGiven(w.s, "/", append([]string{"-C", w.wt}, args...), Given{Stdin: stdin})
}

// merge runs one batch of merges, each `<base tree> -- <tree> <commit>`.
func (w *replayWorld) merge(lines ...string) Result {
	return w.ask(strings.Join(lines, "\n")+"\n", "merge-tree", "--write-tree", "--stdin", "--no-messages", "--name-only")
}

// mergedTrees are the trees of a batch whose merges all came out clean.
func mergedTrees(t *testing.T, got Result) []string {
	t.Helper()
	fields := strings.Split(got.Stdout, "\x00")
	if got.Exit != 0 || len(fields)%3 != 1 {
		t.Fatalf("merge-tree = %+v, want three fields for each clean merge", got)
	}
	var trees []string
	for i := 0; i+2 < len(fields); i += 3 {
		if fields[i] != "1" || fields[i+2] != "" {
			t.Fatalf("merge-tree = %q, want every merge clean", got.Stdout)
		}
		trees = append(trees, fields[i+1])
	}
	return trees
}

// store writes BODY to a file and has it stored as a commit.
func (w *replayWorld) store(t *testing.T, body string) Result {
	t.Helper()
	name := filepath.Join(t.TempDir(), "0")
	if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return w.ask(name+"\n", "hash-object", "-t", "commit", "-w", "--no-filters", "--stdin-paths")
}

// replayedBody is the object of the branch's first commit replayed onto main.
func (w *replayWorld) replayedBody(t *testing.T) string {
	t.Helper()
	tree := mergedTrees(t, w.merge(w.base.TreeOf()+" -- "+w.tip.TreeOf()+" "+w.one.SHA))[0]
	return "tree " + tree + "\nparent " + w.tip.SHA +
		"\nauthor Outside Contributor <oc@example.org> 1700000000 +0000\ncommitter Harness <h@example.com> 1700000009 +0000\n\none\n"
}

func TestReadsStdinNamesTheCommandsThatTakeTheirSubjectsThere(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"commits read", []string{"-C", "/r", "cat-file", "--batch"}, true},
		{"trees merged", []string{"-C", "/r", "merge-tree", "--write-tree", "--stdin"}, true},
		{"commits stored", []string{"-C", "/r", "hash-object", "--stdin-paths"}, true},
		{"a status", []string{"-C", "/r", "status", "--porcelain"}, false},
		{"no command", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := ReadsStdin(tt.args)

			// Assert.
			if got != tt.want {
				t.Fatalf("ReadsStdin(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestTheReplayCommandsRefuseAnyOtherForm(t *testing.T) {
	for _, args := range [][]string{
		{"cat-file", "-p", "HEAD"},
		{"diff-tree", "--stdin", "-r"},
		{"merge-tree", "--stdin"},
		{"hash-object", "--stdin-paths"},
		{"var", "GIT_EDITOR"},
		{"rebase", "--onto", "main", "feature"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			// Arrange.
			w := newReplayWorld(t)

			// Act.
			got := w.ask("", args...)

			// Assert.
			if got.Exit != 128 || !strings.Contains(got.Stderr, "is modeled") {
				t.Fatalf("git %q = %+v, want it refused as a form the fake does not model", args, got)
			}
		})
	}
}

func TestCatFileAnswersEachCommitAsGitStoresIt(t *testing.T) {
	// Arrange: an outside contributor's commit, HEAD, and a root's parent.
	w := newReplayWorld(t)
	w.one.Author, w.one.AuthorEmail = "Outside Contributor", "oc@example.org"
	w.one.Committer, w.one.CommitterEmail = HarnessName, HarnessEmail

	// Act.
	got := w.ask(w.one.SHA+"\nHEAD\n"+w.tip.SHA+"^{commit}\n"+w.base.SHA+"^\n", "cat-file", "--batch")

	// Assert.
	at := epoch(w.one.AtRFC)
	body := "tree " + w.one.TreeOf() + "\nparent " + w.base.SHA +
		"\nauthor Outside Contributor <oc@example.org> " + at + " +0000\ncommitter " + HarnessName + " <" + HarnessEmail + "> " + at + " +0000\n\none\n"
	if want := fmt.Sprintf("%s commit %d\n%s\n", w.one.SHA, len(body), body); got.Exit != 0 || !strings.HasPrefix(got.Stdout, want) {
		t.Fatalf("cat-file = %+v, want it to open with %q", got, want)
	}
	for _, want := range []string{"\n" + w.two.SHA + " commit ", "\n" + w.tip.SHA + " commit ", "\n" + w.base.SHA + "^ missing\n"} {
		if !strings.Contains(got.Stdout, want) {
			t.Fatalf("cat-file = %q, want %q in it", got.Stdout, want)
		}
	}
}

func TestDiffTreeNamesTheAttributesFilesThatChange(t *testing.T) {
	const pathspec = ":(glob,icase)**/.gitattributes"
	tests := []struct {
		name string
		// changes gives one commit an attributes file.
		changes func(w *replayWorld) *Commit
		// want is the line answered, empty for none.
		want func(w *replayWorld) string
	}{
		{"none", func(*replayWorld) *Commit { return nil }, func(*replayWorld) string { return "" }},
		{"a replayed commit's", func(w *replayWorld) *Commit { return w.one }, func(w *replayWorld) string {
			return w.two.TreeOf() + " " + w.tip.TreeOf() + "\nsub/.gitattributes\n" + w.one.SHA + "\nsub/.gitattributes\n"
		}},
		{"the tip's", func(w *replayWorld) *Commit { return w.tip }, func(w *replayWorld) string {
			return w.two.TreeOf() + " " + w.tip.TreeOf() + "\nsub/.gitattributes\n"
		}},
		{"one both sides hold", func(w *replayWorld) *Commit { return w.base }, func(*replayWorld) string { return "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newReplayWorld(t)
			if c := tt.changes(w); c != nil {
				c.Paths = append(c.Paths, "sub/.gitattributes")
			}

			// Act.
			got := w.ask(w.two.TreeOf()+" "+w.tip.TreeOf()+"\n"+w.one.SHA+"\n", "diff-tree", "--stdin", "-r", "--name-only", "--", pathspec)

			// Assert.
			if want := tt.want(w); got.Exit != 0 || got.Stdout != want {
				t.Fatalf("diff-tree = %+v, want %q", got, want)
			}
		})
	}
}

func TestDiffTreeRefusesAnUnknownCommit(t *testing.T) {
	// Arrange.
	w := newReplayWorld(t)

	// Act.
	got := w.ask(strings.Repeat("0", 40)+"\n", "diff-tree", "--stdin", "-r", "--name-only", "--", ":(glob,icase)**/.gitattributes")

	// Assert.
	if got.Exit != 128 || !strings.Contains(got.Stderr, "bad object") {
		t.Fatalf("diff-tree of an unknown commit = %+v, want a loud refusal", got)
	}
}

func TestMergingTwoCommitsAtOnceMakesTheTreeOfMergingEach(t *testing.T) {
	// Arrange.
	w := newReplayWorld(t)

	// Act: both commits brought onto the tip at once, then one after the other.
	first := mergedTrees(t, w.merge(
		w.base.TreeOf()+" -- "+w.tip.TreeOf()+" "+w.one.SHA,
		w.base.TreeOf()+" -- "+w.tip.TreeOf()+" "+w.two.SHA,
	))
	second := mergedTrees(t, w.merge(w.one.TreeOf()+" -- "+first[0]+" "+w.two.SHA))

	// Assert.
	if first[1] != second[0] || first[0] == first[1] {
		t.Fatalf("merged %q at once and %q in turn, want the same last tree and another first", first, second)
	}
}

func TestAScriptedRebaseConflictConflictsAtItsPlaceUntilARebaseMetIt(t *testing.T) {
	tests := []struct {
		name  string
		place int
		met   bool
		// want is the status of the first commit's merge and of the second's.
		want [2]string
	}{
		{"the first commit's", 1, false, [2]string{"0", "1"}},
		{"the second commit's", 2, false, [2]string{"1", "0"}},
		{"one a rebase met", 1, true, [2]string{"1", "1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newReplayWorld(t)
			conflict := &Conflict{Dir: w.repo.Dir, Branch: "feature", Paths: []string{"a.go"}, RebaseCommit: tt.place, Met: tt.met}
			w.s.Conflicts = append(w.s.Conflicts, conflict)

			// Act: each commit onto the tree of the one before it.
			first := w.merge(w.base.TreeOf() + " -- " + w.tip.TreeOf() + " " + w.one.SHA)
			fields := strings.Split(first.Stdout, "\x00")
			second := w.merge(w.one.TreeOf() + " -- " + fields[1] + " " + w.two.SHA)

			// Assert.
			if got := [2]string{fields[0], strings.Split(second.Stdout, "\x00")[0]}; got != tt.want {
				t.Fatalf("the merges answered %q, want %q", got, tt.want)
			}
			for i, answer := range []Result{first, second} {
				if named := strings.Contains(answer.Stdout, "\x00a.go\x00"); named != (tt.want[i] == "0") {
					t.Fatalf("merge %d answered %q, want the conflicted path named only by a conflict", i+1, answer.Stdout)
				}
			}
			if conflict.Met != tt.met {
				t.Fatal("a merge in the object database met the conflict, want it left for the rebase")
			}
		})
	}
}

func TestMergeTreesRefusesWhatItCannotPlace(t *testing.T) {
	tests := []struct {
		name, want string
		line       func(w *replayWorld) string
	}{
		{"a line with no base", "malformed input line", func(w *replayWorld) string { return w.tip.TreeOf() + " " + w.one.SHA }},
		{"an unknown commit", "malformed input line", func(w *replayWorld) string {
			return w.base.TreeOf() + " -- " + w.tip.TreeOf() + " " + strings.Repeat("0", 40)
		}},
		{"a base no ancestor records", "no ancestor of", func(w *replayWorld) string {
			return w.tip.TreeOf() + " -- " + w.tip.TreeOf() + " " + w.one.SHA
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newReplayWorld(t)

			// Act.
			got := w.merge(tt.line(w))

			// Assert.
			if got.Exit != 128 || !strings.Contains(got.Stderr, tt.want) {
				t.Fatalf("merge-tree = %+v, want a refusal saying %q", got, tt.want)
			}
		})
	}
}

func TestHashObjectStoresAReplayedCommitUnderGitsOwnID(t *testing.T) {
	// Arrange.
	w := newReplayWorld(t)
	body := w.replayedBody(t)

	// Act: stored twice, as a replay begun again stores it.
	got, again := w.store(t, body), w.store(t, body)

	// Assert.
	sha := strings.TrimSuffix(got.Stdout, "\n")
	stored := w.s.Commits[sha]
	if got.Exit != 0 || stored == nil || again.Stdout != got.Stdout {
		t.Fatalf("hash-object = %+v and then %+v, want one commit stored and its id both times", got, again)
	}
	if stored.Subject != "one" || stored.Author != "Outside Contributor" || stored.AuthorEmail != "oc@example.org" ||
		stored.Committer != "Harness" || stored.CommitterEmail != "h@example.com" ||
		strings.Join(stored.Parents, " ") != w.tip.SHA || strings.Join(stored.Paths, " ") != "a.go" {
		t.Fatalf("stored = %+v, want the commit its bytes state with the paths of the one it replays", stored)
	}
}

func TestCommitIDIsGitsOwn(t *testing.T) {
	// Act.
	got := commitID("")

	// Assert: the id git gives an empty commit object.
	if want := "dcf5b16e76cce7425d0beaef62d79a7d10fce1f5"; got != want {
		t.Fatalf("commitID of nothing = %s, want %s", got, want)
	}
}

func TestHashObjectRefusesWhatIsNoReplayedCommit(t *testing.T) {
	tests := []struct {
		name, old, new, want string
	}{
		{"no message", "\n\none\n", "\n", "no blank line"},
		{"an unknown parent", "\nparent ", "\nparent f", "is no commit"},
		{"an author that is no identity", "author Outside Contributor <oc@example.org>", "author Outside Contributor", "is no identity"},
		{"a header the fake does not keep", "\ncommitter ", "\ngpgsig x\ncommitter ", `no "gpgsig" header`},
		{"a tree no merge made", "tree ", "tree f", "none a merge made"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newReplayWorld(t)
			body := strings.Replace(w.replayedBody(t), tt.old, tt.new, 1)
			before := len(w.s.Commits)

			// Act.
			got := w.store(t, body)

			// Assert.
			if got.Exit != 128 || !strings.Contains(got.Stderr, tt.want) || len(w.s.Commits) != before {
				t.Fatalf("hash-object = %+v with %d commits more, want nothing stored and %q", got, len(w.s.Commits)-before, tt.want)
			}
		})
	}
}

func TestHashObjectRefusesAFileItCannotRead(t *testing.T) {
	// Arrange.
	w := newReplayWorld(t)

	// Act.
	got := w.ask(filepath.Join(t.TempDir(), "absent")+"\n", "hash-object", "-t", "commit", "-w", "--no-filters", "--stdin-paths")

	// Assert.
	if got.Exit != 128 || !strings.Contains(got.Stderr, "could not open") {
		t.Fatalf("hash-object of an absent file = %+v, want a loud refusal", got)
	}
}

func TestVarAnswersTheHarnessAsTheCommitter(t *testing.T) {
	// Arrange.
	w := newReplayWorld(t)

	// Act.
	got := w.ask("", "var", "GIT_COMMITTER_IDENT")

	// Assert.
	want := fmt.Sprintf("%s <%s> %d +0000\n", HarnessName, HarnessEmail, commitTime(w.s.Seq+1).Unix())
	if got.Exit != 0 || got.Stdout != want {
		t.Fatalf("var = %+v, want %q", got, want)
	}
}

func TestTheHooksPathIsTheRepositorysFromAnyWorktree(t *testing.T) {
	// Arrange.
	w := newReplayWorld(t)

	// Act.
	got := w.ask("", "rev-parse", "--git-path", "hooks")

	// Assert.
	if want := filepath.Join(w.repo.CommonDir, "hooks") + "\n"; got.Stdout != want {
		t.Fatalf("the hooks path = %q, want the common directory's, %q", got.Stdout, want)
	}
}

func TestMoveOntoMovesTheBranchAndItsWorktreeOnce(t *testing.T) {
	// Arrange.
	w := newReplayWorld(t)

	// Act.
	got := RunGiven(w.s, "/", []string{"-C", w.wt, "rebase", "-i", "--empty=drop", "--onto", w.tip.SHA, w.two.SHA},
		Given{SequenceEditor: "test at = " + w.two.SHA})

	// Assert.
	tree := w.repo.Worktree(w.wt)
	if got.Exit != 0 || w.repo.BranchHeads["feature"] != w.tip.SHA || tree.Head != w.tip.SHA || tree.Rebase != nil {
		t.Fatalf("the move = %+v, the branch at %s and the worktree %+v; want both on %s with no rebase standing",
			got, w.repo.BranchHeads["feature"], tree, w.tip.SHA)
	}
}

func TestMoveOntoRefusesWhatGitRefusesAndMovesNothing(t *testing.T) {
	tests := []struct {
		name, want string
		exit       int
		// arrange changes the world, and may answer another sequence editor or
		// another commit to move to than the ordinary ones.
		arrange func(w *replayWorld) (editor, onto string)
	}{
		{"uncommitted changes", "You have unstaged changes", 1, func(w *replayWorld) (string, string) {
			w.repo.Worktree(w.wt).Dirty = true
			return "", ""
		}},
		{"a branch that moved", "problem with the editor", 1, func(w *replayWorld) (string, string) {
			w.s.AddCommit(w.repo, "feature", "meanwhile", []string{w.two.SHA}, []string{"d.go"})
			return "", ""
		}},
		{"a rebase that stands", "already a rebase-merge directory", 128, func(w *replayWorld) (string, string) {
			w.repo.Worktree(w.wt).Rebase = &Rebase{}
			return "", ""
		}},
		{"no guard on where it starts", "needs a sequence editor", 128, func(*replayWorld) (string, string) {
			return "true", ""
		}},
		{"an unknown commit", "valid commit", 128, func(*replayWorld) (string, string) {
			return "", strings.Repeat("0", 40)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newReplayWorld(t)
			editor, onto := tt.arrange(w)
			if editor == "" {
				editor = "test at = " + w.two.SHA
			}
			if onto == "" {
				onto = w.tip.SHA
			}
			before := w.repo.BranchHeads["feature"]

			// Act.
			got := RunGiven(w.s, "/", []string{"-C", w.wt, "rebase", "-i", "--empty=drop", "--onto", onto, w.two.SHA}, Given{SequenceEditor: editor})

			// Assert.
			if got.Exit != tt.exit || !strings.Contains(got.Stderr, tt.want) {
				t.Fatalf("the move = %+v, want exit %d saying %q", got, tt.exit, tt.want)
			}
			if w.repo.BranchHeads["feature"] != before || w.repo.Worktree(w.wt).Head != before {
				t.Fatal("a refused move moved the branch or its worktree")
			}
		})
	}
}
