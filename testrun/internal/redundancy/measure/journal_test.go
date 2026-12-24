package measure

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
)

// A MEASUREMENT CUT ANYWHERE GOES ON WHERE IT STOPPED: together the two run
// what one that was never cut runs, and choose what it chooses.
func TestAMeasurementCutAnywhereGoesOn(t *testing.T) {
	cases := []struct {
		name string
		// cost is a test's, TestC's twice that.
		cost time.Duration
	}{
		{"each fault alone against every test", time.Millisecond},
		{"each alone, then among a few, then among many", time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { cutAnywhere(t, tc.cost) })
	}
}

func cutAnywhere(t *testing.T, cost time.Duration) {
	// Arrange: fault 1 has two catchers that cost the same, 2 one that catches
	// it once and never again, 3 a crash, 4 nothing.
	measured := func(dir string, cut int) (runs []string, kept string, err error) {
		b := &binary{
			does:  map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "2": {"TestB": fails}, "3": {"TestC": crashes}},
			lasts: map[string]int{"2 TestB": 1},
			cut:   max(cut, 0),
		}
		m, p, x := bench(t, b, 4, cost, "TestA", "TestB", "TestC")
		p.Tests[2].Cost = 2 * cost
		if p.Journal, err = OpenJournal(dir, "head"); err != nil {
			t.Fatal(err)
		}
		if cut < 0 {
			// What the first saw of a test that fails once is over for the second.
			b.lasts["2 TestB"] = 0
		}
		if err = m.Kills(context.Background(), p, x); err == nil {
			err = m.Choose(context.Background(), p, x)
		}
		return b.runs, x.kept(), errors.Join(err, p.Journal.Close())
	}
	want, kept, err := measured(t.TempDir(), 1<<20)
	if err != nil || len(want) < 8 {
		t.Fatalf("the measurement never cut: %v after %q", err, want)
	}
	// The one catch that does not repeat must have been seen before the cut.
	seen := slices.IndexFunc(want, func(r string) bool {
		ids, tests, _ := strings.Cut(r, " ")
		return strings.Contains(ids, "2") && strings.Contains(tests, "TestB")
	}) + 1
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

// opened is the journal in dir.
func opened(t *testing.T, dir, head string) *Journal {
	t.Helper()
	j, err := OpenJournal(dir, head)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func closed(t *testing.T, j *Journal) {
	t.Helper()
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTheJournalAnswersEachProcessOnce(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first := opened(t, dir, "head")
	runs := []Ending{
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
	held := j.Held()
	one, _, err1 := j.answer("a")
	two, _, err2 := j.answer("a")
	_, more, err3 := j.answer("a")
	_, other, err4 := j.answer("b")

	// Assert
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		t.Fatal(err)
	}
	if held != 2 || !j.Resumed || own || more || other {
		t.Errorf("it holds %d; the first is answered by its own runs: %t, a third time: %t, for another process: %t", held, own, more, other)
	}
	if !reflect.DeepEqual([]Ending{one, two}, runs) || j.CPU != 3*time.Second {
		t.Errorf("answers %+v and %+v for %s", one, two, j.CPU)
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
		if err := j.record(step.name, Ending{Exit: step.exit}); err != nil {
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
	if err := j.record("a", Ending{}); err != nil {
		t.Fatal(err)
	}
	closed(t, j)

	// Act
	j = opened(t, dir, "now")
	defer closed(t, j)

	// Assert
	b, err := os.ReadFile(filepath.Join(dir, journalName))
	if err != nil || j.Held() != 0 || j.Resumed || string(b) != "now\n" {
		t.Fatalf("it holds %d, and the file %q (%v)", j.Held(), b, err)
	}
}

func TestTheHeadNamesWhatTheProcessesRanUnder(t *testing.T) {
	if a, b, c := JournalHead("i", 2), JournalHead("i", 1), JournalHead("j", 2); a == b || a == c {
		t.Errorf("heads %q, %q and %q", a, b, c)
	}
	if got := JournalHead("", 2); got != "" {
		t.Errorf("with inputs that cannot be listed it is %q", got)
	}
}

func TestTwoMeasurementsNeverShareAJournal(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first := opened(t, dir, "head")

	// Act
	_, during := OpenJournal(dir, "other")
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
	j, err := OpenJournal(dir, "")
	err = errors.Join(err, j.record("a", Ending{}), j.RecordTraces(&Pack{}), j.Finish(), j.Close())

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
			j, err := OpenJournal(dir, "head")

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
			if j.Held() != tc.held {
				t.Errorf("it holds %d", j.Held())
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
	traced := func() *Pack {
		return &Pack{Started: Candidate{Reached: set(1), Changed: set()}, Tests: []*Candidate{
			{Name: "TestA", File: "a_test.go", Cost: time.Second, Reached: set(1, 69), Changed: set(69)},
			{Name: "TestB", File: "a_test.go", Pinned: "it skips here"},
		}}
	}
	bare := func(names ...string) *Pack {
		p := &Pack{}
		for _, n := range names {
			p.Tests = append(p.Tests, &Candidate{Name: n, File: "a_test.go"})
		}
		return p
	}
	j := opened(t, dir, "head")
	if done, err := j.AnswerTraces(bare("TestA", "TestB")); done || err != nil {
		t.Fatalf("an empty journal answers %t (%v)", done, err)
	}
	if err := j.RecordTraces(traced()); err != nil {
		t.Fatal(err)
	}
	closed(t, j)
	j = opened(t, dir, "head")
	defer closed(t, j)

	// Act
	p := bare("TestA", "TestB")
	done, err := j.AnswerTraces(p)
	_, fewer := j.AnswerTraces(bare("TestA"))
	_, others := j.AnswerTraces(bare("TestA", "TestC"))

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
	p.Journal = opened(t, t.TempDir(), "head")
	closed(t, p.Journal)

	// Act
	_, err := m.try(context.Background(), p, []int{1}, []int{0}, 1)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "write the journal") {
		t.Fatalf("try: %v", err)
	}
}
