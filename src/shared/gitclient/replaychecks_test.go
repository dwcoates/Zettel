package gitclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
)

func TestTheInstalledGitsVersionIsReadFromItsAnswer(t *testing.T) {
	tests := []struct {
		answer string
		want   gitVersion
	}{
		{answer: "git version 2.45.1\n", want: gitVersion{2, 45}},
		{answer: "git version 2.39.5 (Apple Git-154)\n", want: gitVersion{2, 39}},
		{answer: "git version 3.0.rc1.windows.1\n", want: gitVersion{3, 0}},
	}
	for _, tt := range tests {
		t.Run(strings.TrimSpace(tt.answer), func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			fake := newFakeGit(t, ok(tt.answer, "version"))

			// Act: twice, as two rebases of one daemon do.
			first, firstErr := git.(*client).gitVersion(context.Background(), "/wt")
			second, secondErr := git.(*client).gitVersion(context.Background(), "/wt")

			// Assert.
			if firstErr != nil || secondErr != nil || first != tt.want || second != tt.want {
				t.Fatalf("gitVersion = (%+v, %v) then (%+v, %v), want %+v twice", first, firstErr, second, secondErr, tt.want)
			}
			fake.only()
		})
	}
}

func TestAGitVersionThatCannotBeReadIsLoggedAndAskedForAgain(t *testing.T) {
	tests := []struct {
		name   string
		answer gitFixture
		want   string
	}{
		{name: "git fails", answer: fails(1, "boom\n", "version"), want: "boom"},
		{name: "no version stated", answer: ok("git something\n", "version"), want: "states no version"},
		{name: "a major number too large", answer: ok("git version 99999999999999999999.1\n", "version"), want: "value out of range"},
		{name: "a minor number too large", answer: ok("git version 2.99999999999999999999\n", "version"), want: "value out of range"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			fake := newFakeGit(t, tt.answer)

			// Act.
			_, firstErr := git.(*client).gitVersion(context.Background(), "/wt")
			_, secondErr := git.(*client).gitVersion(context.Background(), "/wt")

			// Assert.
			for _, err := range []error{firstErr, secondErr} {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("gitVersion errors = (%v, %v), want both naming %q", firstErr, secondErr, tt.want)
				}
			}
			if calls := fake.calls(); len(calls) != 2 {
				t.Fatalf("git was asked %d times, want again after a failed read", len(calls))
			}
			if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.git_version"); !logged {
				t.Fatalf("records = %+v, want the failure at ERROR", surfaces.records())
			}
		})
	}
}

func TestGitVersionsAreOrderedByMajorThenMinor(t *testing.T) {
	tests := []struct {
		name string
		v    gitVersion
		want bool
	}{
		{name: "an older major", v: gitVersion{1, 99}, want: true},
		{name: "an older minor", v: gitVersion{2, 44}, want: true},
		{name: "the same", v: gitVersion{2, 45}},
		{name: "a newer minor", v: gitVersion{2, 46}},
		{name: "a newer major", v: gitVersion{3, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and assert.
			if got := tt.v.before(gitVersion{2, 45}); got != tt.want {
				t.Fatalf("%+v before 2.45 = %t, want %t", tt.v, got, tt.want)
			}
		})
	}
}

