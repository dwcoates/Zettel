// Package gatesuites decides which of this tree's suites the merge queue's
// test gate runs for one merge, from the paths the merge changes. It is part of
// the runner, so the gate asks the TESTED tree (`testrun select`, through the
// tree's tools/test/test-all.sh) and every suite name it hands the runner comes from
// the runner's own roster.
package gatesuites

import (
	"fmt"
	"sort"
	"strings"

	"zettel/testrun/internal/naming"
	"zettel/testrun/roster"
)

// This file decides WHICH of the target repository's suites the test gate runs
// for one merge.
//
// THE INTENDED DESIGN, OWNER-RULED (2026-10-12, amended 2026-10-14):
// AGENTS.md, "The merge queue's test gate and
// remediation contract". Do not change what a region selects, or what an empty
// selection does, without a conversation with the owner first.
//
// ONLY RELEVANT SYSTEMS ARE TESTED. A change to one system runs that system's
// own suites (its unit and integration tests) and the end-to-end suites that
// run that system for real: a system's own suites run every OTHER system as a
// mock (AGENTS.md, "A system's integration tests run that system alone"), so
// they never exercise another system, and only the end-to-end suites test the
// systems together. The wire contract selects every suite. A change to
// something several systems share -- the shared logging module, the
// cross-system harness itself -- fans out to its consumers plus the
// end-to-end suites.
//
// DOCUMENTATION SELECTS NOTHING but for the user guide, whose Setup table a
// check reads, and neither does anything outside the module
// that no suite reads: the owner's own Doom configuration is exercised by no
// Zettel suite. The repository paths a roster harness DOES read (the git
// hooks, the .claude scripts, the repository's bin/) select exactly the suites
// that read them. A selection that comes out EMPTY runs nothing at all
// (gate.go).
//
// UNKNOWN BEATS WRONG, INSIDE THE MODULE. The table is deliberately incomplete
// there: a module path matching no rule selects EVERY suite, so adding a
// directory to the module makes the gate more conservative, never less, and
// forgetting to map one costs time rather than correctness.

// fullRunSuites are the suites a full run runs, in roster order: the roster
// less the suites that run only in a coverage run or only when named. A full
// selection names THESE and never the whole roster: the gate's rest round names
// its suites with --suites, and the runner refuses a named coverage-only suite
// outside a coverage run (naming it and running nothing would read as a pass),
// so a round naming the whole roster ran nothing.
var fullRunSuites = fullRunOf(roster.Suites)

func fullRunOf(suites []roster.Suite) []string {
	var names []string
	for _, s := range suites {
		if s.Runs == roster.RunsAlways {
			names = append(names, s.Name)
		}
	}
	return names
}

// scriptHarnessSuites are the suites that test the module's own scripts
// (roster.Harnesses).
var scriptHarnessSuites = roster.Harnesses()

// matchKind is how one rule matches a repository-relative path.
type matchKind int

const (
	// matchSubtree matches every path under Path, which ends in "/".
	matchSubtree matchKind = iota
	// matchDirFile matches files sitting DIRECTLY in Path whose name starts
	// with Prefix and ends in Suffix. It exists for the module's root-level
	// files, which sit beside directories that map elsewhere.
	matchDirFile
	// matchExact matches one repository-relative path exactly.
	matchExact
	// matchSubtreeFile matches files anywhere under Path whose name ends in
	// Suffix.
	matchSubtreeFile
)

// suiteRule maps a region of the repository to the suites a change there can
// affect. Full selects the conservative full set; otherwise Suites is the
// selection, and an EMPTY Suites selects nothing.
type suiteRule struct {
	Kind   matchKind
	Path   string
	Prefix string
	Suffix string
	Full   bool
	Suites []string
}

