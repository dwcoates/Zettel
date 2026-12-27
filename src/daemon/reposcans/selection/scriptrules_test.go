package selection

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
	"zettel/testrun/roster"
)

// scriptRule is one thing a shell library does for every script, and what a
// script that does it by itself looks like.
//
// THE RULES ARE HELD HERE, never by a harness's own walk of the scripts. A
// harness is confined to the scripts its graph names (roster.Reuse.Scripts), so
// its walk is refused every other one, and each of the six that walked
// swallowed the refusal and passed: on 2026-12-24 five harnesses were found
// reporting by hand under a rule that forbade it.
type scriptRule struct {
	name string
	// does matches a line, comments left out, of a script that does it itself.
	does *regexp.Regexp
	// only is the kind of script the rule holds; the zero value is every script.
	only scriptKind
	// libraries are the scripts that do it for the others, or that stand in for
	// the tool in its tests.
	libraries []string
	// instead says what a script that breaks the rule does.
	instead string
}

type scriptKind int

const (
	everyScript scriptKind = iota
	productionScript
	harnessScript
)

var scriptRules = []scriptRule{
	{name: "reads a file's status with stat", does: regexp.MustCompile(`(^|[^[:alnum:]_-])stat -[fc] `),
		only: productionScript, libraries: []string{"tools/lib/lib-stat.sh"}, instead: "source tools/lib/lib-stat.sh"},
	{name: "drives the service manager", only: productionScript, libraries: []string{"tools/lib/lib-service.sh"},
		// As a command: the first word, after `$(`, or after a list operator or
		// keyword. A mention in prose or usage text is no call.
		does:    regexp.MustCompile(`(^\s*|\$\(\s*|(;|&&|\|\||\||then|do|else)\s+)"?\$?\{?(launchctl|systemctl|LAUNCHCTL|SYSTEMCTL)\}?"?\s`),
		instead: "source tools/lib/lib-service.sh"},
	{name: "reads the worktree list", does: regexp.MustCompile(`worktree list --porcelain`),
		only: productionScript, libraries: []string{"tools/lib/lib-worktrees.sh", "tools/test/fake-git.sh"}, instead: "source tools/lib/lib-worktrees.sh"},
	{name: "defines the stub helpers", does: regexp.MustCompile(`^(write_stub|ran)\(\)`),
		libraries: []string{"tools/lib/lib-harness-stub.sh"}, instead: "source tools/lib/lib-harness-stub.sh"},
	{name: "reports its cases by hand", does: regexp.MustCompile(`^(pass|fail)\(\) \{|^(PASS|FAIL|FAILURES)=0$`),
		only: harnessScript, instead: "source tools/lib/lib-harness-report.sh"},
	{name: "sets up a fake repository by hand", does: regexp.MustCompile(`unset GIT_DIR|^\s*cp .*/hooks/|git commit -qm two`),
		only: harnessScript, instead: "source tools/lib/lib-fake-git-fixture.sh"},
}

// shebangPattern is the first line of a shell script with no extension.
var shebangPattern = regexp.MustCompile(`^#!.*[/ ](ba)?sh( |$)`)

// kindOf is which kind of script the file at path, whose text is src, is, and
// whether it is a shell script at all.
func kindOf(path, src string) (scriptKind, bool) {
	first, _, _ := strings.Cut(src, "\n")
	if filepath.Ext(path) != ".sh" && !shebangPattern.MatchString(first) {
		return 0, false
	}
	if base := filepath.Base(path); base == "test-run.sh" || strings.HasPrefix(base, "test-") {
		return harnessScript, true
	}
	return productionScript, true
}

// breaches are the lines of the script at path that break one of rules, each
// as "path:line: what it does; what to do instead".
func breaches(rules []scriptRule, path, src string) []string {
	kind, ok := kindOf(path, src)
	if !ok {
		return nil
	}
	var out []string
	for i, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, r := range rules {
			if (r.only == everyScript || r.only == kind) && !slices.Contains(r.libraries, path) && r.does.MatchString(line) {
				out = append(out, fmt.Sprintf("%s:%d: %s; %s", path, i+1, r.name, r.instead))
			}
		}
	}
	return out
}

