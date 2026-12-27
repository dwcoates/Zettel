package gatesuites

import (
	"slices"
	"strings"
	"testing"
	"zettel/testrun/roster"
)

// TestSelectNarrowsByBlastRadius covers the ordinary case: paths whose
// blast radius is known select only the suites that can testify about them.
//
// A change to any system also selects repo-scans, which checks this selection
// against every system's go.mod, Vitest imports and integration sources.
func TestSelectNarrowsByBlastRadius(t *testing.T) {
	tests := []struct {
		name  string
		paths []string
		want  []string
	}{
		{
			name:  "a webapp change selects the webapp suite, the build harness and the end-to-end suites",
			paths: []string{"src/webapp/src/App.tsx"},
			want:  []string{"build-frontend-harness", "webapp", "webapp-rules", "webapp-webkit", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a brief change selects the daemon suite that composes and pins it, and the end-to-end suites",
			paths: []string{"harness/prompts/merge-test-failure-resolve.md"},
			want:  []string{"daemon", "shared", "news-digest", "watcher", "e2e"},
		},
		{
			name:  "a daemon change selects the daemon suite and the end-to-end suites",
			paths: []string{"src/daemon/internal/merge/run.go"},
			want:  []string{"daemon", "resources", "watcher", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a change to the config the daemon's binary carries selects the daemon's suites and the build harness",
			paths: []string{"src/daemon/internal/builtconfig/builtconfig.go"},
			want:  []string{"build-frontend-harness", "daemon", "resources", "watcher", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a change to the checkout the daemon's binary names selects the daemon's suites and the build harness",
			paths: []string{"src/daemon/internal/checkout/checkout.go"},
			want:  []string{"build-frontend-harness", "daemon", "resources", "watcher", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "the shared logging module selects its consumers and the cross-system suite",
			paths: []string{"src/logging/go/log.go"},
			want:  []string{"daemon", "sidecar", "store", "lock", "vendor-holder", "sockethold", "learn", "shared", "chessboard", "login", "news-digest", "resources", "watcher", "wifi", "testservice", "shim", "webapp", "webapp-rules", "webapp-webkit", "build-frontend-harness", "testrun", "logging", "logging-density", "e2e-kit", "e2e", "repo-scans", "personal-values-harness"},
		},
		{
			name:  "an ordinary bin script selects the script harnesses",
			paths: []string{"tools/build/build-frontend.sh"},
			want:  append(append([]string(nil), scriptHarnessSuites...), "testrun", "shellcheck", "repo-scans"),
		},
		{
			name:  "module-root elisp selects ert",
			paths: []string{"config.el"},
			want:  []string{"ert", "ert-rules"},
		},
		{
			name:  "src/emacs/lisp/ selects ert, both suites of the byte-compile gate and the repo scans, which read its wire decoders",
			paths: []string{"src/emacs/lisp/core.el"},
			want:  []string{"ert", "ert-rules", "byte-compile", "compiled-modules", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "the byte-compile gate selects its two suites, the script harnesses and the scans",
			paths: []string{"tools/lint/byte-compile.sh"},
			want:  append(append([]string(nil), scriptHarnessSuites...), "byte-compile", "compiled-modules", "repo-scans"),
		},
		{
			name:  "the compiled modules' gate selects its suite, the script harnesses and the scans",
			paths: []string{"tools/lint/compiled-modules.sh", "tools/lint/compiled-modules.el"},
			want:  append(append([]string(nil), scriptHarnessSuites...), "compiled-modules", "repo-scans"),
		},
		{
			name:  "what compiles the modules selects src/emacs/lisp/'s suites and the byte-compile gate's harness, which runs it",
			paths: []string{"src/emacs/lisp/elisp-cache.el", "src/emacs/lisp/home.el"},
			want:  []string{"ert", "ert-rules", "byte-compile", "compiled-modules", "byte-compile-harness", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "the vite server every vite config imports selects the webapp's and the shim's suites besides bin/'s",
			paths: []string{"tools/build/vite-server.mjs"},
			want:  append(append([]string(nil), scriptHarnessSuites...), "repo-scans", "webapp", "webapp-rules", "webapp-webkit", "build-frontend-harness", "shim", "sidecar", "e2e-kit", "e2e"),
		},
		{
			name:  "the vite server's declarations select what the server does",
			paths: []string{"tools/build/vite-server.d.mts"},
			want:  append(append([]string(nil), scriptHarnessSuites...), "repo-scans", "webapp", "webapp-rules", "webapp-webkit", "build-frontend-harness", "shim", "sidecar", "e2e-kit", "e2e"),
		},
		{
			name:  "several regions union their selections",
			paths: []string{"src/webapp/src/App.tsx", "src/daemon/main.go"},
			want:  []string{"build-frontend-harness", "requirements-manifests-harness", "daemon", "resources", "watcher", "webapp", "webapp-rules", "webapp-webkit", "e2e-kit", "e2e", "repo-scans"},
		},
		{
			name:  "the e2e harness selects the cross-system suite, and the scans of its sources",
			paths: []string{"tests/e2e/world_test.go"},
			want:  []string{"requirements-manifests-harness", "e2e-kit", "e2e", "repo-scans"},
		},
		{
			name:  "the e2e harness's world-free kit selects its own suite and the cross-system suite that imports it",
			paths: []string{"tests/e2e/kit/scenario/scenario.go"},
			want:  []string{"e2e-kit", "e2e", "repo-scans"},
		},
		{
			name:  "a shim change selects the shim suite, the sidecar's mocked vendor and the end-to-end suites",
			paths: []string{"src/shim/claude/src/main.ts"},
			want:  []string{"shim", "sidecar", "e2e-kit", "e2e", "repo-scans", "shellcheck", "requirements-manifests-harness", "personal-values-harness"},
		},
		{
			name:  "a sidecar change selects the sidecar suite and the end-to-end suites",
			paths: []string{"src/sidecar/claude/main.go"},
			want:  []string{"sidecar", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "learn selects its own suite and the scans",
			paths: []string{"src/services/learn/main.go"},
			want:  []string{"learn", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a service change selects its own suite, the daemon's and the end-to-end suites",
			paths: []string{"src/services/login/main.go"},
			want:  []string{"login", "daemon", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a Watcher change selects the resources suite too, whose module names the Watcher",
			paths: []string{"src/services/watcher/main.go"},
			want:  []string{"watcher", "resources", "daemon", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a change to what the daemon and the services share selects every consumer's suite",
			paths: []string{"src/shared/dlog/logger.go"},
			want:  []string{"shared", "chessboard", "login", "news-digest", "resources", "watcher", "wifi", "daemon", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "the wifi helper selects the script harnesses, not the wifi service's suite",
			paths: []string{"src/services/wifi/helper/build.sh"},
			want:  append(append([]string(nil), scriptHarnessSuites...), "shellcheck", "repo-scans", "requirements-manifests-harness"),
		},
		{
			name:  "the test service selects its own suite and the scans",
			paths: []string{"tools/test/service/internal/runs/runs.go"},
			want:  []string{"testservice", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a store change selects the store suite and the end-to-end suites",
			paths: []string{"src/store/main.go"},
			want:  []string{"store", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "the committed metaprompt selects the shim suite that reads it back, the end-to-end suites, and the suite that loads the elisp which reads it",
			paths: []string{"harness/metaprompt/base.md"},
			want:  []string{"shim", "sidecar", "e2e", "compiled-modules"},
		},
		{
			name:  "a role's metaprompt selects what the committed one does, but for the elisp's suite",
			paths: []string{"harness/metaprompt/lead.md"},
			want:  []string{"shim", "sidecar", "e2e"},
		},
		{
			name:  "the forwarders to harness/ select the repo scans alone",
			paths: []string{"metaprompt.md", "prompts"},
			want:  []string{"repo-scans"},
		},
		{
			name:  "other Markdown at the module root selects the repo scans alone",
			paths: []string{"README.md"},
			want:  []string{"repo-scans"},
		},
		{
			name:  "documentation beside a daemon change adds nothing to the daemon's selection",
			paths: []string{"docs/anything.md", "src/daemon/main.go"},
			want:  []string{"daemon", "resources", "watcher", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "the license beside a daemon change adds nothing to the daemon's selection",
			paths: []string{"LICENSE", "src/daemon/main.go"},
			want:  []string{"daemon", "resources", "watcher", "e2e-kit", "e2e", "repo-scans", "requirements-manifests-harness"},
		},
		{
			name:  "a hook selects every harness whose scripts come from there, the scans and the manifests' harness",
			paths: []string{".githooks/pre-commit"},
			want:  append(roster.ScriptReaders(".githooks/"), "repo-scans", "testrun", "shellcheck", "requirements-manifests-harness"),
		},
		{
			name:  "a hook's own test selects what the hook does",
			paths: []string{".githooks/test-pre-commit.sh"},
			want:  append(roster.ScriptReaders(".githooks/"), "repo-scans", "testrun", "shellcheck", "requirements-manifests-harness"),
		},
		{
			name:  "a new hook selects what every hook does",
			paths: []string{".githooks/post-checkout"},
			want:  append(roster.ScriptReaders(".githooks/"), "repo-scans", "testrun", "shellcheck", "requirements-manifests-harness"),
		},
		{
			name:  "a .claude script selects every harness whose scripts come from there and the scans",
			paths: []string{".claude/safe-test-run.sh"},
			want:  append(roster.ScriptReaders(".claude/"), "repo-scans", "testrun", "shellcheck"),
		},
		{
			name:  "the installer selects every harness of bin/, which reach it by name",
			paths: []string{"bin/zettel-install"},
			want:  append(roster.Harnesses(), "repo-scans", "testrun", "shellcheck"),
		},
		{
			name:  "a deeper .claude script selects what a top-level one does",
			paths: []string{".claude/skills/other/run.sh"},
			want:  append(roster.ScriptReaders(".claude/"), "repo-scans", "testrun", "shellcheck"),
		},
		{
			name:  "the workspace command selects every harness of bin/",
			paths: []string{"tools/diagnose/zettel_workspace"},
			want:  append(roster.Harnesses(), "repo-scans", "testrun", "shellcheck"),
		},
		{
			name:  "a harness's own script selects every harness of bin/",
			paths: []string{"tools/diagnose/test-zettel_workspace.sh"},
			want:  append(roster.Harnesses(), "repo-scans", "testrun", "shellcheck"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the changed paths are the whole input; selection is pure.
			want := inRosterOrder(setOf(tc.want))

			// Act.
			got := Select(tc.paths)

			// Assert.
			if got.Full {
				t.Fatalf("selection went full for %v, reason %q", tc.paths, got.Reason)
			}
			if strings.Join(got.Suites, ",") != strings.Join(want, ",") {
				t.Fatalf("selected %v, want %v", got.Suites, want)
			}
		})
	}
}

// TestSelectTheDaemonsBuiltConfigKeepsEveryDaemonSuite holds the two
// directories the build harness checks to everything src/daemon/ selects, and the
// harness to those directories alone.
func TestSelectTheDaemonsBuiltConfigKeepsEveryDaemonSuite(t *testing.T) {
	daemon := Select([]string{"src/daemon/internal/merge/run.go"}).Suites
	if slices.Contains(daemon, "build-frontend-harness") {
		t.Fatalf("another daemon path selects the build harness: %v", daemon)
	}
	for _, dir := range []string{"src/daemon/internal/builtconfig/", "src/daemon/internal/checkout/"} {
		t.Run(dir, func(t *testing.T) {
			// Act.
			got := Select([]string{dir + "changed.go"}).Suites

			// Assert.
			for _, suite := range daemon {
				if !slices.Contains(got, suite) {
					t.Errorf("%s selects %v, without src/daemon/'s %s", dir, got, suite)
				}
			}
		})
	}
}

// TestEveryInputOfAHarnessSelectsIt holds the selection to the declarations of
// the harnesses that read files of many systems: a rule that forgets one lands
// a change its cases never saw.
func TestEveryInputOfAHarnessSelectsIt(t *testing.T) {
	// What the personal-value check imports, through its own imports.
	imported := map[string][]string{"personal-values-harness": {
		"src/shim/claude/scripts/capture/anonymize.mjs", "src/shim/claude/scripts/capture/capture.mjs", "src/logging/ts/home.ts",
	}}
	for _, name := range []string{"requirements-manifests-harness", "requirements-harness", "personal-values-harness", "home-lib-harness", "background-harness", "proto", "launcher"} {
		suite, ok := roster.Lookup(name)
		if !ok || suite.Reuse == nil {
			t.Errorf("%s declares no inputs", name)
			continue
		}
		inputs := slices.Concat([]string{suite.Path}, suite.Reuse.Inputs, suite.Reuse.Imports, suite.Reuse.Scripts, imported[name])
		for _, input := range inputs {
			t.Run(name+"/"+input, func(t *testing.T) {
				// Arrange: a file of a declared subtree stands for it.
				path := input
				if strings.HasSuffix(path, "/") {
					path += "changed"
				}

				// Act.
				got := Select([]string{path})

				// Assert.
				if !got.Full && !slices.Contains(got.Suites, name) {
					t.Fatalf("a change to %s selects %v, without %s", path, got.Suites, name)
				}
			})
		}
	}
}

// TestAScriptSelectsEverySuiteWhoseScriptsComeFromItsDirectory holds the
// selection to every suite's Reuse.Scripts: a changed script reaches the suites
// that may name it, and each one's key says whether it does.
func TestAScriptSelectsEverySuiteWhoseScriptsComeFromItsDirectory(t *testing.T) {
	checked := 0
	for _, suite := range roster.Suites {
		if suite.Reuse == nil {
			continue
		}
		for _, dir := range suite.Reuse.Scripts {
			checked++
			t.Run(suite.Name+"/"+dir, func(t *testing.T) {
				// Act.
				got := Select([]string{dir + "changed.sh"})

				// Assert.
				if !got.Full && !slices.Contains(got.Suites, suite.Name) {
					t.Fatalf("a script of %s selects %v, without %s", dir, got.Suites, suite.Name)
				}
			})
		}
	}
	if checked == 0 {
		t.Fatal("no suite declares where its scripts come from")
	}
}

// TestSelectUnknownPathSelectsEverything covers the unknown-beats-wrong
// rule: one unmapped path widens the whole selection.
func TestSelectUnknownPathSelectsEverything(t *testing.T) {
	// Arrange: a mapped path alongside one that matches no rule.
	paths := []string{"src/webapp/src/App.tsx", "newthing/main.go"}

	// Act.
	got := Select(paths)

	// Assert.
	if !got.Full {
		t.Fatalf("an unmapped path did not select the full set: %v", got.Suites)
	}
	if strings.Join(got.Suites, ",") != strings.Join(fullRunSuites, ",") {
		t.Fatalf("full selection = %v, want every suite a full run runs %v", got.Suites, fullRunSuites)
	}
	if !strings.Contains(got.Reason, "newthing/main.go") {
		t.Fatalf("the reason does not name the unmapped path: %q", got.Reason)
	}
}

// TestSelectRunnerScriptSelectsEverything covers the files that
// ARE the runner: a change to one can invalidate any suite.
func TestSelectRunnerScriptSelectsEverything(t *testing.T) {
	tests := []string{
		"tools/test/test-all.sh",
		"tools/test/test-all.sh.accepts",
		"tools/test/runner/internal/sched/plan.go",
		"tools/test/runner/roster/roster.go",
		"tools/lint/report-logging-density.sh",
		"src/proto/src/frontend/v1/feed.proto",
		"src/proto/helpers/go/rosterwalk/rosterwalk.go",
	}
	for _, path := range tests {
		t.Run(path, func(t *testing.T) {
			// Arrange: the runner script alone.
			paths := []string{path}

			// Act.
			got := Select(paths)

			// Assert.
			if !got.Full {
				t.Fatalf("%s did not select the full set: %v", path, got.Suites)
			}
		})
	}
}

// TestSelectMapsShimLockToItsSuiteAndTheShims covers the shim-lock
// module: its own suite, plus the shim's, whose integration files spawn the
// real lock helper, and the end-to-end suites.
func TestSelectMapsShimLockToItsSuiteAndTheShims(t *testing.T) {
	// Act.
	got := Select([]string{"src/shim/lock/main.go"})

	// Assert.
	want := strings.Join(inRosterOrder(setOf([]string{"lock", "shim", "sidecar", "e2e", "repo-scans", "requirements-manifests-harness"})), ",")
	if got.Full || strings.Join(got.Suites, ",") != want {
		t.Fatalf("shim-lock selected %v (full=%v), want %s", got.Suites, got.Full, want)
	}
}

// TestSelectMapsTheVendorHolderToItsSuiteAndTheShims covers the vendor
// holder: its own suite, the shim's, whose integration files hold a scripted
// child with the real one, and the scans.
func TestSelectMapsTheVendorHolderToItsSuiteAndTheShims(t *testing.T) {
	// Act.
	got := Select([]string{"src/shim/vendor-holder/main.go"})

	// Assert.
	want := strings.Join(inRosterOrder(setOf([]string{"vendor-holder", "shim", "repo-scans", "requirements-manifests-harness"})), ",")
	if got.Full || strings.Join(got.Suites, ",") != want {
		t.Fatalf("vendor-holder selected %v (full=%v), want %s", got.Suites, got.Full, want)
	}
}

// TestSelectMapsTheSocketHolderToItsSuite covers the socket holder: its
// own suite, the end-to-end suites and the scans.
func TestSelectMapsTheSocketHolderToItsSuite(t *testing.T) {
	// Act.
	got := Select([]string{"src/sockethold/main.go"})

	// Assert.
	want := strings.Join(inRosterOrder(setOf([]string{"sockethold", "e2e", "repo-scans"})), ",")
	if got.Full || strings.Join(got.Suites, ",") != want {
		t.Fatalf("sockethold selected %v (full=%v), want %s", got.Suites, got.Full, want)
	}
}

// TestSelectMapsTheGrammarToItsConsumers covers src/tree-sitter-tldr/: a
// shared component selects its own suite, its consumer the daemon, the
// resources and Watcher suites that link the daemon's packages, the
// end-to-end suites whose real daemon serves the parse, and the scans, in
// roster order.
func TestSelectMapsTheGrammarToItsConsumers(t *testing.T) {
	// Act.
	got := Select([]string{"src/tree-sitter-tldr/tldr/grammar.js"})

	// Assert.
	if got.Full || strings.Join(got.Suites, ",") != "daemon,resources,watcher,repo-scans,tree-sitter-tldr,shellcheck,e2e-kit,e2e" {
		t.Fatalf("the grammar selected %v (full=%v), want the daemon, resources, watcher, tree-sitter-tldr, shellcheck, e2e-kit, e2e and repo-scans", got.Suites, got.Full)
	}
}

// TestSelectMapsTheProseFixtureToItsWriterAndReader covers the webapp's
// parsed-prose fixture: the daemon suite that writes it, the webapp suite
// that draws from it, and the scans.
func TestSelectMapsTheProseFixtureToItsWriterAndReader(t *testing.T) {
	// Act.
	got := Select([]string{"src/webapp/test/fixtures/parsed-prose.json"})

	// Assert.
	if got.Full || strings.Join(got.Suites, ",") != "daemon,repo-scans,webapp,webapp-rules,webapp-webkit" {
		t.Fatalf("the prose fixture selected %v (full=%v), want daemon, webapp and repo-scans", got.Suites, got.Full)
	}
}

// TestSelectABinScriptSelectsEveryHarness covers bin/: a change there
// can break any of the harnesses that test the module's scripts, and the
// repo-scans suite reads the Go sources there. proto's checks run four of them.
func TestSelectABinScriptSelectsEveryHarness(t *testing.T) {
	tests := []struct {
		path string
		also []string
	}{
		{path: "tools/lib/lib-stat.sh"},
		{path: "tools/test/background.sh", also: append([]string{"proto"}, roster.ScriptReaders("src/proto/scripts/")...)},
		{path: "tools/build/swift-store.sh", also: []string{"proto"}},
		{path: "tools/lib/lib-home.sh", also: []string{"proto"}},
		{path: "tools/lib/lib-bounded.sh", also: []string{"proto"}},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			// Arrange.
			harnesses := append(roster.Harnesses(), "testrun", "shellcheck", "repo-scans")
			want := strings.Join(inRosterOrder(setOf(append(harnesses, tt.also...))), ",")

			// Act.
			got := Select([]string{tt.path})

			// Assert.
			if got.Full || strings.Join(got.Suites, ",") != want {
				t.Fatalf("a change to %s selected %v, want %s", tt.path, got.Suites, want)
			}
		})
	}
}

// TestProseSelectsTheRepoScansAlone covers the documents and root Markdown:
// the scan of the root's and docs/'s entries must run when one is added.
func TestProseSelectsTheRepoScansAlone(t *testing.T) {
	tests := []struct {
		name  string
		paths []string
	}{
		{name: "a document", paths: []string{"docs/a-plan.md"}},
		{name: "a stray document directory", paths: []string{"docs/plans-of-mine/a.md"}},
		{name: "the todo table", paths: []string{"docs/todo.md"}},
		{name: "Markdown at the module root", paths: []string{"AGENTS.md"}},
		{name: "a stray root document", paths: []string{"NOTES.md"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			got := Select(tc.paths)

			// Assert.
			if got.Full || !slices.Equal(got.Suites, []string{"repo-scans"}) {
				t.Fatalf("%v selected %v (full=%v), want repo-scans alone", tc.paths, got.Suites, got.Full)
			}
		})
	}
}

// TestSelectSelectsNothing covers every change that runs no suite.
func TestSelectSelectsNothing(t *testing.T) {
	tests := []struct {
		name  string
		paths []string
	}{
		{name: "an empty diff", paths: nil},
		{name: "the license", paths: []string{"LICENSE"}},
		{name: "git's attributes", paths: []string{".gitattributes"}},
		{name: "the workflows GitHub runs", paths: []string{".github/workflows/install.yml"}},
		{name: ".claude prose", paths: []string{".claude/agents/opus-medium.md"}},
		{name: "the repository's settings", paths: []string{".claude/settings.json"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			got := Select(tc.paths)

			// Assert.
			if !got.Empty() {
				t.Fatalf("%v selected %v (full=%v), want no suite", tc.paths, got.Suites, got.Full)
			}
		})
	}
}

// TestSelectNamesWhyNothingRuns covers the empty selection's reason: it
// names the paths that select nothing.
func TestSelectNamesWhyNothingRuns(t *testing.T) {
	// Act.
	got := Select([]string{"LICENSE"})

	// Assert.
	if !strings.Contains(got.Reason, "LICENSE") || !strings.Contains(got.Reason, "select no suite") {
		t.Fatalf("reason = %q, want the path and why it selects nothing", got.Reason)
	}
}

// TestFullIsEverySuiteAFullRunRuns covers the unread change's
// answer: every suite a full run runs, and not the roster's coverage-only or
// named-only suites.
func TestFullIsEverySuiteAFullRunRuns(t *testing.T) {
	// Act.
	got := Full("the paths could not be read")

	// Assert.
	if !got.Full || strings.Join(got.Suites, ",") != strings.Join(fullRunSuites, ",") || got.Empty() {
		t.Fatalf("Full = %+v, want every suite a full run runs", got)
	}
}

// TestFullRunSuitesAreTheRosterLessTheConditionalSuites covers what a full
// selection may name: the gate passes a non-full phase with --suites, and the
// runner refuses a named coverage-only suite outside a coverage run, so a
// phase naming one ran nothing (eight merges gave up on it on 2026-12-02).
func TestFullRunSuitesAreTheRosterLessTheConditionalSuites(t *testing.T) {
	tests := []struct {
		name  string
		suite string
		runs  roster.RunCondition
		want  bool
	}{
		{name: "an always-run suite is named", suite: "daemon", runs: roster.RunsAlways, want: true},
		{name: "a coverage-only suite is left out", suite: "webapp-coverage-honesty", runs: roster.RunsInCoverage, want: false},
		{name: "a named-only suite is left out", suite: "e2e-perf", runs: roster.RunsWhenNamed, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the case's suite is in the roster under the condition it says.
			s, ok := roster.Lookup(tt.suite)
			if !ok || s.Runs != tt.runs {
				t.Fatalf("roster.Lookup(%q) = %+v, %v; want a suite with Runs %v", tt.suite, s, ok, tt.runs)
			}

			// Act.
			got := slices.Contains(fullRunSuites, tt.suite)

			// Assert.
			if got != tt.want {
				t.Fatalf("fullRunSuites holds %q: %v, want %v", tt.suite, got, tt.want)
			}
		})
	}
	t.Run("every full-run suite is in the roster, in its order", func(t *testing.T) {
		var want []string
		for _, name := range roster.Names() {
			if s, _ := roster.Lookup(name); s.Runs == roster.RunsAlways {
				want = append(want, name)
			}
		}
		if strings.Join(fullRunSuites, ",") != strings.Join(want, ",") {
			t.Fatalf("fullRunSuites = %v, want %v", fullRunSuites, want)
		}
	})
}

// TestSelectReportsInRosterOrder covers the ordering contract: a
// selection reads the way tools/test/test-all.sh runs.
func TestSelectReportsInRosterOrder(t *testing.T) {
	// Arrange: paths given in the reverse of the roster's order.
	paths := []string{
		"src/webapp/src/App.tsx",
		"src/emacs/lisp/core.el",
	}

	// Act.
	got := Select(paths)

	// Assert.
	if strings.Join(got.Suites, ",") != "build-frontend-harness,requirements-manifests-harness,ert,ert-rules,repo-scans,webapp,webapp-rules,webapp-webkit,byte-compile,compiled-modules,e2e-kit,e2e" {
		t.Fatalf("selection order is %v, want the roster's own order", got.Suites)
	}
}

// TestSelectBoundsTheReason covers the reason's bound: it explains rather
// than dumping every path.
func TestSelectBoundsTheReason(t *testing.T) {
	// Arrange: more unmapped paths than the reason names.
	paths := []string{"a/1", "a/2", "a/3", "a/4", "a/5", "a/6", "a/7", "a/8"}

	// Act.
	got := Select(paths)

	// Assert.
	if !strings.Contains(got.Reason, "and 2 more") {
		t.Fatalf("the reason did not summarize the overflow: %q", got.Reason)
	}
}

// TestValidateSuitesRefusesAnUnknownName covers the roster-drift guard: a name
// tools/test/test-all.sh does not declare is refused at selection time.
func TestValidateSuitesRefusesAnUnknownName(t *testing.T) {
	// Arrange: one real suite and one that never existed.
	suites := []string{"daemon", "not-a-suite"}

	// Act.
	err := validateSuites(suites)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "not-a-suite") {
		t.Fatalf("validateSuites accepted an unknown name, err = %v", err)
	}
}

// TestSelectedSuitesAreAllDeclared covers the table's own integrity: every
// suite a rule can select is one the roster declares.
func TestSelectedSuitesAreAllDeclared(t *testing.T) {
	for _, rule := range suiteRules {
		t.Run(rule.Path, func(t *testing.T) {
			// Arrange: the rule's own suite list.
			suites := rule.Suites

			// Act.
			err := validateSuites(suites)

			// Assert.
			if err != nil {
				t.Fatalf("rule %s names a suite the roster does not declare: %v", rule.Path, err)
			}
		})
	}
}

// setOf turns a suite list into the set inRosterOrder consumes.
func setOf(suites []string) map[string]bool {
	out := map[string]bool{}
	for _, s := range suites {
		out[s] = true
	}
	return out
}
