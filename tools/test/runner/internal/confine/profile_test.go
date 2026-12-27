package confine_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
)

// THE PROFILE IS THE GUARANTEE, so it is tested against the kernel itself:
// each case runs a real process under a real profile. This package is never
// confined itself (roster: the testrun suite's Never), because a sandboxed
// process cannot start another sandbox.

func TestTheProfileRefusesEveryReadOutsideTheInputSet(t *testing.T) {
	tests := []struct {
		name    string
		argv    func(root string) []string
		allowed bool
	}{
		{"a file in a flat directory", catOf("pkg/a.go"), true},
		{"a file in a tree", catOf("prompts/p.md"), true},
		{"a file in a generated tree", catOf("pkg/gen/out.js"), true},
		{"a placed file", catOf("go.mod"), true},
		{"a file read as text", catOf("texts/read.txt"), true},
		{"a file beside one read as text", catOf("texts/beside.txt"), false},
		{"a flat directory's listing", lsOf("pkg"), true},
		{"a file outside the set", catOf("other/x.go"), false},
		{"a file in a flat directory's subdirectory", catOf("pkg/sub/deep.go"), false},
		{"a flat directory's subdirectory's listing", lsOf("pkg/sub"), false},
		{"a listed directory inside a flat one", lsOf("pkg/listed"), true},
		{"a file in a listed directory inside a flat one", catOf("pkg/listed/l.go"), false},
		{"a generated tree's listing inside a flat directory", lsOf("pkg/gen"), true},
		{"a flat directory inside a flat one", lsOf("pkg/inner"), true},
		{"a file of a flat directory inside a flat one", catOf("pkg/inner/i.go"), true},
		{"the checkout root's listing", lsOf("."), false},
		{"the metadata of a file outside the set", func(root string) []string {
			return []string{"/usr/bin/stat", filepath.Join(root, "other", "x.go")}
		}, false},
		{"a refused file in a tree", catOf("prompts/session/emacs.log"), false},
		{"a refused directory's listing", lsOf("prompts/session"), false},
		{"a refused file in a flat directory", catOf("pkg/built"), false},
		{"the listing of the tree holding a refused directory", lsOf("prompts"), true},
		{"a listed setuid tool", func(string) []string { return []string{"/bin/ps", "-o", "pid=", "-p", "1"} }, true},
		{"a file outside the set, read by a child process", func(root string) []string {
			return []string{"/bin/sh", "-c", "cat " + filepath.Join(root, "other", "x.go")}
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, confinetest.BaseFiles)
			write(t, root, "pkg/listed/l.go", "package listed")
			write(t, root, "pkg/inner/i.go", "package inner")
			write(t, root, "pkg/built", "a binary")
			write(t, root, "texts/read.txt", "read")
			write(t, root, "texts/beside.txt", "beside")
			write(t, root, "prompts/session/emacs.log", "one session")
			set := confinetest.BaseSet(t)
			for _, err := range []error{set.AddDir("pkg/listed"), set.AddFlatDir("pkg/inner"), set.AddText("texts/read.txt"),
				set.Refuse([]string{"prompts/session/", "pkg/built"})} {
				if err != nil {
					t.Fatal(err)
				}
			}
			profile, err := confine.Profile(root, []string{root}, set)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "p.sb")
			if err := os.WriteFile(path, []byte(profile), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			out, err := exec.Command(confine.SandboxExec, append([]string{"-f", path}, tt.argv(root)...)...).CombinedOutput()

			// Assert
			if allowed := err == nil; allowed != tt.allowed {
				t.Fatalf("allowed = %v, want %v: %v\n%s", allowed, tt.allowed, err, out)
			}
			if !tt.allowed && !strings.Contains(string(out), "Operation not permitted") {
				t.Fatalf("the refusal was not the sandbox's:\n%s", out)
			}
		})
	}
}

// TestMain is `testrun confine` when a test starts this binary with a
// ConfineCommand line, since that command replaces its own process.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "confine" {
		os.Exit(confine.Command(stderrLog{}, os.Args[2:]))
	}
	os.Exit(m.Run())
}

type stderrLog struct{}

func (stderrLog) Infof(format string, args ...any)  { fmt.Fprintf(os.Stderr, format+"\n", args...) }
func (stderrLog) Errorf(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }

