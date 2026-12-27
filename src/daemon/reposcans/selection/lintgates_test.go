package selection

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"

	"zettel/testrun/gatesuites"
	"zettel/testrun/roster"
)

// shellcheckOutput runs tools/lint/shellcheck.sh with arg and answers its lines.
func shellcheckOutput(t *testing.T, arg string) []string {
	t.Helper()
	cmd := exec.Command(filepath.Join(sourcescan.RepoRoot(t), "tools", "lint", "shellcheck.sh"), arg)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tools/lint/shellcheck.sh %s: %v", arg, err)
	}
	return strings.Fields(string(out))
}

// TestTheShellcheckSuiteDeclaresTheRootsItsScriptWalks holds what the
// roster declares the shellcheck suite checks to the roots its script reads: a
// script of a root the roster does not declare is refused by the runner, and a
// root the script never walks is one nothing checks.
func TestTheShellcheckSuiteDeclaresTheRootsItsScriptWalks(t *testing.T) {
	// Arrange.
	suite, ok := roster.Lookup("shellcheck")
	if !ok || suite.Sources == nil {
		t.Fatal("the roster has no shellcheck suite declaring its sources")
	}

	// Act.
	roots := shellcheckOutput(t, "--roots")

	// Assert.
	if !slices.Equal(roots, roster.ShellcheckRoots) || !slices.Equal(suite.Sources.Dirs, roster.ShellcheckRoots) {
		t.Errorf("tools/lint/shellcheck.sh walks %v; roster.ShellcheckRoots is %v and the suite declares %v", roots, roster.ShellcheckRoots, suite.Sources.Dirs)
	}
}

// TestEveryShellScriptSelectsTheShellcheckSuite checks a change to any script
// the shellcheck gate lints selects that gate, so no script's warning can land
// through a merge whose gate never ran it.
func TestEveryShellScriptSelectsTheShellcheckSuite(t *testing.T) {
	// Arrange.
	files := shellcheckOutput(t, "--list")
	if len(files) == 0 {
		t.Fatal("tools/lint/shellcheck.sh --list listed no script")
	}

	// A root the unit may not read lists no script, which find reports on its
	// error stream alone.
	for _, root := range roster.ShellcheckRoots {
		if !slices.ContainsFunc(files, func(file string) bool { return strings.HasPrefix(file, root) }) {
			t.Fatalf("tools/lint/shellcheck.sh --list listed no script under %s", root)
		}
	}

	for _, file := range files {
		// Act.
		got := gatesuites.Select([]string{file})

		// Assert.
		if !got.Full && !slices.Contains(got.Suites, "shellcheck") {
			t.Errorf("a change to %s selects %v, which leaves out shellcheck", file, got.Suites)
		}
	}
}

// TestEveryByteCompiledSourceSelectsTheByteCompileSuite checks a change to any
// source the byte-compile gate compiles, or to the gate, selects
// that gate.
func TestEveryByteCompiledSourceSelectsTheByteCompileSuite(t *testing.T) {
	// Arrange.
	root := sourcescan.RepoRoot(t)
	sources, err := repofiles.Glob(filepath.Join(root, "src", "emacs", "lisp", "*.el"))
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{"tools/lint/byte-compile.sh"}
	for _, src := range sources {
		if !strings.HasPrefix(filepath.Base(src), "test-") {
			paths = append(paths, "src/emacs/lisp/"+filepath.Base(src))
		}
	}
	if len(paths) == 1 {
		t.Fatal("src/emacs/lisp/ holds no source; the glob read nothing")
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "lint", "byte-compile.sh")); err != nil {
		t.Fatalf("the byte-compile gate is gone: %v", err)
	}

	for _, path := range paths {
		// Act.
		got := gatesuites.Select([]string{path})

		// Assert.
		if !got.Full && !slices.Contains(got.Suites, "byte-compile") {
			t.Errorf("a change to %s selects %v, which leaves out byte-compile", path, got.Suites)
		}
	}
}
