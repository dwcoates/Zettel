// webapplayer_e2e_test.go — WEBAPP-LAYER-SPEC.md.
//
// THE WEBAPP IN THE LOOP: the Go half of the one page this suite mounts. Every
// other file in this package dials the daemon's Connect API directly, one
// layer below the webapp (SPEC.md section B, "Frontends: none"). This one
// hands a World's daemon address to a vitest child process, which mounts the
// REAL webapp in jsdom against it, so the chain under test is
//
//	fake SDK -> real shim -> real store + real sidecar -> real zettel
//	         -> real webapp
//
// ONE PAGE, IN THE ONE STEP THAT HANDS A DAEMON OVER
// (testADeployOverARunningTurnHandsItOverAndEndsNothing, deploy_e2e_test.go).
// The page answers two asks, logs a record, and is carried to the successor:
// the three things only the real page on the real chain has. What a fake
// daemon can show a page is held in the webapp's own suites.
//
// THE LIFECYCLE STAYS IN GO: bring-up in this suite is not "start four
// processes", it is kit/stack's world, whose invariants fail SILENTLY when
// broken (SPEC.md section B). This file adds zero process management on the
// TypeScript side. The rejected alternatives are recorded in
// WEBAPP-LAYER-SPEC.md section A.
package e2e

import (
	"sort"
	"testing"

	"zettel/daemon/integration/harness"
	"zettel/e2e/kit"
	"zettel/e2e/kit/stack"
	workspacev1 "zettel/proto/workspace/v1"
)

// wlPageFile is the layer's one gate file, the page's half of the step.
const wlPageFile = "restart-handover.layer.test.ts"

// The operations the page logs through the daemon's own ClientLog, each
// matched VERBATIM against its counterpart in wlPageFile (PAGE_MOUNTED,
// PLANTED, PAGE_READY); the two sides are documented on each other and move
// together.
const (
	// wlPageMountedOperation says the page is mounted and its streams stand.
	wlPageMountedOperation = "webapp-layer.page-mounted"
	// wlPlantedOperation is the one record the page logs on purpose, which
	// this side joins to the other runtimes' records.
	wlPlantedOperation = "webapp-layer.client-log-round-trip"
	// wlPageReadyOperation says both asks are answered and the page is ready
	// for its daemon's handover. IT IS THE RENDEZVOUS: the daemon may not be
	// replaced before that record exists, or the `transferred` push would have
	// no subscriber to reach.
	wlPageReadyOperation = "webapp-layer.handover.page-ready"
)

// wlPage is the layer's page, mounted by a vitest child on one workspace of a
// world.
type wlPage struct {
	child *stack.WlChild
	// coverage is the child's coverage assignment, nil outside a coverage run.
	coverage []string
}

// wlOpenPage mounts the layer's page on WS and answers it once both of its
// asks are answered and it is ready for its daemon's handover.
func wlOpenPage(t *testing.T, w *stack.World, ws *workspacev1.WorkspaceRef) *wlPage {
	t.Helper()
	npm := stack.WlRequireNPM(t)
	webappDir := stack.WlRequireWebappDeps(t)
	coverage, err := kit.DriverCoverageEnv(harness.CoverageRoot())
	if err != nil {
		t.Fatalf("tests/e2e/webapp-layer: %v", err)
	}
	child, err := stack.WlStartVitest(t, npm, webappDir, wlPageFile, append(stack.WlChildEnv(t, w, ws), coverage...))
	if err != nil {
		t.Fatalf("tests/e2e/webapp-layer: starting the page: %v", err)
	}
	// THE FIRST MARKER WAITS ON THE VITEST CHILD'S OWN BOOT, not on a daemon
	// step: npm, node, vite's transform and collect, then the page's mount.
	w.Daemon.AwaitLogRecordWithin(harness.ClientLogPath(ws), "the page's mounted marker, logged through ClientLog",
		stack.WebappLayerColdMountTimeout,
		func(r harness.LogRecord) bool { return r.Operation == wlPageMountedOperation })
	w.Daemon.AwaitLogRecordWithin(harness.ClientLogPath(ws), "the page's ready marker, once both of its asks were answered",
		stack.WebappLayerAsksTimeout,
		func(r harness.LogRecord) bool { return r.Operation == wlPageReadyOperation })
	return &wlPage{child: child, coverage: coverage}
}

