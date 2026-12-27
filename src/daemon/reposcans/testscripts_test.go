package reposcans

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
	"zettel/testrun/roster"
)

// testScriptName is the file name of a test script: a shell, Python, Swift,
// elisp or JavaScript file named as a test. A Go test is its package's, not a
// script.
var testScriptName = regexp.MustCompile(`^test([-_].*)?\.(sh|bash|zsh|py|rb|swift|el|mjs|cjs|js|ts)$|([-_]test|\.test|\.spec)\.(sh|bash|zsh|py|rb|el|mjs|cjs|js|ts|tsx)$`)

// vitestFileName is a test file a Vitest suite collects from its package.
var vitestFileName = regexp.MustCompile(`\.(test|spec)\.(mjs|cjs|js|ts|tsx)$`)

// ranBy says which rostered script runs a test script that is no suite's own
// Path, and the line of that script which runs it.
type ranBy struct {
	script string
	line   string
}

// testScriptRunners are the test scripts a rostered harness compiles and runs.
var testScriptRunners = map[string]ranBy{
	"src/services/wifi/helper/test-args.swift":     {"tools/test/test-wifi-helper.sh", "run_tests args "},
	"src/services/wifi/helper/test-hotspot.swift":  {"tools/test/test-wifi-helper.sh", "run_tests hotspot "},
	"src/services/wifi/helper/test-seats.swift":    {"tools/test/test-wifi-helper.sh", "run_tests seats "},
	"src/services/wifi/helper/test-sharing.swift":  {"tools/test/test-wifi-helper.sh", "run_tests sharing "},
	"src/services/wifi/helper/test-standing.swift": {"tools/test/test-wifi-helper.sh", "run_tests standing "},
}

// testScripts answers every test script under root, relative to it and sorted.
// Fetched packages are not the repository's own, and neither is another
// checkout inside it (a directory holding a .git of its own), such as the
// agent worktrees under .claude/.
func testScripts(root string) ([]string, error) {
	var found []string
	err := repofiles.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == root {
				return nil
			}
			if d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !testScriptName.MatchString(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		found = append(found, filepath.ToSlash(rel))
		return nil
	})
	slices.Sort(found)
	return found, err
}

// suiteRuns reports whether a suite of suites runs the file: as its script, as
// a test file of its Vitest package, or as a test file of its ERT directory.
func suiteRuns(suites []roster.Suite, file string) bool {
	return slices.ContainsFunc(suites, func(s roster.Suite) bool {
		p := strings.TrimPrefix(s.Path, "/")
		switch {
		case p == file:
			return true
		case s.Kind == roster.Vitest:
			return strings.HasPrefix(file, p+"/") && vitestFileName.MatchString(file)
		case s.Kind == roster.ERT:
			return path.Dir(file) == p && strings.HasPrefix(path.Base(file), "test-") && path.Ext(file) == ".el"
		}
		return false
	})
}

// unrunTestScripts answers, sorted, what is wrong with how the test scripts
// found are run: one no suite runs and excluded does not name, a runner that no
// suite runs or that no longer runs its script, and a stale or reasonless
// entry of excluded or runners. read answers a runner's text.
func unrunTestScripts(found []string, suites []roster.Suite, excluded map[string]string, runners map[string]ranBy, read func(string) (string, error)) ([]string, error) {
	var wrong []string
	for _, file := range found {
		if _, ok := excluded[file]; ok || suiteRuns(suites, file) {
			continue
		}
		r, ok := runners[file]
		if !ok {
			wrong = append(wrong, file+": no suite runs it; add it to roster.Suites, or to roster.NotSuites with why")
			continue
		}
		if !suiteRuns(suites, r.script) {
			wrong = append(wrong, fmt.Sprintf("%s: its runner %s is no suite's", file, r.script))
			continue
		}
		text, err := read(r.script)
		if err != nil {
			return nil, fmt.Errorf("read %s, the runner of %s: %w", r.script, file, err)
		}
		if !strings.Contains("\n"+text, "\n"+r.line) {
			wrong = append(wrong, fmt.Sprintf("%s: its runner %s has no line %q", file, r.script, r.line))
		}
	}
	for file, why := range excluded {
		if why == "" {
			wrong = append(wrong, file+": excluded without a reason")
		}
		if !slices.Contains(found, file) {
			wrong = append(wrong, file+": excluded but is no test script any more; drop the stale entry")
		}
	}
	for file := range runners {
		if !slices.Contains(found, file) {
			wrong = append(wrong, file+": has a runner but is no test script any more; drop the stale entry")
		}
	}
	slices.Sort(wrong)
	return wrong, nil
}

