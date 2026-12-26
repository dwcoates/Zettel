// Package plan joins the suites' units to the host's timing history: it
// estimates every unit and item, has the scheduler choose the chunking, and
// after the run turns the results back into measurements.
//
// ESTIMATES FOR WHAT WAS NEVER MEASURED:
//
//   - an atomic unit is assumed as long as the longest measured atomic unit
//     (UnknownUnit when nothing is measured), so it starts early rather than
//     becoming the tail the whole run waits on;
//   - an item is assumed to cost its group's mean measured item, else its
//     suite's (a new Go package is costed like the module's other packages'
//     tests), else UnknownItem, so a new test joins a chunk at an ordinary
//     size;
//   - a chunk's overhead is assumed to be UnknownOverhead.
//
// After one run every one of them is measured.
//
// EVERY UNIT IS COSTED IN CORES TOO, from its own history: the CPU its
// passing runs used over their wall time (the runner's per-unit CPU
// accounting, run.Usage). A run is planned on a budget of cores by them, and
// the host gives each unit its cores by them (cores.Host). An atomic unit's
// cores are its own and a chunk's its group's, each at the size it runs at
// (SizedCoresKey); a unit never measured is costed cores.DefaultCoresPerSlot a
// slot.
//
// A UNIT THAT RUNS WIDER ON THE CORE BUDGET (run.Spec.Widths) IS ESTIMATED,
// COSTED AND BOUNDED AT EACH WIDTH: what is in force can change after the plan,
// and which width the unit runs at is settled only as it gets its cores. A width
// never run at the unit's size is estimated from that size at the pinned width
// before any other size at its own (widthEst).
package plan

import (
	"fmt"
	"math/bits"
	"strings"
	"time"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/history"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/suites"
)

const (
	UnknownUnit     = 60.0
	UnknownItem     = 1.0
	UnknownOverhead = 1.0
)

// unitKeyPrefix starts every atomic unit's history key.
const unitKeyPrefix = "unit:"

// UnitKey is an atomic unit's history key.
func UnitKey(id string) string { return unitKeyPrefix + id }

// CoresPerPackageAbreast is the cores a module's build or vet is taken to use
// for each package it works on at a time, at a width never measured at its size
// (expectedCores). MEASURED
// 2026-12-26, the daemon's test binaries with every compile cached: 1.0 cores at
// 2 packages at a time, 1.9 at 4 and 2.8 at 6, since a link waits half its time.
// Vetting 93 of its packages used 1.0 at 1, 1.8 at 4 and 1.4 to 2.5 at 6.
const CoresPerPackageAbreast = 0.5

// abreast is KEY at the width s runs at, KEY itself for one that runs as its own
// environment pins it.
//
// A TIME TAKEN AT ONE WIDTH IS NOT ANOTHER'S, and neither are cores:
// the daemon's build linked in 28s at 2 packages at a time and in 11 at 6
// (2026-12-26). So each width has histories of its own, its sizes and its
// overall ones alike.
func abreast(key string, s run.Spec) string {
	if s.Abreast == 0 {
		return key
	}
	return fmt.Sprintf("%s -p=%d", key, s.Abreast)
}

// unitKey is the key of s's times over every size it ran at, at its width.
func unitKey(s run.Spec) string { return abreast(UnitKey(s.ID), s) }

// coresKey is the key of s's cores over every size it ran at, at its width.
func coresKey(s run.Spec) string { return abreast(CoresKey(s.ID), s) }

// HistoryKey is the key atomic unit s's times are kept under: its UnitKey,
// and for a module's build or vet its width (abreast) and the size of what it
// covers too.
//
// A BUILD'S TIME FOLLOWS HOW MANY PACKAGES IT BUILDS. Every targeted run of
// one package runs the module's build unit over that package alone, and under
// one key its two seconds were averaged with the full gate's 73 to 95:
// `daemon:build`, which the gate's longest chain waits on, was planned at 17s
// (2026-12-23). Sizes are told apart by powers of two, so a build
// keeps its history until the packages it covers double.
func HistoryKey(s run.Spec) string { return sizedKey(unitKey(s), "packages", s.Packages) }

// sizedKey is key for a unit that covers n of what: n's band, the power of two
// above it, joined to key. Every history kept by size is banded here. A unit
// that covers none of them has no size, and its key is key itself.
func sizedKey(key, what string, n int) string {
	if n == 0 {
		return key
	}
	return fmt.Sprintf("%s %s<%d", key, what, 1<<bits.Len(uint(n)))
}