// A unit whose key lists files of its directory and not the directory itself
// still knows where it is, by the directory's real path however the run came
// there.
func TestAConfinedUnitKnowsADirectoryItMayNotList(t *testing.T) {
	root := confinetest.WriteTree(t, confinetest.BaseFiles)
	write(t, root, "texts/read.txt", "read")
	dir := filepath.Join(root, "texts")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	set := confinetest.BaseSet(t)
	if err := set.AddText("texts/read.txt"); err != nil {
		t.Fatal(err)
	}
	profile, err := confine.Profile(root, []string{root}, set)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "p.sb")
	if err := os.WriteFile(path, []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		pwd     string
		unitEnv []string
	}{
		{"the run came from elsewhere", root, nil},
		{"the run came by a link to it", link, nil},
		{"the unit names another itself", root, []string{"PWD=" + root}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			argv := confine.ConfineCommand(self, path, tt.unitEnv, []string{"/bin/bash", "-c", "pwd && cat read.txt && ! ls . 2>/dev/null"})
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = dir
			cmd.Env = append(append(os.Environ(), "PWD="+tt.pwd), tt.unitEnv...)

			// Act
			out, err := cmd.CombinedOutput()

			// Assert
			if want := dir + "\nread"; err != nil || string(out) != want {
				t.Fatalf("the unit found %q (%v), want %q and no listing", out, err, want)
			}
		})
	}
}

// A test may ask only whether a file is there, which opens nothing: every read
// of an undeclared file could be refused and its deletion still reuse the pass.
func TestAnUndeclaredPathNeverTellsWhetherItExists(t *testing.T) {
	const refused, absent = "Operation not permitted", "No such file or directory"
	tests := []struct {
		name string
		path string
		want string
	}{
		{"a placed file", "go.mod", "seen"},
		{"a file in a flat directory", "pkg/a.go", "seen"},
		{"a flat directory", "pkg", "seen"},
		{"a listed directory", "listed", "seen"},
		{"a file in a tree", "prompts/p.md", "seen"},
		{"a file in a generated tree", "pkg/gen/out.js", "seen"},
		{"a file read as text", "texts/read.txt", "seen"},
		{"the directory above a file read as text", "texts", "seen"},
		{"a refused file in a tree, whose metadata is not refused", "prompts/session/emacs.log", "seen"},
		{"the checkout", ".", "seen"},
		{"the directory above the checkout", "..", "seen"},
		{"a file outside the set", "other/x.go", refused},
		{"a directory outside the set", "other", refused},
		{"a file in a listed directory", "listed/l.go", refused},
		{"a file in a flat directory's subdirectory", "pkg/sub/deep.go", refused},
		{"a file beside one read as text", "texts/beside.txt", refused},
		{"a path outside the set where nothing is", "other/gone.go", refused},
		{"a path known to be absent", "other/tsconfig.json", absent},
		{"a path beneath one known to be absent", "other/node_modules/.bin/env", absent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, confinetest.BaseFiles)
			write(t, root, "listed/l.go", "package listed")
			write(t, root, "texts/read.txt", "read")
			write(t, root, "texts/beside.txt", "beside")
			write(t, root, "prompts/session/emacs.log", "one session")
			set := confinetest.BaseSet(t)
			for _, err := range []error{set.AddDir("listed"), set.AddText("texts/read.txt"), set.Refuse([]string{"prompts/session/"}),
				set.AddAbsent("other/tsconfig.json"), set.AddAbsent("other/node_modules")} {
				if err != nil {
					t.Fatal(err)
				}
			}
			profile, err := confine.Profile(root, []string{root}, set)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			out, err := exec.Command(confine.SandboxExec, "-p", profile, "/usr/bin/perl", "-MPOSIX", "-e",
				`print access($ARGV[0], POSIX::F_OK()) ? "seen" : $!`, filepath.Join(root, tt.path)).CombinedOutput()

			// Assert
			if err != nil || string(out) != tt.want {
				t.Fatalf("access(2) answered %q, %v; want %q", out, err, tt.want)
			}
		})
	}
}

// What a unit may see of a path known to be absent is that nothing is there. A
// file another unit writes there meanwhile is no input, and stays unread.
func TestAPathKnownToBeAbsentIsNeverReadThoughItAppears(t *testing.T) {
	const refused, absent = "Operation not permitted", "No such file or directory"
	tests := []struct{ name, script, path, want string }{
		{"opening where nothing is", "open(my $f, '<', $ARGV[0]) ? 'read' : $!", "other/node_modules/none", absent},
		{"looking where nothing is", "stat($ARGV[0]) ? 'seen' : $!", "other/node_modules/none", absent},
		{"opening what appeared", "open(my $f, '<', $ARGV[0]) ? 'read' : $!", "other/node_modules/dep.js", refused},
		{"looking at what appeared", "stat($ARGV[0]) ? 'seen' : $!", "other/node_modules/dep.js", refused},
		{"listing what appeared", "opendir(my $d, $ARGV[0]) ? 'listed' : $!", "other/node_modules", refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, confinetest.BaseFiles)
			set := confinetest.BaseSet(t)
			if err := set.AddAbsent("other/node_modules"); err != nil {
				t.Fatal(err)
			}
			profile, err := confine.Profile(root, []string{root}, set)
			if err != nil {
				t.Fatal(err)
			}
			write(t, root, "other/node_modules/dep.js", "appeared")

			// Act
			out, err := exec.Command(confine.SandboxExec, "-p", profile, "/usr/bin/perl", "-e", "print("+tt.script+")", filepath.Join(root, tt.path)).CombinedOutput()

			// Assert
			if err != nil || string(out) != tt.want {
				t.Fatalf("answered %q, %v; want %q", out, err, tt.want)
			}
		})
	}
}

