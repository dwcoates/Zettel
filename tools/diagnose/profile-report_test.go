package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestSpreadOf(t *testing.T) {
	ms := time.Millisecond
	tests := []struct {
		name string
		ds   []time.Duration
		want spread
	}{
		{"one duration is its own median, 90th percentile and maximum", []time.Duration{7 * ms}, spread{1, 7 * ms, 7 * ms, 7 * ms}},
		{"unsorted durations are sorted before the percentiles are read", []time.Duration{50 * ms, 10 * ms, 40 * ms, 20 * ms, 30 * ms}, spread{5, 30 * ms, 40 * ms, 50 * ms}},
		{"the 90th percentile of ten durations is the ninth", []time.Duration{1 * ms, 2 * ms, 3 * ms, 4 * ms, 5 * ms, 6 * ms, 7 * ms, 8 * ms, 9 * ms, 10 * ms}, spread{10, 5 * ms, 9 * ms, 10 * ms}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ds := append([]time.Duration(nil), tt.ds...)

			// Act
			got := spreadOf(ds)

			// Assert
			if got != tt.want {
				t.Fatalf("spreadOf(%v) = %+v, want %+v", tt.ds, got, tt.want)
			}
		})
	}
}

func TestSpreadOfPanicsOnNoDurations(t *testing.T) {
	defer func() {
		if r := recover(); r != "spreadOf: no durations" {
			t.Fatalf("recovered %v, want the no-durations panic", r)
		}
	}()
	spreadOf(nil)
}

// TestOnlySpreadOfReadsPercentiles keeps every latency table on the one
// helper: a table that sorts and reads its own percentiles fails here.
func TestOnlySpreadOfReadsPercentiles(t *testing.T) {
	// Arrange
	file, err := parser.ParseFile(token.NewFileSet(), "profile-report.go", nil, 0)
	if err != nil {
		t.Fatalf("parse profile-report.go: %v", err)
	}
	callers := map[string]bool{}

	// Act
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "percentile" {
					callers[fn.Name.Name] = true
				}
			}
			return true
		})
	}

	// Assert
	if len(callers) != 1 || !callers["spreadOf"] {
		t.Fatalf("percentile is called from %v, want spreadOf alone", callers)
	}
}

func TestNextForNeverAnswersAnEdgeBeforeItsStart(t *testing.T) {
	// Arrange: a matching record sorted after the start's index, but stamped
	// before the start, then the real edge.
	base := time.Unix(1000, 0)
	match := func(r record) bool { return r.Message == "edge" }
	records := []record{
		{Message: "edge", WorkspaceID: "A", at: base.Add(5 * time.Millisecond)},
		{Message: "edge", WorkspaceID: "A", at: base.Add(10 * time.Millisecond)},
	}

	// Act
	got, ok := nextFor(records, 0, "A", base.Add(7*time.Millisecond), match)

	// Assert
	if !ok || !got.at.Equal(base.Add(10*time.Millisecond)) {
		t.Fatalf("nextFor = %v at %v, want the edge at +10ms", ok, got.at)
	}
}

func TestLoadBudgetsReadsEveryProfileKindFromTheVocabulary(t *testing.T) {
	// Act
	budgets, err := loadBudgets("../../src/proto/vocab/latencies.json")

	// Assert
	if err != nil {
		t.Fatalf("loadBudgets: %v", err)
	}
	if len(budgets) != len(profileKinds) {
		t.Fatalf("budgets = %d, want one per profile kind (%d)", len(budgets), len(profileKinds))
	}
	if b := budgets["switch_repeat"]; b.limit != 100*time.Millisecond || b.name == "" || b.reason == "" {
		t.Fatalf("switch_repeat = %+v, want a 100ms budget with its name and reason", b)
	}
}

