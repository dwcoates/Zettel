package measure

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zettel/testrun/internal/redundancy"
)

// Status is one fault's fate in its own package's tests.
type Status string

const (
	Killed    Status = "killed"
	Hung      Status = "hung"      // no test failed, some stalled
	Survived  Status = "survived"  // it changed something and no test failed
	Unchanged Status = "unchanged" // reached, and changed nothing in any test's run
	Unreached Status = "unreached"
)

// FaultResult is one fault and the tests that catch it.
type FaultResult struct {
	redundancy.Fault
	Status Status
	// Killers index Matrix.Tests. They are tests known to catch the fault,
	// not all that would: the search stops once it has some. Leaves are the
	// failing subtests themselves.
	Killers []int    `json:",omitempty"`
	Leaves  []string `json:",omitempty"`
	Hung    []int    `json:",omitempty"`
	// Unrun are tests no attempt reached, because the fault kept ending the
	// process; none of them may be called redundant for it.
	Unrun []int `json:",omitempty"`
	// Grouped says it was cleared only beside other faults, one of which
	// may have hidden it.
	Grouped bool `json:",omitempty"`
	// Proof is the kept test seen to catch it twice, the second time alone, or
	// the kept tests seen to catch it twice together.
	Proof *Proof `json:",omitempty"`
	// Unrepeated says a test failed under it once, or a process whose tests all
	// passed, and nothing was shown to catch it again.
	Unrepeated bool `json:",omitempty"`
}

// Proof is a fault caught by a kept test running alone, or by several in one
// process where none does alone.
type Proof struct {
	// Test is that test, or several for a proof by Together.
	Test int
	// Together are the tests of a proof by several, nil for one's.
	Together []int `json:",omitempty"`
	// Hang says a hang would do, since no test fails under the fault.
	Hang bool `json:",omitempty"`
	// Weak says the fence refused that run something, which may be all the
	// test noticed, and that no test catches the fault otherwise.
	Weak bool `json:",omitempty"`
	// Leaves are the subtests that failed, itself where it holds none, and
	// none for a hang. For a hang of several, those a
	// timeout found running.
	Leaves []string `json:",omitempty"`
}

// several is the Test of a proof by more than one: no index of any.
const several = -1

// tests are those the proof rests on.
func (p *Proof) tests() []int {
	if p.Test == several {
		return p.Together
	}
	return []int{p.Test}
}

// TestResult is one test and what became of it.
type TestResult struct {
	Name, File  string
	Line, Lines int
	Cost        time.Duration
	Pinned      string `json:",omitempty"`
	Keep        bool
	// Faults counts the caught faults that change something in its run: it
	// may catch any of them.
	Faults int
	// Instead are the kept tests seen to catch those of a removed test, each
	// with how many, the ones catching those that say most of it first.
	Instead []string `json:",omitempty"`
	// PutBack is the fault that brought a removed test back.
	PutBack string `json:",omitempty"`
	// Rows are a kept table's, nil for a test that is none.
	Rows *RowResult `json:",omitempty"`
}

// Matrix is one package's measurement.
type Matrix struct {
	Package string
	// Tags are the build tags its tests were compiled under.
	Tags string `json:",omitempty"`
	// Inputs names everything the measurement depends on (its adapter says what),
	// and is empty where they cannot be listed.
	Inputs string
	Tests  []TestResult
	// Faults are the package's own, and those of the packages it uses that
	// some test here is changed by and no kept test there catches.
	Faults []FaultResult
	// Checks are how well one kind of fault stands in for another.
	Checks []HoldOut `json:",omitempty"`
	// Narrowed says the kept tests' rows were measured.
	Narrowed bool `json:",omitempty"`
	// Residue, of a suite that spawns programs, is what it reaches that no
	// unit test measured in the same run catches, per test.
	Residue []Residue `json:",omitempty"`
	Wall    time.Duration
	CPU     time.Duration
	// Resumed says it went on where another stopped: Wall is then the last
	// stretch's alone, and CPU leaves out the earlier ones' builds and traces.
	Resumed bool `json:",omitempty"`
	// about are, for each removed test, the caught faults (by index into
	// Faults) that change something in its run, those that say most of it
	// first (rank): digest.md.
	about [][]int
	// share is how many removed tests each fault does so for.
	share []int
}

