package daemonrules

import (
	"testing"
	"time"

	"zettel/logging/logsite/scan"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// daemonLogCalls are the shapes of every dlog call: the four levels, each
// (operation, template, context), and logsite.Msg for a message a helper
// forwards.
var daemonLogCalls = scan.Calls(3, 1, 2, "Debug", "Info", "Warn", "Error")

// TestEveryDaemonLogSiteIsSound scans the source of the daemon, of the shared
// module and of each auxiliary service for every log call, and fails on each
// site docs/developer/logging-contract.md "Log sites" refuses: a template that does not parse
// (a literal brace not doubled), a placeholder the call's own context literal
// does not hold, two calls of one function writing one template, and two sites
// sharing a key. Every fault is listed, not just the first.
func TestEveryDaemonLogSiteIsSound(t *testing.T) {
	// Arrange.
	sourcescan.InPackage(t, daemonRootDir)
	services, err := serviceNames(sourcescan.DaemonRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	// The logger and its context keys are the shared module's (dlog).
	shared := scan.Module{Path: "zettel/shared", Root: "../src/shared"}
	spec := func(module, root string) scan.Spec {
		return scan.Spec{Runtime: "daemon", Module: module, Root: root, Calls: daemonLogCalls, ConstModules: []scan.Module{shared},
			// bin holds the built programs, which are no source and which the
			// test runner lets no suite read.
			Skip: func(dir string) bool { return dir == "bin" }}
	}
	specs := []scan.Spec{spec("zettel/daemon", "."), spec(shared.Path, shared.Root)}
	for _, name := range services {
		specs = append(specs, spec("zettel/services/"+name, serviceDir(name)))
	}

	// Act and Assert.
	started := time.Now()
	sites := scan.RequireAll(t, specs...)
	t.Logf("scanned %d log sites in %s", len(sites), time.Since(started))
}