// TestEveryTestScriptIsRunBySomeSuite holds every test script of the
// repository to the roster: one no suite runs gates no landing, so a break in
// it, or in what it tests, lands unnoticed.
func TestEveryTestScriptIsRunBySomeSuite(t *testing.T) {
	// Arrange
	root := sourcescan.RepoRoot(t)
	found, err := testScripts(root)
	if err != nil {
		t.Fatalf("walk the repository: %v", err)
	}
	if len(found) == 0 {
		t.Fatal("the repository holds no test script; the walk read nothing")
	}

	// Act
	wrong, err := unrunTestScripts(found, roster.Suites, roster.NotSuites, testScriptRunners, func(script string) (string, error) {
		src, err := repofiles.ReadFile(filepath.Join(root, filepath.FromSlash(script)))
		return string(src), err
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(wrong) > 0 {
		t.Fatalf("test scripts no suite runs, or stale entries about them:\n%s", strings.Join(wrong, "\n"))
	}
}

func TestUnrunTestScripts(t *testing.T) {
	suites := []roster.Suite{
		{Name: "h", Kind: roster.Script, Path: "bin/test-h.sh"},
		{Name: "outside", Kind: roster.Script, Path: "/.githooks/test-o.sh"},
		{Name: "v", Kind: roster.Vitest, Path: "web"},
		{Name: "e", Kind: roster.ERT, Path: "lisp"},
	}
	runner := map[string]ranBy{"x/test-a.swift": {"bin/test-h.sh", "run a "}}
	tests := []struct {
		name     string
		found    []string
		excluded map[string]string
		runners  map[string]ranBy
		text     string
		want     []string
	}{
		{name: "a suite's own script", found: []string{"bin/test-h.sh", ".githooks/test-o.sh"}},
		{name: "a script no suite runs", found: []string{"src/proto/scripts/test-x.sh"},
			want: []string{"src/proto/scripts/test-x.sh: no suite runs it; add it to roster.Suites, or to roster.NotSuites with why"}},
		{name: "test files of a vitest package and an ERT directory", found: []string{"web/scripts/a.test.mjs", "lisp/test-a.el"}},
		{name: "a test file outside every vitest package", found: []string{"webby/a.test.ts"},
			want: []string{"webby/a.test.ts: no suite runs it; add it to roster.Suites, or to roster.NotSuites with why"}},
		{name: "a script of a vitest package that vitest does not collect", found: []string{"web/test-a.sh"},
			want: []string{"web/test-a.sh: no suite runs it; add it to roster.Suites, or to roster.NotSuites with why"}},
		{name: "an ERT file below the suite's directory", found: []string{"lisp/sub/test-a.el"},
			want: []string{"lisp/sub/test-a.el: no suite runs it; add it to roster.Suites, or to roster.NotSuites with why"}},
		{name: "an excluded script", found: []string{"tools/test/test-all.sh"}, excluded: map[string]string{"tools/test/test-all.sh": "the runner"}},
		{name: "an exclusion without a reason", found: []string{"tools/test/test-all.sh"}, excluded: map[string]string{"tools/test/test-all.sh": ""},
			want: []string{"tools/test/test-all.sh: excluded without a reason"}},
		{name: "a stale exclusion", excluded: map[string]string{"bin/test-gone.sh": "why"},
			want: []string{"bin/test-gone.sh: excluded but is no test script any more; drop the stale entry"}},
		{name: "a script its runner runs", found: []string{"x/test-a.swift"}, runners: runner, text: "run a Foundation\n"},
		{name: "a runner that no longer runs it", found: []string{"x/test-a.swift"}, runners: runner, text: "# run a Foundation\n",
			want: []string{`x/test-a.swift: its runner bin/test-h.sh has no line "run a "`}},
		{name: "a runner no suite runs", found: []string{"x/test-a.swift"}, runners: map[string]ranBy{"x/test-a.swift": {"bin/other.sh", "run a "}},
			want: []string{"x/test-a.swift: its runner bin/other.sh is no suite's"}},
		{name: "a stale runner entry", runners: runner,
			want: []string{"x/test-a.swift: has a runner but is no test script any more; drop the stale entry"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := unrunTestScripts(tt.found, suites, tt.excluded, tt.runners, func(string) (string, error) { return tt.text, nil })

			// Assert
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("unrunTestScripts = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestUnrunTestScriptsFailsOnAnUnreadableRunner(t *testing.T) {
	// Arrange
	suites := []roster.Suite{{Name: "h", Kind: roster.Script, Path: "bin/test-h.sh"}}
	runners := map[string]ranBy{"x/test-a.swift": {"bin/test-h.sh", "run a "}}

	// Act
	_, err := unrunTestScripts([]string{"x/test-a.swift"}, suites, nil, runners, func(string) (string, error) { return "", fs.ErrPermission })

	// Assert
	if err == nil {
		t.Fatal("unrunTestScripts over an unreadable runner = nil error, want the read's failure")
	}
}

func TestTestScripts(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{name: "every spelling of a test script", files: []string{"a/test.sh", "a/test-x.py", "b/x_test.sh", "c/x.test.mjs", "d/test-y.swift"},
			want: []string{"a/test-x.py", "a/test.sh", "b/x_test.sh", "c/x.test.mjs", "d/test-y.swift"}},
		{name: "a harness of .claude is found", files: []string{".claude/skills/q/test-run.sh"}, want: []string{".claude/skills/q/test-run.sh"}},
		{name: "a nested checkout is skipped", files: []string{".claude/worktrees/a/.git", ".claude/worktrees/a/bin/test-x.sh"}},
		{name: "a fetched package is skipped", files: []string{"web/node_modules/x/x.test.js"}},
		{name: "other files are no test script", files: []string{"a/run.sh", "a/test_time.csv", "a/x_test.go", "a/latest.sh"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			for _, f := range tt.files {
				full := filepath.Join(root, filepath.FromSlash(f))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got, err := testScripts(root)

			// Assert
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("testScripts = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
