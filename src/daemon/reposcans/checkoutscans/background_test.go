package checkoutscans

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	backgroundHelper = "tools/test/background.sh"
	backgroundGuard  = "tools/test/require-background.mjs"
)

var (
	// suiteRunner matches the test-runner invocations a file that is no test
	// script may not carry unwrapped.
	suiteRunner = regexp.MustCompile(`(go test|go -C [^ ]+ test|vitest|ert-run-tests|npm (run )?test|(bin|tools/test)/test-all\.sh|tools/[a-z]+/test-)`)
	// prologue is the line that re-execs a script through the helper it names.
	prologue = regexp.MustCompile(`^\[\[ -n \$\{ZETTEL_BACKGROUND_PRIORITY:-\} \]\] \|\| exec "\$\(dirname "\$\{BASH_SOURCE\[0\]\}"\)/([^"]+)" bash "\$\{BASH_SOURCE\[0\]\}" "\$@"$`)
	// backgroundDef is a Makefile's one definition of $(BACKGROUND).
	backgroundDef = regexp.MustCompile(`^BACKGROUND := \$\(abspath \$\(dir \$\(lastword \$\(MAKEFILE_LIST\)\)\)([^)]+)\)$`)
	buildScript   = regexp.MustCompile(`^(pre)?(build|dev)(:.*)?$`)
	testScript    = regexp.MustCompile(`^(pre)?(test|coverage|smoke)(:.*)?$`)
	wrappedWhole  = regexp.MustCompile(`^sh -c '[^']*'$`)
	guardImport   = regexp.MustCompile(`(?m)^import "([^"]*require-background\.mjs)";$`)
	demotesItself = regexp.MustCompile(`background\.sh|nice -n|"nice"|taskpolicy|require-background`)
	ertGateCall   = regexp.MustCompile(`(?m)^\(zettel-workspace-test--require-background-priority$`)
	// ertHarnessLoad is a suite loading the gated harness, by either spelling:
	// a suite requires it, and the aggregator loads it.
	ertHarnessLoad = regexp.MustCompile(`\((load|require 'test-(integration-)?helpers) \(expand-file-name "test-(integration-)?helpers\.el"`)
	blankOrComment = regexp.MustCompile(`^[[:space:]]*(#|$)`)
)

// entryKind is one kind of test entry point, or of file that must not be one.
type entryKind string

const (
	testScripts    entryKind = "test scripts"
	hookScripts    entryKind = "git and agent hooks"
	makefiles      entryKind = "Makefiles that run a suite"
	packageScripts entryKind = "package scripts that run tests"
	vitestConfigs  entryKind = "vitest configs"
	runtimeFiles   entryKind = "runtime and deploy sources"
	ertSuites      entryKind = "ERT suites"
)

var entryKinds = []entryKind{testScripts, hookScripts, makefiles, packageScripts, vitestConfigs, runtimeFiles, ertSuites}

// backgroundScan reads every test entry point of the files under root.
type backgroundScan struct {
	root  string
	files []string
	// violations are the entry points that do not route through the helper,
	// one line each.
	violations []string
	// read counts the files of each kind the scan judged.
	read map[entryKind]int
}

// scanBackground is every test entry point among root's files that does not
// run through tools/test/background.sh.
func scanBackground(root string, files []string) (*backgroundScan, error) {
	s := &backgroundScan{root: root, files: files, read: map[entryKind]int{}}
	for _, needed := range []string{backgroundHelper, backgroundGuard} {
		if !slices.Contains(files, needed) {
			s.fail("%s: missing", needed)
		}
	}
	if len(s.violations) > 0 {
		return s, nil
	}
	for _, step := range []func() error{s.scripts, s.hooks, s.makefiles, s.packages, s.vitest, s.runtime, s.ert} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *backgroundScan) fail(format string, args ...any) {
	s.violations = append(s.violations, fmt.Sprintf(format, args...))
}