// atomicEst is what the history of atomic unit s's own width says it takes, and
// whether it says anything: its own size's time (HistoryKey), else, for a size
// never measured, its time over whatever sizes it last ran at. A wider way to run
// is estimated by widthEst, which asks the pinned width in between.
func atomicEst(est Estimates, s run.Spec) (float64, bool) {
	if v, ok := est.Get(HistoryKey(s)); ok {
		return v, true
	}
	return est.Get(unitKey(s))
}

// knownOnlyAsPinned is whether AT, a wider way to run a unit, was never timed at
// its own size, and that size was timed at the width the unit's environment pins.
func knownOnlyAsPinned(est Estimates, at run.Spec) bool {
	if _, ok := est.Get(HistoryKey(at)); ok {
		return false
	}
	at.Abreast = 0
	_, ok := est.Get(HistoryKey(at))
	return ok
}

// widthEst is how long atomic spec s is taken to last as AT, one of its wider
// ways to run, whose cores are already set. MEASURED is widths'. It is the first
// of these the history has:
//
//   - the time of its own size at that width;
//   - the time of its own size as s's environment pins it, spread (below);
//   - the time over every size at that width;
//   - s's own estimate, spread.
//
// THE SAME SIZE AT ANOTHER WIDTH COMES BEFORE ANOTHER SIZE AT THE SAME WIDTH. A
// width is first run by the small builds of targeted runs, and by those the
// daemon's build of a merge gate was planned at 1.7s and took 58, so the two
// packages that wait for it were each cut into one chunk, and ran 42 and 35s
// after it (2026-12-26). What a size takes differs by some fifty times between
// sizes, and by two or three between widths.
//
// SPREAD IS THE CPU s DOES OVER THE CORES AT IS TAKEN TO USE, and never longer
// than s: the daemon's build used 31 to 36 CPU-seconds at every width from 2 to 8
// (2026-12-26). An s whose time or cores are no measurement is not spread.
func widthEst(est Estimates, s, at run.Spec, measured bool) float64 {
	if !knownOnlyAsPinned(est, at) {
		if v, ok := atomicEst(est, at); ok {
			return v
		}
	}
	if !measured {
		return s.Est
	}
	return min(s.Est, s.Est*s.Cores/at.Cores)
}

// atomicPeak is atomic unit s's measured peak and whether it has one: the
// larger of its own size's and its peak over every size, since a unit's size
// does not say whether its build is cold. A targeted run of nine daemon
// packages took 28s cold where a warm one takes 3 (2026-12-23), and a limit of
// five times the warm one kills it.
func atomicPeak(est Estimates, s run.Spec) (float64, bool) {
	sized, ok := est.Peak(HistoryKey(s))
	if !ok {
		return 0, false
	}
	overall, _ := est.Peak(unitKey(s))
	return max(sized, overall), true
}

// ItemKey is a splittable item's history key.
func ItemKey(group, item string) string { return "item:" + group + ":" + item }

// OverheadKey is a group's per-chunk overhead history key.
func OverheadKey(group string) string { return "overhead:" + group }

// CoresKey is the history key of the cores a unit uses while it runs, over
// every size it ran at: an atomic unit's own ID, or a chunk's group, since a
// group's chunks are cut differently from run to run. SizedCoresKey is the one
// a unit is costed by first.
func CoresKey(id string) string {
	if group, _, ok := chunkOf(id); ok {
		return "cores:" + group
	}
	return "cores:" + id
}

// SizedCoresKey is the key unit s's cores are kept under at the size it runs
// at: for a chunk how many items its group runs in the run, for a module's
// build or vet how many packages it covers and works on at a time, and for any
// other unit its CoresKey.
//
// A UNIT'S CORES FOLLOW ITS SIZE. Runs of one or two of a group's tests use
// little over one core, and under one key a few of them held the whole group's
// estimate near theirs: a merge gate gave `daemon:integration[integration]#00`
// 1.4 cores and it used 4.1 (2026-12-26). The size is the GROUP'S, never the
// chunk's own item count, which changes with how the group is cut.
func SizedCoresKey(s run.Spec) string {
	if _, _, ok := chunkOf(s.ID); ok {
		return sizedKey(coresKey(s), "items", s.GroupItems)
	}
	return sizedKey(coresKey(s), "packages", s.Packages)
}