func TestTheProfileRefusesASiblingCheckoutWhole(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, confinetest.BaseFiles)
	sibling := confinetest.WriteTree(t, map[string]string{"pkg/a.go": "package pkg"})
	profile, err := confine.Profile(root, []string{root, sibling}, confinetest.BaseSet(t))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "p.sb")
	if err := os.WriteFile(path, []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	out, err := exec.Command(confine.SandboxExec, "-f", path, "/bin/cat", filepath.Join(sibling, "pkg", "a.go")).CombinedOutput()

	// Assert
	if err == nil {
		t.Fatalf("a sibling checkout's copy of an input was readable:\n%s", out)
	}
}

func TestAProfileRootMustBeAbsolute(t *testing.T) {
	// Act
	_, err := confine.Profile("relative", nil, confine.NewInputSet())

	// Assert
	if err == nil {
		t.Fatal("a relative checkout root was accepted")
	}
}

func TestAFlatDirectoryWithAQuoteInItsPathIsRefused(t *testing.T) {
	// Arrange
	set := confine.NewInputSet()
	if err := set.AddFlatDir(`we"ird`); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := confine.Profile("/r", []string{"/r"}, set)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "double quote") {
		t.Fatalf("err = %v, want the quote refused", err)
	}
}

func catOf(p string) func(string) []string {
	return func(root string) []string { return []string{"/bin/cat", filepath.Join(root, filepath.FromSlash(p))} }
}

func lsOf(p string) func(string) []string {
	return func(root string) []string { return []string{"/bin/ls", filepath.Join(root, filepath.FromSlash(p))} }
}

func TestAPlacedViteConfigMayReadItsOwnBundlesOnly(t *testing.T) {
	tests := []struct {
		file string
		want bool
	}{
		{"p/vitest.config.ts", true},
		{"p/vitest.integration.config.ts", true},
		{"p/vite.config.mts", true},
		{"p/src/config.ts", false},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			// Arrange
			set := confine.NewInputSet()
			if err := set.AddFile(tt.file); err != nil {
				t.Fatal(err)
			}

			// Act
			profile, err := confine.Profile("/r", []string{"/r"}, set)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			has := strings.Contains(profile, regexp.QuoteMeta("/r/"+tt.file)+`\.timestamp-[0-9]+-[0-9a-f]+\.mjs$`)
			if has != tt.want {
				t.Fatalf("bundle allowance = %v, want %v:\n%s", has, tt.want, profile)
			}
		})
	}
}

