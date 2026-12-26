package daemonrules

import (
	"go/ast"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
// daemon/AGENTS.md, "The integration suite's canonical daemon", rules.
var freshDaemonTests = map[string]string{
	"TestTheTakeoversOrphanRecoveryReconcilesItsOpenTurn":                               "its daemon is killed under a joining successor",
	"TestAStaleShimIsReplacedInTheMiddleOfATurn":                                        "it installs a newer shim bundle, a boot option that makes every shim of the daemon stale",
	"TestADeployPushesTheWebappReloadToAStaleWebview":                                   "a daemon runs one deploy at a time, and this one is told to every open webview",
	"TestUpdateShutdownScheduleNowLeavesNoShimBehindEvenAtAPermissionGate":              "it stops its daemon",
	"TestTheDaemonExitsAfterTheInFlightTurnEndsDuringADrainAndNeverInterruptsTheVendor": "it drains its daemon to its exit",
	"TestHandoverTransfersAFreeWorkspaceThroughTheAdoptionRendezvous":                   "its daemon hands over to a successor",
	"TestEveryStandingStreamEndsWithItsEndFrameWhenTheDaemonExits":                      "it stops its daemon with a signal",
	"TestDuringAHandoverOnlyTheServingDaemonIngestsAHeldPrompt":                         "its daemon hands over to a successor",
	"TestALayoutChangeRestartsTheDaemonAndItsReplacementServes":                         "a deploy restarts its daemon",
	"TestAMergeRunningThroughAHandoverResumesInTheSuccessorAndLands":                    "its daemon hands over to a successor in the middle of a merge",
	"TestALandedMergeIsSeenByEveryObserver":                                             "its landing deploys, and a daemon runs one deploy at a time",
	"TestATestsDaemonIsProfiledAndCountedUnderItsTest":                                  "its subject is what the harness wires where a test starts a daemon",
	"TestAProfilingRunKeepsTheProfileOfADaemonItKills":                                  "it kills its daemon",
	"TestAPickedEffortIsStatedToTheNextDaemonsSession":                                  "its daemon shuts down and the next one boots over its state",
	"TestACreatesEffortOutlivesADaemonRestartBeforeItsFirstTurn":                        "its daemon stops and is booted again",
	"TestAnOrdinaryBootMovesARunStoredWithItsOutputInline":                              "its subject is a boot over a file an older build left",
	"TestCrashBootAdoptsARunningShimWithoutASecondSpawn":                                "its daemon is killed and booted again",
	"TestADaemonStandsDownWhenWhatItOwnsOnDiskVanishes":                                 "it removes its daemon's state root",
	"TestTheReaperRemovesALandedIdleWorktreeAndKeepsTheRest":                            "the reaper's schedule is a boot option, and its sweeps cover every repository",
}

// daemonStarts is what a package's test sources say of the daemons they start.
type daemonStarts struct {
	// tests are the top-level tests that start one, directly or through any
	// function of the package they name.
	tests []string
	// methods are the methods that start one, as "Receiver.Name".
	methods []string
}

// daemonStartsIn reads the sources in DIR, tests included. A function counts
// when its body names harness.StartDaemon, or names a package function that
// counts, whether it calls the function or hands it on. A method is reported
// by itself and never followed: what a call through a value reaches is not
// readable from the source alone, so a method may start a daemon only where
// the rule names it.
func daemonStartsIn(t testing.TB, dir string) daemonStarts {
	t.Helper()
	names := map[string][]string{}
	starts := map[string]bool{}
	var out daemonStarts
	sourcescan.EachSourceIn(t, dir, true, func(_ *token.FileSet, file *ast.File) {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var named []string
			direct := false
			// members are the names after a dot: a field or a method, never
			// a function of this package.
			members := map[*ast.Ident]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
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
			if fn.Recv != nil {
				if direct {
					out.methods = append(out.methods, receiverName(fn.Recv.List[0].Type)+"."+fn.Name.Name)
				}
				continue
			}
			names[fn.Name.Name] = named
			starts[fn.Name.Name] = direct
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
		if starts[name] && strings.HasPrefix(name, "Test") && name != "TestMain" {
			out.tests = append(out.tests, name)
		}
	}
	return out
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
}

func TestDaemonStartsInFollowsEveryWayATestReachesABoot(t *testing.T) {
	const header = "package p\n"
	cases := []struct {
		name        string
		files       map[string]string
		wantTests   []string
		wantMethods []string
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
			if !slices.Equal(got.tests, tc.wantTests) || !slices.Equal(got.methods, tc.wantMethods) {
				t.Fatalf("daemonStartsIn = %+v, want tests %v and methods %v", got, tc.wantTests, tc.wantMethods)
			}
		})
	}
}