// expectedCores is what the history says unit s uses while it runs, and
// whether that is the unit's own measurement: its own size's (SizedCoresKey),
// else, for a size never measured, its cores over whatever sizes it last ran
// at. With neither, as on its first run, it is a default: one for a
// single-threaded one, CoresPerPackageAbreast a package for one that runs wider
// than its own environment pins it, else cores.DefaultCoresPerSlot.
// With REMEASURE the one there is does not stand.
//
// OTHER SIZES' CORES NEVER COST A WIDER WAY BELOW ITS DEFAULT while its own size
// was timed at the pinned width alone, as widthEst does not take their time: by
// small ones the daemon's vet was costed 1.3 cores at 3 packages at a time and
// used 2.4 (2026-12-26). They stand where they are more, so this costs no unit
// less than they say, and its CPU limit (run.Spec.ExpectedCPU) is never the
// tighter for it. A size timed at its width without cores of its own takes
// theirs: Measurements records both together, so its times are of runs from
// before units under a second had their cores kept (2026-12-26), and it is as
// short as the small ones.
func expectedCores(est Estimates, s run.Spec, remeasure bool) (float64, bool) {
	v, ok := est.Get(SizedCoresKey(s))
	sized := ok
	if !sized {
		v, ok = est.Get(coresKey(s))
	}
	if s.OneThread && (!ok || v <= 0) {
		return 1, false
	}
	if s.Abreast > 0 {
		byWidth := CoresPerPackageAbreast * float64(s.Abreast)
		if !ok || v <= 0 || !sized && v < byWidth && knownOnlyAsPinned(est, s) {
			return byWidth, false
		}
	}
	return cores.ExpectedCores(s.Width(), v, ok), ok && !remeasure
}

// Estimates is what the history answers.
type Estimates interface {
	Get(key string) (float64, bool)
	Peak(key string) (float64, bool)
	Longest(prefix string) (float64, bool)
}

var _ Estimates = (*history.Store)(nil)

// Planned is the run to execute.
type Planned struct {
	Specs    []run.Spec
	Makespan float64
	// Chunks is each splittable group's chunk count.
	Chunks map[string]int
	// Simulated is how many ways to cut the groups were simulated to choose it.
	Simulated int
}

