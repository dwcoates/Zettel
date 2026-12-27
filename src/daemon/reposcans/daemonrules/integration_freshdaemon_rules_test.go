package daemonrules

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// freshDaemonTests are the daemon integration tests that start a daemon of
// their own, each with why the canonical daemon cannot serve it.
//
// A FRESH DAEMON IS THE DEAREST FIXTURE OF THE SUITE: the daemon's boot, its
// stop, and a process of each service it dials. A new test takes the
// canonical daemon (newCanonical, newCanonicalRegistered, canonicalView) or a
// group's (newInGroup); it joins this list only when its subject is the
// daemon's own life or a condition every case of one daemon would share, as
// src/daemon/AGENTS.md, "The integration suite's canonical daemon", rules.
var freshDaemonTests = map[string]string{
	"TestABootBesideALivingDaemonLeavesWhatItHoldsUntilItEnds":                          "its daemon hands over, and it and its successor are killed",
	"TestTheTakeoversOrphanRecoveryReconcilesItsOpenTurn":                               "its daemon is killed under a joining successor",
	"TestAStaleShimIsReplacedInTheMiddleOfATurn":                                        "it installs a newer shim bundle, a boot option that makes every shim of the daemon stale",
	"TestADeployPushesTheWebappReloadToAStaleWebview":                                   "a daemon runs one deploy at a time, and this one is told to every open webview",
	"TestUpdateShutdownScheduleNowLeavesNoShimBehindEvenAtAPermissionGate":              "it stops its daemon",
	"TestTheDaemonExitsAfterTheInFlightTurnEndsDuringADrainAndNeverInterruptsTheVendor": "it drains its daemon to its exit",
	"TestHandoverTransfersAFreeWorkspaceThroughTheAdoptionRendezvous":                   "its daemon hands over to a successor",
	"TestEveryStandingStreamEndsWithItsEndFrameWhenTheDaemonExits":                      "it stops its daemon with a signal",
	"TestALayoutChangeRestartsTheDaemonAndItsReplacementServes":                         "a deploy restarts its daemon",
	"TestAMergeRunningThroughAHandoverResumesInTheSuccessorAndLands":                    "its daemon hands over to a successor in the middle of a merge",
	"TestABatchThroughAConflictAndAFailingTestIsDrawnAlikeEverywhere":                   "its landing deploys, and a daemon runs one deploy at a time",
	"TestALandedMergeIsSeenByEveryObserver":                                             "its landing deploys, and a daemon runs one deploy at a time",
	"TestATestsDaemonIsProfiledAndCountedUnderItsTest":                                  "its subject is what the harness wires where a test starts a daemon",
	"TestADeployOfACommitThatMovesEveryLayoutEntryTakesEverythingFromTheNewPlaces":      "its deploy hands over to a successor, from artifacts its own checkout holds, a boot option",
	"TestCrashBootAdoptsARunningShimWithoutASecondSpawn":                                "its daemon is killed and booted again",
	"TestAFinishedWorkflowRunIsToldThroughTheRealWatcher":                               "a real Watcher attaches its state file, a boot option, since the shared daemons keep their state in memory",
	"TestADaemonStandsDownWhenWhatItOwnsOnDiskVanishes":                                 "it removes its daemon's state root",
	"TestTheReaperRemovesALandedIdleWorktreeAndKeepsTheRest":                            "the reaper's schedule is a boot option, and its sweeps cover every repository",
	"TestACreateTakesTheWorktreeTheDaemonMadeAhead":                                     "how many worktrees a daemon makes ahead is a boot option, and the shared daemons make none",
}

// harnessImport is the daemon integration harness, whose StartDaemon starts a
// daemon.
const harnessImport = "zettel/daemon/integration/harness"

// sharedDaemonFile declares every daemon the suite's cases share.
const sharedDaemonFile = "shareddaemon_test.go"

// daemonStarts is what a package's test sources say of the daemons they start.
type daemonStarts struct {
	// tests are the top-level tests that start one, directly or through any
	// function or variable of the package they name.
	tests []string
	// methods are the methods that start one the same way, as "Receiver.Name".
	methods []string
	// renamed are the files that import the harness under a name of their own,
	// which hides a start from this scan.
	renamed []string
}

