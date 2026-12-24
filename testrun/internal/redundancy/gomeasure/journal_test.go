package gomeasure

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/gofault"
	"zettel/testrun/internal/redundancy/proc"
)

// A MEASUREMENT CUT ANYWHERE GOES ON WHERE IT STOPPED: together the two run
// what one that was never cut runs, and choose what it chooses.
func TestAMeasurementCutAnywhereGoesOn(t *testing.T) {
	// Arrange: fault 1 has two catchers, 2 one that catches it once and never
	// again, 3 a crash, 4 nothing.
	measured := func(dir string, cut int) (runs []string, kept string, err error) {
		b := &binary{
			does:  map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "2": {"TestB": fails}, "3": {"TestC": crashes}},
			lasts: map[string]int{"2 TestB": 1},
		}
		m, p, x := bench(t, b, 4, 0, "TestA", "TestB", "TestC")
		for i, c := range p.tests {
			c.cost = time.Duration(i+1) * time.Millisecond
		}
		if p.journal, err = openJournal(dir, "inputs"); err != nil {
			t.Fatal(err)
		}
		if cut < 0 {
			// What the first saw of a test that fails once is over for the second.
			for name := range b.lasts {
				b.lasts[name] = 0
			}
		}
		exec := m.tests.Exec
		m.tests.Exec = func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
			if len(b.runs) == cut {
				return proc.Result{}, errors.New("cut")
			}
			return exec(ctx, c)
		}
		if err = m.kills(context.Background(), p, x); err == nil {
			err = m.choose(context.Background(), p, x)
		}
		return b.runs, x.kept(), errors.Join(err, p.journal.close())
	}
	want, kept, err := measured(t.TempDir(), 1<<20)
	if err != nil || len(want) < 8 {
		t.Fatalf("the measurement never cut: %v after %q", err, want)
	}
	// The one catch that does not repeat must have been seen before the cut.
	seen := slices.IndexFunc(want, func(r string) bool { return strings.HasPrefix(r, "2 ") }) + 1
	for cut := seen; cut < len(want); cut++ {
		dir := t.TempDir()

		// Act
		first, _, stopped := measured(dir, cut)
		second, again, err := measured(dir, -1)

		// Assert
		if stopped == nil || err != nil {
			t.Fatalf("cut after %d: the first ended with %v, the second with %v", cut, stopped, err)
		}
		if got := slices.Concat(first, second); !slices.Equal(got, want) || again != kept {
			t.Errorf("cut after %d: runs %q, keeping %q, want %q, keeping %q", cut, got, again, want, kept)
		}
	}
}

func TestMeasureGoesOnFromItsJournal(t *testing.T) {
	// Arrange: a package whose measurement breaks after its traces.
	module, out := writeModule(t, shop), t.TempDir()
	journal := filepath.Join(outDir(out, "shop/price", "", false), journalName)
	runs, traces := 0, 0
	breaking := func(after int) proc.Exec {
		runs, traces = 0, 0
		return func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
			if runs++; runs > after {
				return proc.Result{}, errors.New("cut")
			}
			for _, kv := range c.Env {
				if strings.HasPrefix(kv, gofault.EnvTrace+"=") {
					traces++
				}
			}
			return proc.OSExec(ctx, c)
		}
	}
	alone := func(c *Config) { c.Jobs = 1 }

	// Act
	_, _, stopped := measureWith(t, module, out, proc.OSExec, breaking(9), alone, Suite{Package: "./price"})
	_, left := os.Stat(journal)
	xs, said, err := measureWith(t, module, out, proc.OSExec, breaking(1<<20), alone, Suite{Package: "./price"})

	// Assert
	if stopped == nil || left != nil {
		t.Fatalf("the first ended with %v, its journal: %v", stopped, left)
	}
	if err != nil || traces != 0 || !strings.Contains(said, "going on where a measurement stopped, 5 processes in") {
		t.Fatalf("the second (%v) traced %d times:\n%s", err, traces, said)
	}
	if got := xs["price"].kept(); got != "TestOf TestSkips" {
		t.Errorf("it keeps %q", got)
	}
	if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the journal of a whole measurement: %v", err)
	}
}

// opened is the journal in dir, closed when the test ends.
func opened(t *testing.T, dir, inputs string) *journal {
	t.Helper()
	j, err := openJournal(dir, inputs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.close() }) //nolint:errcheck // a test may have closed it
	return j
}