// Build estimates every unit, chooses the chunking for capacity, and returns the
// concrete specs, each bounded by its time limit (bound). With remeasure,
// every unit is bounded as one never measured.
func Build(est Estimates, all []suites.Units, capacity sched.Capacity, remeasure bool) (Planned, error) {
	var atomicSpecs []run.Spec
	var splits []suites.Split
	for _, u := range all {
		u = suites.UsePrepared(u)
		atomicSpecs = append(atomicSpecs, u.Atomic...)
		splits = append(splits, u.Splits...)
	}

	longest, anyKnown := 0.0, false
	for _, s := range atomicSpecs {
		if v, ok := atomicEst(est, s); ok {
			anyKnown = true
			longest = max(longest, v)
		}
	}
	unknownUnit := UnknownUnit
	if anyKnown {
		unknownUnit = longest
	}
	bySpec := map[string]run.Spec{}
	var atomic []sched.Unit
	for _, s := range atomicSpecs {
		s.Est = unknownUnit
		v, timed := atomicEst(est, s)
		if timed {
			s.Est = v
		}
		s.Cores, s.CoresMeasured = expectedCores(est, s, remeasure)
		s.Wider, s.Widths = widths(est, s, timed && s.CoresMeasured, remeasure)
		bySpec[s.ID] = s
		atomic = append(atomic, s.Unit)
	}

	type mean struct {
		sum float64
		n   int
	}
	groupMean, suiteMean := map[string]*mean{}, map[string]*mean{}
	for _, sp := range splits {
		gm := &mean{}
		groupMean[sp.Group] = gm
		sm := suiteMean[sp.Suite]
		if sm == nil {
			sm = &mean{}
			suiteMean[sp.Suite] = sm
		}
		for _, it := range sp.Items {
			if v, ok := est.Get(ItemKey(sp.Group, it)); ok {
				gm.sum, gm.n = gm.sum+v, gm.n+1
				sm.sum, sm.n = sm.sum+v, sm.n+1
			}
		}
	}
	var chunkables []sched.Chunkable
	splitByGroup, overheads := map[string]suites.Split{}, map[string]float64{}
	for _, sp := range splits {
		splitByGroup[sp.Group] = sp
		unknownItem := UnknownItem
		if g := groupMean[sp.Group]; g.n > 0 {
			unknownItem = g.sum / float64(g.n)
		} else if su := suiteMean[sp.Suite]; su.n > 0 {
			unknownItem = su.sum / float64(su.n)
		}
		items := make([]sched.Item, len(sp.Items))
		for i, it := range sp.Items {
			v, ok := est.Get(ItemKey(sp.Group, it))
			if !ok {
				v = unknownItem
			}
			items[i] = sched.Item{Name: it, Est: v}
		}
		overhead, ok := est.Get(OverheadKey(sp.Group))
		if !ok {
			overhead = UnknownOverhead
		}
		if sp.OverheadCap > 0 {
			overhead = min(overhead, sp.OverheadCap)
		}
		overheads[sp.Group] = overhead
		// Every chunk of a group has its group's history (SizedCoresKey), so
		// any one of them stands for all.
		anyChunk := run.Spec{Unit: sched.Unit{ID: sched.ChunkID(sp.Group, 0), Slots: sp.Slots}, OneThread: sp.OneThread, GroupItems: len(sp.Items)}
		perChunk, _ := expectedCores(est, anyChunk, remeasure)
		chunkables = append(chunkables, sched.Chunkable{
			Group: sp.Group, Suite: sp.Suite, Items: items, Overhead: overhead, Deps: sp.Deps, Slots: sp.Slots, Cores: perChunk, Overlap: sp.Overlap, MinChunks: sp.MinChunks,
		})
	}

	p, err := sched.PlanRun(atomic, chunkables, capacity)
	if err != nil {
		return Planned{}, err
	}
	out := Planned{Makespan: p.Makespan, Simulated: p.Simulated, Chunks: map[string]int{}}
	for group, chunks := range p.Chunks {
		out.Chunks[group] = len(chunks)
	}
	for _, u := range p.Units {
		if s, ok := bySpec[u.ID]; ok {
			s.Unit = u
			boundAtomic(est, &s, remeasure)
			out.Specs = append(out.Specs, s)
			continue
		}
		group, idx, ok := chunkOf(u.ID)
		if !ok {
			return Planned{}, fmt.Errorf("plan: the scheduler returned unit %q that no suite built", u.ID)
		}
		sp := splitByGroup[group]
		var names []string
		serial := overheads[group]
		for _, it := range p.Chunks[group][idx] {
			names = append(names, it.Name)
			serial += it.Est
		}
		s := sp.Chunk(u.ID, names)
		s.Unit, s.OneThread, s.GroupItems = u, sp.OneThread, len(sp.Items)
		peak, measured := chunkPeak(est, group, names)
		bound(est, &s, peak, measured && !remeasure, serial)
		_, s.CoresMeasured = expectedCores(est, s, remeasure)
		s.ExpectedCPU = s.Expected.Seconds() * s.Cores
		out.Specs = append(out.Specs, s)
	}
	return out, nil
}

// widths is atomic spec s's wider ways to run, each estimated, costed and
// bounded at its own width, and what the scheduler reads of them. MEASURED is
// whether both s's estimate and its cores, at the width its environment pins, are
// its history's.
func widths(est Estimates, s run.Spec, measured, remeasure bool) ([]sched.Wider, []run.Width) {
	if len(s.Widths) == 0 {
		return nil, nil
	}
	wider, out := make([]sched.Wider, len(s.Widths)), make([]run.Width, len(s.Widths))
	for i, w := range s.Widths {
		at := s.At(w)
		at.Cores, at.CoresMeasured = expectedCores(est, at, remeasure)
		at.Est = widthEst(est, s, at, measured)
		boundAtomic(est, &at, remeasure)
		w.Est, w.Cores = at.Est, at.Cores
		w.Bound, w.Expected, w.ExpectedCPU, w.CoresMeasured = at.Bound, at.Expected, at.ExpectedCPU, at.CoresMeasured
		wider[i], out[i] = w.Wider, w
	}
	return wider, out
}

// boundAtomic holds atomic spec s, estimated and costed, to its time limit
// (bound) and its CPU, by its own history at the width it runs at.
func boundAtomic(est Estimates, s *run.Spec, remeasure bool) {
	peak, measured := atomicPeak(est, *s)
	bound(est, s, peak, measured && !remeasure, s.Est)
	s.ExpectedCPU = s.Expected.Seconds() * s.Cores
}

