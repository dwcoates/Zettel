package gitclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// readyTree makes the linked worktree ID at HOME/ID as git leaves a ready one:
// its `.git` file, and its admin directory in a repository of its own, locked.
func readyTree(t *testing.T, id string) (dir, admin string) {
	t.Helper()
	root := t.TempDir()
	dir = filepath.Join(root, "repo-worktrees", ".zettel-ready", id)
	admin = filepath.Join(root, "repo", ".git", "worktrees", id)
	for _, made := range []string{dir, admin} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatalf("making %s: %v", made, err)
		}
	}
	born := time.Now().Add(-240 * time.Hour)
	for path, content := range map[string]string{
		filepath.Join(dir, ".git"):        "gitdir: " + admin + "\n",
		filepath.Join(admin, "commondir"): "../..\n",
		filepath.Join(admin, "gitdir"):    filepath.Join(dir, ".git") + "\n",
		filepath.Join(admin, "locked"):    readyLockReason,
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
		if err := os.Chtimes(path, born, born); err != nil {
			t.Fatalf("dating %s: %v", path, err)
		}
	}
	return dir, admin
}

func TestEveryCheckoutOfAWholeTreeIsWrittenByFourProcesses(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		act  func(git testGit) error
	}{
		{"a new branch's worktree", func(g testGit) error { return g.CreateWorktree(ctx, "/repo", "x", "main", "/wt") }},
		{"an existing branch's worktree", func(g testGit) error { return g.RestoreWorktree(ctx, "/repo", "/wt", "x") }},
		{"a merge's worktree", func(g testGit) error { return g.AddWorktree(ctx, "/repo", "/wt", "x") }},
		{"a ready worktree", func(g testGit) error { return g.AddReadyWorktree(ctx, "/repo", "/wt", "abc") }},
		{"a ready worktree refreshed", func(g testGit) error { return g.RefreshReadyWorktree(ctx, "/wt", "abc") }},
		{"a take's new branch", func(g testGit) error { return g.SwitchToNewBranch(ctx, "/repo", "/wt", "x", "main") }},
		{"a take's existing branch", func(g testGit) error { return g.SwitchToBranch(ctx, "/wt", "x") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			fake := newFakeGit(t, ok(""))

			// Act.
			err := tc.act(git)

			// Assert. An add reads the repository first, so the checkout is
			// found by what it runs, not by its place.
			calls := fake.calls()
			writes := slices.DeleteFunc(slices.Clone(calls), func(call gitCall) bool {
				subject := call.subject()
				return !hasPrefix(subject, []string{"worktree", "add"}) && !hasPrefix(subject, []string{"switch"})
			})
			if err != nil || len(writes) != 1 || !slices.Contains(writes[0].settings(), "checkout.workers=4") {
				t.Fatalf("checkouts = %v of the calls %v, %v; want one, with checkout.workers=4 on the command itself", writes, subjects(calls), err)
			}
		})
	}
}

func TestTheReadyWorktreesGitCommands(t *testing.T) {
	ctx := context.Background()
	noLog := []string{"checkout.workers=4", noReflog}
	tests := []struct {
		name     string
		act      func(git testGit) error
		want     [][]string
		settings []string
	}{
		{"making one locks it and settles its index", func(g testGit) error { return g.AddReadyWorktree(ctx, "/repo", "/wt", "abc") },
			[][]string{{"worktree", "add", "--lock", "--reason", readyLockReason, "--detach", "/wt", "abc"}, {"status", "--porcelain"}}, noLog},
		{"refreshing one keeps it detached and settles its index", func(g testGit) error { return g.RefreshReadyWorktree(ctx, "/wt", "abc") },
			[][]string{{"switch", "--detach", "abc"}, {"status", "--porcelain"}}, noLog},
		{"an existing branch, never guessed from a remote", func(g testGit) error { return g.SwitchToBranch(ctx, "/wt", "x") },
			[][]string{{"switch", "--no-guess", "x"}}, noLog[:1]},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			fake := newFakeGit(t, ok(""))

			// Act.
			err := tc.act(git)

			// Assert.
			if err != nil {
				t.Fatalf("the command failed: %v", err)
			}
			if got := subjects(fake.calls()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("git ran %v, want %v", got, tc.want)
			}
			if got := fake.call(0).settings(); !reflect.DeepEqual(got, tc.settings) {
				t.Fatalf("settings = %v, want %v", got, tc.settings)
			}
		})
	}
}

func TestSwitchToNewBranchMakesTheBranchAtTheRequestedCommit(t *testing.T) {
	// Arrange
	git, _ := newTestClient(t)
	fake := newFakeGit(t, fails(1, "", "show-ref"), ok(addHead+"\n", "rev-parse"), ok("", "switch"))

	// Act
	err := git.SwitchToNewBranch(context.Background(), "/repo", "/wt", "x", "main")

	// Assert
	calls := fake.calls()
	if err != nil || len(calls) != 3 {
		t.Fatalf("SwitchToNewBranch = %v after %v; want two reads and the switch", err, subjects(calls))
	}
	fake.assertSubject(2, "switch", "-c", "x", "main")
	if calls[2].dashCDir() != "/wt" || !slices.Equal(calls[2].settings(), []string{"checkout.workers=4"}) {
		t.Fatalf("the switch ran in %q under %v; want the ready worktree and four workers", calls[2].dashCDir(), calls[2].settings())
	}
}