// The suites that read the repository's own paths outside the module.
const (
	// manifestsHarness holds every system's requirements.json to the runner's
	// contract, the user guide, the hooks and the skills. It is keyed on those
	// files alone, so a system's rule names it for its manifest and any other
	// change there reuses its pass.
	manifestsHarness = "requirements-manifests-harness"
	// personalValuesHarness runs the personal-value check, which imports the
	// capture tooling's scrub and, through it, the shared home resolver.
	personalValuesHarness = "personal-values-harness"
	// testrunSuite's roster tests check every script path the roster names.
	testrunSuite = "testrun"
	// shellcheck lints every shell script of the module and of the
	// repository's hooks, .claude scripts, bin/ and tools/ (tools/lint/shellcheck.sh).
	shellcheck = "shellcheck"
	// byteCompile byte-compiles src/emacs/lisp/'s and src/emacs/init/'s sources, each by itself
	// (tools/lint/byte-compile.sh).
	byteCompile = "byte-compile"
	// compiledModules compiles what src/emacs/lisp/loader.el loads as the editor does,
	// and loads it (tools/lint/compiled-modules.sh).
	compiledModules = "compiled-modules"
	// repoScans reads every system's go.mod, Vitest imports, integration
	// sources and Go sources, and checks this selection and the proto helpers'
	// call sites against them (src/daemon/reposcans): a change to any system can
	// move its verdict. Its checkout scans read every script and hook too: how
	// each test entry point runs, the home paths spelled, and personal values.
	repoScans = "repo-scans"
)

// viteServerSuites is what a change to tools/build/vite-server.mjs, which every vite
// and vitest config imports, selects: the scripts' harnesses, and the webapp's and
// the shim's.
var viteServerSuites = append(append([]string(nil), scriptHarnessSuites...),
	repoScans, "webapp", "webapp-rules", "webapp-webkit", "build-frontend-harness", "shim", "sidecar", "e2e-kit", "e2e")

// lispSuites is what a change to src/emacs/lisp/ selects.
var lispSuites = []string{"ert", "ert-rules", byteCompile, compiledModules, repoScans, manifestsHarness}

// protoScriptSuites is what a script that proto's checks run selects: the
// scripts' harnesses, and proto.
var protoScriptSuites = append(append([]string(nil), scriptHarnessSuites...), testrunSuite, shellcheck, repoScans, "proto")

// backgroundSuites is what a change to tools/test/background.sh selects: it is the
// priority helper proto's checks run, and every self-test of proto's scripts
// re-execs through it.
var backgroundSuites = append(append([]string(nil), protoScriptSuites...), roster.ScriptReaders("src/proto/scripts/")...)

// daemonSuites is what a change to src/daemon/ selects.
// The resources and Watcher suites hold their services to the daemon's own
// database schema, so a daemon change selects them too.
var daemonSuites = []string{"daemon", "resources", "watcher", "e2e-kit", "e2e", repoScans, manifestsHarness}

// serviceSuites is what a change to an auxiliary service of src/services
// selects: its own suite, the daemon's (whose tests drive the service's real
// program and server), and the end-to-end suites.
func serviceSuites(service string) []string {
	return []string{service, "daemon", "e2e-kit", "e2e", repoScans, manifestsHarness}
}

// sharedSuites is what a change to src/shared selects: the module's own suite
// and every consumer's.
var sharedSuites = []string{"shared", "chessboard", "login", "news-digest", "resources", "watcher", "wifi", "daemon", "e2e-kit", "e2e", repoScans, manifestsHarness}

// daemonBuildSuites is what a change to the daemon's side of what
// tools/build/build-frontend.sh puts into the daemon selects: src/daemon/'s own, and the
// script's harness, which checks it.
var daemonBuildSuites = append(append([]string(nil), daemonSuites...), "build-frontend-harness")

