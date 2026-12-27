package daemonrules

import (
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// ONLY THE BOOT MAKES THE STATE ROOT. A call that makes missing parents can put
// back a root that vanished under a running daemon (2026-12-26: opening a
// workspace's log did). A directory under the root is made with
// stateroot.MkdirBelow, and a log opened while its program runs with
// logging.OpenRotatingIn. Each call left below makes parents for the reason
// beside it, and none of them runs on a path under the state root while the
// daemon serves.
var parentMakers = map[string]int{
	"cmd/zettel/run.go":                                        1, // the boot
	"../src/services/resources/main.go":                        1, // the kernel-lock directory, not under the root
	"internal/account/transcript.go":                           2, // an account's config directory
	"internal/deploy/install.go":                               2, // the live install targets
	"../src/shared/dlog/runlog.go":                             1, // the run log, opened as its program starts
	"../src/shared/dlog/sink.go":                               1, // the link directory in a workspace's worktree
	"../src/shared/layout/layouttest/layouttest.go":            1, // a test's own checkout tree
	"internal/handovercheck/handovercheck.go":                  4, // a check's own temporary tree
	"../src/services/wifi/internal/hotspotdata/hotspotdata.go": 1, // a command run with no daemon
	"internal/merge/failingtests.go":                           1, // a repository's git directory
	"internal/readyworktrees/filler.go":                        1, // the ready worktrees' home
	"internal/readyworktrees/tree.go":                          1, // the ready worktrees' home
	"internal/runtimemetrics/countledger.go":                   1, // the metrics root
	"../src/shared/sessionlock/api.go":                         2, // the kernel-lock directory, not under the root
	"internal/workspace/createproject.go":                      1, // a new project's directory
	"internal/workspace/open.go":                               1, // a chat thread's directory, in the library
	"internal/workspace/thread.go":                             1, // a chat thread's directory, in the library
	"internal/wsm/handoverprobe.go":                            1, // a probe's own temporary tree
	"internal/wsm/open.go":                                     1, // the boot opens the database
}

// makesParents reports whether N calls something that makes missing parents.
func makesParents(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	return sourcescan.IsSelector(call.Fun, "os", "MkdirAll") ||
		sourcescan.IsSelector(call.Fun, "logging", "OpenRotating") ||
		sourcescan.IsSelector(call.Fun, "logging", "OpenRotatingPair") ||
		sourcescan.IsSelector(call.Fun, "recordlog", "Open")
}

// parentMakingCalls counts FILE's calls that make missing parents.
func parentMakingCalls(file *ast.File) int {
	n := 0
	ast.Inspect(file, func(node ast.Node) bool {
		if makesParents(node) {
			n++
		}
		return true
	})
	return n
}

func TestNothingElseMakesMissingParents(t *testing.T) {
	// Arrange.
	root := sourcescan.DaemonRoot(t)
	got := map[string]int{}

	// Act.
	sourcescan.EachDaemonSource(t, root, nil, func(fset *token.FileSet, file *ast.File) {
		n := parentMakingCalls(file)
		if n == 0 {
			return
		}
		rel, err := filepath.Rel(root, fset.Position(file.Pos()).Filename)
		if err != nil {
			t.Fatal(err)
		}
		got[filepath.ToSlash(rel)] = n
	})

	// Assert.
	if !maps.Equal(got, parentMakers) {
		t.Fatalf("calls that make missing parents, by file:\n got  %v\n want %v\nA path under the state root is made with stateroot.MkdirBelow.", got, parentMakers)
	}
}

func TestTheParentMakingScanCatchesEachCall(t *testing.T) {
	// Arrange.
	offending := sourcescan.File{Name: "offending.go", Source: []byte(`package p
func f() {
	os.MkdirAll(dir, 0o755)
	logging.OpenRotating(path, 0, 0)
	logging.OpenRotatingPair(path, 0, 0)
	recordlog.Open("r", path, nil, nil, nil)
	os.Mkdir(dir, 0o755)
	logging.OpenRotatingIn(path, 0, 0)
}`)}
	file, err := offending.Parse()
	if err != nil {
		t.Fatal(err)
	}

	// Act.
	got := parentMakingCalls(file)

	// Assert.
	if got != 4 {
		t.Fatalf("parentMakingCalls = %d, want 4", got)
	}
}
