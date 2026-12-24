package scans

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/e2e/kit"
)

// THE SEAM FAMILIES, AND WHAT JOINS EACH ONE'S HALVES.
//
// A scenario golden holds what every system does with one vendor scenario,
// and each system's own suite projects it: the shim's writes frames.json, the
// sidecar's converts tree/, and the daemon's draws feed.json from that same
// frames.json. A family is a kind of path those halves meet over
// (meta.json's `seam`).
//
// A family is joined in one of three ways, declared here:
//
//   - It CROSSES a real process boundary: something about it (a process
//     spawned, killed, handed over or written to by another) is in no file a
//     golden can hold. Such a family has at least one e2e step that says
//     `Seam: <family>` in its doc comment.
//   - It is PROJECTED only: everything that passes between the systems is in
//     the golden, so the one file both sides read is the join, and an e2e
//     step would run the same bytes through the same functions again.
//   - It is PINNED: a part of what passes between the systems reaches no
//     projection (feed.json holds the root feed alone, so a footer fact, a
//     topbar fact or a diagnostic is drawn in none), and named tests of each
//     system hold it instead. The check fails a pin whose test does not exist,
//     as it does for a retired step's (retired_test.go).

// familyJoin is how one family's halves are joined: exactly one of its three
// fields says so.
type familyJoin struct {
	// crosses is what crosses a process boundary and no golden holds.
	crosses string
	// projected is what the golden holds that makes a step needless.
	projected string
	// pinned is the tests that hold what no golden projects, of at least two
	// systems, so both sides of it are held.
	pinned []retiredPin
}

// ways is how many of its fields say how the family is joined.
func (f familyJoin) ways() int {
	n := 0
	for _, said := range []bool{f.crosses != "", f.projected != "", len(f.pinned) > 0} {
		if said {
			n++
		}
	}
	return n
}

// pinSystem is the system whose own suite holds the pinned test, or "". The
// sidecar counts here and not in retiredPin.tier: a family is about any two
// systems, a retired step about the shim's half and the daemon's.
func pinSystem(p retiredPin) string {
	if p.flag == "-go" && strings.HasPrefix(p.path, "agent-shim/claude/shim-sidecar") {
		return "sidecar"
	}
	return p.tier()
}

// The suites most pins sit in.
const (
	shimSessionTests = "agent-shim/claude/shim/test/engine/session.test.ts"
	shimUpdateTests  = "agent-shim/claude/shim/test/convert/session-updates.test.ts"
	daemonFooter     = "daemon/internal/resolve/footer"
	daemonTopbar     = "daemon/internal/resolve/topbar"
)

