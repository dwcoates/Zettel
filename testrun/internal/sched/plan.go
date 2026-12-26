package sched

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

// Item is one indivisible piece of a splittable suite: an ERT test file, a
// vitest file, an e2e top-level test.
type Item struct {
	Name string
	Est  float64
}

// Chunkable is a suite whose items may be split across any number of
// processes. Every process pays Overhead once (an Emacs loading its helpers, a
// vitest booting, an e2e binary starting), so more chunks spread the work
// wider at the price of more overhead. The planner picks the count.
type Chunkable struct {
	// Group names the chunks: chunk i is Group#i, and a unit that lists Group
	// in its Deps waits for every chunk.
	Group    string
	Suite    string
	Items    []Item
	Overhead float64
	Deps     []string
	// Slots is every chunk's width, as Unit.Slots: zero is one slot.
	Slots int
	// MinChunks is the least number of chunks the group is cut into, however
	// little the estimates say a cut saves; more than its items or the slots
	// allow is as many as they do. Zero is no floor.
	MinChunks int
	// Cores is every chunk's expected cores, as Unit.Cores.
	Cores float64
	// Overlap is how many of its items one chunk runs side by side
	// (roster.Parallel.Tests): zero and one run them one after another.
	Overlap int
}

// Span is how long a chunk of ITEMS takes past its overhead: their sum when
// it runs them one after another, and Span of their sum and longest when it
// overlaps them.
func (c Chunkable) Span(items []Item) float64 {
	sum, longest := 0.0, 0.0
	for _, it := range items {
		sum += it.Est
		longest = max(longest, it.Est)
	}
	return Span(sum, longest, c.Overlap)
}

// Span is how long work items that take SUM seconds together, the longest of
// them LONGEST, take when OVERLAP of them run side by side: never less than
// the longest, nor than an even share of the sum.
//
// A CHUNK THAT OVERLAPS ITS TESTS IS NOT AS LONG AS THEIR SUM. Costed so,
// the daemon's integration chunks were planned at 153s and took 24
// (2026-12-23), which started them ahead of the module build that the run's
// longest chain waits on, and hid from the planner that splitting that
// chain's test package would shorten the run.
func Span(sum, longest float64, overlap int) float64 {
	return max(longest, sum/float64(max(overlap, 1)))
}

// chunk is what every one of the group's chunks takes of a capacity.
func (c Chunkable) chunk() Unit { return Unit{Slots: c.Slots, Cores: c.Cores} }

// Plan is the schedule's input after chunking: every unit, with group aliases
// expanded to the concrete chunk IDs.
type Plan struct {
	Units []Unit
	// Chunks holds each group's chunk contents, indexed as the chunk IDs are.
	Chunks map[string][][]Item
	// Makespan is the simulated wall time of this plan.
	Makespan float64
	// Simulated is how many cuts were simulated to choose this one.
	Simulated int
}

// ChunkID is chunk i of a group.
func ChunkID(group string, i int) string { return fmt.Sprintf("%s#%02d", group, i) }

// Pack splits items into k chunks, longest item first onto the lightest
// chunk (LPT), so the chunks come out as even as the items allow.
func Pack(items []Item, k int) [][]Item {
	if k < 1 {
		panic(fmt.Sprintf("sched: Pack into %d chunks", k))
	}
	sorted := append([]Item(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Est != sorted[j].Est {
			return sorted[i].Est > sorted[j].Est
		}
		return sorted[i].Name < sorted[j].Name
	})
	return packSorted(sorted, k)
}

// packSorted is Pack after its invariant-preserving sort. Of chunks equally
// light the one with fewer items is next, so no chunk is left empty by items
// measured at no time at all. PlanRun prepares each group once and reuses that
// ordering across every candidate.
func packSorted(sorted []Item, k int) [][]Item {
	if k > len(sorted) {
		k = len(sorted)
	}
	chunks := make([][]Item, k)
	load := make([]float64, k)
	for _, it := range sorted {
		lightest := 0
		for c := 1; c < k; c++ {
			if load[c] < load[lightest] || load[c] == load[lightest] && len(chunks[c]) < len(chunks[lightest]) {
				lightest = c
			}
		}
		chunks[lightest] = append(chunks[lightest], it)
		load[lightest] += it.Est
	}
	return chunks
}