func TestAFailedSwitchLeavesNoBranchItMade(t *testing.T) {
	const operation = "daemon.gitclient.switch_to_new_branch"
	tests := []struct {
		name string
		// stood and made say the branch stood before the switch, and that the
		// switch had made it when it failed.
		stood, made bool
		deletion    gitFixture
		wantDeleted bool
		wantCause   string
		wantLevel   string
	}{
		{name: "made, HEAD not yet on it", made: true, deletion: ok("", "update-ref"), wantDeleted: true, wantLevel: "info"},
		{name: "not made", deletion: ok("", "update-ref"), wantLevel: "info"},
		{name: "somebody else's", stood: true, deletion: ok("", "update-ref"), wantLevel: "info"},
		{name: "made, and git refuses to delete it", made: true, deletion: fails(1, "fatal: it moved\n", "update-ref"), wantDeleted: true, wantCause: "it moved", wantLevel: "error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			git, surfaces := newTestClient(t)
			marker := filepath.Join(t.TempDir(), "branch-made")
			failing := fails(128, "fatal: the hook failed\n", "switch")
			if tc.made {
				failing.MakeDir = marker
			}
			stands := ok("", "show-ref")
			if !tc.stood {
				stands.IfPresent = marker
			}
			fake := newFakeGit(t, failing, stands, fails(1, "", "show-ref"), ok(addHead+"\n", "rev-parse"), tc.deletion)

			// Act
			err := git.SwitchToNewBranch(context.Background(), "/repo", "/wt", "fix", "main")

			// Assert
			if err == nil || !strings.Contains(err.Error(), "the hook failed") || !strings.Contains(err.Error(), tc.wantCause) {
				t.Fatalf("SwitchToNewBranch = %v, want the switch's failure joined with %q", err, tc.wantCause)
			}
			deletion, deleted := fake.find("update-ref")
			if deleted != tc.wantDeleted {
				t.Fatalf("branch deleted = %v, want %v", deleted, tc.wantDeleted)
			}
			if deleted && (strings.Join(deletion.subject(), " ") != "update-ref -d refs/heads/fix "+addHead || deletion.dashCDir() != "/repo") {
				t.Fatalf("deletion = %v in %q, want only the commit the switch cut, from the repository", deletion.subject(), deletion.dashCDir())
			}
			if _, logged := recordFor(surfaces.records(), tc.wantLevel, operation); !logged {
				t.Fatalf("records = %+v, want the outcome at %s", surfaces.records(), tc.wantLevel)
			}
		})
	}
}