// Residue is one traced test's faults that nothing cheaper catches.
type Residue struct {
	Test    string
	Changed int
	// Faults are the ones no measured unit test catches, by key.
	Faults []string
}

// NewMatrix is p's measurement before any fault has run. open says a fault
// of another package is still uncaught.
func NewMatrix(p *Pack, faults []redundancy.Fault, open func(redundancy.Fault) bool) *Matrix {
	x := &Matrix{Package: p.Name, Tags: p.Tags}
	for _, f := range faults {
		changes := func(c *Candidate) bool { return c.Changed != nil && c.Changed.Has(f.ID-1) }
		if f.Pkg == p.Name || !p.Programs && open(f) && slices.ContainsFunc(p.Tests, changes) {
			x.Faults = append(x.Faults, FaultResult{Fault: f})
		}
	}
	for _, c := range p.Tests {
		x.Tests = append(x.Tests, TestResult{Name: c.Name, File: c.File, Line: c.Line, Lines: c.Lines, Cost: c.Cost, Pinned: c.Pinned, Keep: true})
	}
	x.about, x.share = make([][]int, len(x.Tests)), make([]int, len(x.Faults))
	return x
}

// AddResidue fills in what p's tests reach that no measured unit test catches,
// caught naming the package that catches each fault one does.
func (x *Matrix) AddResidue(p *Pack, faults []redundancy.Fault, caught map[int]string) {
	for _, c := range p.Tests {
		r := Residue{Test: c.Name}
		if c.Changed != nil {
			r.Changed = c.Changed.Len()
			for _, f := range faults {
				if c.Changed.Has(f.ID-1) && caught[f.ID] == "" {
					r.Faults = append(r.Faults, f.Key())
				}
			}
		}
		x.Residue = append(x.Residue, r)
	}
}

// catchers are the tests that satisfy fault f: those that fail under it,
// else those that stall.
func (f FaultResult) catchers() []int {
	if len(f.Killers) > 0 {
		return f.Killers
	}
	return f.Hung
}

func (x *Matrix) weights() []redundancy.CoverTest {
	out := make([]redundancy.CoverTest, len(x.Tests))
	for i, t := range x.Tests {
		out[i] = redundancy.CoverTest{Weight: float64(t.Lines) + float64(t.Cost)/float64(time.Millisecond), Pinned: t.Pinned != ""}
	}
	return out
}

// needs are what a kept set must still have: a catcher of every caught
// fault that use admits, and a test reaching every reached one of the
// package's own, so no line a fault stands on goes unrun.
func (x *Matrix) needs(p *Pack, use func(redundancy.Fault) bool) [][]int {
	var out [][]int
	seen := map[string]bool{}
	add := func(tests []int) {
		if len(tests) == 0 {
			return
		}
		key := JoinIDs(tests)
		if !seen[key] {
			seen[key] = true
			out = append(out, tests)
		}
	}
	for _, f := range x.Faults {
		if !use(f.Fault) {
			continue
		}
		add(f.catchers())
		var reach []int
		for t, c := range p.Tests {
			if f.Pkg == p.Name && c.Reached != nil && c.Reached.Has(f.ID-1) {
				reach = append(reach, t)
			}
		}
		add(reach)
		// A test the fault never let run may be the one that catches it.
		if len(f.catchers()) == 0 {
			for _, t := range f.Unrun {
				add([]int{t})
			}
		}
	}
	return out
}

// Choose picks the kept tests, proves the choice (prove.go), then picks the
// rows they need (rows.go).
func (m *Measurer) Choose(ctx context.Context, p *Pack, x *Matrix) error {
	c := newChoice(m, p, x, redundancy.Cover(x.weights(), x.needs(p, func(redundancy.Fault) bool { return true })))
	if err := c.proveAll(ctx); err != nil {
		return err
	}
	if err := c.narrow(ctx); err != nil {
		return err
	}
	x.settle(p, c.keep)
	x.Checks = x.holdOuts(p)
	return nil
}