// daemonStartsIn reads the sources in DIR, tests included. A function or a
// package variable counts when its body or value names harness.StartDaemon, or
// names another that counts, whether it calls it or hands it on. A method
// counts the same way but is reported by itself and never followed: what a call
// through a value reaches is not readable from the source alone, so a method
// may start a daemon only where the rule names it.
func daemonStartsIn(t testing.TB, dir string) daemonStarts {
	t.Helper()
	// Every declaration by its name, a method's holding a dot, which no
	// identifier does.
	names := map[string][]string{}
	starts := map[string]bool{}
	var out daemonStarts
	declare := func(name string, body ast.Node) {
		named, direct := namesIn(body)
		names[name] = append(names[name], named...)
		starts[name] = starts[name] || direct
	}
	sourcescan.EachSourceIn(t, dir, true, func(fset *token.FileSet, file *ast.File) {
		for _, imported := range file.Imports {
			if imported.Name != nil && imported.Path.Value == strconv.Quote(harnessImport) {
				out.renamed = append(out.renamed, filepath.Base(fset.Position(file.Pos()).Filename))
			}
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				name := decl.Name.Name
				if decl.Recv != nil {
					name = receiverName(decl.Recv.List[0].Type) + "." + name
				}
				declare(name, decl.Body)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, name := range value.Names {
						for _, v := range value.Values {
							declare(name.Name, v)
						}
					}
				}
			}
		}
	})
	for grew := true; grew; {
		grew = false
		for name, named := range names {
			if !starts[name] && slices.ContainsFunc(named, func(n string) bool { return starts[n] }) {
				starts[name] = true
				grew = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(starts)) {
		switch {
		case !starts[name]:
		case strings.Contains(name, "."):
			out.methods = append(out.methods, name)
		case strings.HasPrefix(name, "Test") && name != "TestMain":
			out.tests = append(out.tests, name)
		}
	}
	return out
}

// namesIn answers the identifiers BODY uses that may name a declaration of its
// own package, never the field or method after a dot, and whether it names
// harness.StartDaemon.
func namesIn(body ast.Node) (named []string, direct bool) {
	members := map[*ast.Ident]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if sourcescan.IsSelector(n, "harness", "StartDaemon") {
			direct = true
		}
		switch n := n.(type) {
		case *ast.SelectorExpr:
			members[n.Sel] = true
		case *ast.Ident:
			if !members[n] {
				named = append(named, n.Name)
			}
		}
		return true
	})
	return named, direct
}

// sharedDaemonsIn answers the package variables of FILE that make a
// sharedDaemon, and how many the file makes in all, wherever it makes them. A
// list, a map or another type that holds one counts as making it.
func sharedDaemonsIn(file *ast.File) (declared []string, made int) {
	makes := func(node ast.Node) (n int) {
		ast.Inspect(node, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CompositeLit:
				if node.Type != nil && namesIdent(node.Type, "sharedDaemon") {
					n++
				}
			case *ast.CallExpr:
				if isIdent(node.Fun, "new") && len(node.Args) == 1 && namesIdent(node.Args[0], "sharedDaemon") {
					n++
				}
			case *ast.ValueSpec:
				// Declared by value, the zero one is made; a nil pointer is none.
				if _, pointer := node.Type.(*ast.StarExpr); node.Type != nil && !pointer && namesIdent(node.Type, "sharedDaemon") {
					n++
				}
			case *ast.TypeSpec:
				if node.Name.Name != "sharedDaemon" && namesIdent(node.Type, "sharedDaemon") {
					n++
				}
			}
			return true
		})
		return n
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok && makes(value) > 0 {
				for _, name := range value.Names {
					declared = append(declared, name.Name)
				}
			}
		}
	}
	return declared, makes(file)
}

// isIdent answers whether EXPR is the bare identifier NAME.
func isIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

// namesIdent answers whether NODE names NAME anywhere.
func namesIdent(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
		}
		return !found
	})
	return found
}