// firstCodeLine is the first line after the shebang that is neither blank nor
// a comment.
func firstCodeLine(src string) string {
	for i, line := range strings.Split(src, "\n") {
		if i > 0 && !blankOrComment.MatchString(line) {
			return line
		}
	}
	return ""
}

// anyLine reports whether re matches a line of src.
func anyLine(re *regexp.Regexp, src string) bool {
	return slices.ContainsFunc(strings.Split(src, "\n"), re.MatchString)
}

// scripts checks that every bash test script, and each suite runner not named
// as one, has the prologue as its first executable line, and that it names the
// helper.
func (s *backgroundScan) scripts() error {
	named := []string{"tools/test/coverage-honesty.sh", "tools/test/e2e-perf.sh", ".claude/safe-test-run.sh"}
	for _, rel := range s.files {
		isTest, err := path.Match("test-*.sh", path.Base(rel))
		if err != nil {
			return err
		}
		if (!isTest || inDir(rel, "testdata")) && !slices.Contains(named, rel) {
			continue
		}
		src, err := read(s.root, rel)
		if err != nil {
			return err
		}
		s.read[testScripts]++
		m := prologue.FindStringSubmatch(firstCodeLine(src))
		switch {
		case m == nil:
			s.fail("%s: first executable line is not the background prologue", rel)
		case path.Join(path.Dir(rel), m[1]) != backgroundHelper:
			s.fail("%s: prologue names %s, which is not %s", rel, m[1], backgroundHelper)
		}
	}
	return nil
}

// hooks checks that a git hook or agent hook that runs a suite has the
// prologue too. The pre-commit hook runs only the grep boundary lint and so is
// not demoted; the day it runs a suite again, this is what makes it route.
func (s *backgroundScan) hooks() error {
	for _, rel := range s.files {
		dir, base := path.Dir(rel), path.Base(rel)
		if (dir != ".githooks" && (dir != ".claude" || path.Ext(base) != ".sh")) || strings.HasPrefix(base, "test-") {
			continue
		}
		src, err := read(s.root, rel)
		if err != nil {
			return err
		}
		s.read[hookScripts]++
		runs := slices.ContainsFunc(strings.Split(src, "\n"), func(line string) bool {
			return !strings.HasPrefix(strings.TrimSpace(line), "#") && suiteRunner.MatchString(line)
		})
		if runs && !prologue.MatchString(firstCodeLine(src)) {
			s.fail("%s: runs a test suite without the background prologue", rel)
		}
	}
	return nil
}