// suiteRules is the mapping, most specific first: the FIRST rule that matches a
// path decides it. Each entry answers "a change here can break what?".
var suiteRules = []suiteRule{
	// The runner itself and the scripts it delegates to. A change to any of them
	// can invalidate any suite in the roster, so they take the full set rather
	// than the harness subset their directory otherwise maps to.
	{Kind: matchSubtree, Path: "tools/test/runner/", Full: true},
	{Kind: matchExact, Path: "tools/test/test-all.sh", Full: true},
	{Kind: matchExact, Path: "tools/test/test-all.sh.accepts", Full: true},
	{Kind: matchExact, Path: "tools/lint/report-logging-density.sh", Full: true},
	// The byte-compile gate: its two suites, and the harnesses.
	{Kind: matchExact, Path: "tools/lint/byte-compile.sh", Suites: append(append([]string(nil), scriptHarnessSuites...), byteCompile, compiledModules, repoScans)},
	{Kind: matchExact, Path: "tools/lint/compiled-modules.sh", Suites: append(append([]string(nil), scriptHarnessSuites...), compiledModules, repoScans)},
	{Kind: matchExact, Path: "tools/lint/compiled-modules.el", Suites: append(append([]string(nil), scriptHarnessSuites...), compiledModules, repoScans)},
	// What compiles the modules, which the gate's own harness runs too.
	{Kind: matchExact, Path: "src/emacs/lisp/elisp-cache.el", Suites: append(append([]string(nil), lispSuites...), "byte-compile-harness")},
	{Kind: matchExact, Path: "src/emacs/lisp/home.el", Suites: append(append([]string(nil), lispSuites...), "byte-compile-harness")},
	// THE VITE SERVER EVERY VITE AND VITEST CONFIG SERVES THE MODULE THROUGH:
	// the webapp's and the shim's suites and builds read it, and what runs them.
	{Kind: matchExact, Path: "tools/build/vite-server.mjs", Suites: viteServerSuites},
	{Kind: matchExact, Path: "tools/build/vite-server.d.mts", Suites: viteServerSuites},
	// PROTO'S CHECKS RUN FOUR SCRIPTS: the priority helper, and the
	// store that holds the host's protoc-gen-swift, with the two it sources.
	{Kind: matchExact, Path: "tools/test/background.sh", Suites: backgroundSuites},
	{Kind: matchExact, Path: "tools/build/swift-store.sh", Suites: protoScriptSuites},
	{Kind: matchExact, Path: "tools/lib/lib-home.sh", Suites: protoScriptSuites},
	{Kind: matchExact, Path: "tools/lib/lib-bounded.sh", Suites: protoScriptSuites},
	// Every harness of the module's scripts, the commands' too: which of them a
	// script really reaches is its key's to say, and the rest reuse their
	// passes. testrun's roster tests check every path the roster names, and
	// repo-scans reads the Go sources and every test script.
	{Kind: matchSubtree, Path: "bin/", Suites: append(append([]string(nil), scriptHarnessSuites...), testrunSuite, shellcheck, repoScans)},

	// The e2e harness, its own module (the world every scenario builds, and
	// its world-free helpers): its own suite, and the cross-system suite,
	// which imports it.
	{Kind: matchSubtree, Path: "tests/e2e/kit/", Suites: []string{"e2e-kit", "e2e", repoScans}},
	// The cross-system suite lives in tests/e2e/; e2e-kit's scans read its sources.
	{Kind: matchSubtree, Path: "tests/e2e/", Suites: []string{"e2e-kit", "e2e", repoScans, manifestsHarness}},

	// ONE SYSTEM, ITS OWN SUITES, PLUS THE END-TO-END SUITES THAT RUN IT.
	// Every world of the end-to-end suite runs the store, the sidecar, the
	// daemon and its shims for real, and its webapp layer drives the real
	// webapp, so each system selects it. The daemon suite carries the
	// daemon's integration tests (src/daemon/integration) with it.
	// THE WEBAPP'S PARSED-PROSE FIXTURE IS THE DAEMON'S ANSWER: the daemon's
	// prose suite writes it from its inputs and fails while it is stale, and
	// the webapp's tests draw from it.
	{Kind: matchSubtree, Path: "src/webapp/test/fixtures/", Suites: []string{"daemon", "webapp", "webapp-rules", "webapp-webkit", repoScans}},
	// e2e-kit reads the webapp layer's areas (its scenario matrix) and its driver's boot budget.
	{Kind: matchSubtree, Path: "src/webapp/", Suites: []string{"webapp", "webapp-rules", "webapp-webkit", "build-frontend-harness", "e2e-kit", "e2e", repoScans, manifestsHarness}},
	// The whole-module scans are their own suite; nothing else reads them.
	{Kind: matchSubtree, Path: "src/daemon/reposcans/", Suites: []string{repoScans}},
	// THE DEPLOY CONFIG THE DAEMON'S BINARY CARRIES, AND THE CHECKOUT IT NAMES:
	// only build-frontend-harness checks that the build script puts them there.
	{Kind: matchSubtree, Path: "src/daemon/internal/builtconfig/", Suites: daemonBuildSuites},
	{Kind: matchSubtree, Path: "src/daemon/internal/checkout/", Suites: daemonBuildSuites},
	{Kind: matchSubtree, Path: "src/daemon/", Suites: daemonSuites},
	// The sidecar's mocked vendor IS the shim's fake mode, built from this tree,
	// and e2e-kit's scenario matrix reads its scenarios and its AGENTS.md.
	{Kind: matchSubtree, Path: "src/shim/claude/", Suites: []string{"shim", "sidecar", "e2e-kit", "e2e", repoScans, shellcheck, manifestsHarness, personalValuesHarness}},
	{Kind: matchSubtree, Path: "src/sidecar/claude/", Suites: []string{"sidecar", "e2e", repoScans, manifestsHarness}},
	{Kind: matchSubtree, Path: "src/store/", Suites: []string{"store", "e2e", repoScans, manifestsHarness}},
	// learn, the knowledge graph service: its own suite.
	{Kind: matchSubtree, Path: "src/services/learn/", Suites: []string{"learn", repoScans, manifestsHarness}},
	// THE PERSISTENT WI-FI HELPER APP, which its build script's harnesses
	// check, the signing library's included.
	{Kind: matchSubtree, Path: "src/services/wifi/helper/", Suites: append(append([]string(nil), scriptHarnessSuites...), shellcheck, repoScans, manifestsHarness)},
	{Kind: matchSubtree, Path: "src/services/chessboard/", Suites: serviceSuites("chessboard")},
	{Kind: matchSubtree, Path: "src/services/login/", Suites: serviceSuites("login")},
	{Kind: matchSubtree, Path: "src/services/news-digest/", Suites: serviceSuites("news-digest")},
	{Kind: matchSubtree, Path: "src/services/resources/", Suites: serviceSuites("resources")},
	// The resources service's tests drive the daemon's workspace store, whose own
	// tests import the Watcher's fixture, so its go.mod names the Watcher.
	{Kind: matchSubtree, Path: "src/services/watcher/", Suites: append(serviceSuites("watcher"), "resources")},
	{Kind: matchSubtree, Path: "src/services/wifi/", Suites: serviceSuites("wifi")},
	{Kind: matchSubtree, Path: "src/shared/", Suites: sharedSuites},
	// the test service, which runs every merge gate: its own suite.
	{Kind: matchSubtree, Path: "tools/test/service/", Suites: []string{"testservice", repoScans, manifestsHarness}},
	// Every other script, under tools/ (the runner and the test service have
	// their own rules above): what bin/'s commands get.
	{Kind: matchSubtree, Path: "tools/", Suites: append(append([]string(nil), scriptHarnessSuites...), testrunSuite, shellcheck, repoScans)},
	// The shim's integration files, and the sidecar's mocked vendor, spawn the
	// real lock helper.
	{Kind: matchSubtree, Path: "src/shim/lock/", Suites: []string{"lock", "shim", "sidecar", "e2e", repoScans, manifestsHarness}},
	// So do they the real vendor holder; every world's vendor is the mocked
	// one, which is no process to hold.
	{Kind: matchSubtree, Path: "src/shim/vendor-holder/", Suites: []string{"vendor-holder", "shim", repoScans, manifestsHarness}},
	{Kind: matchSubtree, Path: "src/sockethold/", Suites: []string{"sockethold", "e2e", repoScans}},

	// SHARED BY SEVERAL SYSTEMS: their consumers, plus the end-to-end suites.
	// The logging module's Go half is replaced into the daemon, the store, the
	// sidecar, the lock helper, the vendor holder, the test runner, learn and the test service; its TS half is imported by the shim and the
	// webapp (whose build harness builds the webapp).
	{Kind: matchSubtree, Path: "src/logging/", Suites: []string{
		"logging", "logging-density", "daemon", "store", "sidecar", "lock", "vendor-holder", "sockethold", "learn", "shared", "chessboard", "login", "news-digest", "resources", "watcher", "wifi", "testservice", "shim", "webapp", "webapp-rules", "webapp-webkit", "build-frontend-harness", testrunSuite, "e2e-kit", "e2e", repoScans, personalValuesHarness}},
	// The TLDR-tree grammars: their consumer, the daemon (which parses every
	// drawn text with tldr through cgo, internal/prose, and holds its reading
	// to tldr's golden answers), the end-to-end suites whose real daemon serves
	// that parse, the resources and Watcher suites, whose tests link the daemon's
	// packages, and the scans that read the Go binding's go.mod. Each later
	// consumer joins this list as it starts parsing with them.
	{Kind: matchSubtree, Path: "src/tree-sitter-tldr/", Suites: []string{"tree-sitter-tldr", "daemon", "resources", "watcher", "e2e-kit", "e2e", repoScans, shellcheck}},

	// The wire contract every producer and consumer is generated from, and the
	// Go helpers beside it: every system and suite reads it, so every suite
	// runs.
	{Kind: matchSubtree, Path: "src/proto/", Full: true},

	// THE BRIEFS ARE THE DAEMON'S INPUT, not prose: the daemon composes every
	// merge and repair prompt from harness/prompts/, its suite pins each brief's
	// placeholders (src/shared/prompts), and its integration harness copies them
	// into every test daemon. A broken placeholder would land untested and then
	// fail every merge's brief, so harness/prompts/ selects the daemon suite.
	{Kind: matchSubtree, Path: "harness/prompts/", Suites: []string{"daemon", "shared", "news-digest", "watcher", "e2e"}},

	// DOCUMENTATION SELECTS ONLY THE REPO SCANS, which hold the root's and
	// docs/'s entries to their approved list (reposcans/layout_test.go), so a
	// stray document fails its own landing. The module's docs/ holds prose, and
	// so does every Markdown file at the module root -- except the metaprompts,
	// whose committed text the shim's own suite reads back
	// (test/metaprompt.test.ts). Markdown deeper in the tree belongs to its
	// system's region above: a suite may read it (the shim's AGENTS.md, a
	// testdata MANIFEST.md, a skill's SKILL.md).
	// The user guide is the one page a check reads: every value a manifest says
	// the user supplies has a row in its Setup table.
	{Kind: matchExact, Path: "docs/user/USER-GUIDE.md", Suites: []string{manifestsHarness, repoScans}},
	{Kind: matchSubtree, Path: "docs/", Suites: []string{repoScans}},
	// input.el reads the metaprompt as it loads, and compiledModules loads every
	// module.
	{Kind: matchExact, Path: "harness/metaprompt/base.md", Suites: []string{"shim", "sidecar", "e2e", compiledModules}},
	// Every metaprompt the shim composes a session's metaprompt from, which its suite,
	// the sidecar's and the e2e suites read back.
	{Kind: matchSubtree, Path: "harness/metaprompt/", Suites: []string{"shim", "sidecar", "e2e"}},
	// The forwarders to harness/, at the places a version already running
	// names (src/daemon/reposcans/harnessforwarders_test.go).
	{Kind: matchExact, Path: "metaprompt.md", Suites: []string{repoScans}},
	{Kind: matchExact, Path: "prompts", Suites: []string{repoScans}},
	{Kind: matchDirFile, Path: "", Suffix: ".md", Suites: []string{repoScans}},

	// The module's elisp: every source and suite lives in src/emacs/lisp/, while the
	// files a Doom configuration reads stand at the root and in doom/. `ert` carries Emacs's unit
	// and integration tests both.
	{Kind: matchDirFile, Path: "", Suffix: ".el", Suites: []string{"ert", "ert-rules"}},
	// The repo scans read the wire decoders against the schema
	// (reposcans/wiredecoders/wire_decoders_test.go).
	{Kind: matchSubtree, Path: "src/emacs/lisp/", Suites: lispSuites},

	// OUTSIDE THE MODULE, the paths a roster harness reads select exactly the
	// suites that read them (roster.Suites spells them with a leading "/").
	// The shellcheck gate lints every script under these three roots
	// (roster.ShellcheckRoots), so each rule selects it too.
	// The hooks: every harness whose scripts come from there, the repo scans,
	// the manifests' harness, which holds each hook to its git_hook entry, and
	// testrun, whose roster tests check the hooks' paths the roster names.
	{Kind: matchSubtree, Path: ".githooks/", Suites: append(roster.ScriptReaders(".githooks/"), repoScans, testrunSuite, shellcheck, manifestsHarness)},
	// The .claude scripts: the same, less the manifests' harness.
	{Kind: matchSubtreeFile, Path: ".claude/", Suffix: ".sh", Suites: append(roster.ScriptReaders(".claude/"), repoScans, testrunSuite, shellcheck)},
	// What is left of .claude is prose and Claude Code's settings. These paths,
	// like the documentation, are read by the repo scans' personal-value scan
	// alone, which the next merge of any system runs over them.
	{Kind: matchSubtree, Path: ".claude/", Suites: []string{}},
	{Kind: matchExact, Path: "LICENSE", Suites: []string{}},
	{Kind: matchExact, Path: ".gitattributes", Suites: []string{}},
	{Kind: matchSubtree, Path: ".github/", Suites: []string{}},
}