func TestACancelledSwitchStillDeletesTheBranchItMade(t *testing.T) {
	// Arrange
	git, _ := newTestClient(t)
	fifo := newFifo(t)
	marker := filepath.Join(t.TempDir(), "branch-made")
	stands := ok("", "show-ref")
	stands.IfPresent = marker
	fake := newFakeGitProcess(t, blocks(fifo, "switch"), stands, fails(1, "", "show-ref"), ok(addHead+"\n", "rev-parse"), ok("", "update-ref"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- git.SwitchToNewBranch(ctx, "/repo", "/wt", "fix", "main") }()
	awaitOpen(t, fifo)
	if err := os.Mkdir(marker, 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	cancel()
	err := <-done

	// Assert
	if _, deleted := fake.find("update-ref"); !IsCancelled(err) || !deleted {
		t.Fatalf("SwitchToNewBranch = %v, branch deleted %v; want the cancellation, and the branch gone", err, deleted)
	}
}

func TestAReadyWorktreesGitFailureIsReturned(t *testing.T) {
	ctx := context.Background()
	refuse := []gitFixture{fails(128, "fatal: no\n")}
	tests := []struct {
		name     string
		fixtures []gitFixture
		act      func(git testGit) error
	}{
		{"the add", refuse, func(g testGit) error { return g.AddReadyWorktree(ctx, "/repo", "/wt", "abc") }},
		{"the add's status", []gitFixture{fails(128, "fatal: no\n", "status"), ok("")}, func(g testGit) error { return g.AddReadyWorktree(ctx, "/repo", "/wt", "abc") }},
		{"the refresh", refuse, func(g testGit) error { return g.RefreshReadyWorktree(ctx, "/wt", "abc") }},
		{"the look for a new branch", refuse, func(g testGit) error { return g.SwitchToNewBranch(ctx, "/repo", "/wt", "x", "main") }},
		{"the commit of a new branch", []gitFixture{fails(1, "", "show-ref"), fails(128, "fatal: no\n", "rev-parse")}, func(g testGit) error { return g.SwitchToNewBranch(ctx, "/repo", "/wt", "x", "main") }},
		{"the switch to a new branch", []gitFixture{fails(128, "fatal: no\n", "switch"), ok("")}, func(g testGit) error { return g.SwitchToNewBranch(ctx, "/repo", "/wt", "x", "main") }},
		{"the switch to an existing branch", refuse, func(g testGit) error { return g.SwitchToBranch(ctx, "/wt", "x") }},
		{"the settings", refuse, func(g testGit) error { _, err := g.CheckoutFacts(ctx, "/repo", "main"); return err }},
		{"the hook and the commit", []gitFixture{ok("", "config"), fails(128, "fatal: no\n", "rev-parse")}, func(g testGit) error { _, err := g.CheckoutFacts(ctx, "/repo", "main"); return err }},
		{"the tree", []gitFixture{ok("", "config"), ok("/h\n/absent\nabc\n", "rev-parse"), fails(128, "fatal: no\n", "ls-tree")}, func(g testGit) error { _, err := g.CheckoutFacts(ctx, "/repo", "main"); return err }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			newFakeGit(t, tc.fixtures...)

			// Act.
			err := tc.act(git)

			// Assert.
			var failure *Error
			if !errors.As(err, &failure) || !strings.Contains(failure.Stderr, "fatal: no") {
				t.Fatalf("error = %v (%T), want git's own refusal", err, err)
			}
		})
	}
}

func TestCheckoutFactsReadWhatACheckoutDependsOn(t *testing.T) {
	noUserAttributes(t)
	hooks := t.TempDir()
	executable := filepath.Join(hooks, "runs", "post-checkout")
	plain := filepath.Join(hooks, "plain", "post-checkout")
	for path, mode := range map[string]os.FileMode{executable: 0o755, plain: 0o644} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	file, submodule := "100644 blob aa\tlisp/a.el\x00", "160000 commit bb\tvendor/x\x00"
	tests := []struct {
		name, config, hook, tree string
		want                     CheckoutFacts
	}{
		{"an ordinary repository", "", filepath.Join(hooks, "absent"), file, CheckoutFacts{Commit: "abc"}},
		{"a hook git would run", "", executable, file, CheckoutFacts{Commit: "abc", PostCheckoutHook: executable}},
		{"a hook that is not executable", "", plain, file, CheckoutFacts{Commit: "abc"}},
		{"a submodule", "", filepath.Join(hooks, "absent"), file + submodule, CheckoutFacts{Commit: "abc", Submodules: true}},
		{"per-worktree config", "extensions.worktreeconfig\ntrue\x00", filepath.Join(hooks, "absent"), file,
			CheckoutFacts{Commit: "abc", Settings: "extensions.worktreeconfig\ntrue\x00", WorktreeConfig: true}},
		{"worktrees linked by relative paths", "extensions.relativeworktrees\ntrue\x00", filepath.Join(hooks, "absent"), file,
			CheckoutFacts{Commit: "abc", Settings: "extensions.relativeworktrees\ntrue\x00", RelativeLinks: true}},
		{"worktrees to be linked by relative paths", "worktree.userelativepaths\ntrue\x00", filepath.Join(hooks, "absent"), file,
			CheckoutFacts{Commit: "abc", Settings: "worktree.userelativepaths\ntrue\x00", RelativeLinks: true}},
		{"a sparse checkout, with no value", "core.sparsecheckout\x00", filepath.Join(hooks, "absent"), file,
			CheckoutFacts{Commit: "abc", Settings: "core.sparsecheckout\x00", SparseCheckout: true}},
		{"a sparse checkout turned off again", "core.sparsecheckout\ntrue\x00core.sparsecheckout\nfalse\x00", filepath.Join(hooks, "absent"), file,
			CheckoutFacts{Commit: "abc", Settings: "core.sparsecheckout\ntrue\x00core.sparsecheckout\nfalse\x00"}},
		{"a relative hooks path whose hook the commit holds", "core.hookspath\n.hooks\x00", ".hooks/post-checkout", file + "100755 blob cc\t.hooks/post-checkout\x00",
			CheckoutFacts{Commit: "abc", Settings: "core.hookspath\n.hooks\x00", PostCheckoutHook: ".hooks/post-checkout"}},
		{"a relative hooks path with no such hook", "core.hookspath\n.hooks\x00", ".hooks/post-checkout", file,
			CheckoutFacts{Commit: "abc", Settings: "core.hookspath\n.hooks\x00"}},
		{"a relative hooks path out of the worktree", "core.hookspath\n../hooks\x00", "../hooks/post-checkout", file,
			CheckoutFacts{Commit: "abc", Settings: "core.hookspath\n../hooks\x00", PostCheckoutHook: "../hooks"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: git lists no matching setting by exiting 1 in silence.
			git, _ := newTestClient(t)
			config := ok(tc.config, "config")
			if tc.config == "" {
				config = fails(1, "", "config")
			}
			fake := newFakeGit(t, config, ok(tc.hook+"\n/absent\nabc\n", "rev-parse"), ok(tc.tree, "ls-tree"))

			// Act.
			got, err := git.CheckoutFacts(context.Background(), "/repo", "main")

			// Assert.
			if err != nil || got != tc.want {
				t.Fatalf("CheckoutFacts = %+v, %v; want %+v", got, err, tc.want)
			}
			fake.assertSubject(1, "rev-parse", "--git-path", "hooks/post-checkout", "--git-path", "info/attributes", "main^{commit}")
			fake.assertSubject(2, "ls-tree", "-r", "-z", "--full-tree", "abc")
		})
	}
}

// noUserAttributes gives the test a user with no attributes file.
func noUserAttributes(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func TestCheckoutFactsSettingsHoldTheAttributesOutsideTheTree(t *testing.T) {
	// Arrange: the repository's own file, relative to it, and the user's.
	repo := t.TempDir()
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	own, user := filepath.Join(repo, ".git", "info", "attributes"), filepath.Join(config, "git", "attributes")
	write := func(path, content string) {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		git, _ := newTestClient(t)
		newFakeGit(t, fails(1, "", "config"), ok("/absent\n.git/info/attributes\nabc\n", "rev-parse"), ok("", "ls-tree"))
		facts, err := git.CheckoutFacts(context.Background(), repo, "main")
		if err != nil {
			t.Fatal(err)
		}
		return facts.Settings
	}

	// Act
	none := read()
	write(own, "*.txt eol=lf\n")
	withOwn := read()
	write(user, "*.md eol=crlf\n")
	withUser := read()
	write(user, "*.md eol=lf\n")
	edited := read()

	// Assert
	if none != "" || withOwn == none || withUser == withOwn || edited == withUser || !strings.Contains(edited, "*.txt eol=lf") {
		t.Fatalf("settings = %q, %q, %q, %q; want each edit to change them", none, withOwn, withUser, edited)
	}
}

func TestUserAttributesIsTheFileGitReads(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]string
		env      map[string]string
		want     string
	}{
		{"a configured file", map[string]string{"core.attributesfile": "/etc/mine"}, map[string]string{"HOME": "/home/u"}, "/etc/mine"},
		{"a configured file in the home directory", map[string]string{"core.attributesfile": "~/mine"}, map[string]string{"HOME": "/home/u"}, "/home/u/mine"},
		{"the user's configuration directory", nil, map[string]string{"HOME": "/home/u", "XDG_CONFIG_HOME": "/cfg"}, "/cfg/git/attributes"},
		{"its default place", nil, map[string]string{"HOME": "/home/u"}, "/home/u/.config/git/attributes"},
		{"no home at all", nil, nil, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := userAttributes(tc.settings, func(name string) string { return tc.env[name] }); got != tc.want {
				t.Fatalf("userAttributes = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWorktreeRegisteredKnowsAMissingWorktreeByItsPath(t *testing.T) {
	// Arrange: git lists a worktree by its resolved path, here one whose
	// directory is gone, and the daemon names it through a link.
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	listing := "worktree /repo\x00HEAD aa\x00branch refs/heads/main\x00\x00worktree " + filepath.Join(real, "gone") + "\x00HEAD aa\x00detached\x00prunable gitdir file points to non-existent location\x00\x00"
	for _, tc := range []struct {
		name, dir string
		want      bool
	}{
		{"by git's own path", filepath.Join(real, "gone"), true},
		{"through a link", filepath.Join(link, "gone"), true},
		{"in another case", filepath.Join(real, "Gone"), true},
		{"another directory", filepath.Join(real, "fix"), false},
		{"in a directory that does not stand", filepath.Join(real, "absent", "gone"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git, _ := newTestClient(t)
			newFakeGit(t, ok(listing))

			// Act
			got, err := git.WorktreeRegistered(context.Background(), "/repo", tc.dir)

			// Assert
			if err != nil || got != tc.want {
				t.Fatalf("WorktreeRegistered = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestWorktreeRegisteredThatCannotBeToldIsAnError(t *testing.T) {
	git, _ := newTestClient(t)
	newFakeGit(t, fails(128, "fatal: no\n"))
	if _, err := git.WorktreeRegistered(context.Background(), "/repo", filepath.Join(t.TempDir(), "fix")); err == nil {
		t.Fatal("git's refusal was answered as an answer")
	}
}

func TestWorktreeRegisteredWithAPathThatCannotBeComparedIsAnError(t *testing.T) {
	listing := "worktree /repo\x00HEAD aa\x00branch refs/heads/main\x00\x00worktree elsewhere/fix\x00HEAD aa\x00detached\x00\x00"
	for _, tc := range []struct{ name, dir string }{
		{"the directory asked about is relative", "elsewhere/fix"},
		{"git's own answer is relative", filepath.Join(t.TempDir(), "fix")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			git, surfaces := newTestClient(t)
			newFakeGit(t, ok(listing))

			// Act
			got, err := git.WorktreeRegistered(context.Background(), "/repo", tc.dir)

			// Assert
			if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.worktree_registered"); err == nil || got || !logged {
				t.Fatalf("WorktreeRegistered = %v, %v, logged %v; want an error on record", got, err, logged)
			}
		})
	}
}

func TestReadyWorktreeUntouchedCountsEveryFileGitDidNotCheckOut(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status gitFixture
		want   bool
		err    bool
	}{
		{"nothing", ok(""), true, false},
		{"a changed file", ok(" M README.md\n"), false, false},
		{"an added file", ok("?? notes.txt\n"), false, false},
		{"an ignored file", ok("!! node_modules/\n"), false, false},
		{"git's refusal", fails(128, "fatal: no\n"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			git, _ := newTestClient(t)
			fake := newFakeGit(t, tc.status)

			// Act
			got, err := git.ReadyWorktreeUntouched(context.Background(), "/repo")

			// Assert
			if (err != nil) != tc.err || got != tc.want {
				t.Fatalf("ReadyWorktreeUntouched = %v, %v; want %v, an error %v", got, err, tc.want, tc.err)
			}
			fake.assertSubject(0, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal", "--ignored")
		})
	}
}

func TestOnBranchComparesHeadsOwnRef(t *testing.T) {
	for _, tc := range []struct {
		name string
		head gitFixture
		want bool
		err  bool
	}{
		{"on it", ok("refs/heads/fix\n"), true, false},
		{"on another", ok("refs/heads/fix-2\n"), false, false},
		{"detached", fails(1, ""), false, false},
		{"no repository", fails(128, "fatal: not a git repository\n"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			git, _ := newTestClient(t)
			fake := newFakeGit(t, tc.head)

			// Act
			got, err := git.OnBranch(context.Background(), "/repo", "fix")

			// Assert
			if (err != nil) != tc.err || got != tc.want {
				t.Fatalf("OnBranch = %v, %v; want %v, an error %v", got, err, tc.want, tc.err)
			}
			fake.assertSubject(0, "symbolic-ref", "--quiet", "HEAD")
		})
	}
}

func TestDeleteBranchDeletesABranchThatStands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		exists gitFixture
		calls  int
	}{
		{"it stands", ok("abc\n", "show-ref"), 2},
		{"it is already gone", fails(1, "", "show-ref"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			git, _ := newTestClient(t)
			fake := newFakeGit(t, tc.exists, ok("", "branch"))

			// Act
			err := git.DeleteBranch(context.Background(), "/repo", "fix")

			// Assert
			if err != nil || len(fake.calls()) != tc.calls {
				t.Fatalf("DeleteBranch = %v after %d commands, want %d", err, len(fake.calls()), tc.calls)
			}
			if tc.calls == 2 {
				fake.assertSubject(1, "branch", "-D", "fix")
			}
		})
	}
}

func TestCheckoutFactsReadADefaultHookInTheRepository(t *testing.T) {
	noUserAttributes(t)
	// Arrange: with no core.hooksPath git answers `.git/hooks/...`, relative to
	// the repository it was asked in.
	repo := t.TempDir()
	hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	git, _ := newTestClient(t)
	newFakeGit(t, fails(1, "", "config"), ok(".git/hooks/post-checkout\n.git/info/attributes\nabc\n", "rev-parse"), ok("", "ls-tree"))

	// Act.
	got, err := git.CheckoutFacts(context.Background(), repo, "main")

	// Assert.
	if err != nil || got.PostCheckoutHook != hook {
		t.Fatalf("CheckoutFacts = %+v, %v; want the hook %s", got, err, hook)
	}
}

func TestCheckoutFactsThatDoNotReadAreAnError(t *testing.T) {
	unreadable := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(unreadable, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	noUserAttributes(t)
	tests := []struct{ name, revParse string }{
		{"rev-parse answered no commit", "/hooks/post-checkout\n/absent\n"},
		{"the hook cannot be read", filepath.Join(unreadable, "post-checkout") + "\n/absent\nabc\n"},
		{"the attributes cannot be read", "/hooks/post-checkout\n" + filepath.Join(unreadable, "attributes") + "\nabc\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			newFakeGit(t, fails(1, "", "config"), ok(tc.revParse, "rev-parse"))

			// Act.
			_, err := git.CheckoutFacts(context.Background(), "/repo", "main")

			// Assert.
			if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.checkout_facts"); err == nil || !logged {
				t.Fatalf("CheckoutFacts error = %v, logged %v; want an error on record", err, logged)
			}
		})
	}
}

func TestMoveReadyWorktreeMovesItLockedAndDatesItsBirthToNow(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	from, admin := readyTree(t, "0a1b")
	to := filepath.Join(t.TempDir(), "fix")
	fake := newFakeGit(t, gitFixture{Match: []string{"worktree", "move"}, MoveFrom: from, MoveTo: to})
	before := time.Now().Add(-time.Minute)

	// Act.
	err := git.MoveReadyWorktree(context.Background(), "/repo", from, to)

	// Assert.
	if err != nil {
		t.Fatalf("MoveReadyWorktree: %v", err)
	}
	fake.assertSubject(0, "worktree", "move", "--force", "--force", from, to)
	info, statErr := os.Stat(filepath.Join(admin, "commondir"))
	if statErr != nil || info.ModTime().Before(before) {
		t.Fatalf("the tree's birth = %v (%v), want now: a workspace is as old as its take", info.ModTime(), statErr)
	}
	if _, err := os.Stat(filepath.Join(admin, "locked")); err != nil {
		t.Fatalf("the moved tree's lock = %v, want it held until the hand-over", err)
	}
}

func TestMoveReadyWorktreeFailures(t *testing.T) {
	const operation = "daemon.gitclient.move_ready_worktree"
	tests := []struct {
		name    string
		arrange func(t *testing.T, from, admin, to string) []gitFixture
		// asked says whether git was asked to move anything.
		asked bool
	}{
		{"something stands at the destination", func(t *testing.T, _, _, to string) []gitFixture {
			if err := os.MkdirAll(to, 0o755); err != nil {
				t.Fatal(err)
			}
			return nil
		}, false},
		{"the tree is gone", func(t *testing.T, from, _, _ string) []gitFixture {
			if err := os.RemoveAll(from); err != nil {
				t.Fatal(err)
			}
			return nil
		}, false},
		{"its birth cannot be dated", func(t *testing.T, _, admin, _ string) []gitFixture {
			if err := os.Remove(filepath.Join(admin, "commondir")); err != nil {
				t.Fatal(err)
			}
			return nil
		}, false},
		{"git refuses", func(*testing.T, string, string, string) []gitFixture {
			return []gitFixture{fails(128, "fatal: no\n", "worktree", "move")}
		}, true},
		{"git moved it elsewhere", func(*testing.T, string, string, string) []gitFixture {
			return []gitFixture{ok("", "worktree", "move")}
		}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			from, admin := readyTree(t, "0a1b")
			to := filepath.Join(t.TempDir(), "fix")
			fake := newFakeGit(t, tc.arrange(t, from, admin, to)...)

			// Act.
			err := git.MoveReadyWorktree(context.Background(), "/repo", from, to)

			// Assert.
			if _, logged := recordFor(surfaces.records(), "error", operation); err == nil || !logged {
				t.Fatalf("MoveReadyWorktree = %v, logged %v; want an error on record", err, logged)
			}
			if asked := len(fake.calls()) > 0; asked != tc.asked {
				t.Fatalf("git was asked = %v, want %v", asked, tc.asked)
			}
		})
	}
}

func TestHandOverReadyWorktreeUnlocksItAndAttachesItsLogs(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	dir, admin := readyTree(t, "0a1b")

	// Act.
	err := git.HandOverReadyWorktree(dir)

	// Assert.
	if err != nil || !slices.Equal(surfaces.dirEvents, []string{"attach " + dir}) {
		t.Fatalf("HandOverReadyWorktree = %v, log sinks %v; want the directory attached", err, surfaces.dirEvents)
	}
	if _, err := os.Stat(filepath.Join(admin, "locked")); !os.IsNotExist(err) {
		t.Fatalf("the lock after the hand-over = %v, want it gone", err)
	}
}

func TestHandOverReadyWorktreeFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, s *testSurfaces, dir, admin string)
	}{
		{"the tree names no admin directory", func(t *testing.T, _ *testSurfaces, dir, _ string) {
			if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("nothing"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"it is not locked", func(t *testing.T, _ *testSurfaces, _, admin string) {
			if err := os.Remove(filepath.Join(admin, "locked")); err != nil {
				t.Fatal(err)
			}
		}},
		{"its log sinks cannot be attached", func(_ *testing.T, s *testSurfaces, _, _ string) { s.attachFailure = errors.New("attach refused") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			dir, admin := readyTree(t, "0a1b")
			tc.arrange(t, surfaces, dir, admin)

			// Act.
			err := git.HandOverReadyWorktree(dir)

			// Assert.
			record, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.hand_over_ready_worktree")
			if err == nil || !logged || record.Context[dlog.KeyWorkspaceDir] != dir {
				t.Fatalf("HandOverReadyWorktree = %v, record %+v; want an error naming %s", err, record, dir)
			}
		})
	}
}

func TestReadyWorktreeAtKnowsATreeByItsID(t *testing.T) {
	git, _ := newTestClient(t)
	dir, _ := readyTree(t, "0a1b")
	relative := t.TempDir()
	if err := os.WriteFile(filepath.Join(relative, ".git"), []byte("gitdir: ../repo/.git/worktrees/0a1b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repository := t.TempDir()
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dir, id string
		want          bool
	}{
		{"a repository of its own", repository, "0a1b", false},
		{"its own tree", dir, "0a1b", true},
		{"a tree that names git by a relative path", relative, "0a1b", true},
		{"another tree", dir, "ffff", false},
		{"no tree at all", filepath.Join(dir, "absent"), "0a1b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := git.ReadyWorktreeAt(tc.dir, tc.id); err != nil || got != tc.want {
				t.Fatalf("ReadyWorktreeAt = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestReadyWorktreeAtOfAnUnreadableTreeIsAnError(t *testing.T) {
	// Arrange: a `.git` file that names no gitdir.
	git, _ := newTestClient(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("nothing"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act and assert.
	if got, err := git.ReadyWorktreeAt(dir, "0a1b"); err == nil || got {
		t.Fatalf("ReadyWorktreeAt = %v, %v; want an error", got, err)
	}
}

func TestFinishReadyWorktreeMoveRecordsWhereTheTreeIsAndUnlocksIt(t *testing.T) {
	// Arrange: git died between its rename and its record of the new place.
	git, _ := newTestClient(t)
	from, admin := readyTree(t, "0a1b")
	to := filepath.Join(t.TempDir(), "fix")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}

	// Act.
	err := git.FinishReadyWorktreeMove(to)

	// Assert.
	recorded, readErr := os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil || readErr != nil || string(recorded) != filepath.Join(to, ".git")+"\n" {
		t.Fatalf("FinishReadyWorktreeMove = %v; git's record = %q, %v; want %s", err, recorded, readErr, to)
	}
	if _, err := os.Stat(filepath.Join(admin, "locked")); !os.IsNotExist(err) {
		t.Fatalf("the lock = %v, want it gone", err)
	}
}

func TestFinishReadyWorktreeMoveLeavesATreeHandedOverAlone(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	dir, admin := readyTree(t, "0a1b")
	if err := os.Remove(filepath.Join(admin, "locked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte("as git left it"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act.
	err := git.FinishReadyWorktreeMove(dir)

	// Assert.
	if recorded, _ := os.ReadFile(filepath.Join(admin, "gitdir")); err != nil || string(recorded) != "as git left it" {
		t.Fatalf("FinishReadyWorktreeMove = %v, git's record = %q; want it untouched", err, recorded)
	}
}

func TestFinishReadyWorktreeMoveFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, dir, admin string)
	}{
		{"the tree names no admin directory", func(t *testing.T, dir, _ string) {
			if err := os.Remove(filepath.Join(dir, ".git")); err != nil {
				t.Fatal(err)
			}
		}},
		{"where it is cannot be recorded", func(t *testing.T, _, admin string) {
			if err := errors.Join(os.Remove(filepath.Join(admin, "gitdir")), os.Mkdir(filepath.Join(admin, "gitdir"), 0o755)); err != nil {
				t.Fatal(err)
			}
		}},
		{"it cannot be unlocked", func(t *testing.T, _, admin string) {
			lock := filepath.Join(admin, "locked")
			if err := errors.Join(os.Remove(lock), os.MkdirAll(filepath.Join(lock, "held"), 0o755)); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			dir, admin := readyTree(t, "0a1b")
			tc.arrange(t, dir, admin)

			// Act.
			err := git.FinishReadyWorktreeMove(dir)

			// Assert.
			if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.finish_ready_worktree_move"); err == nil || !logged {
				t.Fatalf("FinishReadyWorktreeMove = %v, logged %v; want an error on record", err, logged)
			}
		})
	}
}

func TestRemoveReadyWorktreeRemovesATreeInAnyState(t *testing.T) {
	remove := []string{"worktree", "remove"}
	tests := []struct {
		name     string
		fixtures func(dir string) []gitFixture
		calls    int
	}{
		{"whole and registered", func(dir string) []gitFixture {
			return []gitFixture{{Match: remove, RemovePath: dir}}
		}, 1},
		{"never registered", func(string) []gitFixture {
			return []gitFixture{fails(128, "fatal: '/x' is not a working tree\n", remove...)}
		}, 1},
		{"of a repository whose git directory is broken", func(string) []gitFixture {
			return []gitFixture{fails(128, "fatal: not a git repository (or any of the parent directories): .git\n", remove...)}
		}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			dir, _ := readyTree(t, "0a1b")
			fake := newFakeGit(t, tc.fixtures(dir)...)

			// Act.
			err := git.RemoveReadyWorktree(context.Background(), "/repo", dir)

			// Assert.
			if _, statErr := os.Stat(dir); err != nil || !os.IsNotExist(statErr) {
				t.Fatalf("RemoveReadyWorktree = %v, the tree = %v; want it gone", err, statErr)
			}
			if got := len(fake.calls()); got != tc.calls {
				t.Fatalf("git was asked %d times, want %d", got, tc.calls)
			}
			fake.assertSubject(0, "worktree", "remove", "--force", "--force", dir)
		})
	}
}

func TestRemoveReadyWorktreeAsksGitAgainAfterFinishingItsDelete(t *testing.T) {
	// Arrange: git's own delete keeps failing, so git is asked a second time
	// once the directory is gone, and its second refusal is the answer.
	git, surfaces := newTestClient(t)
	dir, _ := readyTree(t, "0a1b")
	fake := newFakeGit(t, fails(255, "error: failed to delete: Directory not empty\n", "worktree", "remove"))

	// Act.
	err := git.RemoveReadyWorktree(context.Background(), "/repo", dir)

	// Assert.
	if got := len(fake.calls()); err == nil || got != 2 {
		t.Fatalf("RemoveReadyWorktree = %v after %d asks, want git's failure after two", err, got)
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("the tree = %v, want it gone", statErr)
	}
	if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.remove_ready_worktree"); !logged {
		t.Fatal("git's failure was not recorded at ERROR")
	}
}

func TestRemoveReadyWorktreeThatCannotDeleteTheTreeFails(t *testing.T) {
	// Arrange: the tree's own directory refuses its entries' removal.
	git, surfaces := newTestClient(t)
	dir, _ := readyTree(t, "0a1b")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	newFakeGit(t, fails(255, "error: failed to delete\n", "worktree", "remove"))

	// Act.
	err := git.RemoveReadyWorktree(context.Background(), "/repo", dir)

	// Assert.
	if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.remove_ready_worktree"); err == nil || !logged {
		t.Fatalf("RemoveReadyWorktree = %v, logged %v; want an error on record", err, logged)
	}
}

func TestNewWorkspaceWorktreesRequiresItsLogAndItsMeter(t *testing.T) {
	s := newTestSurfaces()
	if git, err := NewWorkspaceWorktrees(nil, s); err == nil || git != nil {
		t.Fatalf("NewWorkspaceWorktrees with no log = %v, %v; want a refusal", git, err)
	}
	if git, err := NewWorkspaceWorktrees(s, nil); err == nil || git != nil {
		t.Fatalf("NewWorkspaceWorktrees with no meter = %v, %v; want a refusal", git, err)
	}
	if git, err := NewWorkspaceWorktrees(s, s); err != nil || git == nil {
		t.Fatalf("NewWorkspaceWorktrees = %v, %v; want the leaf", git, err)
	}
}

func TestAReadyWorktreesConfigBooleans(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		bare, set   bool
		want        bool
	}{
		{"not set", "", false, false, false},
		{"set with no value", "", true, true, true},
		{"empty", "", false, true, false},
		{"false", "false", false, true, false},
		{"No", "No", false, true, false},
		{"off", "off", false, true, false},
		{"0", "0", false, true, false},
		{"true", "true", false, true, true},
		{"1", "1", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := repoSettings{values: map[string]string{}, bare: map[string]bool{}}
			if tc.set {
				settings.values["k"], settings.bare["k"] = tc.value, tc.bare
			}
			if got := settings.on("k"); got != tc.want {
				t.Fatalf("on = %v, want %v", got, tc.want)
			}
		})
	}
}