// settle records the choice, and what stands in for each removed test: of the
// caught faults that change something in its run, which kept test was seen to
// catch each.
func (x *Matrix) settle(p *Pack, keep []bool) {
	for i := range x.Tests {
		x.Tests[i].Keep = keep[i]
	}
	for i, f := range x.Faults {
		if f.Proof == nil && !f.Unrepeated {
			continue
		}
		// Of one never caught twice, any test it changes may be the one that did.
		for t := range changedBy(p, f.ID) {
			if f.Proof != nil {
				x.Tests[t].Faults++
			}
			if !keep[t] {
				x.about[t] = append(x.about[t], i)
				x.share[i]++
			}
		}
	}
	for t := range x.about {
		x.rank(x.about[t])
		x.Tests[t].Instead = x.instead(x.about[t])
	}
}

// instead names the first few that stand in for a removed test, given its
// faults in order, each with how many of them it stands in for.
func (x *Matrix) instead(faults []int) []string {
	var names []string
	count := map[string]int{}
	for _, i := range faults {
		p := x.Faults[i].Proof
		if p == nil {
			continue
		}
		name := x.by(p)
		if count[name]++; count[name] == 1 {
			names = append(names, name)
		}
	}
	names = names[:min(4, len(names))]
	for i, n := range names {
		names[i] = fmt.Sprintf("%s (%d)", n, count[n])
	}
	return names
}

// by names what the proof rests on.
func (x *Matrix) by(p *Proof) string {
	if p.Test == several {
		return fmt.Sprintf("%d kept tests together", len(p.Together))
	}
	return x.Tests[p.Test].Name
}

// HoldOut is a check on the measure itself: tests chosen without looking at
// one kind of fault, and how many of that kind the choice then misses. It
// estimates what the choice misses of the faults no operator here makes.
type HoldOut struct {
	Kind   string
	Caught int
	Missed int
}

// randomFolds is how many parts the random check holds out in turn.
const randomFolds = 10

func (x *Matrix) holdOuts(p *Pack) []HoldOut {
	check := func(kind string, held func(redundancy.Fault) bool) HoldOut {
		keep := redundancy.Cover(x.weights(), x.needs(p, func(f redundancy.Fault) bool { return !held(f) }))
		h := HoldOut{Kind: kind}
		for _, f := range x.Faults {
			// Of a fault no one test catches, the killers are only suspects.
			if len(f.Killers) == 0 || f.Unrepeated || f.Proof != nil && f.Proof.Test == several || !held(f.Fault) {
				continue
			}
			h.Caught++
			if !slices.ContainsFunc(f.Killers, func(t int) bool { return keep[t] }) {
				h.Missed++
			}
		}
		return h
	}
	var out []HoldOut
	kinds := map[string]bool{}
	for _, f := range x.Faults {
		kinds[f.Kind] = true
	}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		out = append(out, check(kind, func(f redundancy.Fault) bool { return f.Kind == kind }))
	}
	for _, c := range p.Checks {
		out = append(out, check(c.Name, c.Held))
	}
	// Whole functions are held out, not single faults: a fault's neighbors
	// in its own function would all but answer for it.
	random := HoldOut{Kind: "one function in ten, each tenth in turn"}
	for fold := range randomFolds {
		h := check("", func(f redundancy.Fault) bool { return foldOf(f) == fold })
		random.Caught += h.Caught
		random.Missed += h.Missed
	}
	return append(out, random)
}

func foldOf(f redundancy.Fault) int {
	h := fnv.New32a()
	io.WriteString(h, f.File+" "+f.Func) //nolint:errcheck // a hash never fails a write
	return int(h.Sum32() % randomFolds)
}

// OutDir is where a package's files are written. A tagged pass of a package
// is a measurement of its own.
func OutDir(dir, importPath, tags string, residue bool) string {
	name := strings.ReplaceAll(importPath, "/", "_")
	if tags != "" {
		name += "+" + tags
	}
	if residue {
		name += "+programs"
	}
	return filepath.Join(dir, name)
}