// seamFamilies is every family a golden may name.
var seamFamilies = map[string]familyJoin{
	"answer-path":         {crosses: "an answer given on the page reaches the vendor callback parked in a live shim"},
	"clear-rotation":      {crosses: "a clear at the cold gate starts a new session in a real shim and store"},
	"cold-gate":           {crosses: "a real shim holds a prompt on what a real store says the last session cost"},
	"interrupt-live-tool": {crosses: "an interrupt reaches a tool running in a live shim, across a deploy"},
	"prompt-round-trip":   {crosses: "a prompt sent to the daemon comes back through the shim, the sidecar and the store"},
	"shell-spool":         {crosses: "the vendor's shell writes a spool file the sidecar watches while the daemon serves its growth"},
	"skill":               {crosses: "a skill's tool call and its body reach one card by two planes, the frames and the file"},
	"two-plane-episode":   {crosses: "one episode is told by the live frames and by the transcript, and drawn once"},

	"compaction":       {projected: "the cut, its summary and its token counts are all in the boundary frame"},
	"query-death":      {projected: "the shim's end of a dead query is a frame like any other end"},
	"stream-tool-card": {projected: "a tool's call, growth and result are frames keyed by its call id"},
	"subagent-file":    {projected: "the subagent's transcript is in the tree the sidecar converts"},
	"subagent-frames":  {projected: "the subagent's work arrives as frames naming their parent call"},
	"turn-failure":     {projected: "a failed turn's end is a frame carrying its error"},

	// The cancel is the daemon's act on a live fan, and a golden records a
	// scenario nobody cancels.
	"fan-cancel": {pinned: []retiredPin{
		{"-go", "daemon/internal/workspace", "TestInterruptAllAgentsStopsEveryLiveDetachedItem"},
		{"-vitest", "agent-shim/claude/shim/test/integration/detached.test.ts", "a fan-wide cancel !cancel-all concludes every live item"},
	}},
	// Each side holds the marker against the one vocabulary file.
	"keepalive-marker": {pinned: []retiredPin{
		{"-vitest", "agent-shim/claude/shim/test/engine/keepalive.test.ts", "the keep-alive prompt is exactly the marker and the prompt the sidecar is held to"},
		{"-go", "agent-shim/claude/shim-sidecar/internal/convert", "TestTheShimsKeepalivePromptIsWithheld"},
	}},
	// A session fact is drawn in the footer or the topbar, or in neither.
	"session-footer": {pinned: []retiredPin{
		{"-vitest", shimUpdateTests, "the conversions the proto names carries the vendor's FRACTION as the percent the wire carries"},
		{"-vitest", shimUpdateTests, "the conversions the proto names carries the vendor's SECONDS as the unix millis the wire carries"},
		{"-go", daemonFooter, "TestAnAllowanceIsCarriedAsAFractionAndEpochSeconds"},
		{"-vitest", shimSessionTests, "the turn loop pushes context usage at the turn's end"},
		{"-go", daemonTopbar, "TestTheContextChipCarriesTheVendorsFigure"},
		{"-vitest", shimSessionTests, "mcp server status, pushed at StartSession pushes one mcpServer update per declared server, each its own health arm"},
		{"-go", daemonTopbar, "TestTheMcpPanelRetainsAServerHealth"},
		{"-vitest", shimSessionTests, "the model the vendor answers on folds the vendor's refusal fallback into model_changed"},
		{"-go", daemonTopbar, "TestTheLastModelChangeWins"},
		{"-vitest", shimSessionTests, "fast mode distinguishes a cooldown from off"},
		{"-go", daemonTopbar, "TestAFastModeStatementChangesNoTopbarView"},
	}},
	// A diagnostic opens and clears a workspace fault, which no feed row draws.
	"shim-diagnostics": {pinned: []retiredPin{
		{"-vitest", shimSessionTests, "the converter's own health reports a refused message as a converter_defect fault"},
		{"-go", "daemon/internal/shimclient", "TestFaultKindNamesEveryArm"},
		{"-go", "daemon/internal/turnpath", "TestAnUnhealthyDiagnosticsPushOpensAShimReportedFault"},
		{"-go", "daemon/internal/turnpath", "TestAHealthyDiagnosticsPushRetractsTheStandingShimReportedFault"},
	}},
}

// joinedSeams says, for every family of FAMILIES whose halves are joined, how:
// a crossing family by the e2e steps that wire it, a projected one by its
// golden, a pinned one by its tests. A crossing family no step wires is left
// out.
func joinedSeams(families map[string]familyJoin, wiring map[string][]string) map[string]string {
	joined := map[string]string{}
	for name, f := range families {
		switch {
		case f.projected != "":
			joined[name] = "crosses no process the goldens leave out"
		case len(f.pinned) > 0:
			joined[name] = "is held on each side by the tests seamFamilies pins"
		case len(wiring[name]) > 0:
			joined[name] = "is wired by " + strings.Join(wiring[name], ", ")
		}
	}
	return joined
}

// checkSeamFamilies is check (vii): every golden is whole and in a declared
// family, every declared family is joined in exactly one way and named by some
// golden, every crossing family has an e2e step, every pinned family's tests
// exist in two systems' suites, and every step's family is a crossing one.
func checkSeamFamilies(t errorReporter, families map[string]familyJoin, halves halvesByScenario, wiring map[string][]string, moduleDir string) {
	t.Helper()
	named := map[string]bool{}
	for _, scenario := range kit.SortedKeys(halves) {
		h := halves[scenario]
		var missing []string
		for _, part := range []struct {
			what string
			held bool
		}{{"frames.json", h.shim}, {"tree/", h.tree}, {"feed.json", h.daemon}} {
			if !part.held {
				missing = append(missing, part.what)
			}
		}
		if len(missing) > 0 {
			t.Errorf("the scenario golden %s has no %s, so a system that reads it projects nothing for the scenario", scenario, strings.Join(missing, " and no "))
		}
		if h.seam == "" {
			continue
		}
		named[h.seam] = true
		if _, ok := families[h.seam]; !ok {
			t.Errorf("the scenario golden %s is in the seam family %q, which seamFamilies does not declare: say what crosses a process boundary, why the golden holds it all, or which tests hold each side", scenario, h.seam)
		}
	}
	for _, name := range kit.SortedKeys(families) {
		f := families[name]
		if f.ways() != 1 {
			t.Errorf("the seam family %q must say exactly one of what crosses a process boundary, why its golden holds it all, and which tests hold each side", name)
		}
		systems := map[string]bool{}
		for _, p := range f.pinned {
			if err := pinnedTestExists(moduleDir, p); err != nil {
				t.Errorf("the seam family %q pins %s: %v", name, p, err)
				continue
			}
			systems[pinSystem(p)] = true
		}
		delete(systems, "")
		if len(f.pinned) > 0 && len(systems) < 2 {
			t.Errorf("the seam family %q pins tests of %q alone: both sides are held only by tests of two systems", name, kit.SortedKeys(systems))
		}
		if !named[name] {
			t.Errorf("seamFamilies declares %q, a family no scenario golden is in", name)
		}
		if f.crosses != "" && len(wiring[name]) == 0 {
			t.Errorf("the seam family %q crosses a process boundary (%s) and has no e2e step: the step that wires it says `Seam: %s` in its doc comment", name, f.crosses, name)
		}
	}
	for _, name := range kit.SortedKeys(wiring) {
		if families[name].crosses == "" {
			t.Errorf("%v say `Seam: %s`, which is no family that crosses a process boundary", wiring[name], name)
		}
	}
}