func TestLoadBudgetsRefusesAVocabularyMissingAKind(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "latencies.json")
	if err := os.WriteFile(path, []byte(`{"latencies":[{"name":"switch_repeat","threshold_ms":100}]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := loadBudgets(path)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "has no budget for prompt_echo") {
		t.Fatalf("err = %v, want the missing kind named", err)
	}
}

func TestLoadBudgetsRefusesAnUnreadableVocabulary(t *testing.T) {
	// Act
	_, err := loadBudgets(filepath.Join(t.TempDir(), "absent.json"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "read the latency vocabulary") {
		t.Fatalf("err = %v, want the read refused", err)
	}
}

func TestSampleTop(t *testing.T) {
	report := "Call graph:\n    10 Thread_1\n\nTotal number in stack (recursive counted multiple, when >=5):\n\n" +
		"Sort by top of stack, same collapsed (when >= 5):\n" +
		"        mach_msg2_trap  (in libsystem_kernel.dylib)        900\n" +
		"        process_mark_stack  (in Emacs)        80\n" +
		"        exec_byte_code  (in Emacs)        20\n" +
		"\nBinary Images:\n    0x1 Emacs\n"
	tests := []struct {
		name    string
		content string
		n       int
		want    string
		wantErr string
	}{
		{name: "every leaf of the section", content: report, n: 15,
			want: "mach_msg2_trap  (in libsystem_kernel.dylib)        900\nprocess_mark_stack  (in Emacs)        80\nexec_byte_code  (in Emacs)        20\n"},
		{name: "the first n leaves", content: report, n: 2,
			want: "mach_msg2_trap  (in libsystem_kernel.dylib)        900\nprocess_mark_stack  (in Emacs)        80\n"},
		{name: "a report without the section", content: "Call graph:\n    10 Thread_1\n", n: 15,
			wantErr: `has no "Sort by top of stack" section`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "emacs-1.cpu.sample")
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}
			// Act
			got, err := sampleTop(path, tt.n)
			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("sampleTop error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("sampleTop: %v", err)
			}
			if got != tt.want {
				t.Fatalf("sampleTop = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSampleTopRefusesAMissingFile(t *testing.T) {
	// Act
	_, err := sampleTop(filepath.Join(t.TempDir(), "absent.cpu.sample"), 15)
	// Assert
	if err == nil {
		t.Fatal("sampleTop of an absent file answered no error")
	}
}

// unloadedSwitch is the records of one switch whose page was loaded for it,
// each edge MS milliseconds after the key (a page.boot-timing record carries
// its offsets as data, against a time origin of ORIGIN milliseconds after it).
func unloadedSwitch(base time.Time, ws string, originMs float64, offsets map[string]float64) []record {
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	timing := map[string]any{"time_origin_epoch_ms": float64(base.UnixMilli()) + originMs}
	for k, v := range offsets {
		timing[k] = v
	}
	return []record{
		{Runtime: "emacs", Message: "elisp.host.editor-switch ws=" + ws, WorkspaceID: ws, at: at(0)},
		{Runtime: "emacs", Message: "elisp.webhost.show ws=" + ws, WorkspaceID: ws, at: at(20)},
		{Runtime: "emacs", Message: "elisp.panels.webview-on-switch: ws=" + ws + " view=first ", WorkspaceID: ws, at: at(25)},
		{Runtime: "webapp", Operation: "page.host-joined", WorkspaceID: ws, at: at(300)},
		{Runtime: "webapp", Operation: "main.boot", WorkspaceID: ws, at: at(310)},
		{Runtime: "webapp", Operation: "page.boot-timing", WorkspaceID: ws, at: at(311), Context: timing},
		{Runtime: "webapp", Operation: "feed.open-asked", WorkspaceID: ws, at: at(330)},
		{Runtime: "webapp", Operation: "feed.page-placed", WorkspaceID: ws, at: at(400)},
		{Runtime: "webapp", Operation: "feed.page-painted", WorkspaceID: ws, at: at(420)},
	}
}

var healthyBootOffsets = map[string]float64{"fetch_start_ms": 5, "response_end_ms": 40, "last_resource_end_ms": 200}

func TestUnloadedPhaseDurationsSplitsALoadAtTheBrowsersOwnInstants(t *testing.T) {
	// Arrange: the page's time origin is 30ms after the key, so its fetch
	// starts at +35, its document ends at +70 and its last resource at +230.
	records := unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets)

	// Act
	took, incomplete := unloadedPhaseDurations(records)

	// Assert
	want := []time.Duration{20, 15, 35, 160, 70, 10, 20, 70, 20}
	if incomplete != 0 || len(took) != len(want) {
		t.Fatalf("incomplete=%d phases=%d, want 0 and %d", incomplete, len(took), len(want))
	}
	for k, w := range want {
		if len(took[k]) != 1 || took[k][0] != w*time.Millisecond {
			t.Errorf("phase %d (%s) = %v, want %v", k, unloadedPhases[k].name, took[k], w*time.Millisecond)
		}
	}
}

func TestUnloadedPhaseDurationsLeavesOutASwitchMissingAnEdge(t *testing.T) {
	// Arrange: a page that never recorded the frame that painted its rows.
	records := unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets)
	records = records[:len(records)-1]

	// Act
	took, incomplete := unloadedPhaseDurations(records)

	// Assert
	if incomplete != 1 || len(took[0]) != 0 {
		t.Fatalf("incomplete=%d, first phase durations=%v, want 1 and none", incomplete, took[0])
	}
}

func TestUnloadedPhaseDurationsLeavesOutAPhaseThatRunsBackwards(t *testing.T) {
	// Arrange: a resource that ended after the page's first JS ran (a lazy
	// chunk), so the fetch phase would end after the next edge.
	offsets := map[string]float64{"fetch_start_ms": 5, "response_end_ms": 40, "last_resource_end_ms": 400}
	records := unloadedSwitch(time.Unix(2000, 0), "A", 30, offsets)

	// Act
	_, incomplete := unloadedPhaseDurations(records)

	// Assert
	if incomplete != 1 {
		t.Fatalf("incomplete = %d, want the backwards switch counted out", incomplete)
	}
}

func TestUnloadedPhaseDurationsLeavesOutABootTimingWithoutItsOrigin(t *testing.T) {
	// Arrange
	records := unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets)
	delete(records[5].Context, "time_origin_epoch_ms")

	// Act
	_, incomplete := unloadedPhaseDurations(records)

	// Assert
	if incomplete != 1 {
		t.Fatalf("incomplete = %d, want 1", incomplete)
	}
}

// spareSwitch is unloadedSwitch's records when the switch took the spare page:
// its document loaded a minute before the key, and it was given the workspace
// ASSIGNED milliseconds after it.
func spareSwitch(base time.Time, ws string, assignedMs float64) []record {
	const loadedBefore = 60_000
	return unloadedSwitch(base, ws, -loadedBefore, map[string]float64{
		"fetch_start_ms": 5, "response_end_ms": 40, "last_resource_end_ms": 200, "assigned_ms": loadedBefore + assignedMs,
	})
}

func TestSparePhaseDurationsBeginWhereThePageWasGivenItsWorkspace(t *testing.T) {
	// Arrange
	records := spareSwitch(time.Unix(2000, 0), "A", 15)

	// Act
	took, incomplete := sparePhaseDurations(records)

	// Assert
	want := []time.Duration{15, 285, 10, 20, 70, 20}
	if incomplete != 0 || len(took) != len(want) {
		t.Fatalf("incomplete=%d phases=%d, want 0 and %d", incomplete, len(took), len(want))
	}
	for k, w := range want {
		if len(took[k]) != 1 || took[k][0] != w*time.Millisecond {
			t.Errorf("phase %d (%s) = %v, want %v", k, sparePhases[k].name, took[k], w*time.Millisecond)
		}
	}
}

func TestAFirstSwitchIsInOnePhaseTableByWhetherItTookTheSpare(t *testing.T) {
	cases := map[string]struct {
		records         []record
		unloaded, spare int
	}{
		"the page was loaded for it": {unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets), 1, 0},
		"it took the spare":          {spareSwitch(time.Unix(2000, 0), "A", 15), 0, 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			unloaded, unloadedLeftOut := unloadedPhaseDurations(tc.records)
			spare, spareLeftOut := sparePhaseDurations(tc.records)

			// Assert
			if len(unloaded[0]) != tc.unloaded || len(spare[0]) != tc.spare || unloadedLeftOut != 0 || spareLeftOut != 0 {
				t.Fatalf("unloaded=%d (left out %d) spare=%d (left out %d), want %d and %d, none left out",
					len(unloaded[0]), unloadedLeftOut, len(spare[0]), spareLeftOut, tc.unloaded, tc.spare)
			}
		})
	}
}

func TestPairLatenciesTimesASwitchThatTookTheSpareAsBothKinds(t *testing.T) {
	cases := map[string]struct {
		records []record
		want    []string
	}{
		"the page was loaded for it": {unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets), []string{"switch_first"}},
		"it took the spare":          {spareSwitch(time.Unix(2000, 0), "A", 15), []string{"switch_first", "switch_first_spare"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			var kinds []string
			for _, l := range pairLatencies(tc.records) {
				if strings.HasPrefix(l.kind, "switch_") {
					kinds = append(kinds, l.kind)
					if l.took != 420*time.Millisecond {
						t.Errorf("%s took %v, want 420ms", l.kind, l.took)
					}
				}
			}

			// Assert
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("kinds = %v, want %v", kinds, tc.want)
			}
		})
	}
}

func TestShownSwitchPhasesIgnoreAnUnloadedSwitch(t *testing.T) {
	// Arrange
	records := unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets)

	// Act
	took, incomplete := switchPhaseDurations(records)

	// Assert
	if incomplete != 0 || len(took[0]) != 0 {
		t.Fatalf("incomplete=%d first phase=%v, want the unloaded switch not counted at all", incomplete, took[0])
	}
}

func TestPairLatenciesEndsAnUnloadedSwitchAtThePaintedFrame(t *testing.T) {
	// Arrange
	records := unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets)

	// Act
	got := pairLatencies(records)

	// Assert
	var first []latency
	for _, l := range got {
		if l.kind == "switch_first" {
			first = append(first, l)
		}
	}
	if len(first) != 1 || first[0].took != 420*time.Millisecond {
		t.Fatalf("switch_first = %v, want one of 420ms (the painted frame, not the placement at 400ms)", first)
	}
}

func TestPairLatenciesFallsBackToThePlacementWithoutAPaintedFrame(t *testing.T) {
	// Arrange: a page of a build that recorded no painted frame.
	records := unloadedSwitch(time.Unix(2000, 0), "A", 30, healthyBootOffsets)
	records = records[:len(records)-1]

	// Act
	got := pairLatencies(records)

	// Assert
	var first []latency
	for _, l := range got {
		if l.kind == "switch_first" {
			first = append(first, l)
		}
	}
	if len(first) != 1 || first[0].took != 400*time.Millisecond {
		t.Fatalf("switch_first = %v, want one of 400ms", first)
	}
}

// TestReadRecordsLeavesOutCountsOfRepeats holds the report to records that say
// when something happened: a count (src/proto/vocab/log-repeats.json) says only
// when it was written.
func TestReadRecordsLeavesOutCountsOfRepeats(t *testing.T) {
	const count = `"repeats":2,"first_repeat":"2026-12-24T10:00:01Z","last_repeat":"2026-12-24T10:00:02Z"`
	tests := []struct {
		name    string
		context string
		kept    bool
	}{
		{"a record is kept", `{"path":"a"}`, true},
		{"a count is left out", `{"path":"a",` + count + `}`, false},
		{"a record with a field of its own named repeats is kept", `{"repeats":2}`, true},
		{"a record with no context is kept", `null`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "records.jsonl")
			line := `{"timestamp":"2026-12-24T10:01:00Z","runtime":"emacs","message":"m","context":` + tt.context + "}\n"
			if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := readRecords(path)

			// Assert
			if err != nil {
				t.Fatalf("readRecords: %v", err)
			}
			if kept := len(got) == 1; kept != tt.kept {
				t.Fatalf("kept = %v (%d records), want %v", kept, len(got), tt.kept)
			}
		})
	}
}

// TestIsCountReadsTheContractsFields holds the fields to the shared contract.
func TestIsCountReadsTheContractsFields(t *testing.T) {
	// Arrange
	raw, err := os.ReadFile("../../src/proto/vocab/log-repeats.json")
	if err != nil {
		t.Fatal(err)
	}
	var vocab struct {
		CountFields map[string]string `json:"count_fields"`
	}
	if err := json.Unmarshal(raw, &vocab); err != nil {
		t.Fatal(err)
	}
	context := map[string]any{}
	for _, field := range vocab.CountFields {
		context[field] = 1
	}

	// Act / Assert
	if len(context) != 3 || !(record{Context: context}).isCount() {
		t.Fatalf("a record with every count field of the contract (%v) is no count", vocab.CountFields)
	}
	for field := range context {
		partial := map[string]any{}
		for other := range context {
			if other != field {
				partial[other] = 1
			}
		}
		if (record{Context: partial}).isCount() {
			t.Errorf("a record without %s is read as a count", field)
		}
	}
}

// shownSwitch is the records of one switch to a page already shown, STARTED
// being how each of Emacs's names it ("" for an Emacs that named none).
func shownSwitch(at time.Time, ws, started string) []record {
	after := func(ms int) time.Time { return at.Add(time.Duration(ms) * time.Millisecond) }
	field := func(name string) string {
		if started == "" {
			return ""
		}
		return " " + name + "=" + started
	}
	return []record{
		{Runtime: "emacs", Message: "elisp.host.editor-switch ws=" + ws + field("started-ms"), WorkspaceID: ws, at: at},
		{Runtime: "emacs", Message: "elisp.webhost.show ws=" + ws + field("switch-started-ms"), WorkspaceID: ws, at: after(20)},
		{Runtime: "emacs", Message: "elisp.panels.webview-on-switch: ws=" + ws + field("started-ms") + " view=same ", WorkspaceID: ws, at: after(25)},
		{Runtime: "webapp", Operation: "page.switched-to", WorkspaceID: ws, at: after(30)},
		{Runtime: "webapp", Operation: "page.shown-frame", WorkspaceID: ws, at: after(50)},
	}
}

func TestTwoSwitchesToOneWorkspaceArePairedEachWithItsOwn(t *testing.T) {
	base := time.Unix(2000, 0)
	tests := []struct {
		name               string
		first, second      string
		keepOfFirst        int
		wantTook           []time.Duration
		wantUnseen         int
		wantPhases, wantIn int
	}{
		{"both whole", "1", "2", 5, []time.Duration{50, 50}, 0, 2, 0},
		{"an Emacs that names no switch", "", "", 5, []time.Duration{50, 50}, 0, 2, 0},
		{"the first shown nothing", "1", "2", 1, []time.Duration{50}, 1, 1, 0},
		{"the first shown nothing, unnamed, takes the second's", "", "", 1, []time.Duration{150, 50}, 0, 2, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			records := append(shownSwitch(base, "A", tt.first)[:tt.keepOfFirst:tt.keepOfFirst],
				shownSwitch(base.Add(100*time.Millisecond), "A", tt.second)...)

			// Act
			latencies := pairLatencies(records)
			unseen, _ := switchesUnseen(records)
			took, incomplete := switchPhaseDurations(records)

			// Assert
			if len(latencies) != len(tt.wantTook) {
				t.Fatalf("latencies = %v, want %d of them", latencies, len(tt.wantTook))
			}
			for i, want := range tt.wantTook {
				if latencies[i].took != want*time.Millisecond {
					t.Errorf("switch %d took %v, want %v", i, latencies[i].took, want*time.Millisecond)
				}
			}
			if unseen != tt.wantUnseen || len(took[0]) != tt.wantPhases || incomplete != tt.wantIn {
				t.Errorf("unseen=%d phased=%d incomplete=%d, want %d, %d and %d",
					unseen, len(took[0]), incomplete, tt.wantUnseen, tt.wantPhases, tt.wantIn)
			}
		})
	}
}

func TestASwitchIsNotGivenAnothersShow(t *testing.T) {
	// Arrange: the first switch's page was already shown, so it told the webhost
	// nothing, and the second's show comes inside its window.
	base := time.Unix(2000, 0)
	first := shownSwitch(base, "A", "1")
	records := append([]record{first[0], first[2]}, shownSwitch(base.Add(100*time.Millisecond), "A", "2")...)

	// Act
	took, incomplete := switchPhaseDurations(records)

	// Assert
	if incomplete != 1 || len(took[0]) != 1 || took[0][0] != 20*time.Millisecond {
		t.Fatalf("incomplete=%d first phase=%v, want 1 and the second switch's own 20ms", incomplete, took[0])
	}
}

func TestTheReportSaysHowManySwitchesItCouldNotMeasure(t *testing.T) {
	// Arrange: one switch measured, one overtaken before its pass ran.
	base := time.Unix(2000, 0)
	records := append(shownSwitch(base, "B", "1")[:1:1],
		record{Runtime: "emacs", Message: "elisp.panels.switch-activation-superseded ws=B generation=1 newest=2", WorkspaceID: "B", at: base.Add(time.Millisecond)})
	records = append(records, shownSwitch(base.Add(100*time.Millisecond), "A", "2")...)
	var latencies, phases strings.Builder

	// Act
	latencyTable(&latencies, records, map[string]budget{"switch_repeat": {name: "switch", limit: time.Second}})
	switchPhaseTable(&phases, records)

	// Assert
	if want := "1 of 2 switches are in no row above"; !strings.Contains(latencies.String(), want) {
		t.Errorf("the latency table does not say %q:\n%s", want, latencies.String())
	}
	if want := "1 switches are in neither table: no elisp.panels.webview-on-switch record of theirs is in the logs. 1 switch passes were superseded"; !strings.Contains(phases.String(), want) {
		t.Errorf("the phase tables do not say %q:\n%s", want, phases.String())
	}
}

func TestASwitchToAWorkspaceWithNoTabIsCountedApart(t *testing.T) {
	// Arrange: one switch measured, and one Emacs could not name.
	base := time.Unix(2000, 0)
	records := append([]record{{Runtime: "emacs", Message: "elisp.host.editor-switch ws=nil origin=cycle count=1 started-ms=nil", at: base}},
		shownSwitch(base.Add(100*time.Millisecond), "A", "2")...)
	var latencies, phases strings.Builder

	// Act
	latencyTable(&latencies, records, map[string]budget{"switch_repeat": {name: "switch", limit: time.Second}})
	switchPhaseTable(&phases, records)

	// Assert
	if want := "1 more switches went to a workspace this Emacs held no tab for."; !strings.Contains(latencies.String(), want) {
		t.Errorf("the latency table does not say %q:\n%s", want, latencies.String())
	}
	if all := latencies.String() + phases.String(); strings.Contains(all, "missing from the logs") || strings.Contains(all, "in neither table") {
		t.Errorf("a switch nothing could pair is said to have lost its record:\n%s", all)
	}
}

func TestTheReportIsSilentWhenEverySwitchIsMeasured(t *testing.T) {
	// Arrange
	records := shownSwitch(time.Unix(2000, 0), "A", "1")
	var out strings.Builder

	// Act
	latencyTable(&out, records, map[string]budget{"switch_repeat": {name: "switch", limit: time.Second}})
	switchPhaseTable(&out, records)

	// Assert
	if strings.Contains(out.String(), "switches are in") {
		t.Fatalf("a whole session's report speaks of switches left out:\n%s", out.String())
	}
}

func TestTwoToursOfOneLabelAreTwoTours(t *testing.T) {
	// Arrange: the first was cancelled, the second ran two keys.
	base := time.Unix(2000, 0)
	at := func(ms int, message string) record {
		return record{Runtime: "emacs", Message: "profiling.switch-tour-" + message, at: base.Add(time.Duration(ms) * time.Millisecond)}
	}
	records := []record{
		at(0, "started label=t started-ms=1 count=1 interval=1"),
		at(1, "key label=t started-ms=1 key=k remaining=1"),
		at(10, "started label=t started-ms=2 count=1 interval=1"),
		at(11, "key label=t started-ms=2 key=k remaining=1"),
		at(12, "key label=t started-ms=2 key=k remaining=0"),
		at(13, "done label=t started-ms=2 switches=2"),
	}
	var out strings.Builder

	// Act
	switchTourTables(&out, records)

	// Assert
	if got := strings.Count(out.String(), "The tour never recorded its end"); got != 1 {
		t.Errorf("%d tours never ended, want the first alone:\n%s", got, out.String())
	}
	if want := "| 2 | 0 | 0 | 0 | 0 | 0 |"; !strings.Contains(out.String(), want) {
		t.Errorf("the second tour's row is not %q:\n%s", want, out.String())
	}
}

// TestEveryEmacsEdgeIsOneTheContractTellsApart holds the records the report
// reads to the contract's list of them, which Emacs's own test
// (src/emacs/lisp/test-log-repeats.el) drives each of.
func TestEveryEmacsEdgeIsOneTheContractTellsApart(t *testing.T) {
	// Arrange
	raw, err := os.ReadFile("../../src/proto/vocab/log-repeats.json")
	if err != nil {
		t.Fatal(err)
	}
	var vocab struct {
		Paired map[string]string `json:"paired_emacs_records"`
	}
	if err := json.Unmarshal(raw, &vocab); err != nil {
		t.Fatal(err)
	}

	// Act
	var read, listed []string
	for _, first := range emacsEdges {
		read = append(read, strings.TrimSuffix(first, ":"))
	}
	for first := range vocab.Paired {
		listed = append(listed, first)
	}
	sort.Strings(read)
	sort.Strings(listed)

	// Assert
	if !slices.Equal(read, listed) {
		t.Fatalf("the report reads %v\nthe contract lists %v", read, listed)
	}
}