// requirePassed fails t unless the page's own tests, wlPageFile's, all passed.
func (p *wlPage) requirePassed(t *testing.T) {
	t.Helper()
	if err := p.child.WaitFor(stack.WebappLayerHandoverTimeout); err != nil {
		t.Fatalf("tests/e2e/webapp-layer: %s failed: %v", wlPageFile, err)
	}
	if err := kit.RequireDriverReport(p.coverage); err != nil {
		t.Fatalf("tests/e2e/webapp-layer: %v", err)
	}
}

// wlRequireTheRecordJoins is the five-runtime JOIN the logging contract
// promises, asserted where it is real: the record the page logged on purpose
// lands in the daemon's own `webapp.log` carrying the identity that ties it to
// the daemon's records and the shim's for the same session.
//
// `ClientLog` is the console-less client's only evidence path, a page inside
// an xwidget having no console anybody reads. THE ASSERTION IS A JOIN, NOT AN
// ECHO: the identities must be the SAME strings the other runtimes wrote for
// the same session, which is what makes one incident readable across five
// logs.
func wlRequireTheRecordJoins(t *testing.T, w *stack.World, ws *workspacev1.WorkspaceRef) {
	t.Helper()
	planted := w.Daemon.AwaitLogRecord(harness.ClientLogPath(ws), "the page's planted client-log record",
		func(r harness.LogRecord) bool { return r.Operation == wlPlantedOperation })

	if planted.Runtime != "webapp" {
		t.Errorf("the forwarded record's runtime = %q, want webapp: a forwarded record keeps the SENDING runtime's name", planted.Runtime)
	}
	// A FORWARDED RECORD CARRIES NO PID, deliberately: stamping the daemon's
	// would attribute a browser's record to the daemon process.
	if planted.PID != 0 {
		t.Errorf("the forwarded record carries pid %d, want none: the daemon's pid would misattribute a browser's record", planted.PID)
	}
	if planted.ZettelSessionID == "" || planted.ClaudeSessionID == "" {
		t.Fatalf("the forwarded record carries zettel_session_id=%q claude_session_id=%q, want both: without them the record joins to the workspace and no further",
			planted.ZettelSessionID, planted.ClaudeSessionID)
	}
	// THE WORKSPACE ID IS THE DAEMON'S OWN, NOT THE REF'S. ClientLog stamps
	// the routing identity the daemon resolved the record's workspace to
	// (src/shared/dlog/surfaces.go), so it joins to the daemon's records for
	// this workspace rather than echoing the ref.
	daemonRecords := w.Daemon.WorkspaceLog(ws.GetDir(), "daemon")
	wlRequireJoin(t, "the daemon's own records", daemonRecords, "workspace_id", planted.WorkspaceID,
		func(r harness.LogRecord) string { return r.WorkspaceID })
	// The daemon's session-scoped logger binds zettel_session_id
	// (internal/workspace/sessions.go).
	wlRequireJoin(t, "the daemon's own records", daemonRecords, "zettel_session_id", planted.ZettelSessionID,
		func(r harness.LogRecord) string { return r.ZettelSessionID })
	// The shim binds claude_session_id once the vendor names the session: the
	// browser and the process talking to the vendor agree on one conversation.
	wlRequireJoin(t, "the shim's records", w.Daemon.WorkspaceLog(ws.GetDir(), "shim"), "claude_session_id", planted.ClaudeSessionID,
		func(r harness.LogRecord) string { return r.ClaudeSessionID })
}

// wlRequireJoin fails unless some record in `records` carries `want` in the
// field `field` reads, naming what it did see so a mismatch is read here
// rather than diffed by hand out of two log files.
func wlRequireJoin(t *testing.T, whose string, records []harness.LogRecord, field, want string, idOf func(harness.LogRecord) string) {
	t.Helper()
	seen := map[string]bool{}
	for _, r := range records {
		if got := idOf(r); got != "" {
			if got == want {
				return
			}
			seen[got] = true
		}
	}
	values := make([]string, 0, len(seen))
	for v := range seen {
		values = append(values, v)
	}
	sort.Strings(values)
	t.Errorf("the page's %s=%q appears in no record of %s (%d records, ids seen: %v); the webapp record does not join to them",
		field, want, whose, len(records), values)
}