// ReadMatrix is p's measurement already in dir, nil when there is none of
// the same inputs, or no telling.
func ReadMatrix(dir string, p *Pack, inputs string) (*Matrix, error) {
	if inputs == "" {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(OutDir(dir, p.Name, p.Tags, p.Programs), "matrix.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("measure: %w", err)
	}
	var x Matrix
	if err := json.Unmarshal(b, &x); err != nil {
		return nil, fmt.Errorf("measure: read the measurement of %s in %s: %w", p.Name, dir, err)
	}
	if x.Inputs != inputs {
		return nil, nil
	}
	return &x, nil
}

// Write writes the measurement beneath dir.
func (x *Matrix) Write(dir string) error {
	dir = OutDir(dir, x.Package, x.Tags, len(x.Residue) > 0)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("measure: %w", err)
	}
	if err := draw(filepath.Join(dir, "report.md"), x.report); err != nil {
		return err
	}
	// A suite that is only traced proposes no test to remove.
	if len(x.Residue) == 0 {
		if err := draw(filepath.Join(dir, digestName), x.digest); err != nil {
			return err
		}
	}
	b, err := json.Marshal(x)
	if err != nil {
		return fmt.Errorf("measure: encode the matrix: %w", err)
	}
	// Last and at once: a matrix that is there is whole, and is resumed from.
	whole := filepath.Join(dir, "matrix.json")
	if err := errors.Join(os.WriteFile(whole+".new", b, 0o644), os.Rename(whole+".new", whole)); err != nil {
		return fmt.Errorf("measure: %w", err)
	}
	return nil
}

// draw writes to the file at path what do writes.
func draw(path string, do func(io.Writer)) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("measure: %w", err)
	}
	w := bufio.NewWriter(f)
	do(w)
	if err := errors.Join(w.Flush(), f.Close()); err != nil {
		return fmt.Errorf("measure: write %s: %w", path, err)
	}
	return nil
}

// Summary is the measurement in one line.
func (x *Matrix) Summary() string {
	if len(x.Residue) > 0 {
		return fmt.Sprintf("%s: %d tests traced in %s", x.Package, len(x.Residue), x.Wall.Round(time.Second))
	}
	gone, lines := 0, 0
	for _, t := range x.Tests {
		if !t.Keep {
			gone++
			lines += t.Lines
		}
	}
	narrowed := ""
	if x.Narrowed {
		rows, lines := x.rowsGone()
		narrowed = fmt.Sprintf(" and %d rows of kept tests, %d lines,", rows, lines)
	}
	return fmt.Sprintf("%s: %d of %d tests removable, %d lines,%s %s", x.Package, gone, len(x.Tests), lines, narrowed, x.took())
}

// took is what the measurement cost.
func (x *Matrix) took() string {
	if x.Resumed {
		return fmt.Sprintf("measured for %s of CPU in several stretches, the last of %s", x.CPU.Round(time.Second), x.Wall.Round(time.Second))
	}
	return fmt.Sprintf("measured in %s for %s of CPU", x.Wall.Round(time.Second), x.CPU.Round(time.Second))
}