func TestCheckSeamFamiliesNamesEachBrokenJoin(t *testing.T) {
	whole := func(seam string) scenarioHalves {
		return scenarioHalves{shim: true, tree: true, daemon: true, seam: seam}
	}
	module := t.TempDir()
	write := func(path, text string) {
		full := filepath.Join(module, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("agent-shim/claude/shim/test/marker.test.ts", `describe("the marker", () => { it("is written", () => {}); });`)
	write("agent-shim/claude/shim-sidecar/marker_test.go", "package sidecar\n\nimport \"testing\"\n\nfunc TestTheMarkerIsRead(t *testing.T) {}\n")
	shim := retiredPin{"-vitest", "agent-shim/claude/shim/test/marker.test.ts", "the marker is written"}
	sidecar := retiredPin{"-go", "agent-shim/claude/shim-sidecar", "TestTheMarkerIsRead"}
	good := func() (map[string]familyJoin, halvesByScenario, map[string][]string) {
		return map[string]familyJoin{"spool": {crosses: "a file"}, "card": {projected: "frames"}, "marker": {pinned: []retiredPin{shim, sidecar}}},
			halvesByScenario{"a": whole("spool"), "b": whole("card"), "m": whole("marker")},
			map[string][]string{"spool": {"TestX/Y"}}
	}
	tests := []struct {
		name    string
		breakIt func(f map[string]familyJoin, h halvesByScenario, w map[string][]string)
		want    []string
	}{
		{name: "whole goldens in joined families pass"},
		{
			name: "a golden the daemon projects nothing from",
			breakIt: func(_ map[string]familyJoin, h halvesByScenario, _ map[string][]string) {
				h["b"] = scenarioHalves{shim: true, tree: true, seam: "card"}
			},
			want: []string{"golden b has no feed.json,"},
		},
		{
			name: "a golden the sidecar converts nothing from",
			breakIt: func(_ map[string]familyJoin, h halvesByScenario, _ map[string][]string) {
				h["b"] = scenarioHalves{shim: true, daemon: true, seam: "card"}
			},
			want: []string{"golden b has no tree/,"},
		},
		{
			name: "a golden with no frames",
			breakIt: func(_ map[string]familyJoin, h halvesByScenario, _ map[string][]string) {
				h["b"] = scenarioHalves{tree: true, daemon: true, seam: "card"}
			},
			want: []string{"golden b has no frames.json,"},
		},
		{
			name:    "a golden in an undeclared family",
			breakIt: func(_ map[string]familyJoin, h halvesByScenario, _ map[string][]string) { h["c"] = whole("new") },
			want:    []string{`golden c is in the seam family "new"`},
		},
		{
			name:    "a crossing family with no step",
			breakIt: func(_ map[string]familyJoin, _ halvesByScenario, w map[string][]string) { delete(w, "spool") },
			want:    []string{`family "spool" crosses a process boundary (a file) and has no e2e step`},
		},
		{
			name: "a step wiring a family that needs none",
			breakIt: func(_ map[string]familyJoin, _ halvesByScenario, w map[string][]string) {
				w["card"] = []string{"TestX/Z"}
			},
			want: []string{"[TestX/Z] say `Seam: card`"},
		},
		{
			name: "a step wiring an unknown family",
			breakIt: func(_ map[string]familyJoin, _ halvesByScenario, w map[string][]string) {
				w["gone"] = []string{"TestX/Z"}
			},
			want: []string{"[TestX/Z] say `Seam: gone`"},
		},
		{
			name: "a declared family no golden is in",
			breakIt: func(f map[string]familyJoin, _ halvesByScenario, _ map[string][]string) {
				f["old"] = familyJoin{projected: "frames"}
			},
			want: []string{`declares "old", a family no scenario golden is in`},
		},
		{
			name: "a family joined both ways",
			breakIt: func(f map[string]familyJoin, _ halvesByScenario, _ map[string][]string) {
				f["spool"] = familyJoin{crosses: "a file", projected: "frames"}
			},
			want: []string{`family "spool" must say`},
		},
		{
			name: "a family projected and pinned",
			breakIt: func(f map[string]familyJoin, _ halvesByScenario, _ map[string][]string) {
				f["marker"] = familyJoin{projected: "frames", pinned: []retiredPin{shim, sidecar}}
			},
			want: []string{`family "marker" must say`},
		},
		{
			name: "a pinned test that does not exist",
			breakIt: func(f map[string]familyJoin, _ halvesByScenario, _ map[string][]string) {
				f["marker"] = familyJoin{pinned: []retiredPin{shim, sidecar, {"-go", sidecar.path, "TestRenamed"}}}
			},
			want: []string{"declares TestRenamed"},
		},
		{
			name: "pins of one system alone",
			breakIt: func(f map[string]familyJoin, _ halvesByScenario, _ map[string][]string) {
				f["marker"] = familyJoin{pinned: []retiredPin{shim, shim}}
			},
			want: []string{`family "marker" pins tests of ["shim"] alone`},
		},
		{
			name: "a step wiring a pinned family",
			breakIt: func(_ map[string]familyJoin, _ halvesByScenario, w map[string][]string) {
				w["marker"] = []string{"TestX/Z"}
			},
			want: []string{"[TestX/Z] say `Seam: marker`"},
		},
		{
			name:    "a family joined neither way",
			breakIt: func(f map[string]familyJoin, _ halvesByScenario, _ map[string][]string) { f["card"] = familyJoin{} },
			want:    []string{`family "card" must say`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			families, halves, wiring := good()
			if tt.breakIt != nil {
				tt.breakIt(families, halves, wiring)
			}
			got := &errorRecorder{}

			// Act
			checkSeamFamilies(got, families, halves, wiring, module)

			// Assert
			if !slices.EqualFunc(got.errs, tt.want, strings.Contains) {
				t.Fatalf("errors = %q, want one naming each of %q", got.errs, tt.want)
			}
		})
	}
}

func TestJoinedSeamsSaysWhatJoinsEachFamily(t *testing.T) {
	// Arrange
	families := map[string]familyJoin{"spool": {crosses: "a file"}, "gate": {crosses: "a price"}, "card": {projected: "frames"}, "marker": {pinned: []retiredPin{{"-go", "daemon/x", "TestX"}}}}

	// Act
	got := joinedSeams(families, map[string][]string{"spool": {"TestX/Y", "TestX/Z"}})

	// Assert: a crossing family no step wires joins nothing.
	if got["spool"] != "is wired by TestX/Y, TestX/Z" || got["card"] == "" || got["marker"] == "" || got["gate"] != "" || len(got) != 3 {
		t.Fatalf("joined = %q, want the wired, the projected and the pinned family alone", got)
	}
}

func TestAScenarioIsCoveredByItsHalvesOnlyWhenBothArePinnedAndJoined(t *testing.T) {
	joined := map[string]string{"card": "is joined"}
	tests := []struct {
		name string
		half scenarioHalves
		want bool
	}{
		{"both halves in a joined family", scenarioHalves{shim: true, daemon: true, seam: "card"}, true},
		{"no daemon half", scenarioHalves{shim: true, seam: "card"}, false},
		{"no shim half", scenarioHalves{daemon: true, seam: "card"}, false},
		{"an unjoined family", scenarioHalves{shim: true, daemon: true, seam: "gate"}, false},
		{"no family", scenarioHalves{shim: true, daemon: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := scenarioCovered("x", coverage{}, halvesByScenario{"x": tt.half}, joined, nil)

			// Assert
			if got != tt.want {
				t.Fatalf("covered = %v, want %v", got, tt.want)
			}
		})
	}
}