func TestNoScriptDoesALibrarysWorkItself(t *testing.T) {
	// Arrange
	root := sourcescan.RepoRoot(t)
	read := map[string]bool{}
	var got []string

	// Act
	for _, dir := range roster.ShellcheckRoots {
		scripts := 0
		err := repofiles.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(path string, e fs.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() {
				return err
			}
			// A document is no script, and the run refuses its contents.
			if filepath.Ext(path) == ".md" {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if _, ok := kindOf(rel, string(src)); ok {
				scripts++
				read[rel] = true
			}
			got = append(got, breaches(scriptRules, rel, string(src))...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if scripts == 0 {
			t.Errorf("%s holds no shell script, so the scan read nothing there", dir)
		}
	}

	// Assert
	if len(got) > 0 {
		t.Errorf("a script does what a library does for every script:\n%s", strings.Join(got, "\n"))
	}
	for _, r := range scriptRules {
		for _, lib := range r.libraries {
			if !read[lib] {
				t.Errorf("the rule %q excuses %s, which is no script of the repository", r.name, lib)
			}
		}
	}
}

func TestBreaches(t *testing.T) {
	tests := []struct {
		name string
		path string
		src  string
		want string
	}{
		{"a status read by hand", "scripts/x.sh", "m=$(stat -f %m f)\n", "scripts/x.sh:1: reads a file's status with stat; source tools/lib/lib-stat.sh"},
		{"the library that reads it", "tools/lib/lib-stat.sh", "stat -f \"$1\" \"$3\"\n", ""},
		{"a harness that stubs stat", "bin/test-x.sh", "stat -f %m f\n", ""},
		{"a comment that names the flag", "bin/x.sh", "  # stat -f %m is Darwin's\n", ""},
		{"another command's flag", "bin/x.sh", "vmstat -c 1\ngitstat -f x\n", ""},
		{"the service manager as a command", "bin/x.sh", "set -e\nif ok; then launchctl print x; fi\n", "bin/x.sh:2: drives the service manager; source tools/lib/lib-service.sh"},
		{"the service manager through its variable", "bin/x.sh", "\"$LAUNCHCTL\" print x\n", "bin/x.sh:1: drives the service manager; source tools/lib/lib-service.sh"},
		{"the service manager in a message", "bin/x.sh", "echo \"run launchctl print x\"\n", ""},
		{"the worktree list in a script with no extension", "bin/x", "#!/usr/bin/env bash\ngit worktree list --porcelain\n", "bin/x:2: reads the worktree list; source tools/lib/lib-worktrees.sh"},
		{"a file that is no shell script", "bin/x.mjs", "run('git worktree list --porcelain')\n", ""},
		{"stub helpers in a harness", "bin/test-x.sh", "write_stub() {\n", "bin/test-x.sh:1: defines the stub helpers; source tools/lib/lib-harness-stub.sh"},
		{"stub helpers in a library", "bin/lib-x.sh", "ran() {\n", "bin/lib-x.sh:1: defines the stub helpers; source tools/lib/lib-harness-stub.sh"},
		{"counters in a harness", ".githooks/test-x.sh", "PASS=0\n", ".githooks/test-x.sh:1: reports its cases by hand; source tools/lib/lib-harness-report.sh"},
		{"a report function in a skill's harness", "skills/x/test-run.sh", "fail() {\n", "skills/x/test-run.sh:1: reports its cases by hand; source tools/lib/lib-harness-report.sh"},
		{"a production script's own fail", "bin/x.sh", "fail() {\n", ""},
		{"a fixture by hand", "scripts/test-x.sh", "unset GIT_DIR\n", "scripts/test-x.sh:1: sets up a fake repository by hand; source tools/lib/lib-fake-git-fixture.sh"},
		{"a production script that clears a hook's bindings", "bin/x.sh", "unset GIT_DIR\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := strings.Join(breaches(scriptRules, tt.path, tt.src), "\n")

			// Assert
			if got != tt.want {
				t.Fatalf("breaches = %q, want %q", got, tt.want)
			}
		})
	}
}