func TestTheJournalAnswersEachProcessOnce(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first := opened(t, dir, "inputs")
	runs := []proc.Result{
		{Lines: []proc.Line{{At: time.Second, Text: "one\ttwo"}}, Exit: 1, CPU: 2 * time.Second},
		{TimedOut: true, Exit: -1, CPU: time.Second},
	}
	for _, r := range runs {
		if err := first.record("a", r); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.record("a", proc.Result{Exit: -1}); err != nil {
		t.Fatal(err)
	}
	_, own, _ := first.answer("a")

	// Act
	j := opened(t, dir, "inputs")
	held := j.held()
	one, _, err1 := j.answer("a")
	two, _, err2 := j.answer("a")
	_, more, err3 := j.answer("a")
	_, other, err4 := j.answer("b")

	// Assert
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		t.Fatal(err)
	}
	if held != 2 || own || more || other {
		t.Errorf("it holds %d; the first is answered by its own runs: %t, a third time: %t, for another process: %t", held, own, more, other)
	}
	if !reflect.DeepEqual([]proc.Result{one, two}, runs) || j.cpu != 3*time.Second {
		t.Errorf("answers %+v and %+v for %s", one, two, j.cpu)
	}
}

func TestTheJournalOfOtherInputsIsNotTakenUp(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	if err := opened(t, dir, "before").record("a", proc.Result{}); err != nil {
		t.Fatal(err)
	}

	// Act
	held := opened(t, dir, "now").held()

	// Assert
	b, err := os.ReadFile(filepath.Join(dir, journalName))
	if err != nil || held != 0 || string(b) != "now\n" {
		t.Fatalf("it holds %d, and the file %q (%v)", held, b, err)
	}
}

func TestAMeasurementOfNoListedInputsKeepsNoJournal(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "package")

	// Act
	j, err := openJournal(dir, "")
	err = errors.Join(err, j.record("a", proc.Result{}), j.drop(), j.close())

	// Assert
	if _, none := os.Stat(dir); err != nil || !errors.Is(none, os.ErrNotExist) {
		t.Fatalf("journal: %v, its directory: %v", err, none)
	}
}

func TestADamagedJournal(t *testing.T) {
	cases := []struct {
		name, records string
		held          int
		open, answer  string
	}{
		{"a record cut off is dropped", "a AAAA\na AA", 1, "", "cannot be read"},
		{"a line that is no record", "nonsense\n", 0, `holds the line "nonsense"`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := filepath.Join(dir, journalName)
			if err := os.WriteFile(path, []byte("inputs\n"+tc.records), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			j, err := openJournal(dir, "inputs")

			// Assert
			if tc.open != "" {
				if err == nil || !strings.Contains(err.Error(), tc.open) || !strings.Contains(err.Error(), "remove it") {
					t.Fatalf("open: %v", err)
				}
				return
			}
			if err != nil || j.held() != tc.held {
				t.Fatalf("open: %v, holding %d", err, j.held())
			}
			defer j.close() //nolint:errcheck // nothing was written
			if _, _, err := j.answer("a"); err == nil || !strings.Contains(err.Error(), tc.answer) || !strings.Contains(err.Error(), path) {
				t.Errorf("answer: %v", err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "inputs\na AAAA\n" {
				t.Errorf("the file is left as %q (%v)", b, err)
			}
		})
	}
}

func TestTheJournalKeepsTraces(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	set := func(is ...int) redundancy.IndexSet {
		s := redundancy.NewIndexSet(70)
		for _, i := range is {
			s.Add(i)
		}
		return s
	}
	traced := func() *pack {
		return &pack{started: candidate{reached: set(1), changed: set()}, tests: []*candidate{
			{name: "TestA", file: "a_test.go", cost: time.Second, reached: set(1, 69), changed: set(69)},
			{name: "TestB", file: "a_test.go", pinned: "it skips here"},
		}}
	}
	bare := func(names ...string) *pack {
		p := &pack{}
		for _, n := range names {
			p.tests = append(p.tests, &candidate{name: n, file: "a_test.go"})
		}
		return p
	}
	j := opened(t, dir, "inputs")
	if done, err := j.answerTraces(bare("TestA", "TestB")); done || err != nil {
		t.Fatalf("an empty journal answers %t (%v)", done, err)
	}
	if err := j.recordTraces(traced()); err != nil {
		t.Fatal(err)
	}

	// Act
	p := bare("TestA", "TestB")
	done, err := opened(t, dir, "inputs").answerTraces(p)
	_, fewer := opened(t, dir, "inputs").answerTraces(bare("TestA"))
	_, others := opened(t, dir, "inputs").answerTraces(bare("TestA", "TestC"))

	// Assert
	if !done || err != nil || !reflect.DeepEqual(p, traced()) {
		t.Errorf("answered %t (%v): %+v", done, err, p)
	}
	if fewer == nil || !strings.Contains(fewer.Error(), "the traces of 2 tests, not 1") {
		t.Errorf("for fewer tests: %v", fewer)
	}
	if others == nil || !strings.Contains(others.Error(), "the traces of TestB where TestC stands") {
		t.Errorf("for other tests: %v", others)
	}
}

func TestAJournalThatCannotBeWrittenEndsTheMeasurement(t *testing.T) {
	// Arrange
	m, p, _ := bench(t, &binary{}, 1, 0, "TestA")
	p.journal = opened(t, t.TempDir(), "inputs")
	if err := p.journal.close(); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := m.try(context.Background(), p, []int{1}, []int{0}, 1)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "write the journal") {
		t.Fatalf("try: %v", err)
	}
}