// bound sets a spec's time limit: run.BoundFactor times its expected time.
//
// THE EXPECTED TIME IS THE UNIT'S PEAK, not its mean: a unit's healthy runs
// vary by up to four times their median (cold builds, a loaded host), so a
// limit three times the mean killed about one healthy run in 180 of the 8,807
// recorded (2026-11-09). An atomic unit's peak is its own (atomicPeak); a chunk's is its
// group's overhead peak plus every item's.
//
// A UNIT NOT MEASURED (no peak for it or one of its items, or a remeasure)
// is expected to take as long as the longest unit this host has measured, or
// its own SERIAL time if that is longer, and never less than UnknownUnit: a host
// that has measured a few quick units knows nothing yet of a slow one, and a
// second run on a new host killed 30 units at five times half a second
// (2026-12-23). Its passing run records its peak, so its next run is held to
// its own. SERIAL is an atomic unit's estimate, and for a chunk its overhead and
// its items' estimates one after another: its own estimate is their span where
// it overlaps them, and a limit is never sized from a span (chunkPeak).
//
// THREE FLOORS HOLD UNDER A MEASURED PEAK:
//   - No unit is expected to finish before its suite's slowest measured
//     process start (startFloor): a unit first measured on a quiet host at
//     25ms (`daemon:internal/rostermirror`) was killed at five times that
//     under governed load, where its test binary's start alone took longer
//     (2026-11-13).
//   - A program build is expected to take as long as the slowest program
//     build the host has measured (programFloor): its own peak is of runs on
//     a warm Go build cache, so the first build after its sources change is
//     cold and could not fit (`program:git`, killed at three times its 202ms
//     peak twice in a row, 2026-11-12), and a killed build never fills the
//     cache, so every later run was cold too.
//   - A Go module's build, and a unit that keeps what it makes, are expected to
//     take UnknownUnit (coldFloor), for the same reason: no peak of their
//     history says they will find a warm cache, and every peak decays over the
//     warm runs since. A module's slowest recorded build, cold and whole, took
//     95s (2026-12-23), a third of the limit.
func bound(est Estimates, s *run.Spec, peak float64, measured bool, serial float64) {
	expected := peak
	if !measured {
		longest, _ := est.Longest(unitKeyPrefix)
		expected = max(longest, serial, UnknownUnit)
	}
	expected = max(expected, startFloor(est, s.Suite), programFloor(est, s.ID), coldFloor(*s))
	s.Expected = time.Duration(expected * float64(time.Second))
	s.Bound = time.Duration(run.BoundFactor * expected * float64(time.Second))
}

// startFloor is the slowest per-process start the host has measured for any
// chunk group of SUITE (OverheadKey), 0 when none is measured.
func startFloor(est Estimates, suite string) float64 {
	floor := 0.0
	for _, sep := range []string{":", "/"} {
		if v, ok := est.Longest(OverheadKey(suite + sep)); ok {
			floor = max(floor, v)
		}
	}
	return floor
}

// coldFloor is UnknownUnit for a unit over a Go module's packages, its build
// and its vet, and for one that keeps what it makes (run.Spec.Keeps), and 0 for
// every other unit. A cold one compiles what a warm one finds cached, so a warm
// history says nothing of its longest healthy time;
// the price is that a hung one of any size runs to a cold one's limit.
func coldFloor(s run.Spec) float64 {
	if s.Packages == 0 && !s.Keeps {
		return 0
	}
	return UnknownUnit
}

// programFloor is, for a program build unit ID, the slowest program build
// the host has measured, and 0 for every other unit.
func programFloor(est Estimates, id string) float64 {
	if !strings.HasPrefix(id, suites.ProgramUnitID("")) {
		return 0
	}
	v, _ := est.Longest(UnitKey(suites.ProgramUnitID("")))
	return v
}

// chunkPeak is a chunk's measured peak: its group's overhead peak plus each of
// its items', and whether every one of them was measured.
//
// IT IS THE ITEMS' SUM EVEN WHERE THE CHUNK OVERLAPS THEM, though the estimate
// is their span (sched.Span): only the tests that call t.Parallel overlap, and
// a limit sized from a span kills a healthy chunk of those that do not.
func chunkPeak(est Estimates, group string, items []string) (float64, bool) {
	total, ok := est.Peak(OverheadKey(group))
	if !ok {
		return 0, false
	}
	for _, it := range items {
		v, ok := est.Peak(ItemKey(group, it))
		if !ok {
			return 0, false
		}
		total += v
	}
	return total, true
}