// PlanRun chooses how many chunks each splittable suite gets so that the
// simulated makespan on capacity is smallest, and returns that plan.
//
// Every splittable suite is cut to one common target chunk size: a chunk much
// longer than its peers is the one the run waits on, and a chunk much shorter
// pays its overhead for little work. The candidate sizes are the C/k a suite
// could produce up to as many as run side by side, thinned where they are many
// (candidates), and each is simulated with the runner's own policy.
//
// The winner is the plan with the LEAST TOTAL WORK among those whose makespan
// is within MakespanSlack of the best. Pure makespan would buy a 1% faster run
// with ten extra process startups; that overhead is CPU the machine (and any
// concurrent run on it) pays for nothing anyone would notice.
func PlanRun(atomic []Unit, chunkables []Chunkable, capacity Capacity) (Plan, error) {
	if capacity.Size <= 0 {
		return Plan{}, fmt.Errorf("sched: plan needs some capacity, got %v", capacity.Size)
	}
	for _, c := range chunkables {
		if len(c.Items) == 0 {
			return Plan{}, fmt.Errorf("sched: splittable group %q has no items", c.Group)
		}
		if c.Slots < 0 {
			return Plan{}, fmt.Errorf("sched: splittable group %q has a negative width %d", c.Group, c.Slots)
		}
		if c.MinChunks < 0 {
			return Plan{}, fmt.Errorf("sched: splittable group %q has a negative least chunk count %d", c.Group, c.MinChunks)
		}
		if w := c.chunk().Width(); capacity.Seats && float64(w) > capacity.Size {
			return Plan{}, fmt.Errorf("sched: splittable group %q's chunks need %d core slots but this host has only %d", c.Group, w, int(capacity.Size))
		}
	}
	prepared := prepare(chunkables)
	cuts := candidates(atomic, prepared, capacity)
	best, err := choose(atomic, prepared, cuts, capacity)
	if err != nil {
		return Plan{}, err
	}
	winner, err := build(atomic, prepared, best.counts)
	if err != nil {
		return Plan{}, err
	}
	winner.Makespan, winner.Simulated = best.makespan, len(cuts)
	return winner, nil
}

// prepare is the groups with their items in the order packSorted takes them.
func prepare(chunkables []Chunkable) []Chunkable {
	prepared := append([]Chunkable(nil), chunkables...)
	for i := range prepared {
		prepared[i].Items = append([]Item(nil), prepared[i].Items...)
		sort.SliceStable(prepared[i].Items, func(a, b int) bool {
			if prepared[i].Items[a].Est != prepared[i].Items[b].Est {
				return prepared[i].Items[a].Est > prepared[i].Items[b].Est
			}
			return prepared[i].Items[a].Name < prepared[i].Items[b].Name
		})
	}
	return prepared
}

// scored is what one choice of chunk counts comes to.
type scored struct {
	counts   []int
	makespan float64
	work     float64
	units    int
}

// choose simulates every one of CUTS and answers the winner (PlanRun).
func choose(atomic []Unit, prepared []Chunkable, cuts [][]int, capacity Capacity) (scored, error) {
	var all []scored
	bestMakespan := math.Inf(1)
	for _, counts := range cuts {
		p, err := build(atomic, prepared, counts)
		if err != nil {
			return scored{}, err
		}
		p.Makespan, err = Simulate(p.Units, capacity)
		if err != nil {
			return scored{}, err
		}
		work := 0.0
		for _, u := range p.Units {
			work += u.Est
		}
		// Retain only the score and the small chunk-count vector. Keeping every
		// candidate's complete plan makes planning memory proportional to the
		// product of candidates and roster units; a full roster can otherwise
		// consume hundreds of megabytes before a single test starts.
		all = append(all, scored{counts: counts, makespan: p.Makespan, work: work, units: len(p.Units)})
		bestMakespan = math.Min(bestMakespan, p.Makespan)
	}
	// better orders plans by less work, then a shorter makespan, then fewer
	// units (fewer processes for the same predicted result).
	better := func(a, b scored) bool {
		if math.Abs(a.work-b.work) > 1e-9 {
			return a.work < b.work
		}
		if math.Abs(a.makespan-b.makespan) > 1e-9 {
			return a.makespan < b.makespan
		}
		return a.units < b.units
	}
	var best *scored
	for i := range all {
		s := &all[i]
		if s.makespan > bestMakespan*(1+MakespanSlack)+1e-9 {
			continue
		}
		if best == nil || better(*s, *best) {
			best = s
		}
	}
	return *best, nil
}