// recipes are the logical recipe lines of a Makefile: continuations joined.
func recipes(src string) []string {
	var out []string
	acc, continued := "", false
	for _, line := range strings.Split(src, "\n") {
		if continued {
			line = acc + " " + line
		}
		if head, ok := strings.CutSuffix(line, `\`); ok {
			acc, continued = head, true
			continue
		}
		acc, continued = "", false
		if strings.HasPrefix(line, "\t") {
			out = append(out, line)
		}
	}
	return out
}

// makefiles checks that every recipe that runs a suite goes through
// $(BACKGROUND), and that $(BACKGROUND) is the helper.
func (s *backgroundScan) makefiles() error {
	for _, rel := range s.files {
		if path.Base(rel) != "Makefile" {
			continue
		}
		src, err := read(s.root, rel)
		if err != nil {
			return err
		}
		for _, recipe := range recipes(src) {
			if suiteRunner.MatchString(recipe) && !strings.Contains(recipe, "$(BACKGROUND)") {
				s.fail("%s: recipe runs a suite without $(BACKGROUND): %s", rel, strings.Join(strings.Fields(recipe), " "))
			}
		}
		if !strings.Contains(src, "$(BACKGROUND)") {
			continue
		}
		s.read[makefiles]++
		var defs []string
		for _, line := range strings.Split(src, "\n") {
			if strings.HasPrefix(line, "BACKGROUND := ") {
				defs = append(defs, line)
			}
		}
		if len(defs) != 1 || !backgroundDef.MatchString(defs[0]) {
			s.fail("%s: uses $(BACKGROUND) without the standard definition", rel)
			continue
		}
		if named := backgroundDef.FindStringSubmatch(defs[0])[1]; path.Join(path.Dir(rel), named) != backgroundHelper {
			s.fail("%s: BACKGROUND names %s, which is not %s", rel, named, backgroundHelper)
		}
	}
	return nil
}

// packages checks that every package script that runs tests starts with the
// helper, and that a compound one is wrapped whole (`<helper> sh -c '...'`).
// Build and dev scripts are what a deploy runs, and must NOT be demoted.
func (s *backgroundScan) packages() error {
	for _, rel := range s.files {
		if path.Base(rel) != "package.json" {
			continue
		}
		src, err := read(s.root, rel)
		if err != nil {
			return err
		}
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if err := json.Unmarshal([]byte(src), &pkg); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		for _, name := range slices.Sorted(maps.Keys(pkg.Scripts)) {
			s.packageScript(rel, name, pkg.Scripts[name])
		}
	}
	return nil
}

func (s *backgroundScan) packageScript(rel, name, value string) {
	if buildScript.MatchString(name) {
		if strings.Contains(value, "background.sh") {
			s.fail("%s: build script %q is demoted; the deploy build must stay at normal priority", rel, name)
		}
		return
	}
	if !testScript.MatchString(name) && !strings.Contains(value, "vitest") {
		return
	}
	s.read[packageScripts]++
	first, rest, _ := strings.Cut(value, " ")
	if path.Join(path.Dir(rel), first) != backgroundHelper {
		s.fail("%s: script %q does not start with the background helper: %s", rel, name, value)
		return
	}
	// "||" and "&&" hold "|" and are named by it and by "&&".
	if (strings.Contains(rest, "&&") || strings.ContainsAny(rest, ";|")) && !wrappedWhole.MatchString(rest) {
		s.fail("%s: script %q chains commands outside the helper: %s", rel, name, value)
	}
}

// vitest checks that every vitest config imports the guard that refuses an
// unwrapped run.
func (s *backgroundScan) vitest() error {
	for _, rel := range s.files {
		if ok, err := path.Match("vitest*.config.ts", path.Base(rel)); err != nil {
			return err
		} else if !ok {
			continue
		}
		src, err := read(s.root, rel)
		if err != nil {
			return err
		}
		s.read[vitestConfigs]++
		m := guardImport.FindStringSubmatch(src)
		if m == nil || path.Join(path.Dir(rel), m[1]) != backgroundGuard {
			s.fail("%s: does not import %s", rel, backgroundGuard)
		}
	}
	return nil
}

// runtime checks that the live runtime and the deploy's builds are never
// demoted: the daemon's deploy (src/daemon/internal/deploy) runs
// tools/build/build-frontend.sh, and tools/install/requirements.sh renders every service's
// definition.
func (s *backgroundScan) runtime() error {
	for _, rel := range s.files {
		dir, base := path.Dir(rel), path.Base(rel)
		live := rel == "tools/build/build-frontend.sh" || rel == "tools/install/requirements.sh" ||
			(dir == "src/daemon/internal/deploy" && strings.HasSuffix(base, ".go") && !strings.HasSuffix(base, "_test.go")) ||
			(dir == "src/emacs/lisp" && strings.HasSuffix(base, ".el") && !strings.HasPrefix(base, "test-"))
		if !live {
			continue
		}
		src, err := read(s.root, rel)
		if err != nil {
			return err
		}
		s.read[runtimeFiles]++
		if demotesItself.MatchString(src) {
			s.fail("%s: live runtime or deploy path references the test background helper", rel)
		}
	}
	return nil
}

// ert checks that every ERT suite loads the gated batch harness:
// test-helpers.el makes the gate call at top level, and every other
// src/emacs/lisp/test-*.el loads it, directly or through test-integration-helpers.el
// (which loads it).
func (s *backgroundScan) ert() error {
	const helpers = "src/emacs/lisp/test-helpers.el"
	for _, rel := range s.files {
		if path.Dir(rel) != "src/emacs/lisp" || !strings.HasPrefix(path.Base(rel), "test-") || path.Ext(rel) != ".el" {
			continue
		}
		src, err := read(s.root, rel)
		if err != nil {
			return err
		}
		s.read[ertSuites]++
		switch {
		case rel == helpers && !ertGateCall.MatchString(src):
			s.fail("%s: does not call zettel-workspace-test--require-background-priority at load", rel)
		case rel != helpers && !anyLine(ertHarnessLoad, src):
			s.fail("%s: does not load the gated batch harness test-helpers.el", rel)
		}
	}
	return nil
}

// Tests run only at background priority (tools/test/background.sh), and the live
// runtime never does.
func TestEveryTestEntryPointRunsThroughTheBackgroundHelper(t *testing.T) {
	// Arrange
	root, files := realSources(t)

	// Act
	scan, err := scanBackground(root, files)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.violations) > 0 {
		t.Fatalf("test entry points not routed through %s:\n  %s", backgroundHelper, strings.Join(scan.violations, "\n  "))
	}
	for _, kind := range entryKinds {
		if scan.read[kind] == 0 {
			t.Errorf("the scan read no %s; it checked nothing of that kind", kind)
		}
	}
	if !slices.Contains(files, "src/emacs/lisp/test-helpers.el") {
		t.Error("src/emacs/lisp/test-helpers.el, whose gate call every ERT suite relies on, is gone: this scan's name for it moved")
	}
}

// idleNames are the scripts of bin/ and tools/ whose names the priority
// helper's text holds though it does not run them, one line each. Every script
// harness reads the helper, and a harness is keyed on every script a script it
// reads names in its code, so one idle name re-runs all of them on a change to
// that script. A comment's mention is refused too, though the key does not
// count one: a rule that reads the text whole cannot mistake code for a
// comment.
func idleNames(root string, files []string) ([]string, error) {
	src, err := read(root, backgroundHelper)
	if err != nil {
		return nil, fmt.Errorf("read the priority helper %s: %w", backgroundHelper, err)
	}
	var idle []string
	for _, f := range files {
		// The front door bin/zettel shares the product's own name, which
		// the state directories the helper writes to hold too.
		if !holdsScripts(f) || f == "bin/zettel" || f == backgroundHelper {
			continue
		}
		if strings.Contains(src, path.Base(f)) {
			idle = append(idle, fmt.Sprintf("%s names %s", backgroundHelper, path.Base(f)))
		}
	}
	return idle, nil
}

// holdsScripts reports whether rel stands where the checkout's scripts do: a
// command of bin/, or a file of tools/ that is no document and no part of the
// Go programs there.
func holdsScripts(rel string) bool {
	if strings.HasPrefix(rel, "tools/test/runner/") || strings.HasPrefix(rel, "tools/test/service/") {
		return false
	}
	return (strings.HasPrefix(rel, "bin/") || strings.HasPrefix(rel, "tools/")) && path.Ext(rel) != ".md" && path.Ext(rel) != ".csv"
}

func TestThePriorityHelperNamesNoOtherScript(t *testing.T) {
	// Arrange
	root, files := realSources(t)

	// Act
	idle, err := idleNames(root, files)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(idle) > 0 {
		t.Fatalf("every script harness is keyed on what the priority helper names; describe the script instead:\n  %s", strings.Join(idle, "\n  "))
	}
}

func TestIdleNames(t *testing.T) {
	const front = "bin/zettel"
	tests := []struct {
		name  string
		files map[string]string
		want  []string
		err   string
	}{
		{name: "its own name and the product's", files: map[string]string{
			backgroundHelper: "# background.sh, for zettel", front: "", "bin/other.sh": ""}},
		{name: "a comment's mention", files: map[string]string{
			backgroundHelper: "# as bin/other.sh does", "bin/other.sh": ""},
			want: []string{"tools/test/background.sh names other.sh"}},
		{name: "a script of tools", files: map[string]string{
			backgroundHelper: "# other.sh", "tools/lib/other.sh": ""},
			want: []string{"tools/test/background.sh names other.sh"}},
		{name: "a document and the runner's source in tools", files: map[string]string{
			backgroundHelper: "# AGENTS.md, main.go", "tools/AGENTS.md": "", "tools/test/runner/main.go": ""}},
		{name: "a script outside bin and tools", files: map[string]string{
			backgroundHelper: "# other.sh", "scripts/other.sh": ""}},
		{name: "the helper gone", files: map[string]string{front: ""}, err: "read the priority helper tools/test/background.sh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := plant(t, tt.files)
			files := slices.Sorted(maps.Keys(tt.files))

			// Act
			idle, err := idleNames(root, files)

			// Assert
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("answered %v, want an error naming %q", err, tt.err)
				}
				return
			}
			if err != nil || !slices.Equal(idle, tt.want) {
				t.Fatalf("answered %q, %v; want %q", idle, err, tt.want)
			}
		})
	}
}

// cleanEntryPoints is a tree with one of each kind of entry point, every one
// routed through the helper.
func cleanEntryPoints() map[string]string {
	return map[string]string{
		"tools/test/background.sh":          "#!/bin/bash\n",
		"tools/test/require-background.mjs": "// guard\n",
		"tools/test/test-thing.sh": "#!/usr/bin/env bash\n# a harness\n" +
			`[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"` +
			"\nset -euo pipefail\n",
		"svc/Makefile": "BACKGROUND := $(abspath $(dir $(lastword $(MAKEFILE_LIST)))../tools/test/background.sh)\n" +
			"test:\n\tTMPDIR=/tmp $(BACKGROUND) go test ./... \\\n\t\t-count=1\nbuild:\n\tgo build ./...\n",
		"pkg/package.json": `{ "scripts": {
  "build": "node build.mjs",
  "pretest": "../tools/test/background.sh npm run ensure-deps",
  "test": "../tools/test/background.sh vitest run",
  "pretest:integration": "../tools/test/background.sh sh -c 'npm run build && npm run lock'"
} }`,
		"pkg/vitest.config.ts":                  "import \"../tools/test/require-background.mjs\";\nimport { defineConfig } from \"vitest/config\";\n",
		".githooks/pre-commit":                  "#!/usr/bin/env bash\n./lint.sh\n",
		"src/daemon/internal/deploy/builder.go": "package deploy\n",
		"src/emacs/lisp/daemon.el":              ";;; daemon.el\n",
		"src/emacs/lisp/test-helpers.el":        "(defun zettel-workspace-test--require-background-priority (m b))\n(zettel-workspace-test--require-background-priority\n (getenv \"X\") noninteractive)\n",
		"src/emacs/lisp/test-zettel.el":         "(load (expand-file-name \"test-helpers.el\" dir) nil t)\n",
		"src/emacs/lisp/test-daemon.el":         "(require 'test-helpers (expand-file-name \"test-helpers.el\" dir))\n",
		"src/daemon/internal/deploy/x_test.go":  "package deploy // names tools/test/background.sh\n",
		"bin/testdata/test-not-a-harness.sh":    "#!/bin/sh\n",
	}
}

func TestScanBackground(t *testing.T) {
	// swap replaces one text of a clean file.
	swap := func(file, old, with string) func(map[string]string) {
		return func(tree map[string]string) {
			if !strings.Contains(tree[file], old) {
				panic(file + " no longer holds " + old)
			}
			tree[file] = strings.Replace(tree[file], old, with, 1)
		}
	}
	put := func(file, body string) func(map[string]string) {
		return func(tree map[string]string) { tree[file] = body }
	}
	clean := cleanEntryPoints()
	tests := []struct {
		name string
		edit func(map[string]string)
		want string // "" for a clean tree
	}{
		{name: "the clean tree", edit: func(map[string]string) {}},
		{name: "a test script without the prologue", edit: put("tools/test/test-thing.sh", "#!/usr/bin/env bash\nset -euo pipefail\n"),
			want: "tools/test/test-thing.sh: first executable line is not the background prologue"},
		{name: "a test script deep in the tree without the prologue", edit: put("a/b/test-x.sh", "#!/bin/sh\ntrue\n"),
			want: "a/b/test-x.sh: first executable line is not the background prologue"},
		{name: "a suite runner under another name without the prologue", edit: put("tools/test/e2e-perf.sh", "#!/bin/sh\ntrue\n"),
			want: "tools/test/e2e-perf.sh: first executable line is not the background prologue"},
		{name: "the agent's test wrapper without the prologue", edit: put(".claude/safe-test-run.sh", "#!/bin/sh\ntrue\n"),
			want: ".claude/safe-test-run.sh: first executable line is not the background prologue"},
		{name: "a prologue naming a path that is not the helper", edit: swap("tools/test/test-thing.sh", `/background.sh" bash`, `/other.sh" bash`),
			want: "prologue names other.sh"},
		{name: "a prologue that runs after other code", edit: swap("tools/test/test-thing.sh", "# a harness\n", "set -euo pipefail\n"),
			want: "tools/test/test-thing.sh: first executable line is not the background prologue"},
		{name: "a Makefile recipe running go test without $(BACKGROUND)",
			edit: put("svc/Makefile", clean["svc/Makefile"]+"integration:\n\tgo test -tags integration ./...\n"),
			want: "recipe runs a suite without $(BACKGROUND): go test -tags integration"},
		{name: "a Makefile recipe whose continuation runs go test without $(BACKGROUND)",
			edit: put("svc/Makefile", clean["svc/Makefile"]+"integration:\n\tcd x && \\\n\t\tgo test ./...\n"),
			want: "recipe runs a suite without $(BACKGROUND): cd x && go test"},
		{name: "a Makefile whose BACKGROUND names another path", edit: swap("svc/Makefile", "../tools/test/background.sh)", "../bin/nothing.sh)"),
			want: "BACKGROUND names ../bin/nothing.sh"},
		{name: "a Makefile that uses BACKGROUND without defining it", edit: put("svc/Makefile", "test:\n\t$(BACKGROUND) go test ./...\n"),
			want: "uses $(BACKGROUND) without the standard definition"},
		{name: "a package test script that does not start with the helper",
			edit: swap("pkg/package.json", `"test": "../tools/test/background.sh vitest run"`, `"test": "vitest run"`),
			want: `script "test" does not start with the background helper`},
		{name: "a compound package script chaining outside the helper",
			edit: swap("pkg/package.json", `sh -c 'npm run build && npm run lock'`, `npm run build && npm run lock`),
			want: `script "pretest:integration" chains commands outside the helper`},
		{name: "a package script piping outside the helper", edit: swap("pkg/package.json", "vitest run", "vitest run | tee x"),
			want: `script "test" chains commands outside the helper`},
		{name: "a vitest-running package script under a name that is no test's",
			edit: swap("pkg/package.json", `"build": "node build.mjs",`, `"build": "node build.mjs", "check": "vitest run",`),
			want: `script "check" does not start with the background helper`},
		{name: "a demoted build script", edit: swap("pkg/package.json", `"node build.mjs"`, `"../tools/test/background.sh node build.mjs"`),
			want: `build script "build" is demoted`},
		{name: "a vitest config that does not import the guard",
			edit: put("pkg/vitest.config.ts", "import { defineConfig } from \"vitest/config\";\n"), want: "pkg/vitest.config.ts: does not import"},
		{name: "a vitest config importing another guard", edit: swap("pkg/vitest.config.ts", "../tools/test/", "./"),
			want: "pkg/vitest.config.ts: does not import"},
		{name: "a git hook that runs a suite without the prologue", edit: put(".githooks/pre-commit", "#!/usr/bin/env bash\nbin/test-all.sh\n"),
			want: ".githooks/pre-commit: runs a test suite without the background prologue"},
		{name: "a git hook that only mentions a suite", edit: put(".githooks/pre-commit", "#!/usr/bin/env bash\n# not tools/test/test-all.sh\n./lint.sh\n")},
		{name: "an agent hook that runs a suite without the prologue", edit: put(".claude/x.sh", "#!/usr/bin/env bash\ngo test ./...\n"),
			want: ".claude/x.sh: runs a test suite without the background prologue"},
		{name: "the deploy path demoting its build",
			edit: put("src/daemon/internal/deploy/builder.go", "package deploy\n\nvar argv = []string{\"tools/test/background.sh\", \"bash\"}\n"),
			want: "builder.go: live runtime or deploy path references the test background helper"},
		{name: "the frontend build demoting itself", edit: put("tools/build/build-frontend.sh", "#!/bin/sh\nnice -n 19 make\n"),
			want: "tools/build/build-frontend.sh: live runtime or deploy path references the test background helper"},
		{name: "a live-runtime spawn demoting the daemon", edit: put("src/emacs/lisp/daemon.el", "(list \"nice\" \"-n\" \"19\" daemon)\n"),
			want: "src/emacs/lisp/daemon.el: live runtime or deploy path references the test background helper"},
		{name: "an ERT suite that requires the harness from nowhere", edit: put("src/emacs/lisp/test-daemon.el", "(require 'test-helpers)\n"),
			want: "src/emacs/lisp/test-daemon.el: does not load the gated batch harness"},
		{name: "an ERT suite that does not load test-helpers.el", edit: put("src/emacs/lisp/test-daemon.el", "(require (quote ert))\n"),
			want: "src/emacs/lisp/test-daemon.el: does not load the gated batch harness"},
		{name: "a batch harness that no longer calls its gate",
			edit: put("src/emacs/lisp/test-helpers.el", "(defun zettel-workspace-test--require-background-priority (m b))\n"),
			want: "src/emacs/lisp/test-helpers.el: does not call zettel-workspace-test--require-background-priority"},
		{name: "no helper", edit: func(tree map[string]string) { delete(tree, backgroundHelper) }, want: "tools/test/background.sh: missing"},
		{name: "no guard", edit: func(tree map[string]string) { delete(tree, backgroundGuard) }, want: "tools/test/require-background.mjs: missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			tree := cleanEntryPoints()
			tt.edit(tree)
			root := plant(t, tree)

			// Act
			scan, err := scanBackground(root, slices.Sorted(maps.Keys(tree)))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(scan.violations, "\n")
			if tt.want == "" && got != "" {
				t.Fatalf("violations:\n%s\nwant none", got)
			}
			if !strings.Contains(got, tt.want) || (tt.want != "" && len(scan.violations) != 1) {
				t.Fatalf("violations:\n%s\nwant one, holding %q", got, tt.want)
			}
		})
	}
}

func TestScanBackgroundCountsEachKindOfTheCleanTree(t *testing.T) {
	// Arrange
	tree := cleanEntryPoints()
	root := plant(t, tree)

	// Act
	scan, err := scanBackground(root, slices.Sorted(maps.Keys(tree)))

	// Assert
	want := map[entryKind]int{testScripts: 1, hookScripts: 1, makefiles: 1, packageScripts: 3, vitestConfigs: 1, runtimeFiles: 2, ertSuites: 3}
	if err != nil || !maps.Equal(scan.read, want) {
		t.Fatalf("read = %v, %v; want %v", scan.read, err, want)
	}
}

func TestScanBackgroundNamesAPackageThatDoesNotParse(t *testing.T) {
	// Arrange
	tree := cleanEntryPoints()
	tree["pkg/package.json"] = "{"
	root := plant(t, tree)

	// Act
	_, err := scanBackground(root, slices.Sorted(maps.Keys(tree)))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "pkg/package.json") {
		t.Fatalf("err = %v, want it to name pkg/package.json", err)
	}
}
