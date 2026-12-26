package plan

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/history"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/suites"
)

// estimates is a history of estimates alone, with no peaks: every unit is
// bounded as one never measured.
type estimates map[string]float64

func (e estimates) Get(key string) (float64, bool) {
	v, ok := e[key]
	return v, ok
}

func (e estimates) Peak(string) (float64, bool) { return 0, false }

func (e estimates) Longest(prefix string) (float64, bool) {
	longest, known := 0.0, false
	for k, v := range e {
		if strings.HasPrefix(k, prefix) {
			longest, known = max(longest, v), true
		}
	}
	return longest, known
}

// peaked is a history whose keys also have peaks.
type peaked struct {
	estimates
	peaks map[string]float64
}

func (e peaked) Peak(key string) (float64, bool) {
	v, ok := e.peaks[key]
	return v, ok
}

func (e peaked) Longest(prefix string) (float64, bool) {
	longest, known := e.estimates.Longest(prefix)
	for k, v := range e.peaks {
		if strings.HasPrefix(k, prefix) {
			longest, known = max(longest, v), true
		}
	}
	return longest, known
}

// fromSamples is the history one run's measurements leave behind.
func fromSamples(m map[string]history.Sample) peaked {
	e := peaked{estimates: estimates{}, peaks: map[string]float64{}}
	for k, v := range m {
		e.estimates[k], e.peaks[k] = v.Seconds, v.Peak
	}
	return e
}

// secs is a whole number of seconds as a duration.
func secs(v float64) time.Duration { return time.Duration(v * float64(time.Second)) }

func atomic(id, suite string) run.Spec {
	s := run.Spec{Argv: []string{id}}
	s.ID, s.Suite = id, suite
	return s
}

func split(group string, items ...string) suites.Split {
	return suites.Split{
		Group: group, Suite: group, Items: items,
		Chunk: func(id string, items []string) run.Spec {
			s := run.Spec{Argv: append([]string{"chunk"}, items...)}
			s.ID, s.Suite = id, group
			return s
		},
	}
}

func specByID(p Planned) map[string]run.Spec {
	m := map[string]run.Spec{}
	for _, s := range p.Specs {
		m[s.ID] = s
	}
	return m
}