// notesLowered has the client's priority lowering answer FAILURE and note the
// process groups it was asked for.
func notesLowered(t *testing.T, failure error) *[]int {
	t.Helper()
	was, lowered := lowerPriority, &[]int{}
	lowerPriority = func(pgid int) error {
		*lowered = append(*lowered, pgid)
		return failure
	}
	t.Cleanup(func() { lowerPriority = was })
	return lowered
}

func TestOnlyTheGitNobodyWaitsForYieldsToEveryOther(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name   string
		act    func(git testGit) error
		yields bool
	}{
		{"making a ready worktree", func(g testGit) error { return g.AddReadyWorktree(ctx, "/repo", "/wt", "abc") }, true},
		{"refreshing one", func(g testGit) error { return g.RefreshReadyWorktree(ctx, "/wt", "abc") }, true},
		{"a take's new branch", func(g testGit) error { return g.SwitchToNewBranch(ctx, "/repo", "/wt", "x", "main") }, false},
		{"a take's existing branch", func(g testGit) error { return g.SwitchToBranch(ctx, "/wt", "x") }, false},
		{"a workspace's own worktree", func(g testGit) error { return g.CreateWorktree(ctx, "/repo", "x", "main", "/wt") }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			fake := newFakeGit(t, ok(""))
			lowered := notesLowered(t, nil)

			// Act.
			err := tc.act(git)

			// Assert.
			var want []int
			if tc.yields {
				for i := range fake.calls() {
					want = append(want, fake.call(i).Pid)
				}
			}
			if err != nil || !slices.Equal(*lowered, want) {
				t.Fatalf("lowered %v, %v; want %v", *lowered, err, want)
			}
		})
	}
}