// MakespanSlack is how much slower than the fastest simulated plan a plan may
// be and still win on doing less total work.
const MakespanSlack = 0.02

// mostSimulated is the most cuts a plan simulates. One of a large merge gate
// takes one or two milliseconds (2026-12-26).
const mostSimulated = 200

// firstStep is the smallest step sizes are thinned by (thinned). It starts far
// below MakespanSlack because a plan just past the slack loses to one of more
// chunks, and doubles until few enough cuts are left.
const firstStep = MakespanSlack / 64

// load is the group's whole work as chunks spend it, which a chunk count
// divides: its items' sum over how many of them a chunk overlaps.
func (c Chunkable) load() float64 {
	sum := 0.0
	for _, it := range c.Items {
		sum += it.Est
	}
	return sum / float64(max(c.Overlap, 1))
}

// candidates is the chunk counts PlanRun simulates a run of, one for each group:
// what each candidate size cuts, each different cut once. Of more than
// mostSimulated, it is what the sizes thinned by the first step to leave so few
// do, each step twice the one before.
//
// EVERY GO PACKAGE IS A GROUP, and each offers as many sizes as its chunks fit
// side by side, 48 on 12 cores. The 457 groups of one merge gate gave thousands
// of sizes, a whole run was simulated for each, and that gate waited 32s for its
// plan (2026-12-26).
//
// A FEW GROUPS ARE NOT THINNED. A slightly larger size can cut one group into a
// chunk fewer, and among a few groups no other size may give the cut that was
// dropped: of two groups on five cores, one such run took 25s for 20.
func candidates(atomic []Unit, chunkables []Chunkable, capacity Capacity) [][]int {
	sizes := candidateSizes(chunkables, capacity)
	if every, all := cutsOf(sizes, chunkables, capacity, mostSimulated); all {
		return every
	}
	finest := 0.0
	if !groupsWaitOnGroups(atomic, chunkables) {
		finest = MakespanSlack * leastMakespan(atomic, chunkables, capacity)
	}
	for step := firstStep; ; step *= 2 {
		if cuts, all := cutsOf(thinned(sizes, step, finest), chunkables, capacity, mostSimulated); all {
			return cuts
		}
	}
}

// cutsOf is the chunk counts each of SIZES gives, each different one once, and
// whether that is all of them: it stops past MOST.
func cutsOf(sizes []float64, chunkables []Chunkable, capacity Capacity, most int) (cuts [][]int, all bool) {
	seen := map[string]bool{}
	for _, size := range sizes {
		counts := chunkCounts(chunkables, size, capacity)
		key := fmt.Sprint(counts)
		if seen[key] {
			continue
		}
		if len(cuts) == most {
			return cuts, false
		}
		seen[key] = true
		cuts = append(cuts, counts)
	}
	return cuts, true
}

// groupsWaitOnGroups is whether any group waits on another, itself or through
// atomic units.
func groupsWaitOnGroups(atomic []Unit, chunkables []Chunkable) bool {
	deps, groups := map[string][]string{}, map[string]bool{}
	for _, u := range atomic {
		deps[u.ID] = u.Deps
	}
	var waitedOn []string
	for _, c := range chunkables {
		groups[c.Group] = true
		waitedOn = append(waitedOn, c.Deps...)
	}
	seen := map[string]bool{}
	for len(waitedOn) > 0 {
		id := waitedOn[len(waitedOn)-1]
		waitedOn = waitedOn[:len(waitedOn)-1]
		if groups[id] {
			return true
		}
		if !seen[id] {
			seen[id] = true
			waitedOn = append(waitedOn, deps[id]...)
		}
	}
	return false
}