func TestBuildEstimatesAtomicUnits(t *testing.T) {
	tests := []struct {
		name string
		est  estimates
		want map[string]float64
	}{
		{"measured units take their measurement", estimates{UnitKey("a"): 3, UnitKey("b"): 7}, map[string]float64{"a": 3, "b": 7}},
		{"an unmeasured unit is as long as the longest measured one", estimates{UnitKey("a"): 3}, map[string]float64{"a": 3, "b": 3}},
		{"nothing measured is UnknownUnit", estimates{}, map[string]float64{"a": UnknownUnit, "b": UnknownUnit}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := Build(tt.est, []suites.Units{{Atomic: []run.Spec{atomic("a", "s"), atomic("b", "s")}}}, sched.SeatPool(4), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]float64{}
			for id, s := range specByID(p) {
				got[id] = s.Est
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("estimates = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildChunksASplitAndBuildsEachChunksSpec(t *testing.T) {
	// Arrange: four 2s items, a 0.1s overhead, two slots.
	est := estimates{OverheadKey("ert"): 0.1}
	for _, it := range []string{"a", "b", "c", "d"} {
		est[ItemKey("ert", it)] = 2
	}

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{split("ert", "a", "b", "c", "d")}}}, sched.SeatPool(2), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if p.Chunks["ert"] != 2 {
		t.Fatalf("chunks = %v, want ert=2", p.Chunks)
	}
	var all []string
	for _, s := range p.Specs {
		if s.Est != 4.1 {
			t.Errorf("%s estimate = %v, want 4.1", s.ID, s.Est)
		}
		all = append(all, s.Argv[1:]...)
	}
	sort.Strings(all)
	if want := []string{"a", "b", "c", "d"}; !reflect.DeepEqual(all, want) {
		t.Fatalf("items across chunks = %v, want each exactly once", all)
	}
}

func TestBuildStartsEnoughSplitsFromTheirSharedStart(t *testing.T) {
	// Arrange
	prepared := &suites.Prepared{Unit: atomic("s:image", "s"), Chunk: func(id string, items []string) run.Spec {
		s := atomic(id, "s")
		s.Argv = append([]string{"prepared"}, items...)
		return s
	}}
	var splits []suites.Split
	for _, g := range []string{"s/a", "s/b", "s/c"} {
		sp := split(g, "x")
		sp.Prepared = prepared
		splits = append(splits, sp)
	}

	// Act
	p, err := Build(estimates{}, []suites.Units{{Splits: splits}}, sched.SeatPool(2), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	specs := specByID(p)
	if _, ok := specs["s:image"]; !ok {
		t.Fatalf("the plan %v holds no shared start", specs)
	}
	for _, id := range []string{"s/a#00", "s/b#00", "s/c#00"} {
		if s := specs[id]; s.Argv[0] != "prepared" || !slices.Contains(s.Deps, "s:image") {
			t.Errorf("%s runs %v after %v, want it started from s:image", id, s.Argv, s.Deps)
		}
	}
}

func TestBuildGivesEachChunkItsSplitsWidth(t *testing.T) {
	// Arrange
	sp := split("it", "a", "b")
	sp.Slots = 2

	// Act
	p, err := Build(estimates{}, []suites.Units{{Splits: []suites.Split{sp}}}, sched.SeatPool(4), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range p.Specs {
		if s.Width() != 2 {
			t.Fatalf("%s is %d wide, want the split's 2", s.ID, s.Width())
		}
	}
}

func TestBuildCutsASplitIntoItsLeastChunks(t *testing.T) {
	// Arrange: a longer atomic unit sets the run's length, so nothing but the
	// split's own floor cuts it.
	sp := split("it", "a", "b", "c")
	sp.MinChunks = 3
	est := estimates{UnitKey("long"): 100}

	// Act
	p, err := Build(est, []suites.Units{{Atomic: []run.Spec{{Unit: sched.Unit{ID: "long", Suite: "x"}}}, Splits: []suites.Split{sp}}}, sched.SeatPool(4), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Chunks["it"]; got != 3 {
		t.Fatalf("chunks = %d, want the split's least, 3", got)
	}
}

func TestBuildCapsAProvenProcessOverhead(t *testing.T) {
	// Arrange: history attributed a large queueing gap to startup, but this
	// split's provider knows its already-built process starts within one second.
	sp := split("go", "a", "b", "c", "d")
	sp.OverheadCap = 1
	est := estimates{OverheadKey("go"): 100}
	for _, item := range sp.Items {
		est[ItemKey("go", item)] = 10
	}

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{sp}}}, sched.SeatPool(4), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Chunks["go"]; got != 4 {
		t.Fatalf("chunks = %d, want 4 after the one-second overhead cap", got)
	}
	for _, spec := range p.Specs {
		if spec.Est != 11 {
			t.Fatalf("%s estimate = %v, want one 10s item + 1s startup", spec.ID, spec.Est)
		}
	}
}

func TestBuildEstimatesAnUnmeasuredItemAtItsGroupsMean(t *testing.T) {
	// Arrange: two measured items average 3s; "new" is unmeasured; one slot
	// keeps everything in one chunk so its estimate is the sum.
	est := estimates{ItemKey("g", "a"): 2, ItemKey("g", "b"): 4, OverheadKey("g"): 0}

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{split("g", "a", "b", "new")}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Specs[0].Est; got != 9 {
		t.Fatalf("chunk estimate = %v, want 2+4+3", got)
	}
}

func TestBuildEstimatesAnUnmeasuredGroupAtItsSuitesMean(t *testing.T) {
	// Arrange: package "old" of suite "s" is measured at 0.5s a test; package
	// "new" of the same suite was never run.
	est := estimates{ItemKey("s:old", "a"): 0.5, OverheadKey("s:new"): 0}
	old, fresh := split("s:old", "a"), split("s:new", "x", "y")
	old.Suite, fresh.Suite = "s", "s"

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{old, fresh}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := specByID(p)["s:new#00"].Est; got != 1.0 {
		t.Fatalf("new package estimate = %v, want 2 x the suite's 0.5s", got)
	}
}

func TestBuildWithNothingMeasuredUsesTheUnknownItemAndOverhead(t *testing.T) {
	// Act
	p, err := Build(estimates{}, []suites.Units{{Splits: []suites.Split{split("g", "a", "b")}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.Specs[0].Est, 2*UnknownItem+UnknownOverhead; got != want {
		t.Fatalf("chunk estimate = %v, want %v", got, want)
	}
}

func TestChunkOf(t *testing.T) {
	tests := []struct {
		id        string
		wantGroup string
		wantIdx   int
		wantOK    bool
	}{
		{"ert#03", "ert", 3, true},
		{"daemon:internal/x", "", 0, false},
		{"weird#x", "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			// Act
			g, i, ok := chunkOf(tt.id)

			// Assert
			if g != tt.wantGroup || i != tt.wantIdx || ok != tt.wantOK {
				t.Fatalf("chunkOf = %q, %d, %v", g, i, ok)
			}
		})
	}
}

func result(id string, outcome run.Outcome, wall float64, items map[string]float64) run.Result {
	s := run.Spec{}
	s.ID = id
	start := time.Unix(0, 0)
	return run.Result{Spec: s, Outcome: outcome, Start: start, End: start.Add(time.Duration(wall * float64(time.Second))), Items: items}
}

func TestMeasurements(t *testing.T) {
	// Arrange
	results := []run.Result{
		result("daemon:x", run.Passed, 5, nil),
		result("ert#00", run.Passed, 10, map[string]float64{"a.el": 3, "b.el": 5}),
		result("ert#01", run.Passed, 6, map[string]float64{"c.el": 2}),
		result("broken", run.Failed, 99, nil),
		result("ert#02", run.Failed, 99, map[string]float64{"d.el": 1}),
	}

	// Act
	got := Measurements(results)

	// Assert
	want := map[string]history.Sample{
		UnitKey("daemon:x"):    {Seconds: 5, Peak: 5},
		ItemKey("ert", "a.el"): {Seconds: 3, Peak: 3},
		ItemKey("ert", "b.el"): {Seconds: 5, Peak: 5},
		ItemKey("ert", "c.el"): {Seconds: 2, Peak: 2},
		// (10-8 + 6-2) / 2 chunks, and the larger of the two
		OverheadKey("ert"): {Seconds: 3, Peak: 4},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Measurements = %v, want %v", got, want)
	}
}

func TestBuildCostsAnOverlappedChunkAtItsSpanAndBoundsItAtItsSum(t *testing.T) {
	// Arrange
	est := peaked{
		estimates: estimates{OverheadKey("g"): 1, ItemKey("g", "a"): 8, ItemKey("g", "b"): 8, ItemKey("g", "c"): 8, ItemKey("g", "d"): 8},
		peaks:     map[string]float64{OverheadKey("g"): 2, ItemKey("g", "a"): 12, ItemKey("g", "b"): 12, ItemKey("g", "c"): 12, ItemKey("g", "d"): 12},
	}
	sp := split("g", "a", "b", "c", "d")
	sp.Overlap = 4

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{sp}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	s := specByID(p)["g#00"]
	if s.Est != 9 || s.Expected != secs(50) {
		t.Fatalf("est %v, expected %v; want the span's 9, and the 50s its tests take when none of them overlaps", s.Est, s.Expected)
	}
}

func TestBuildBoundsAnUnmeasuredOverlappedChunkAtItsSerialTime(t *testing.T) {
	// Arrange: four tests of 100s that may overlap, one of them never peaked,
	// so the chunk is unmeasured. Its span is 101s; one after another they take
	// 401s, longer than any unit the host has measured.
	est := peaked{
		estimates: estimates{OverheadKey("g"): 1, ItemKey("g", "a"): 100, ItemKey("g", "b"): 100, ItemKey("g", "c"): 100, ItemKey("g", "d"): 100},
		peaks:     map[string]float64{OverheadKey("g"): 1, ItemKey("g", "a"): 100, ItemKey("g", "b"): 100, ItemKey("g", "c"): 100},
	}
	sp := split("g", "a", "b", "c", "d")
	sp.Overlap = 4

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{sp}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	s := specByID(p)["g#00"]
	if s.Est != 101 || s.Expected != secs(401) {
		t.Fatalf("est %v, expected %v; want the span's 101, and the 401s its tests take when none of them overlaps", s.Est, s.Expected)
	}
}

func TestHistoryKey(t *testing.T) {
	tests := []struct {
		name     string
		packages int
		want     string
	}{
		{"a unit that covers no packages keeps its unit key", 0, UnitKey("m:build")},
		{"a build of one package", 1, UnitKey("m:build") + " packages<2"},
		{"the last size of a power of two", 255, UnitKey("m:build") + " packages<256"},
		{"the first of the next", 256, UnitKey("m:build") + " packages<512"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := atomic("m:build", "m")
			s.Packages = tt.packages

			// Act
			got := HistoryKey(s)

			// Assert
			if got != tt.want {
				t.Fatalf("HistoryKey = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildEstimatesAModuleBuildByItsSize(t *testing.T) {
	// Arrange: the module's build was measured whole, then over one package.
	whole, one := atomic("m:build", "m"), atomic("m:build", "m")
	whole.Packages, one.Packages = 270, 1
	est := estimates{HistoryKey(whole): 90, HistoryKey(one): 2, UnitKey("m:build"): 10}
	tests := []struct {
		name     string
		packages int
		want     float64
	}{
		{"the whole module", 280, 90},
		{"one package", 1, 2},
		{"a size never measured takes the unit's time over every size", 20, 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := atomic("m:build", "m")
			s.Packages = tt.packages

			// Act
			p, err := Build(est, []suites.Units{{Atomic: []run.Spec{s}}}, sched.SeatPool(1), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := specByID(p)["m:build"].Est; got != tt.want {
				t.Fatalf("est = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildBoundsAModuleBuildAtTheLargestPeakOfAnySize(t *testing.T) {
	// Arrange: nine packages were measured warm, the whole module cold.
	nine := atomic("m:build", "m")
	nine.Packages = 9
	est := peaked{
		estimates: estimates{HistoryKey(nine): 3, UnitKey("m:build"): 10, UnitKey("long"): 200},
		peaks:     map[string]float64{HistoryKey(nine): 3, UnitKey("m:build"): 72},
	}
	one := atomic("warm:build", "m")
	one.Packages = 1
	est.estimates[HistoryKey(one)], est.peaks[HistoryKey(one)], est.peaks[UnitKey("warm:build")] = 2, 2, 4
	tests := []struct {
		name     string
		id       string
		packages int
		want     time.Duration
	}{
		{"a measured size holds a cold build", "m:build", 9, secs(72)},
		{"a size never measured is bounded as an unmeasured unit", "m:build", 100, secs(200)},
		{"a size whose every peak has decayed to warm builds still holds a cold one", "warm:build", 1, secs(UnknownUnit)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := atomic(tt.id, "m")
			s.Packages = tt.packages

			// Act
			p, err := Build(est, []suites.Units{{Atomic: []run.Spec{s}}}, sched.SeatPool(1), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := specByID(p)[tt.id].Expected; got != tt.want {
				t.Fatalf("expected = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMeasurementsRecordAModuleBuildUnderItsSizeAndItsUnit(t *testing.T) {
	// Arrange
	r := result("m:build", run.Passed, 90, nil)
	r.Spec.Packages = 270

	// Act
	got := Measurements([]run.Result{r})

	// Assert
	want := map[string]history.Sample{
		HistoryKey(r.Spec): {Seconds: 90, Peak: 90},
		UnitKey("m:build"): {Seconds: 90, Peak: 90},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Measurements = %v, want %v", got, want)
	}
}

func TestBuildCostsEachUnitInCoresByItsOwnHistory(t *testing.T) {
	// Arrange: the heavy unit and the group's chunks were measured, the new
	// unit never was.
	heavy, fresh := atomic("heavy", "s"), atomic("fresh", "s")
	heavy.Slots, fresh.Slots = 2, 2
	est := estimates{CoresKey("heavy"): 6.1, CoresKey("g#00"): 1.3}

	// Act
	p, err := Build(est, []suites.Units{{Atomic: []run.Spec{heavy, fresh}, Splits: []suites.Split{split("g", "i", "j")}}}, sched.SeatPool(4), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	got := specByID(p)
	if got["heavy"].Cores != 6.1 {
		t.Fatalf("heavy costs %v cores; want its history's 6.1", got["heavy"].Cores)
	}
	if got["fresh"].Cores != 2*cores.DefaultCoresPerSlot {
		t.Fatalf("fresh costs %v cores; want the default for its two slots", got["fresh"].Cores)
	}
	for id, s := range got {
		if strings.HasPrefix(id, "g#") && s.Cores != 1.3 {
			t.Fatalf("chunk %s costs %v cores; want its group's 1.3", id, s.Cores)
		}
	}
}

func TestMeasurementsRecordTheCoresAUnitUsed(t *testing.T) {
	// Arrange
	inGroupOfTwo := func(r run.Result) run.Result {
		r.Spec.GroupItems = 2
		return r
	}
	results := []run.Result{
		withCPU(result("heavy", run.Passed, 10, nil), 61),
		inGroupOfTwo(withCPU(result("g#00", run.Passed, 4, map[string]float64{"i": 3}), 4)),
		inGroupOfTwo(withCPU(result("g#01", run.Passed, 2, map[string]float64{"j": 1}), 4)),
		withCPU(result("brief", run.Passed, 0.5, nil), 1),
		withCPU(result("failed", run.Failed, 10, nil), 30),
	}

	// Act
	got := Measurements(results)

	// Assert: a unit's own, a brief one's too, a group's chunks' CPU over their
	// wall and the largest of them, and none for a failed one.
	if got[CoresKey("heavy")] != (history.Sample{Seconds: 6.1, Peak: 6.1}) {
		t.Fatalf("heavy's cores = %+v; want 6.1", got[CoresKey("heavy")])
	}
	if got[CoresKey("g#07")] != (history.Sample{Seconds: 8.0 / 6, Peak: 2}) {
		t.Fatalf("g's cores = %+v; want 8 CPU-seconds over 6 of wall and the peak 2", got[CoresKey("g#07")])
	}
	if got[CoresKey("brief")] != (history.Sample{Seconds: 2, Peak: 2}) {
		t.Fatalf("brief's cores = %+v; want 2", got[CoresKey("brief")])
	}
	if _, ok := got[CoresKey("failed")]; ok {
		t.Fatal("a failed unit had its cores recorded")
	}
}

// items is n item names.
func items(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("i%03d", i)
	}
	return out
}

// chunkOfGroup is a chunk of a group that runs groupItems items in its run.
func chunkOfGroup(id string, groupItems int) run.Spec {
	s := atomic(id, "g")
	s.GroupItems = groupItems
	return s
}

// moduleUnit is a module's build or vet unit over packages.
func moduleUnit(id string, packages int) run.Spec {
	s := atomic(id, "m")
	s.Packages = packages
	return s
}

// ranAt is spec s having ended with outcome after wall seconds, on average on
// used cores.
func ranAt(s run.Spec, outcome run.Outcome, wall, used float64) run.Result {
	r := result(s.ID, outcome, wall, nil)
	r.Spec, r.Usage.CPU = s, used*wall
	return r
}

// withCPU is r having used cpu seconds of it.
func withCPU(r run.Result, cpu float64) run.Result {
	r.Usage.CPU = cpu
	return r
}

func TestSizedCoresKey(t *testing.T) {
	tests := []struct {
		name string
		spec run.Spec
		want string
	}{
		{"a unit with no size keeps its cores key", atomic("u", "s"), "cores:u"},
		{"a chunk of a group of one item", chunkOfGroup("g#00", 1), "cores:g items<2"},
		{"a chunk of a group of the last size of a power of two", chunkOfGroup("g#00", 255), "cores:g items<256"},
		{"a chunk of a group of the first of the next", chunkOfGroup("g#00", 256), "cores:g items<512"},
		{"another chunk of that group", chunkOfGroup("g#07", 256), "cores:g items<512"},
		{"a build of one package", moduleUnit("m:build", 1), "cores:m:build packages<2"},
		{"a build of a whole module", moduleUnit("m:build", 270), "cores:m:build packages<512"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := SizedCoresKey(tt.spec)

			// Assert
			if got != tt.want {
				t.Fatalf("SizedCoresKey = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildCostsAUnitInCoresAtTheSizeItRunsAt(t *testing.T) {
	group := func(n int) suites.Units { return suites.Units{Splits: []suites.Split{split("g", items(n)...)}} }
	build := func(n int) suites.Units {
		return suites.Units{Atomic: []run.Spec{moduleUnit("m:build", n)}}
	}
	thread := split("sc", items(1)...)
	thread.OneThread = true
	oneThread := suites.Units{Splits: []suites.Split{thread}}
	est := estimates{
		SizedCoresKey(chunkOfGroup("g#00", 200)): 4.1, SizedCoresKey(chunkOfGroup("g#00", 2)): 1.3, CoresKey("g#00"): 1.4,
		SizedCoresKey(moduleUnit("m:build", 270)): 1.9, SizedCoresKey(moduleUnit("m:build", 2)): 1.1, CoresKey("m:build"): 1.2,
	}
	tests := []struct {
		name         string
		est          estimates
		units        suites.Units
		want         float64
		wantMeasured bool
	}{
		{"a whole group", est, group(200), 4.1, true},
		{"two of its items", est, group(2), 1.3, true},
		{"a whole group whose size was never measured", est, group(20), 1.4, true},
		{"a whole group measured at its size alone", estimates{SizedCoresKey(chunkOfGroup("g#00", 200)): 4.1}, group(200), 4.1, true},
		{"a group measured at another size alone", estimates{SizedCoresKey(chunkOfGroup("g#00", 200)): 4.1}, group(2), cores.DefaultCoresPerSlot, false},
		{"a build of many packages", est, build(270), 1.9, true},
		{"a build of few", est, build(2), 1.1, true},
		{"a build of a size never measured", est, build(20), 1.2, true},
		{"one thread never measured", estimates{}, oneThread, 1, false},
		{"one thread measured", estimates{CoresKey("sc#00"): 1.2}, oneThread, 1.2, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := Build(tt.est, []suites.Units{tt.units}, sched.SeatPool(4), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Specs) == 0 {
				t.Fatal("no unit was planned")
			}
			for _, s := range p.Specs {
				if s.Cores != tt.want || s.CoresMeasured != tt.wantMeasured {
					t.Fatalf("%s costs %v cores (measured: %v), want %v (%v)", s.ID, s.Cores, s.CoresMeasured, tt.want, tt.wantMeasured)
				}
			}
		})
	}
}

func TestBuildCostsAUnitUnderASecond(t *testing.T) {
	check := atomic("p:vet", "s")
	wide := atomic("p:vet", "s")
	wide.Slots = 2
	group, thread := split("g", "i"), split("g", "i")
	thread.OneThread = true
	atomicUnits := func(s run.Spec) suites.Units { return suites.Units{Atomic: []run.Spec{s}} }
	chunks := func(sp suites.Split) suites.Units { return suites.Units{Splits: []suites.Split{sp}} }
	// What a history from before such units had their cores kept says of them.
	timesAlone := `{"version": 1, "entries": {
		"unit:p:vet": {"seconds": 0.02, "samples": 9, "peak": 0.03},
		"item:g:i": {"seconds": 0.01, "samples": 9, "peak": 0.02},
		"overhead:g": {"seconds": 0.01, "samples": 9, "peak": 0.02}}}`
	nothing := `{"version": 1, "entries": {}}`
	tests := []struct {
		name  string
		hist  string
		units suites.Units
		// ran is recorded in the history before the plan.
		ran          []run.Result
		want         float64
		wantMeasured bool
	}{
		{"never run takes the default", nothing, atomicUnits(check), nil, cores.DefaultCoresPerSlot, false},
		{"never run, of two slots, takes it for each", nothing, atomicUnits(wide), nil, 2 * cores.DefaultCoresPerSlot, false},
		{"never run, one thread, takes one core", nothing, chunks(thread), nil, 1, false},
		{"timed by an old history without its cores takes the default", timesAlone, atomicUnits(check), nil, cores.DefaultCoresPerSlot, false},
		{"a chunk so timed", timesAlone, chunks(group), nil, cores.DefaultCoresPerSlot, false},
		{"one thread so timed takes one core", timesAlone, chunks(thread), nil, 1, false},
		{"run once on an old history takes what it used", timesAlone, atomicUnits(check),
			[]run.Result{ranAt(check, run.Passed, 0.02, 0.875)}, 0.875, true},
		{"a chunk run once takes what it used", timesAlone, chunks(group),
			[]run.Result{ranAt(chunkOfGroup("g#00", 1), run.Passed, 0.02, 0.875)}, 0.875, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "history.json")
			if err := os.WriteFile(path, []byte(tt.hist), 0o600); err != nil {
				t.Fatal(err)
			}
			hist, err := history.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if tt.ran != nil {
				if err := hist.Record(Measurements(tt.ran)); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			p, err := Build(hist, []suites.Units{tt.units}, sched.CoreBudget(6), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Specs) != 1 {
				t.Fatalf("planned %d units, want 1", len(p.Specs))
			}
			if s := p.Specs[0]; math.Abs(s.Cores-tt.want) > 1e-9 || s.CoresMeasured != tt.wantMeasured {
				t.Fatalf("%s costs %v cores (measured: %v), want %v (%v)", s.ID, s.Cores, s.CoresMeasured, tt.want, tt.wantMeasured)
			}
		})
	}
}

// Most of the 1,100 units that a run on 6 cores left for its last 25s took about
// 20ms and were costed the default 2.0 cores for 0.9 (2026-12-26): only three fit
// at a time, and none beside the longer units that left a core or two.
func TestShortUnitsRunInTheGapsLongOnesLeave(t *testing.T) {
	// Arrange: five units of 10s on a core each leave one core of six, and 400 of
	// 20ms take 8s of it one after another.
	var specs []run.Spec
	var ran []run.Result
	for i := range 5 {
		s := atomic(fmt.Sprintf("long%d", i), "s")
		specs, ran = append(specs, s), append(ran, ranAt(s, run.Passed, 10, 1))
	}
	for i := range 400 {
		s := atomic(fmt.Sprintf("p%03d:vet", i), "s")
		specs, ran = append(specs, s), append(ran, ranAt(s, run.Passed, 0.02, 0.9))
	}
	measured := fromSamples(Measurements(ran))
	atTheDefault := measured
	atTheDefault.estimates = maps.Clone(measured.estimates)
	maps.DeleteFunc(atTheDefault.estimates, func(key string, _ float64) bool { return strings.HasPrefix(key, "cores:p") })
	units := []suites.Units{{Atomic: specs}}

	// Act
	p, err := Build(measured, units, sched.CoreBudget(6), false)
	tailed, tailedErr := Build(atTheDefault, units, sched.CoreBudget(6), false)

	// Assert
	if err != nil || tailedErr != nil {
		t.Fatal(err, tailedErr)
	}
	if math.Abs(p.Makespan-10) > 1e-6 {
		t.Fatalf("the run is planned at %vs, want the long units' own 10", p.Makespan)
	}
	if tailed.Makespan < 12 {
		t.Fatalf("with the short units at the default the run is planned at %vs, want a tail of over 2s after the long units, or this case proves nothing", tailed.Makespan)
	}
}

func TestOneSizesRunsLeaveAnothersCoresAlone(t *testing.T) {
	small := Measurements([]run.Result{
		ranAt(chunkOfGroup("g#00", 2), run.Passed, 2, 1.3),
		ranAt(moduleUnit("m:build", 1), run.Passed, 2, 1.1),
	})
	tests := []struct {
		name  string
		later map[string]history.Sample
	}{
		{"runs of two tests, and builds of one package", small},
		{"runs of an older branch, which knows no sizes", map[string]history.Sample{
			CoresKey("g#00"):    {Seconds: 1.3, Peak: 1.3},
			CoresKey("m:build"): {Seconds: 1.1, Peak: 1.1},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the whole group and module ran once, then six other runs.
			hist, err := history.Load(filepath.Join(t.TempDir(), "history.json"))
			if err != nil {
				t.Fatal(err)
			}
			whole := Measurements([]run.Result{
				ranAt(chunkOfGroup("g#00", 200), run.Passed, 14, 4),
				ranAt(moduleUnit("m:build", 270), run.Passed, 80, 2),
			})
			for _, m := range append([]map[string]history.Sample{whole}, slices.Repeat([]map[string]history.Sample{tt.later}, 6)...) {
				if err := hist.Record(m); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			p, err := Build(hist, []suites.Units{{
				Atomic: []run.Spec{moduleUnit("m:build", 270)}, Splits: []suites.Split{split("g", items(200)...)},
			}}, sched.SeatPool(4), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := specByID(p)
			if got["g#00"].Cores != 4 || got["m:build"].Cores != 2 {
				t.Fatalf("the whole group costs %v cores and the whole build %v; want the 4 and 2 they used", got["g#00"].Cores, got["m:build"].Cores)
			}
		})
	}
}

func TestBuildKeepsAGroupsCoresUnderOneKeyHoweverItIsCut(t *testing.T) {
	want := SizedCoresKey(chunkOfGroup("g#00", 6))
	for _, chunks := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d chunks", chunks), func(t *testing.T) {
			// Arrange: a seat for each chunk, and no fewer chunks than seats.
			sp := split("g", items(6)...)
			sp.MinChunks = chunks

			// Act
			p, err := Build(estimates{}, []suites.Units{{Splits: []suites.Split{sp}}}, sched.SeatPool(chunks), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Specs) != chunks {
				t.Fatalf("the group was cut into %d chunks, want %d", len(p.Specs), chunks)
			}
			for _, s := range p.Specs {
				if got := SizedCoresKey(s); got != want {
					t.Fatalf("%s's cores are kept under %q, want %q", s.ID, got, want)
				}
			}
		})
	}
}

func TestMeasurementsRecordCoresUnderTheSizeAndTheUnit(t *testing.T) {
	sample := func(mean, peak float64) history.Sample { return history.Sample{Seconds: mean, Peak: peak} }
	tests := []struct {
		name    string
		results []run.Result
		want    map[string]history.Sample
	}{
		{"a group's chunks, weighed by how long each ran, and the largest", []run.Result{
			ranAt(chunkOfGroup("g#00", 200), run.Passed, 6, 1), ranAt(chunkOfGroup("g#01", 200), run.Passed, 2, 2),
		}, map[string]history.Sample{"cores:g items<256": sample(1.25, 2), "cores:g": sample(1.25, 2)}},
		{"a short chunk, hardly moving a long one's", []run.Result{
			ranAt(chunkOfGroup("g#00", 200), run.Passed, 32, 4), ranAt(chunkOfGroup("g#01", 200), run.Passed, 0.0625, 0.5),
		}, map[string]history.Sample{"cores:g items<256": sample(128.03125/32.0625, 4), "cores:g": sample(128.03125/32.0625, 4)}},
		{"a module's build", []run.Result{ranAt(moduleUnit("m:build", 270), run.Passed, 80, 2)},
			map[string]history.Sample{"cores:m:build packages<512": sample(2, 2), "cores:m:build": sample(2, 2)}},
		{"a unit with no size, under its own key alone", []run.Result{ranAt(atomic("u", "s"), run.Passed, 10, 3)},
			map[string]history.Sample{"cores:u": sample(3, 3)}},
		{"a unit of 16ms", []run.Result{ranAt(atomic("p:vet", "s"), run.Passed, 1.0/64, 0.875)},
			map[string]history.Sample{"cores:p:vet": sample(0.875, 0.875)}},
		{"a unit whose CPU reads zero, nothing", []run.Result{ranAt(atomic("u", "s"), run.Passed, 0.02, 0)}, map[string]history.Sample{}},
		{"a unit whose wall reads zero, nothing", []run.Result{withCPU(ranAt(atomic("u", "s"), run.Passed, 0, 0), 0.01)}, map[string]history.Sample{}},
		{"a failed one, nothing", []run.Result{
			ranAt(chunkOfGroup("g#00", 2), run.Failed, 10, 2), ranAt(moduleUnit("m:build", 1), run.Failed, 10, 2),
		}, map[string]history.Sample{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Measurements(tt.results)

			// Assert
			for key := range got {
				if !strings.HasPrefix(key, "cores:") {
					delete(got, key)
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("cores recorded = %v, want %v", got, tt.want)
			}
		})
	}
}

// The mean of equal chunks can round to above each of them, and a history
// refuses a sample whose peak is below its mean, and the whole run's with it.
func TestARunOfEqualChunksIsRecorded(t *testing.T) {
	tests := []struct {
		name      string
		key       string
		wall, cpu float64
	}{
		{"their cores", CoresKey("g#00"), 0.7, 0.1},
		{"their overheads", OverheadKey("g"), 0.1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			hist, err := history.Load(filepath.Join(t.TempDir(), "history.json"))
			if err != nil {
				t.Fatal(err)
			}
			var results []run.Result
			for i := range 3 {
				results = append(results, withCPU(ranAt(chunkOfGroup(sched.ChunkID("g", i), 3), run.Passed, tt.wall, 0), tt.cpu))
			}

			// Act
			m := Measurements(results)

			// Assert
			if one := Measurements(results[:1])[tt.key].Seconds; m[tt.key].Seconds <= one {
				t.Fatalf("the mean %v does not round to above each chunk's own %v, so this case proves nothing", m[tt.key].Seconds, one)
			}
			if err := hist.Record(m); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMeasurementsPanicOnAChunkWithoutItsGroupsSize(t *testing.T) {
	// Arrange: Build sets the size on every chunk, so one without it is a bug.
	r := ranAt(chunkOfGroup("g#00", 0), run.Passed, 10, 2)
	defer func() {
		// Assert
		if got := fmt.Sprint(recover()); !strings.Contains(got, "chunk g#00 ran with GroupItems 0") {
			t.Fatalf("panic = %q, want it to name the chunk and its missing size", got)
		}
	}()

	// Act
	Measurements([]run.Result{r})
}

func TestMeasurementsNeverRecordANegativeOverhead(t *testing.T) {
	// Arrange: the items claim more than the chunk's wall (clock skew).
	results := []run.Result{result("g#00", run.Passed, 1, map[string]float64{"x": 2})}

	// Act
	got := Measurements(results)

	// Assert
	if got[OverheadKey("g")] != (history.Sample{}) {
		t.Fatalf("overhead = %+v, want 0", got[OverheadKey("g")])
	}
}

func TestMeasurementsAndEstimatesShareTheirKeys(t *testing.T) {
	// Arrange: what one run measures must be exactly what the next estimates.
	results := []run.Result{
		result("u", run.Passed, 7, nil),
		result("g#00", run.Passed, 5, map[string]float64{"i": 4}),
	}
	est := fromSamples(Measurements(results))

	// Act
	p, err := Build(est, []suites.Units{{Atomic: []run.Spec{atomic("u", "s")}, Splits: []suites.Split{split("g", "i")}}}, sched.SeatPool(4), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	got := specByID(p)
	if got["u"].Est != 7 || got["g#00"].Est != 5 {
		t.Fatalf("estimates = u:%v g#00:%v, want the measurements back", got["u"].Est, got["g#00"].Est)
	}
	if got["u"].Expected != secs(7) || got["g#00"].Expected != secs(5) {
		t.Fatalf("expected = u:%v g#00:%v, want the measured peaks back", got["u"].Expected, got["g#00"].Expected)
	}
}

func TestBuildBoundsEveryUnitAtBoundFactorTimesItsExpectedTime(t *testing.T) {
	// Arrange: a's peak is measured; b's is not; the chunk's overhead and items are.
	est := peaked{
		estimates: estimates{UnitKey("a"): 3, UnitKey("b"): 2, OverheadKey("g"): 1, ItemKey("g", "i"): 2, ItemKey("g", "j"): 3},
		peaks:     map[string]float64{UnitKey("a"): 5, OverheadKey("g"): 2, ItemKey("g", "i"): 4, ItemKey("g", "j"): 6},
	}
	tests := []struct {
		name         string
		id           string
		wantExpected time.Duration
	}{
		{"a measured unit is expected to take its peak", "a", secs(5)},
		{"an unmeasured unit beside quicker ones is expected to take UnknownUnit", "b", secs(UnknownUnit)},
		{"a chunk is expected to take its overhead peak plus its items' peaks", "g#00", secs(2 + 4 + 6)},
	}
	units := []suites.Units{{Atomic: []run.Spec{atomic("a", "s"), atomic("b", "s")}, Splits: []suites.Split{split("g", "i", "j")}}}

	// Act
	p, err := Build(est, units, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	got := specByID(p)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := got[tt.id]
			if s.Expected != tt.wantExpected || s.Bound != run.BoundFactor*tt.wantExpected {
				t.Fatalf("%s: expected %v, bound %v; want %v, %v", tt.id, s.Expected, s.Bound, tt.wantExpected, run.BoundFactor*tt.wantExpected)
			}
		})
	}
}

func TestBuildBoundsAChunkWithAnUnmeasuredItemAsUnmeasured(t *testing.T) {
	// Arrange: the chunk's new item has no peak; the longest unit takes 90s.
	est := peaked{
		estimates: estimates{UnitKey("long"): 90, OverheadKey("g"): 1, ItemKey("g", "i"): 2},
		peaks:     map[string]float64{OverheadKey("g"): 2, ItemKey("g", "i"): 4},
	}

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{split("g", "i", "new")}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if s := specByID(p)["g#00"]; s.Expected != secs(90) {
		t.Fatalf("expected = %v, want the longest unit's 90s", s.Expected)
	}
}

func TestBuildBoundsAnUnmeasuredUnitByItsOwnEstimateWhenLonger(t *testing.T) {
	// Arrange: the chunk's estimate (overhead and items) passes every unit's.
	est := estimates{UnitKey("short"): 1, OverheadKey("g"): 5, ItemKey("g", "i"): 80}

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{split("g", "i")}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if s := specByID(p)["g#00"]; s.Expected != secs(85) {
		t.Fatalf("expected = %v, want its own 85s estimate", s.Expected)
	}
}

func TestBuildBoundsOnAHostThatMeasuredNothingByUnknownUnit(t *testing.T) {
	// Act
	p, err := Build(estimates{}, []suites.Units{{Atomic: []run.Spec{atomic("a", "s")}}}, sched.SeatPool(1), false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if s := specByID(p)["a"]; s.Expected != secs(UnknownUnit) {
		t.Fatalf("expected = %v, want UnknownUnit", s.Expected)
	}
}

func TestBuildRemeasureBoundsAMeasuredUnitAsUnmeasured(t *testing.T) {
	// Arrange: a's peak is 1s; the longest unit takes 90s.
	est := peaked{estimates: estimates{UnitKey("a"): 1, UnitKey("long"): 90}, peaks: map[string]float64{UnitKey("a"): 1}}

	// Act
	p, err := Build(est, []suites.Units{{Atomic: []run.Spec{atomic("a", "s")}}}, sched.SeatPool(1), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if s := specByID(p)["a"]; s.Expected != secs(90) {
		t.Fatalf("expected = %v, want the longest unit's 90s, not a's own peak", s.Expected)
	}
}

func TestBuildHoldsAUnitsExpectedTimeAboveItsFloors(t *testing.T) {
	// Arrange: a Go package unit measured at 25ms in a suite whose chunks
	// start in up to 0.4s; program builds measured warm at 0.2s, the slowest
	// at 3s; an ERT chunk group starting in 1.5s.
	est := peaked{
		estimates: estimates{},
		peaks: map[string]float64{
			UnitKey("daemon:internal/tiny"): 0.025, OverheadKey("daemon:internal/merge"): 0.4, OverheadKey("daemon-other:x"): 9,
			UnitKey("program:git"): 0.2, UnitKey("program:learn"): 3,
			UnitKey("ert:solo"): 0.01, OverheadKey("ert/wire"): 1.5,
			UnitKey("lone"): 0.05, UnitKey("keeper"): 0.05,
		},
	}
	keeper := atomic("keeper", "keeper")
	keeper.Keeps = true
	tests := []struct {
		name         string
		spec         run.Spec
		wantExpected time.Duration
	}{
		{"a unit that keeps what it makes may find nothing kept", keeper, secs(UnknownUnit)},
		{"a tiny unit is held to its suite's slowest Go start, not another suite's", atomic("daemon:internal/tiny", "daemon"), secs(0.4)},
		{"a program build is held to the slowest program build", atomic("program:git", "e2e"), secs(3)},
		{"the slowest program build is held to its own peak", atomic("program:learn", "e2e"), secs(3)},
		{"a unit is held to its suite's slowest start under a slash group", atomic("ert:solo", "ert"), secs(1.5)},
		{"a unit of a suite with no measured start keeps its own peak", atomic("lone", "lone"), secs(0.05)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := Build(est, []suites.Units{{Atomic: []run.Spec{tt.spec}}}, sched.SeatPool(1), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if s := specByID(p)[tt.spec.ID]; s.Expected != tt.wantExpected || s.Bound != run.BoundFactor*tt.wantExpected {
				t.Fatalf("expected %v, bound %v; want %v", s.Expected, s.Bound, tt.wantExpected)
			}
		})
	}
}

func TestBuildExpectsTheCPUItsExpectedTimeAtItsExpectedCores(t *testing.T) {
	tests := []struct {
		name string
		est  estimates
		want float64
	}{
		{"a unit with a measured width", estimates{UnitKey("a"): 100, CoresKey("a"): 1.5}, 150},
		{"a unit never measured for cores takes the default a slot", estimates{UnitKey("a"): 100}, 100 * cores.ExpectedCores(1, 0, false)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := Build(tt.est, []suites.Units{{Atomic: []run.Spec{atomic("a", "s")}}}, sched.SeatPool(4), false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			s := specByID(p)["a"]
			if want := s.Expected.Seconds() * s.Cores; s.ExpectedCPU != want || s.ExpectedCPU != tt.want {
				t.Fatalf("ExpectedCPU = %v, want %v (expected %v at %v cores)", s.ExpectedCPU, tt.want, s.Expected, s.Cores)
			}
		})
	}
}

func TestBuildSaysWhetherAUnitsCoresWereMeasured(t *testing.T) {
	tests := []struct {
		name      string
		est       estimates
		remeasure bool
		want      bool
	}{
		{name: "by its own history", est: estimates{CoresKey("ert"): 0.5, CoresKey("vet"): 1}, want: true},
		{name: "not by the default", est: estimates{}},
		{name: "not when it is measured again", est: estimates{CoresKey("ert"): 0.5, CoresKey("vet"): 1}, remeasure: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: one whole unit and one group of chunks.
			whole := run.Spec{Argv: []string{"x"}}
			whole.ID, whole.Suite = "vet", "vet"

			// Act
			p, err := Build(tc.est, []suites.Units{{Atomic: []run.Spec{whole}, Splits: []suites.Split{split("ert", "a", "b")}}}, sched.SeatPool(1), tc.remeasure)

			// Assert
			if err != nil || len(p.Specs) < 2 {
				t.Fatalf("planned %v, %v; want the unit and a chunk", p.Specs, err)
			}
			for _, s := range p.Specs {
				if s.CoresMeasured != tc.want {
					t.Fatalf("%s: CoresMeasured = %v, want %v", s.ID, s.CoresMeasured, tc.want)
				}
			}
		})
	}
}

func TestBuildExpectsAChunksCPUAsAnAtomicUnits(t *testing.T) {
	// Arrange: a group whose chunks average half a core.
	est := estimates{CoresKey("ert"): 0.5}

	// Act
	p, err := Build(est, []suites.Units{{Splits: []suites.Split{split("ert", "a", "b")}}}, sched.SeatPool(1), false)

	// Assert: without it a chunk is never told from a hung one.
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Specs) == 0 {
		t.Fatal("no chunk was planned")
	}
	for _, s := range p.Specs {
		if want := s.Expected.Seconds() * 0.5; s.ExpectedCPU != want || want <= 0 {
			t.Fatalf("%s: ExpectedCPU = %v, want %v (expected %v at half a core)", s.ID, s.ExpectedCPU, want, s.Expected)
		}
	}
}

// atWidth is a module's build of packages working on n of them at a time, zero
// as its own environment pins it.
func atWidth(packages, n int) run.Spec {
	s := moduleUnit("m:build", packages)
	s.Abreast = n
	return s
}

// wideBuild is that build, which may work on 3 or 6 at a time.
func wideBuild(packages int) run.Spec {
	s := moduleUnit("m:build", packages)
	s.Slots = 2
	for _, n := range []int{3, 6} {
		s.Widths = append(s.Widths, run.Width{Wider: sched.Wider{Budget: float64(2 * n), Abreast: n}})
	}
	return s
}

func TestEachWidthHasHistoryKeysOfItsOwn(t *testing.T) {
	tests := []struct {
		name                   string
		spec                   run.Spec
		wantHistory, wantCores string
	}{
		{"as its environment pins it", atWidth(270, 0), "unit:m:build packages<512", "cores:m:build packages<512"},
		{"6 at a time", atWidth(270, 6), "unit:m:build -p=6 packages<512", "cores:m:build -p=6 packages<512"},
		{"3 at a time", atWidth(270, 3), "unit:m:build -p=3 packages<512", "cores:m:build -p=3 packages<512"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			history, cores := HistoryKey(tt.spec), SizedCoresKey(tt.spec)

			// Assert
			if history != tt.wantHistory || cores != tt.wantCores {
				t.Fatalf("keys = %q and %q, want %q and %q", history, cores, tt.wantHistory, tt.wantCores)
			}
		})
	}
}

func TestMeasurementsOfOneWidthLeaveAnothersAlone(t *testing.T) {
	// Act
	got := Measurements([]run.Result{ranAt(atWidth(270, 6), run.Passed, 40, 3)})

	// Assert
	want := map[string]history.Sample{
		"unit:m:build -p=6":               {Seconds: 40, Peak: 40},
		"unit:m:build -p=6 packages<512":  {Seconds: 40, Peak: 40},
		"cores:m:build -p=6":              {Seconds: 3, Peak: 3},
		"cores:m:build -p=6 packages<512": {Seconds: 3, Peak: 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Measurements = %v, want %v", got, want)
	}
}

func TestBuildPlansEachWidthByItsOwnHistory(t *testing.T) {
	narrow := estimates{HistoryKey(atWidth(270, 0)): 170, SizedCoresKey(atWidth(270, 0)): 1.2}
	measured := estimates{HistoryKey(atWidth(270, 0)): 170, SizedCoresKey(atWidth(270, 0)): 1.2, HistoryKey(atWidth(270, 6)): 50, SizedCoresKey(atWidth(270, 6)): 3.4}
	ran := fromSamples(Measurements([]run.Result{ranAt(atWidth(270, 0), run.Passed, 170, 1.2), ranAt(atWidth(270, 6), run.Passed, 50, 3.4)}))
	type width struct {
		est, cores float64
		measured   bool
		expected   time.Duration
	}
	tests := []struct {
		name      string
		est       Estimates
		remeasure bool
		// want is the build at 3 packages at a time, then at 6.
		want [2]width
	}{
		{"a width never measured takes the narrow build's CPU over half its width", narrow, false,
			[2]width{{136, 1.5, false, secs(170)}, {68, 3, false, secs(170)}}},
		{"one measured takes its own, its limit too", ran, false,
			[2]width{{136, 1.5, false, secs(170)}, {50, 3.4, true, secs(UnknownUnit)}}},
		{"one measured at another size alone is still never measured at this one",
			estimates{HistoryKey(atWidth(270, 0)): 170, SizedCoresKey(atWidth(270, 0)): 1.2, unitKey(atWidth(0, 6)): 44, coresKey(atWidth(0, 6)): 2.6}, false,
			[2]width{{136, 1.5, false, secs(170)}, {68, 3, false, secs(170)}}},
		{"a build never measured at all is as long as any unmeasured unit", estimates{}, false,
			[2]width{{UnknownUnit, 1.5, false, secs(UnknownUnit)}, {UnknownUnit, 3, false, secs(UnknownUnit)}}},
		{"a narrow build of little CPU is no longer than itself when wide",
			estimates{HistoryKey(atWidth(270, 0)): 100, SizedCoresKey(atWidth(270, 0)): 4}, false,
			[2]width{{100, 1.5, false, secs(100)}, {100, 3, false, secs(100)}}},
		{"a remeasured build is bounded as one never measured", measured, true,
			[2]width{{170, 1.5, false, secs(170)}, {50, 3.4, false, secs(170)}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := Build(tt.est, []suites.Units{{Atomic: []run.Spec{wideBuild(270)}}}, sched.CoreBudget(12), tt.remeasure)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			s := specByID(p)["m:build"]
			if len(s.Widths) != 2 || len(s.Wider) != 2 {
				t.Fatalf("the build has widths %+v scheduled as %+v, want two of each", s.Widths, s.Wider)
			}
			for i, want := range tt.want {
				w := s.Widths[i]
				if math.Abs(w.Est-want.est) > 1e-9 || w.Cores != want.cores || w.CoresMeasured != want.measured || w.Expected != want.expected {
					t.Errorf("%d at a time = %+v, want %+v", w.Abreast, w, want)
				}
				if s.Wider[i] != w.Wider || w.Bound != run.BoundFactor*w.Expected || w.ExpectedCPU != w.Expected.Seconds()*w.Cores {
					t.Errorf("%d at a time is scheduled as %+v, bound %v and expected to use %v CPU-seconds; want what %+v says", w.Abreast, s.Wider[i], w.Bound, w.ExpectedCPU, w)
				}
			}
		})
	}
}

func TestBuildPredictsTheRunAtTheWidthOfWhatIsInForce(t *testing.T) {
	est := estimates{HistoryKey(atWidth(270, 0)): 170, HistoryKey(atWidth(270, 3)): 90, HistoryKey(atWidth(270, 6)): 50}
	tests := []struct {
		name     string
		capacity sched.Capacity
		want     float64
	}{
		{"a budget of 12", sched.CoreBudget(12), 50},
		{"a budget of 6", sched.CoreBudget(6), 90},
		{"core seats", sched.SeatPool(11), 170},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := Build(est, []suites.Units{{Atomic: []run.Spec{wideBuild(270)}}}, tt.capacity, false)

			// Assert
			if err != nil || p.Makespan != tt.want {
				t.Fatalf("makespan = %v, %v; want %v", p.Makespan, err, tt.want)
			}
		})
	}
}

// ofSmallBuilds is the history that builds of two packages leave: seconds long at
// every width, on fewer cores than a large one uses.
func ofSmallBuilds() estimates {
	return fromSamples(Measurements([]run.Result{
		ranAt(atWidth(2, 0), run.Passed, 2, 1.1),
		ranAt(atWidth(2, 3), run.Passed, 1.7, 1.2),
		ranAt(atWidth(2, 6), run.Passed, 1.5, 1.4),
	})).estimates
}

// with is e with MORE's estimates over it.
func (e estimates) with(more estimates) estimates {
	out := maps.Clone(e)
	maps.Copy(out, more)
	return out
}

func TestBuildEstimatesAWidthByItsOwnSizeBeforeAnyOther(t *testing.T) {
	pinned := estimates{HistoryKey(atWidth(270, 0)): 100, SizedCoresKey(atWidth(270, 0)): 1.2}
	wide := estimates{HistoryKey(atWidth(270, 6)): 40, SizedCoresKey(atWidth(270, 6)): 2.8}
	tests := []struct {
		name string
		est  estimates
		// remeasure is Build's.
		remeasure    bool
		want, cores  float64
		wantMeasured bool
	}{
		{"a size measured at neither width takes the wider one's over every size", ofSmallBuilds(), false, 1.5, 1.4, true},
		{"one measured at the pinned width alone takes its CPU over half the width", ofSmallBuilds().with(pinned), false, 40, 3, false},
		{"one measured at the wider width alone takes that", ofSmallBuilds().with(wide), false, 40, 2.8, true},
		{"one measured at both takes the wider one's", ofSmallBuilds().with(pinned).with(wide), false, 40, 2.8, true},
		{"cores over every size stand where they are more than half the width",
			ofSmallBuilds().with(pinned).with(estimates{coresKey(atWidth(0, 6)): 4}), false, 30, 4, true},
		{"cores of its own size stand however few they are",
			ofSmallBuilds().with(pinned).with(estimates{SizedCoresKey(atWidth(270, 6)): 2}), false, 60, 2, true},
		{"one timed at the wider width without cores of its own takes the cores over every size",
			ofSmallBuilds().with(pinned).with(estimates{HistoryKey(atWidth(270, 6)): 0.9}), false, 0.9, 1.4, true},
		{"a remeasured one is as long as it is at the pinned width", ofSmallBuilds().with(pinned), true, 100, 3, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			p, err := Build(tt.est, []suites.Units{{Atomic: []run.Spec{wideBuild(270)}}}, sched.CoreBudget(12), tt.remeasure)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			w := specByID(p)["m:build"].Widths[1]
			if w.Abreast != 6 || math.Abs(w.Est-tt.want) > 1e-9 || math.Abs(w.Cores-tt.cores) > 1e-9 || w.CoresMeasured != tt.wantMeasured {
				t.Fatalf("6 at a time = %+v, want %vs on %v cores, measured %v", w, tt.want, tt.cores, tt.wantMeasured)
			}
		})
	}
}

// A large build first run at a width that only small ones ran at must not hide
// the chain behind it: the gate of 2026-12-26 cut each package that waited for
// the build into one chunk, and waited 42s for it.
func TestBuildCutsWhatWaitsForABuildAsIfItsWidthWereMeasured(t *testing.T) {
	waiting := split("p", items(10)...)
	waiting.Deps = []string{"m:build"}
	all := []suites.Units{{Atomic: []run.Spec{wideBuild(270), atomic("other", "o")}, Splits: []suites.Split{waiting}}}
	unmeasured := ofSmallBuilds().with(estimates{
		HistoryKey(atWidth(270, 0)): 99, SizedCoresKey(atWidth(270, 0)): 1.4,
		UnitKey("other"): 60, CoresKey("other"): 1,
		OverheadKey("p"): 0.5, CoresKey("p"): 1,
	})
	for _, it := range items(10) {
		unmeasured[ItemKey("p", it)] = 4.2
	}
	measured := unmeasured.with(estimates{HistoryKey(atWidth(270, 3)): 58, SizedCoresKey(atWidth(270, 3)): 2.1})

	// Act
	got, err := Build(unmeasured, all, sched.CoreBudget(6), false)
	want, wantErr := Build(measured, all, sched.CoreBudget(6), false)

	// Assert
	if err != nil || wantErr != nil {
		t.Fatal(err, wantErr)
	}
	if want.Chunks["p"] < 2 || got.Chunks["p"] != want.Chunks["p"] {
		t.Fatalf("the package behind the build is cut into %d chunks, and into %d once the build's width is measured; want as many, and more than one", got.Chunks["p"], want.Chunks["p"])
	}
}
