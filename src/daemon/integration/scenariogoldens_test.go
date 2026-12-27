//go:build integration

package integration

import (
	"path/filepath"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/scenariogolden"
)

// scenarioGoldensDir is the scenario goldens, from this package's directory.
const scenarioGoldensDir = "../../../tests/testdata/scenario-goldens"

// endToEndScenario is the scenario driven through a real daemon: it opens a
// subagent's watch and carries session updates. Every scenario's projection is
// proved in process (internal/scenariogolden, src/daemon/AGENTS.md "Projection
// goldens run in process"); this one proves the seam that projection cannot:
// frames served by a shim process over its socket, routed by the daemon's own
// watcher into its own feed and read back over its API.
const endToEndScenario = "subagent"

// TestScenarioGoldensRouteThroughARealDaemon drives the end-to-end scenario
// through a real daemon and its fake shim process with the same drive loop as
// the in-process projection (scenariogolden.Drive), and compares the root feed
// it draws against the scenario's feed.json. The scenario warns of nothing, so
// the daemon's own sweep fails on any warning it records.
func TestScenarioGoldensRouteThroughARealDaemon(t *testing.T) {
	t.Parallel()
	// Arrange
	path := filepath.Join(scenarioGoldensDir, endToEndScenario, "feed.json")
	want := scenariogolden.ReadFeedGolden(t, path)
	if len(want.Warnings) != 0 {
		t.Fatalf("%s warns of %v; the scenario driven through a real daemon warns of nothing", path, want.Warnings)
	}
	f := newCanonical(t)

	// Act
	got := scenariogolden.Drive(t, &daemonDriver{f: f}, scenarioGoldensDir, endToEndScenario)

	// Assert
	if string(got) != string(want.Rows) {
		t.Fatalf("the daemon's feed for %s differs from its golden %s (rewrite with %s=1 in internal/scenariogolden if the change is intended):\ngot:\n%s\nwant:\n%s",
			endToEndScenario, path, scenariogolden.WriteEnv, got, want.Rows)
	}
}

// daemonDriver serves a scenario through a real daemon: its fake shim process
// pushes each entry, and the daemon's workspace log holds the routing records
// the drive awaits.
type daemonDriver struct{ f *fixture }

// OpenTurn implements scenariogolden.Driver: a SubmitPrompt, which the daemon
// opens on its shim.
func (d *daemonDriver) OpenTurn(t *testing.T, prompt, key string) string {
	t.Helper()
	turn := d.f.submit(prompt, key, conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT).GetSuccess().GetTurn().GetTurn().GetValue()
	d.f.shim.ExpectStartTurn()
	return turn
}

// MainAgent implements scenariogolden.Driver.
func (d *daemonDriver) MainAgent() string { return mainAgent }

// Workspace implements scenariogolden.Driver.
func (d *daemonDriver) Workspace() string { return d.f.ws.GetId() }

// Records implements scenariogolden.Driver: the workspace's daemon log.
func (d *daemonDriver) Records(t *testing.T) []scenariogolden.Record {
	t.Helper()
	var out []scenariogolden.Record
	for _, r := range d.f.d.WorkspaceLog(d.f.ws.GetDir(), "daemon") {
		out = append(out, scenariogolden.Record{Operation: r.Operation, Context: r.Context})
	}
	return out
}

// AwaitRecords implements scenariogolden.Driver.
func (d *daemonDriver) AwaitRecords(t *testing.T, what string, match func(scenariogolden.Record) bool, n int) {
	t.Helper()
	d.f.d.AwaitWorkspaceLogRecordCount(d.f.ws.GetDir(), what, n, func(r harness.LogRecord) bool {
		return match(scenariogolden.Record{Operation: r.Operation, Context: r.Context})
	})
}

// stamp is STAMP as the fake shim's push takes it.
func stamp(s scenariogolden.Stamp) harness.EntryStamp {
	return harness.EntryStamp{Pointer: s.Pointer, Turn: s.Turn, PlaceMs: s.PlaceMs}
}

// PushPrompt implements scenariogolden.Driver.
func (d *daemonDriver) PushPrompt(t *testing.T, agent string, s scenariogolden.Stamp, prompt *conversationv1.AgentPrompt) {
	t.Helper()
	d.f.shim.PushUserPromptStamped(agent, stamp(s), prompt)
}

// PushFrame implements scenariogolden.Driver.
func (d *daemonDriver) PushFrame(t *testing.T, agent string, s scenariogolden.Stamp, frame *conversationv1.AgentFrame) {
	t.Helper()
	d.f.shim.PushAgentFrameStamped(agent, stamp(s), frame)
}

// PushSessionUpdate implements scenariogolden.Driver.
func (d *daemonDriver) PushSessionUpdate(t *testing.T, u *conversationv1.SessionUpdate) {
	t.Helper()
	d.f.shim.PushSessionUpdate(u)
}

// AwaitRow implements scenariogolden.Driver.
func (d *daemonDriver) AwaitRow(t *testing.T, what string, match func(*frontendv1.FeedRow) bool) {
	t.Helper()
	d.f.awaitRowInFeed(nil, what, match)
}

// RootRows implements scenariogolden.Driver.
func (d *daemonDriver) RootRows(t *testing.T) []*frontendv1.FeedRow {
	t.Helper()
	page, _ := d.f.openFeed(nil)
	return page.GetSuccess().GetRows()
}