// leastMakespan is a time no plan of the run is shorter than: all of its work,
// each group in one chunk, spread evenly over the whole capacity. A unit wider
// than the capacity runs alone, so it takes no more than all of it.
func leastMakespan(atomic []Unit, chunkables []Chunkable, capacity Capacity) float64 {
	work := 0.0
	add := func(u Unit) { work += u.Est * min(capacity.Cost(u), capacity.Size) }
	for _, u := range atomic {
		add(capacity.Unit(u))
	}
	for _, c := range chunkables {
		u := c.chunk()
		u.Est = c.Overhead + c.load()
		add(u)
	}
	return work / capacity.Size
}

// thinned is the sorted SIZES without those a kept one stands for, the more
// closely the smaller STEP is:
//
//   - A size with a kept one at most STEP of it above it. THE LARGER IS KEPT, so
//     what stands for a dropped size never has more chunks, and the group whose
//     own split gave the dropped size is cut into as many at the kept one (up to
//     1/STEP of them).
//   - A size below FINEST, MakespanSlack of the least the run can take, but for
//     the largest of those. Cutting finer evens out how the run ends, by about
//     one chunk's length, and a chunk that short is within the slack already.
//     That is once for each group that waits on another, so candidates sets no
//     finest size where any does.
func thinned(sizes []float64, step, finest float64) []float64 {
	var kept []float64
	for i := len(sizes) - 1; i >= 0; i-- {
		n := len(kept)
		if n > 0 && kept[n-1] < finest {
			break
		}
		if last := i == 0 || sizes[i] < finest; last || n == 0 || sizes[i]*(1+step) < kept[n-1] {
			kept = append(kept, sizes[i])
		}
	}
	slices.Reverse(kept)
	return kept
}

// candidateSizes is every chunk size some suite's own split could use on
// capacity, plus "everything in one chunk".
func candidateSizes(chunkables []Chunkable, capacity Capacity) []float64 {
	var sizes []float64
	for _, c := range chunkables {
		total := c.load()
		// More chunks than fit at once cannot increase this group's
		// concurrency; it only adds process overhead and candidate
		// simulations. Other suites still sequence independently through the
		// same capacity.
		for k := 1; k <= min(len(c.Items), capacity.abreast(c.chunk())); k++ {
			sizes = append(sizes, total/float64(k))
		}
	}
	sizes = append(sizes, math.Inf(1))
	sort.Float64s(sizes)
	return sizes
}

// chunkCounts is each suite's chunk count for a target chunk size.
func chunkCounts(chunkables []Chunkable, size float64, capacity Capacity) []int {
	counts := make([]int, len(chunkables))
	for i, c := range chunkables {
		total := c.load()
		k := 1
		if !math.IsInf(size, 1) && size > 0 {
			k = int(math.Ceil(total/size - 1e-9))
		}
		k = max(1, min(max(k, c.MinChunks), len(c.Items), capacity.abreast(c.chunk())))
		counts[i] = k
	}
	return counts
}

// build lays out the concrete units for one choice of chunk counts.
func build(atomic []Unit, chunkables []Chunkable, counts []int) (Plan, error) {
	p := Plan{Chunks: map[string][][]Item{}}
	groups := map[string][]string{}
	for i, c := range chunkables {
		if _, dup := groups[c.Group]; dup {
			return Plan{}, fmt.Errorf("sched: duplicate splittable group %q", c.Group)
		}
		chunks := packSorted(c.Items, counts[i])
		p.Chunks[c.Group] = chunks
		ids := make([]string, len(chunks))
		for j := range chunks {
			ids[j] = ChunkID(c.Group, j)
		}
		groups[c.Group] = ids
	}
	expand := func(deps []string) []string {
		var out []string
		for _, d := range deps {
			if ids, ok := groups[d]; ok {
				out = append(out, ids...)
				continue
			}
			out = append(out, d)
		}
		return out
	}
	for _, u := range atomic {
		if strings.Contains(u.ID, "#") {
			return Plan{}, fmt.Errorf("sched: atomic unit ID %q may not contain '#', which names chunks", u.ID)
		}
		u.Deps = expand(u.Deps)
		p.Units = append(p.Units, u)
	}
	for _, c := range chunkables {
		for j, chunk := range p.Chunks[c.Group] {
			est := c.Overhead + c.Span(chunk)
			p.Units = append(p.Units, Unit{ID: ChunkID(c.Group, j), Suite: c.Suite, Deps: expand(c.Deps), Est: est, Slots: c.Slots, Cores: c.Cores})
		}
	}
	return p, nil
}