func TestChangedSettingNamesWhatOnlyARebaseObeys(t *testing.T) {
	tests := []struct {
		name string
		// answer is git's, one entry a setting: key, newline, value.
		answer []string
		want   string
	}{
		{name: "signing", answer: []string{"commit.gpgsign\ntrue"}, want: "commit.gpgsign=true"},
		{name: "signing with no value, which is true", answer: []string{"commit.gpgsign"}, want: "commit.gpgsign=true"},
		{name: "signing turned off", answer: []string{"commit.gpgsign\nfalse"}},
		{name: "signing turned off for this repository", answer: []string{"commit.gpgsign\ntrue", "commit.gpgsign\nno"}},
		{name: "signing turned on for this repository", answer: []string{"commit.gpgsign\noff", "commit.gpgsign\n1"}, want: "commit.gpgsign=1"},
		{name: "another encoding", answer: []string{"i18n.commitencoding\nISO-8859-1"}, want: "i18n.commitencoding=ISO-8859-1"},
		{name: "git's own encoding, stated", answer: []string{"i18n.commitencoding\nutf-8"}},
		{name: "git's own encoding, in its other spelling", answer: []string{"i18n.commitencoding\nUTF8"}},
		{name: "autostash", answer: []string{"rebase.autostash\nyes"}, want: "rebase.autostash=yes"},
		{name: "autostash turned off", answer: []string{"rebase.autostash\n"}},
		{name: "a judged todo list", answer: []string{"rebase.missingcommitscheck\nerror"}, want: "rebase.missingcommitscheck=error"},
		{name: "a todo list left alone", answer: []string{"rebase.missingcommitscheck\nIgnore"}},
		{name: "submodules that move", answer: []string{"submodule.recurse\ntrue"}, want: "submodule.recurse=true"},
		{name: "a message cleanup", answer: []string{"commit.cleanup\nscissors"}, want: "commit.cleanup=scissors"},
		{name: "a merge strategy", answer: []string{"pull.twohead\nresolve"}, want: "pull.twohead=resolve"},
		{name: "notes that follow", answer: []string{"notes.rewriteref\nrefs/notes/*"}, want: "notes.rewriteref=refs/notes/*"},
		{name: "attributes from a tree", answer: []string{"attr.tree\nHEAD"}, want: "attr.tree=HEAD"},
		{name: "a default merge driver", answer: []string{"merge.default\nunion"}, want: "merge.default=union"},
		{name: "a merge driver, its value over two lines", answer: []string{"merge.a.b.driver\nrun %A\n%B"}, want: "merge.a.b.driver=run %A\n%B"},
		{name: "a hook from the settings", answer: []string{"hook.lint.command\nlint"}, want: "hook.lint.command=lint"},
		{name: "one that changes nothing before one that does", answer: []string{"commit.gpgsign\nfalse", "attr.tree\nHEAD"}, want: "attr.tree=HEAD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			fake := newFakeGit(t, ok(strings.Join(tt.answer, "\x00")+"\x00", "config", "-z", "--get-regexp"))

			// Act.
			got, err := git.(*client).changedSetting(context.Background(), "/wt")

			// Assert.
			if err != nil || got != tt.want {
				t.Fatalf("changedSetting = (%q, %v), want %q", got, err, tt.want)
			}
			// Git is asked for every key it answered, and in one process.
			asked := regexp.MustCompile(fake.only().subject()[3])
			for _, entry := range tt.answer {
				if key, _, _ := strings.Cut(entry, "\n"); !asked.MatchString(key) {
					t.Fatalf("git was asked for %s, which leaves out %s", asked, key)
				}
			}
		})
	}
}

func TestChangedSettingIsNoneWhenGitHoldsNone(t *testing.T) {
	// Arrange.
	git, surfaces := newTestClient(t)
	newFakeGit(t, fails(1, "", "config"))

	// Act.
	got, err := git.(*client).changedSetting(context.Background(), "/wt")

	// Assert.
	if err != nil || got != "" {
		t.Fatalf("changedSetting = (%q, %v), want none", got, err)
	}
	if _, logged := dlog.FindRecord(surfaces.records(), dlog.RecordQuery{Level: dlog.LevelError}); logged {
		t.Fatalf("records = %+v, want no failure for an answer", surfaces.records())
	}
}

