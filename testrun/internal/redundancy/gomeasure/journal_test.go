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
	// Arrange: fault 1 has two catchers that cost the same, 2 one that catches
	// it once and never again, 3 a crash, 4 nothing.
	measured := func(dir string, cut int) (runs []string, kept string, err error) {
		b := &binary{
			does:  map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "2": {"TestB": fails}, "3": {"TestC": crashes}},
			lasts: map[string]int{"2 TestB": 1},
		}
		m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB", "TestC")
		p.tests[2].cost = 2 * time.Millisecond
		if p.journal, err = openJournal(dir, "head"); err != nil {
			t.Fatal(err)
		}
		if cut < 0 {
			// What the first saw of a test that fails once is over for the second.
			b.lasts["2 TestB"] = 0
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
	// Arrange: measurements of one package that break after so many runs, each
	// of a CPU hour.
	module := writeModule(t, shop)
	price := filepath.Join(module, "price", "price_test.go")
	run := func(t *testing.T, out string, after int) (x *Matrix, said string, traces, runs int, err error) {
		xs, said, err := measureWith(t, module, out, proc.OSExec, func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
			if runs++; runs > after {
				return proc.Result{}, errors.New("cut")
			}
			for _, kv := range c.Env {
				if strings.HasPrefix(kv, gofault.EnvTrace+"=") {
					traces++
				}
			}
			res, err := proc.OSExec(ctx, c)
			res.CPU = time.Hour
			return res, err
		}, func(c *Config) { c.Jobs = 1 }, Suite{Package: "./price"})
		return xs["price"], said, traces, runs, err
	}
	journal := func(out string) string { return filepath.Join(outDir(out, "shop/price", "", false), journalName) }

	t.Run("of the same inputs", func(t *testing.T) {
		// Arrange: four traces, then five faulted runs.
		out := t.TempDir()
		_, _, _, _, stopped := run(t, out, 9)
		_, left := os.Stat(journal(out))

		// Act
		x, said, traces, runs, err := run(t, out, 1<<20)

		// Assert
		if stopped == nil || left != nil {
			t.Fatalf("the first ended with %v, its journal: %v", stopped, left)
		}
		if err != nil || traces != 0 || !strings.Contains(said, "going on where a measurement stopped, 5 processes in") {
			t.Fatalf("the second (%v) traced %d times:\n%s", err, traces, said)
		}
		if got := x.kept(); got != "TestOf TestSkips" {
			t.Errorf("it keeps %q", got)
		}
		if hours := int(x.CPU / time.Hour); !x.Resumed || hours != runs+5 {
			t.Errorf("resumed: %t, for %d hours of CPU in %d runs and 5 recorded", x.Resumed, hours, runs)
		}
		if !strings.Contains(x.Summary(), "in several stretches, the last of") {
			t.Errorf("it says %q", x.Summary())
		}
		if _, err := os.Stat(journal(out)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the journal of a whole measurement: %v", err)
		}
	})

	t.Run("not of a changed test", func(t *testing.T) {
		// Arrange
		out := t.TempDir()
		_, _, _, _, stopped := run(t, out, 9)
		if err := os.WriteFile(price, []byte(shop["price/price_test.go"]+"\n// changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Act
		x, said, traces, _, err := run(t, out, 1<<20)

		// Assert
		if stopped == nil || err != nil || traces != 4 || x.Resumed || strings.Contains(said, "going on where") {
			t.Fatalf("after %v, the second (%v) traced %d times:\n%s", stopped, err, traces, said)
		}
	})
}

// opened is the journal in dir.
func opened(t *testing.T, dir, head string) *journal {
	t.Helper()
	j, err := openJournal(dir, head)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func closed(t *testing.T, j *journal) {
	t.Helper()
	if err := j.close(); err != nil {
		t.Fatal(err)
	}
}

func TestTheJournalAnswersEachProcessOnce(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first := opened(t, dir, "head")
	runs := []ending{
		{Failed: map[string][]string{"TestA": {"TestA/one"}}, Left: []string{"TestB"}, Skipped: []string{"TestC"}, Current: "TestB", Exit: 1, Refused: true, CPU: 2 * time.Second},
		{TimedOut: []string{"TestA"}, Stalled: true, Exit: -1, CPU: time.Second},
	}
	for _, e := range runs {
		if err := first.record("a", e); err != nil {
			t.Fatal(err)
		}
	}
	_, own, _ := first.answer("a")
	closed(t, first)

	// Act
	j := opened(t, dir, "head")
	defer closed(t, j)
	held := j.held()
	one, _, err1 := j.answer("a")
	two, _, err2 := j.answer("a")
	_, more, err3 := j.answer("a")
	_, other, err4 := j.answer("b")

	// Assert
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		t.Fatal(err)
	}
	if held != 2 || !j.resumed || own || more || other {
		t.Errorf("it holds %d; the first is answered by its own runs: %t, a third time: %t, for another process: %t", held, own, more, other)
	}
	if !reflect.DeepEqual([]ending{one, two}, runs) || j.cpu != 3*time.Second {
		t.Errorf("answers %+v and %+v for %s", one, two, j.cpu)
	}
}

// WHAT ENDS A MEASUREMENT MAY END ITS PROCESSES FIRST, which would read as
// caught faults. One a signal ended is kept once another ends otherwise, in
// its own place: a later pass must never answer for it.
func TestAProcessASignalEndedIsKeptOnceAnotherEndsOtherwise(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	j := opened(t, dir, "head")
	for _, step := range []struct {
		name string
		exit int
	}{{"a", -1}, {"b", 0}, {"a", 0}, {"c", -1}} {
		if err := j.record(step.name, ending{Exit: step.exit}); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, j)

	// Act
	j = opened(t, dir, "head")
	defer closed(t, j)
	first, _, err := j.answer("a")
	second, _, again := j.answer("a")
	_, last, never := j.answer("c")

	// Assert
	if err := errors.Join(err, again, never); err != nil {
		t.Fatal(err)
	}
	if first.Exit != -1 || second.Exit != 0 || last {
		t.Fatalf("answers exit %d, then %d; the last one is kept: %t", first.Exit, second.Exit, last)
	}
}

func TestAJournalOfAnotherHeadIsNotTakenUp(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	j := opened(t, dir, "before")
	if err := j.record("a", ending{}); err != nil {
		t.Fatal(err)
	}
	closed(t, j)

	// Act
	j = opened(t, dir, "now")
	defer closed(t, j)

	// Assert
	b, err := os.ReadFile(filepath.Join(dir, journalName))
	if err != nil || j.held() != 0 || j.resumed || string(b) != "now\n" {
		t.Fatalf("it holds %d, and the file %q (%v)", j.held(), b, err)
	}
}

func TestTheHeadNamesWhatTheProcessesRanUnder(t *testing.T) {
	if a, b, c := journalHead("i", 2), journalHead("i", 1), journalHead("j", 2); a == b || a == c {
		t.Errorf("heads %q, %q and %q", a, b, c)
	}
	if got := journalHead("", 2); got != "" {
		t.Errorf("with inputs that cannot be listed it is %q", got)
	}
}

func TestTwoMeasurementsNeverShareAJournal(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first := opened(t, dir, "head")

	// Act
	_, during := openJournal(dir, "other")
	closed(t, first)
	after := opened(t, dir, "head")
	defer closed(t, after)

	// Assert
	if during == nil || !strings.Contains(during.Error(), "another measurement is writing the journal "+filepath.Join(dir, journalName)) {
		t.Fatalf("a second one opens it: %v", during)
	}
}

func TestAJournalRemovedAsItIsOpenedIsNotWritten(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), journalName)
	create := func() *os.File {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() }) //nolint:errcheck // nothing is written to it
		return f
	}
	f := create()

	// Act
	there := stillNamed(f, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	gone := stillNamed(f, path)
	create()
	replaced := stillNamed(f, path)

	// Assert
	if there != nil || gone == nil || replaced == nil || !strings.Contains(gone.Error(), "another measurement is writing") {
		t.Fatalf("in place: %v, removed: %v, replaced: %v", there, gone, replaced)
	}
}