func (x *Matrix) report(w io.Writer) {
	fmt.Fprintf(w, "# Redundant tests: %s\n\n", x.Package)
	if len(x.Residue) > 0 {
		x.reportResidue(w)
		return
	}
	var gone, lines, all, pinned int
	var saved, total time.Duration
	for _, t := range x.Tests {
		all += t.Lines
		total += t.Cost
		if t.Pinned != "" {
			pinned++
		}
		if !t.Keep {
			gone++
			lines += t.Lines
			saved += t.Cost
		}
	}
	fmt.Fprintf(w, "- Tests: %d, removable: %d, kept unmeasured or pinned: %d\n", len(x.Tests), gone, pinned)
	fmt.Fprintf(w, "- Lines in tests: %d, removable: %d\n", all, lines)
	fmt.Fprintf(w, "- Test time: %s, removable: %s\n", total.Round(time.Millisecond), saved.Round(time.Millisecond))
	status := map[Status]int{}
	unrun, used, usedCaught, weak, grouped := 0, 0, 0, 0, 0
	var unrepeated, together []string
	for _, f := range x.Faults {
		if f.Pkg == x.Package {
			status[f.Status]++
		} else if used++; f.Status == Killed {
			usedCaught++
		}
		if len(f.Unrun) > 0 {
			unrun++
		}
		if f.Proof != nil && f.Proof.Weak {
			weak++
		}
		if f.Proof != nil && f.Proof.Test == several {
			together = append(together, fmt.Sprintf("`%s`: %s", f.Key(), x.tests(f.Proof.Together)))
		}
		if f.Grouped {
			grouped++
		}
		if f.Unrepeated {
			unrepeated = append(unrepeated, f.Key())
		}
	}
	for _, s := range []Status{Killed, Hung, Survived, Unchanged, Unreached} {
		fmt.Fprintf(w, "- Faults %s: %d\n", s, status[s])
	}
	fmt.Fprintf(w, "- Faults of the packages it uses that their own kept tests miss: %d, caught here: %d\n", used, usedCaught)
	fmt.Fprintf(w, "- Faults some test never ran under: %d; caught only where the fence refused the run something: %d\n", unrun, weak)
	fmt.Fprintf(w, "- Faults no test catches alone, caught twice by the kept tests together in one process: %d\n", len(together))
	fmt.Fprintf(w, "- Faults cleared only beside others, one of which may have hidden them: %d\n", grouped)
	fmt.Fprintf(w, "- Cost: %s\n\n", x.took())
	fmt.Fprint(w, "## What the measure misses\n\nTests chosen without one kind of fault, and how many caught faults of that kind the choice loses.\n\n| Kind | Caught | Lost |\n|---|---|---|\n")
	for _, h := range x.Checks {
		fmt.Fprintf(w, "| %s | %d | %d |\n", h.Kind, h.Caught, h.Missed)
	}
	fmt.Fprint(w, "\n## Removable\n\n| Test | At | Lines | Caught faults that change its run | Caught by |\n|---|---|---|---|---|\n")
	for _, t := range x.Tests {
		if !t.Keep {
			fmt.Fprintf(w, "| `%s` | %s:%d | %d | %d | %s |\n", t.Name, t.File, t.Line, t.Lines, t.Faults, strings.Join(t.Instead, ", "))
		}
	}
	x.reportRows(w)
	fmt.Fprint(w, "\n## Pinned and put back\n\n")
	for _, t := range x.Tests {
		if t.Pinned != "" {
			fmt.Fprintf(w, "- `%s`: %s\n", t.Name, t.Pinned)
		}
		if t.PutBack != "" {
			fmt.Fprintf(w, "- `%s`: put back for `%s`\n", t.Name, t.PutBack)
		}
	}
	fmt.Fprintf(w, "\n## Caught only by kept tests together: %d\n\n", len(together))
	for _, k := range together {
		fmt.Fprintf(w, "- %s\n", k)
	}
	fmt.Fprintf(w, "\n## Caught once and never again: %d\n\n", len(unrepeated))
	for _, k := range unrepeated {
		fmt.Fprintf(w, "- `%s`\n", k)
	}
}

// rowsGone counts the rows kept tests can do without, and their lines.
func (x *Matrix) rowsGone() (rows, lines int) {
	for _, t := range x.Tests {
		if t.Rows != nil {
			rows += len(t.Rows.Gone)
			lines += t.Rows.Lines
		}
	}
	return rows, lines
}

func (x *Matrix) reportRows(w io.Writer) {
	if !x.Narrowed {
		return
	}
	rows, lines := x.rowsGone()
	fmt.Fprintf(w, "\n## Removable rows of kept tests: %d, of %d lines\n\n| Test | At | Removable | Lines | Rows |\n|---|---|---|---|---|\n", rows, lines)
	for _, t := range x.Tests {
		if t.Rows == nil || len(t.Rows.Gone) == 0 {
			continue
		}
		var names []string
		for _, r := range t.Rows.Gone {
			names = append(names, "`"+strings.TrimPrefix(r, t.Name+"/")+"`")
		}
		fmt.Fprintf(w, "| `%s` | %s:%d | %d of %d | %d | %s |\n", t.Name, t.File, t.Line, len(t.Rows.Gone), t.Rows.Total, t.Rows.Lines, strings.Join(names, ", "))
	}
	fmt.Fprint(w, "\n### Tables kept whole\n\n")
	for _, t := range x.Tests {
		if t.Rows != nil && t.Rows.Whole != "" {
			fmt.Fprintf(w, "- `%s`: %s\n", t.Name, t.Rows.Whole)
		}
	}
}

func (x *Matrix) reportResidue(w io.Writer) {
	fmt.Fprint(w, "Each test, how many faults change something in its run, and how many of those no unit test measured beside it catches.\n\n| Test | Changed | Uncaught by a unit test |\n|---|---|---|\n")
	for _, r := range x.Residue {
		fmt.Fprintf(w, "| `%s` | %d | %d |\n", r.Test, r.Changed, len(r.Faults))
	}
}