// chunkOf splits a chunk ID into its group and index.
func chunkOf(id string) (string, int, bool) {
	i := strings.LastIndex(id, "#")
	if i < 0 {
		return "", 0, false
	}
	var n int
	if _, err := fmt.Sscanf(id[i+1:], "%d", &n); err != nil {
		return "", 0, false
	}
	return id[:i], n, true
}

// coresKeys are the keys unit s's cores are recorded under, each once: its own
// size's, and the one over every size, which a unit with no size has alone.
//
// It panics on a chunk that does not say how many items its group ran: Build
// sets that on every chunk, and without it small runs and whole ones would share
// one key again, with nothing to show it.
func coresKeys(s run.Spec) []string {
	if _, _, ok := chunkOf(s.ID); ok && s.GroupItems <= 0 {
		panic(fmt.Sprintf("plan: chunk %s ran with GroupItems %d, which Build sets to how many items its group runs", s.ID, s.GroupItems))
	}
	sized, overall := SizedCoresKey(s), coresKey(s)
	if sized == overall {
		return []string{overall}
	}
	return []string{sized, overall}
}

// coresUse is what the passed units of one cores key used together: a group's
// chunks share theirs.
//
// A UNIT'S CORES ARE KEPT HOWEVER SHORT IT IS, since its CPU over its wall is
// exact at any length: it is the kernel's count of a process tree already
// reaped. With those under a second left at the default 2.0, 678 units that use
// 0.9 were costed 2.0 in every run, and only three of them fit 6 cores: the last
// 25s of a run of 1,349 units were theirs (2026-12-26).
//
// THEIR MEAN IS WEIGHED BY WALL, all their CPU over all their wall, so a chunk
// of 50ms does not move what one of 30s is costed.
type coresUse struct{ cpu, wall, most float64 }

// and is u with one more unit, which used cpu seconds over wall.
func (u coresUse) and(cpu, wall float64) coresUse {
	return coresUse{cpu: u.cpu + cpu, wall: u.wall + wall, most: max(u.most, cpu/wall)}
}

// sample is u's history entry.
func (u coresUse) sample() history.Sample { return meanSample(u.cpu/u.wall, u.most) }

// meanSample is the history entry of units measured together: their mean, and
// the most any of them came to. THE MEAN OF EQUAL UNITS CAN ROUND TO ABOVE EVERY
// ONE OF THEM, and history.Record refuses a peak below its mean, and the whole
// run's measurements with it.
func meanSample(mean, most float64) history.Sample {
	return history.Sample{Seconds: mean, Peak: max(most, mean)}
}

// Measurements turns the passed units' results into history entries. A failed
// unit's time says how long it took to fail, not how long it takes, so it is
// never recorded.
// A group's overhead is the mean over its chunks this run, and its peak the
// largest of them.
func Measurements(results []run.Result) map[string]history.Sample {
	m := map[string]history.Sample{}
	overheadSum, overheadN, overheadMax := map[string]float64{}, map[string]int{}, map[string]float64{}
	coresUsed := map[string]coresUse{}
	for _, r := range results {
		if r.Outcome != run.Passed {
			continue
		}
		if r.Wall() > 0 && r.Usage.CPU > 0 {
			for _, key := range coresKeys(r.Spec) {
				coresUsed[key] = coresUsed[key].and(r.Usage.CPU, r.Wall())
			}
		}
		group, _, isChunk := chunkOf(r.Spec.ID)
		if !isChunk {
			sample := history.Sample{Seconds: r.Wall(), Peak: r.Wall()}
			m[unitKey(r.Spec)], m[HistoryKey(r.Spec)] = sample, sample
			continue
		}
		sum := 0.0
		for item, secs := range r.Items {
			m[ItemKey(group, item)] = history.Sample{Seconds: secs, Peak: secs}
			sum += secs
		}
		overhead := max(0, r.Wall()-sum)
		overheadSum[group] += overhead
		overheadN[group]++
		overheadMax[group] = max(overheadMax[group], overhead)
	}
	for key, use := range coresUsed {
		m[key] = use.sample()
	}
	for group, total := range overheadSum {
		m[OverheadKey(group)] = meanSample(total/float64(overheadN[group]), overheadMax[group])
	}
	return m
}