func TestAPriorityThatCannotBeLoweredFailsNoFilling(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failure  error
		recorded bool
	}{
		{"refused", syscall.EPERM, true},
		{"the git had already ended", syscall.ESRCH, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			newFakeGit(t, ok(""))
			notesLowered(t, tc.failure)

			// Act.
			err := git.RefreshReadyWorktree(context.Background(), "/wt", "abc")

			// Assert.
			record, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.refresh_ready_worktree")
			if err != nil || logged != tc.recorded {
				t.Fatalf("RefreshReadyWorktree = %v, record %+v; want no failure and recorded %v", err, record, tc.recorded)
			}
			if logged && record.Context["niceness"] != yieldingNiceness {
				t.Fatalf("record = %+v, want the niceness it asked for", record)
			}
		})
	}
}

func TestLowerPriorityRanksTheWholeProcessGroupLast(t *testing.T) {
	// Arrange: a git still running, in a process group of its own.
	git, _ := newTestClient(t)
	fifo := newFifo(t)
	newFakeGitProcess(t, blocks(fifo, "switch"))
	niceness := make(chan int, 1)
	was := lowerPriority
	lowerPriority = func(pgid int) error {
		err := was(pgid)
		got, readErr := syscall.Getpriority(syscall.PRIO_PGRP, pgid)
		if readErr != nil {
			t.Errorf("Getpriority: %v", readErr)
		}
		niceness <- got
		return err
	}
	t.Cleanup(func() { lowerPriority = was })
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)

	// Act.
	go func() { ended <- git.RefreshReadyWorktree(ctx, "/wt", "abc") }()
	got := <-niceness
	awaitOpen(t, fifo)
	cancel()
	<-ended

	// Assert.
	want := yieldingNiceness
	if runtime.GOOS == "linux" {
		// The bare system call answers 20 less the niceness there.
		want = 20 - yieldingNiceness
	}
	if got != want {
		t.Fatalf("the group's niceness reads %d, want %d", got, want)
	}
}