// TestOnlyAListedIntegrationTestStartsItsOwnDaemon refuses a new test that
// starts a daemon for itself, and a listed one that no longer does.
func TestOnlyAListedIntegrationTestStartsItsOwnDaemon(t *testing.T) {
	// Act
	found := daemonStartsIn(t, filepath.Join(sourcescan.DaemonRoot(t), integrationDir))

	// Assert
	for _, name := range found.tests {
		if strings.TrimSpace(freshDaemonTests[name]) == "" {
			t.Errorf("%s starts a daemon of its own; take the canonical daemon (newCanonical) or a group's (newInGroup), or list the test in freshDaemonTests with why neither can serve it", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(freshDaemonTests)) {
		if !slices.Contains(found.tests, name) {
			t.Errorf("freshDaemonTests lists %s, which starts no daemon of its own; remove it from the list", name)
		}
	}
	// The one method that starts a daemon starts the shared ones.
	if want := []string{"sharedDaemon.owner"}; !slices.Equal(found.methods, want) {
		t.Errorf("methods that start a daemon = %v, want %v: a test's own daemon is started by a function, which this rule can follow", found.methods, want)
	}
	if len(found.renamed) > 0 {
		t.Errorf("%v import the harness under another name, which hides a daemon they start from this rule; import it as harness", found.renamed)
	}
}

// TestTheSuitesSharedDaemonsAreTheDeclaredOnes refuses a shared daemon made for
// one case, which would be a fresh daemon the rule above does not see. A new
// group is added here with the precondition its cases share.
func TestTheSuitesSharedDaemonsAreTheDeclaredOnes(t *testing.T) {
	// Arrange
	want := []string{"theCanonicalDaemon", "groupHostState"}
	var declared, outside []string
	made := 0

	// Act
	sourcescan.EachSourceIn(t, filepath.Join(sourcescan.DaemonRoot(t), integrationDir), true, func(fset *token.FileSet, file *ast.File) {
		name := filepath.Base(fset.Position(file.Pos()).Filename)
		if name == sharedDaemonFile {
			declared, made = sharedDaemonsIn(file)
		} else if namesIdent(file, "sharedDaemon") {
			outside = append(outside, name)
		}
	})

	// Assert
	if !slices.Equal(declared, want) || made != len(want) {
		t.Errorf("%s declares the shared daemons %v and makes %d, want %v alone", sharedDaemonFile, declared, made, want)
	}
	if len(outside) > 0 {
		t.Errorf("%v name sharedDaemon, which only %s may: a case shares a declared daemon (newCanonical, newInGroup)", outside, sharedDaemonFile)
	}
}

// TestTheHarnessStartsADaemonThroughStartDaemonAlone keeps harness.StartDaemon
// the one name a test's daemon starts under, which the rule above looks for.
func TestTheHarnessStartsADaemonThroughStartDaemonAlone(t *testing.T) {
	// Arrange
	var others []string

	// Act
	sourcescan.EachSourceIn(t, filepath.Join(sourcescan.DaemonRoot(t), integrationDir, "harness"), false, func(_ *token.FileSet, file *ast.File) {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "StartDaemon" {
				continue
			}
			if namesIdent(decl, "StartDaemon") {
				others = append(others, file.Name.Name)
			}
		}
	})

	// Assert
	if len(others) > 0 {
		t.Errorf("%d declarations of the harness name StartDaemon beside itself; a wrapper of it hides the daemon a test starts", len(others))
	}
}

func TestSharedDaemonsInFindsEveryWayOneIsMade(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		declared []string
		made     int
	}{
		{name: "a pointer to a literal", body: `var a = &sharedDaemon{what: "x"}`, declared: []string{"a"}, made: 1},
		{name: "the zero value", body: "var a sharedDaemon", declared: []string{"a"}, made: 1},
		{name: "new", body: "var a = new(sharedDaemon)", declared: []string{"a"}, made: 1},
		{name: "one made inside a function", body: "func f() { g(&sharedDaemon{}) }", made: 1},
		{name: "a list that elides the type", body: `var a = []*sharedDaemon{{what: "x"}}`, declared: []string{"a"}, made: 1},
		{name: "a map to fill later", body: "var a map[string]*sharedDaemon", declared: []string{"a"}, made: 1},
		{name: "another type that holds one", body: "type a struct{ d sharedDaemon }", made: 1},
		{name: "the type itself", body: "type sharedDaemon struct{ what string }"},
		{name: "one only taken", body: "var a *sharedDaemon\nfunc f(s *sharedDaemon) {}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			file, err := parser.ParseFile(token.NewFileSet(), "a_test.go", "package p\n"+tc.body, 0)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			declared, made := sharedDaemonsIn(file)

			// Assert
			if !slices.Equal(declared, tc.declared) || made != tc.made {
				t.Fatalf("sharedDaemonsIn = %v, %d, want %v, %d", declared, made, tc.declared, tc.made)
			}
		})
	}
}