// maxReasonPaths bounds how many touched paths the recorded reason names before
// it summarizes the rest. The reason is drawn, so it is bounded rather than
// complete; the daemon log carries the full list.
const maxReasonPaths = 6

// Selection is the gate's decision for one merge.
type Selection struct {
	// Suites are the selected suite names, in roster order. It holds every
	// suite a full run runs when Full is true, so a caller never has to
	// special-case the conservative answer into an empty argument list. It is
	// EMPTY when nothing the merge changed is something a suite tests: the
	// gate then runs nothing.
	Suites []string
	// Full reports that the complete set was chosen, because a touched module
	// path matched no rule, a path can invalidate any suite, or no paths could
	// be read.
	Full bool
	// Reason names the paths that drove the decision. It reads as an
	// explanation rather than a dump.
	Reason string
}

// Empty reports that the selection runs no suite at all.
func (s Selection) Empty() bool { return !s.Full && len(s.Suites) == 0 }

// matches reports whether one repository-relative path falls under this rule.
func (r suiteRule) matches(path string) bool {
	switch r.Kind {
	case matchExact:
		return path == r.Path
	case matchSubtree:
		return strings.HasPrefix(path, r.Path)
	case matchDirFile:
		rest, under := strings.CutPrefix(path, r.Path)
		return under && !strings.Contains(rest, "/") && strings.HasPrefix(rest, r.Prefix) && strings.HasSuffix(rest, r.Suffix)
	case matchSubtreeFile:
		return strings.HasPrefix(path, r.Path) && strings.HasSuffix(path, r.Suffix)
	}
	return false
}