func TestIsConfigBundle(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"vitest.config.ts.timestamp-1794416560305-e10a16afab32.mjs", true},
		{"vite.config.mts.timestamp-1-abc.mjs", true},
		{"vitest.config.ts", false},
		{"notes.timestamp-1-abc.txt", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := confine.IsConfigBundle(tt.name)

			// Assert
			if got != tt.want {
				t.Fatalf("IsConfigBundle = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestADocumentIsNamedAndOpenedOnlyWhereSomethingSaysSo(t *testing.T) {
	const (
		refused = "Operation not permitted"
		open    = "open(my $f, '<', $ARGV[0]) ? 'read' : $!"
	)
	tests := []struct{ name, script, path, want string }{
		{"a subtree's document", open, "docs/p.md", refused},
		{"a document deeper in the subtree", open, "docs/deep/q.md", refused},
		{"a flat directory's document", open, "pkg/notes.md", refused},
		{"its name in a listing", "opendir(D, $ARGV[0]) ? join(' ', sort grep { /p/ } readdir D) : $!", "docs", "deep p.md p.md.sh"},
		{"what it is", "-f $ARGV[0] ? 'a file' : $!", "docs/p.md", "a file"},
		{"another file of the subtree", open, "docs/run.sh", "read"},
		{"a file that only holds the suffix", open, "docs/p.md.sh", "read"},
		{"a directory named with the suffix", "opendir(my $d, $ARGV[0]) ? 'listed' : $!", "docs/dir.md", "listed"},
		{"a generated subtree's document", open, "docs/cache/c.md", "read"},
		{"a subtree's document placed by its path", open, "docs/named.md", "read"},
		{"a subtree's document placed as text", open, "docs/text.md", "read"},
		{"a flat directory's document placed by its path", open, "pkg/named.md", "read"},
		{"a document whose Markdown is data", open, "docs/data/deep/d.md", "read"},
		{"a flat directory's document whose Markdown is data", open, "flat/f.md", "read"},
		{"a document no directory holds, though the Markdown over it is data", open, "flat/sub/s.md", refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root, profile := documentsCheckout(t)

			// Act
			out, err := exec.Command(confine.SandboxExec, "-p", profile, "/usr/bin/perl", "-e", "print(do {"+tt.script+"})", filepath.Join(root, tt.path)).CombinedOutput()

			// Assert
			if err != nil || string(out) != tt.want {
				t.Fatalf("answered %q, %v; want %q", out, err, tt.want)
			}
		})
	}
}

// documentsCheckout is a checkout of documents, each placed another way, and the
// profile of a set that places them.
func documentsCheckout(t *testing.T) (root, profile string) {
	t.Helper()
	files := map[string]string{}
	for _, p := range []string{"docs/p.md", "docs/deep/q.md", "docs/run.sh", "docs/p.md.sh", "docs/dir.md/x.sh", "docs/cache/c.md", "docs/named.md",
		"docs/text.md", "docs/data/deep/d.md", "pkg/notes.md", "pkg/named.md", "flat/f.md", "flat/sub/s.md"} {
		files[p] = "x"
	}
	root = confinetest.WriteTree(t, files)
	set := confine.NewInputSet()
	for _, err := range []error{set.AddTree("docs"), set.AddGenerated("docs/cache"), set.AddFlatDir("pkg"), set.AddFlatDir("flat"),
		set.AddFile("docs/named.md"), set.AddText("docs/text.md"), set.AddFile("pkg/named.md"), set.AddMarkdown("docs/data"), set.AddMarkdown("flat")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	profile, err := confine.Profile(root, []string{root}, set)
	if err != nil {
		t.Fatal(err)
	}
	return root, profile
}

// cloneCall is clonefileat(2), which perl has no name for, of its first argument to
// its second.
const cloneCall = "syscall(462, -2, $ARGV[0], -2, $ARGV[1], 0) == 0 or print $!"

// A clone of a directory would hand over every file in it unread.
func TestNoCopyOfADocumentLeavesTheCheckout(t *testing.T) {
	tests := []struct {
		name string
		argv []string
		// copied is where the copy of the document would be, out what the
		// command may still make.
		copied, out string
	}{
		{"a clone of its directory", []string{"/usr/bin/perl", "-e", cloneCall, "docs", "OUT/all"}, "all/p.md", ""},
		{"a clone of the checkout", []string{"/usr/bin/perl", "-e", cloneCall, ".", "OUT/all"}, "all/docs/p.md", ""},
		{"a clone of the document", []string{"/usr/bin/perl", "-e", cloneCall, "docs/p.md", "OUT/p.md"}, "p.md", ""},
		{"a hard link to it", []string{"/bin/ln", "docs/p.md", "OUT/p.md"}, "p.md", ""},
		{"a copy of its directory, file by file", []string{"/bin/cp", "-cR", "docs", "OUT/all"}, "all/p.md", "all/run.sh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: beside the checkout, so on its own volume.
			root, profile := documentsCheckout(t)
			into, err := os.MkdirTemp(filepath.Dir(root), "copies")
			if err != nil {
				t.Fatal(err)
			}
			argv := []string{"-p", profile}
			for _, a := range tt.argv {
				switch {
				case strings.HasPrefix(a, "OUT/"):
					a = filepath.Join(into, strings.TrimPrefix(a, "OUT/"))
				case a == "." || strings.HasPrefix(a, "docs"):
					a = filepath.Join(root, a)
				}
				argv = append(argv, a)
			}

			// Act
			said, _ := exec.Command(confine.SandboxExec, argv...).CombinedOutput()

			// Assert
			if !strings.Contains(string(said), "Operation not permitted") {
				t.Errorf("the copy said %q, want it refused", said)
			}
			if _, err := os.Lstat(filepath.Join(into, tt.copied)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the document's copy stands at %s (%v)", tt.copied, err)
			}
			if tt.out != "" {
				if _, err := os.Lstat(filepath.Join(into, tt.out)); err != nil {
					t.Errorf("the copy lacks %s, which may be read: %v", tt.out, err)
				}
			}
		})
	}
}

func TestACheckoutWithAQuoteInItsPathCannotKeepItsDocumentsUnread(t *testing.T) {
	// Act
	_, err := confine.Profile(`/we"ird`, []string{`/we"ird`}, confine.NewInputSet())

	// Assert
	if err == nil || !strings.Contains(err.Error(), "double quote") {
		t.Fatalf("err = %v, want the quote refused", err)
	}
}