func TestDaemonStartsInFollowsEveryWayATestReachesABoot(t *testing.T) {
	const header = "package p\n"
	cases := []struct {
		name        string
		files       map[string]string
		wantTests   []string
		wantMethods []string
		wantRenamed []string
	}{
		{
			name:      "a test that starts one directly",
			files:     map[string]string{"a_test.go": header + "func TestA(t *testing.T) { harness.StartDaemon(t, o) }"},
			wantTests: []string{"TestA"},
		},
		{
			name: "a test that starts one through helpers of another file",
			files: map[string]string{
				"a_test.go": header + "func TestA(t *testing.T) { outer(t) }",
				"b_test.go": header + "func outer(t *testing.T) { inner(t) }\nfunc inner(t *testing.T) { harness.StartDaemon(t, o) }",
			},
			wantTests: []string{"TestA"},
		},
		{
			name:      "a test that starts one inside a subtest",
			files:     map[string]string{"a_test.go": header + `func TestA(t *testing.T) { t.Run("x", func(t *testing.T) { harness.StartDaemon(t, o) }) }`},
			wantTests: []string{"TestA"},
		},
		{
			name:      "a test that hands the starting function on",
			files:     map[string]string{"a_test.go": header + "func TestA(t *testing.T) { each(t, boot) }\nfunc each(t *testing.T, f func()) {}\nfunc boot() { harness.StartDaemon(t, o) }"},
			wantTests: []string{"TestA"},
		},
		{
			name:        "a method is reported and never followed",
			files:       map[string]string{"a_test.go": header + "func TestA(t *testing.T) { s.owner(t) }\nfunc (s *shared) owner(t *testing.T) { harness.StartDaemon(t, o) }"},
			wantMethods: []string{"shared.owner"},
		},
		{
			name:        "a method that starts one through a function",
			files:       map[string]string{"a_test.go": header + "func (f *fixture) second() { boot(f.t) }\nfunc boot(t *testing.T) { harness.StartDaemon(t, o) }"},
			wantMethods: []string{"fixture.second"},
		},
		{
			name:      "a test that starts one through a package variable's function",
			files:     map[string]string{"a_test.go": header + "func TestA(t *testing.T) { boot(t) }\nvar boot = func(t *testing.T) { harness.StartDaemon(t, o) }"},
			wantTests: []string{"TestA"},
		},
		{
			name:      "a test over a package table that holds the starting function",
			files:     map[string]string{"a_test.go": header + "func TestA(t *testing.T) { for _, c := range table { c.open(t) } }\nvar table = []row{{open: boot}}\nfunc boot(t *testing.T) { harness.StartDaemon(t, o) }"},
			wantTests: []string{"TestA"},
		},
		{
			name:        "a file that renames the harness",
			files:       map[string]string{"a_test.go": header + "import h \"zettel/daemon/integration/harness\"\nfunc TestA(t *testing.T) { h.StartDaemon(t, o) }"},
			wantRenamed: []string{"a_test.go"},
		},
		{
			name:  "a test that starts none, and a TestMain",
			files: map[string]string{"a_test.go": header + "func TestA(t *testing.T) { newCanonical(t) }\nfunc newCanonical(t *testing.T) {}\nfunc TestMain(m *testing.M) { harness.StartDaemon(m, o) }"},
		},
		{
			name:  "a method named as a starting function is",
			files: map[string]string{"a_test.go": header + "func TestA(t *testing.T) { f.boot() }\nfunc boot(t *testing.T) { harness.StartDaemon(t, o) }"},
		},
		{
			name:  "helpers that name each other and start none",
			files: map[string]string{"a_test.go": header + "func TestA(t *testing.T) { b() }\nfunc b() { c() }\nfunc c() { b() }"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			for name, body := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
			}

			// Act
			got := daemonStartsIn(t, dir)

			// Assert
			if !slices.Equal(got.tests, tc.wantTests) || !slices.Equal(got.methods, tc.wantMethods) || !slices.Equal(got.renamed, tc.wantRenamed) {
				t.Fatalf("daemonStartsIn = %+v, want tests %v, methods %v and renamed %v", got, tc.wantTests, tc.wantMethods, tc.wantRenamed)
			}
		})
	}
}