// Full is the conservative answer, for a caller that needs every suite a full
// run runs: a change whose paths could not be read (a gate that narrowed itself
// on an unread change would be narrowing on nothing), or a run of the whole
// gate.
func Full(reason string) Selection {
	return Selection{Suites: append([]string(nil), fullRunSuites...), Full: true, Reason: reason}
}

// Select decides which suites the gate runs for a change touching paths.
//
// It is a pure function of the path set, so the decision is reproducible from
// the merge's own record: the same paths always select the same suites, in the
// same order.
//
// AN EMPTY PATH SET SELECTS NOTHING: the branch changes nothing against the
// tip it stands on, so there is nothing for a suite to testify about. A path
// set that could not be READ is not empty; the caller asks for every suite
// instead.
func Select(paths []string) Selection {
	if len(paths) == 0 {
		return Selection{Reason: "the branch changes no path against the tip it stands on, so no suite runs"}
	}
	selected := map[string]bool{}
	var unmapped []string
	for _, path := range paths {
		rule, ok := ruleFor(path)
		if !ok {
			// Unknown beats wrong.
			unmapped = append(unmapped, path)
			continue
		}
		if rule.Full {
			return Full(fmt.Sprintf("%s can invalidate any suite, so every suite runs", path))
		}
		for _, suite := range rule.Suites {
			selected[suite] = true
		}
	}
	if len(unmapped) > 0 {
		return Full(fmt.Sprintf("%s map to no known blast radius, so every suite runs", namePaths(unmapped)))
	}
	suites := inRosterOrder(selected)
	if len(suites) == 0 {
		return Selection{Reason: fmt.Sprintf("%s select no suite: documentation, or paths outside Zettel that no suite reads", namePaths(paths))}
	}
	return Selection{Suites: suites,
		Reason: fmt.Sprintf("%s select %s", namePaths(paths), strings.Join(suites, ", "))}
}

// ruleFor finds the first rule matching a path.
func ruleFor(path string) (suiteRule, bool) {
	for _, rule := range suiteRules {
		if rule.matches(path) {
			return rule, true
		}
	}
	return suiteRule{}, false
}

// inRosterOrder renders a selected set in roster order.
func inRosterOrder(selected map[string]bool) []string {
	var out []string
	for _, suite := range roster.Names() {
		if selected[suite] {
			out = append(out, suite)
		}
	}
	return out
}

// namePaths renders a bounded, stable list of paths for a reason sentence.
func namePaths(paths []string) string {
	unique := map[string]bool{}
	for _, p := range paths {
		unique[p] = true
	}
	named := make([]string, 0, len(unique))
	for p := range unique {
		named = append(named, p)
	}
	sort.Strings(named)
	return naming.First(maxReasonPaths, named)
}

// validateSuites refuses a name the roster does not declare, at selection
// time. The runner would refuse it at run time, and a gate that discovers its
// own roster drift by failing a run has told the user nothing useful.
func validateSuites(suites []string) error {
	for _, suite := range suites {
		if _, ok := roster.Lookup(suite); !ok {
			return fmt.Errorf("gatesuites: %q is not a suite the roster declares", suite)
		}
	}
	return nil
}
