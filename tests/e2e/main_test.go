// Package e2e is the cross-system end-to-end suite: a real zettel, a
// real shim-store, a real shim-claude-sidecar, and the real TypeScript shim
// (built from source, running its `--fake` offline scripted vendor),
// composed exactly as production wires them. The world every scenario builds
// is kit/stack's; see SPEC.md for the full design and the list of steps.
//
// Nothing here reaches inside any of the four systems. Every assertion an
// area test makes is on what crossed a real wire: the daemon's Connect API
// (zettelv1connect.ZettelClient) and its watch streams, or a
// structured-log record from one of the four processes.
//
// SYNCHRONIZATION IS ALWAYS A REAL SIGNAL — a watch-stream frame, a
// structured-log record, or a change to a file another process writes. There is
// no time.Sleep and no poll anywhere in this package.
package e2e

import (
	"fmt"
	"os"
	"testing"

	"zettel/e2e/kit/stack"
)

// TestMain runs the suite over kit/stack's world (stack.RunSuite): every
// scenario, then the perf phase's final summary block
// (PERF-SPEC.md §D4), which is a no-op in the default build, where the perf
// files are not compiled at all.
func TestMain(m *testing.M) {
	// A test runs in its package's directory (runtime.Caller's file carries
	// no absolute path under -trimpath).
	here, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e: the working directory, which is the e2e package's:", err)
		os.Exit(1)
	}
	os.Exit(stack.RunSuite(m, here, perfReportSummary))
}