func TestChangedSettingFailsOnAnAnswerItCannotTake(t *testing.T) {
	tests := []struct {
		name   string
		answer gitFixture
		want   string
	}{
		{name: "exit 1 with a complaint", answer: fails(1, "error: bad config line 1\n", "config"), want: "bad config line 1"},
		{name: "another exit", answer: fails(3, "", "config"), want: "exited 3"},
		{name: "a setting that was not asked for", answer: ok("user.name\nx\x00", "config"), want: `the setting "user.name"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, surfaces := newTestClient(t)
			newFakeGit(t, tt.answer)

			// Act.
			got, err := git.(*client).changedSetting(context.Background(), "/wt")

			// Assert.
			if got != "" || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("changedSetting = (%q, %v), want an error naming %q", got, err, tt.want)
			}
			if _, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay_settings"); !logged {
				t.Fatalf("records = %+v, want the failure at ERROR", surfaces.records())
			}
		})
	}
}

func TestChangedSettingReadsGitsOwnBindingForRewrittenNotes(t *testing.T) {
	// Arrange.
	git, _ := newTestClient(t)
	fake := newFakeGit(t)
	t.Setenv(rewriteNotesEnv, "refs/notes/commits")

	// Act.
	got, err := git.(*client).changedSetting(context.Background(), "/wt")

	// Assert.
	if err != nil || got != rewriteNotesEnv || len(fake.calls()) != 0 {
		t.Fatalf("changedSetting = (%q, %v) after %v, want the binding named and nothing run", got, err, subjects(fake.calls()))
	}
}

func TestStandingHookNamesAHookARebaseRuns(t *testing.T) {
	names := append([]string{"", "reference-transaction", "pre-commit", "pre-push", "post-commit.sample"}, rebaseHooks...)
	for _, name := range names {
		t.Run("hook "+name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			hooks := existingDir(t, "hooks")
			if name != "" {
				if err := os.WriteFile(filepath.Join(hooks, name), nil, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			newFakeGit(t, ok(hooks+"\n", "rev-parse", "--git-path", "hooks"))
			want := ""
			for _, hook := range rebaseHooks {
				if hook == name {
					want = name
				}
			}

			// Act.
			got, err := git.(*client).standingHook(context.Background(), "/wt")

			// Assert.
			if err != nil || got != want {
				t.Fatalf("standingHook = (%q, %v), want %q", got, err, want)
			}
		})
	}
}

func TestStandingHookIsNoneWithoutAHooksDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, hooks string }{
		{name: "it is absent", hooks: filepath.Join(t.TempDir(), "absent")},
		{name: "it is a file, as /dev/null is", hooks: file},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			newFakeGit(t, ok(tt.hooks+"\n", "rev-parse"))

			// Act.
			got, err := git.(*client).standingHook(context.Background(), "/wt")

			// Assert.
			if err != nil || got != "" {
				t.Fatalf("standingHook = (%q, %v), want none", got, err)
			}
		})
	}
}

func TestStandingHookFailsWhenAHookCannotBeRead(t *testing.T) {
	// Arrange: the hooks directory cannot be searched.
	git, surfaces := newTestClient(t)
	hooks := existingDir(t, "hooks")
	if err := os.Chmod(hooks, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(hooks, 0o700); err != nil {
			t.Error(err)
		}
	})
	newFakeGit(t, ok(hooks+"\n", "rev-parse"))

	// Act.
	got, err := git.(*client).standingHook(context.Background(), "/wt")

	// Assert.
	if got != "" || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("standingHook = (%q, %v), want the refusal of the filesystem", got, err)
	}
	record, logged := recordFor(surfaces.records(), "error", "daemon.gitclient.replay_hooks")
	if !logged || record.Context["path"] != filepath.Join(hooks, rebaseHooks[0]) {
		t.Fatalf("record = %+v (logged %v), want the hook named at ERROR", record, logged)
	}
}

func TestAttributesDifferReadsEveryCommitInOneProcess(t *testing.T) {
	picks := picksNamed("a", "b")
	tests := []struct {
		name, answer string
		want         bool
	}{
		{name: "none", answer: ""},
		{name: "ids alone, of commits that change none", answer: "a\nb\n"},
		{name: "one at the top", answer: "a\n.gitattributes\n", want: true},
		{name: "one in a directory, in capitals", answer: "sub/dir/.GITATTRIBUTES\n", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			git, _ := newTestClient(t)
			fake := newFakeGit(t, ok(tt.answer, "diff-tree"))

			// Act.
			got, err := git.(*client).attributesDiffer(context.Background(), "/wt", "head", "tip", picks)

			// Assert.
			if err != nil || got != tt.want {
				t.Fatalf("attributesDiffer = (%t, %v), want %t", got, err, tt.want)
			}
			fake.assertSubject(0, "diff-tree", "--stdin", "-r", "--name-only", "--", ":(glob,icase)**/.gitattributes")
			if input := fake.only().Input; input != "head tip\na\nb\n" {
				t.Fatalf("git compared %q, want the two ends and every commit", input)
			}
		})
	}
}