func TestAMeasurementOfNoListedInputsKeepsNoJournal(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "package")

	// Act
	j, err := openJournal(dir, "")
	err = errors.Join(err, j.record("a", ending{}), j.recordTraces(&pack{}), j.finish(), j.close())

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
			if err := os.WriteFile(path, []byte("head\n"+tc.records), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			j, err := openJournal(dir, "head")

			// Assert
			if tc.open != "" {
				if err == nil || !strings.Contains(err.Error(), tc.open) || !strings.Contains(err.Error(), "remove it") {
					t.Fatalf("open: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer closed(t, j)
			if j.held() != tc.held {
				t.Errorf("it holds %d", j.held())
			}
			if _, _, err := j.answer("a"); err == nil || !strings.Contains(err.Error(), tc.answer) || !strings.Contains(err.Error(), path) {
				t.Errorf("answer: %v", err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "head\na AAAA\n" {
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
	j := opened(t, dir, "head")
	if done, err := j.answerTraces(bare("TestA", "TestB")); done || err != nil {
		t.Fatalf("an empty journal answers %t (%v)", done, err)
	}
	if err := j.recordTraces(traced()); err != nil {
		t.Fatal(err)
	}
	closed(t, j)
	j = opened(t, dir, "head")
	defer closed(t, j)

	// Act
	p := bare("TestA", "TestB")
	done, err := j.answerTraces(p)
	_, fewer := j.answerTraces(bare("TestA"))
	_, others := j.answerTraces(bare("TestA", "TestC"))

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
	p.journal = opened(t, t.TempDir(), "head")
	closed(t, p.journal)

	// Act
	_, err := m.try(context.Background(), p, []int{1}, []int{0}, 1)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "write the journal") {
		t.Fatalf("try: %v", err)
	}
}
