package measure

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
)

// chosen runs the choice over a binary whose kills are already known.
func chosen(t *testing.T, b *binary, x *Matrix, m *Measurer, p *Pack) {
	t.Helper()
	if err := m.Choose(context.Background(), p, x); err != nil {
		t.Fatal(err)
	}
}

// digested is what a reader is given of x.
func digested(x *Matrix) string {
	var b strings.Builder
	x.digest(&b)
	return b.String()
}

func TestChooseRemovesWhatTheOthersCatch(t *testing.T) {
	// Arrange
	b := &binary{does: map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "2": {"TestA": fails}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
	x.Faults[0].Killers, x.Faults[1].Killers = []int{0, 1}, []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if x.kept() != "TestA" || strings.Join(x.Tests[1].Instead, ",") != "TestA (2)" || x.Tests[1].Faults != 2 {
		t.Fatalf("tests %+v", x.Tests)
	}
	if got := digested(x); !strings.Contains(got, "- 1: `a.go:1:0:negate` in `f` -> `TestA`\n- 1: `a.go:2:0:negate` in `f` -> `TestA`\n") {
		t.Fatalf("digest:\n%s", got)
	}
}

func TestAStandInSeenOnlyWhereTheFenceRefusedIsMarked(t *testing.T) {
	// Arrange
	b := &binary{does: map[string]map[string]behavior{"1": {"TestA": refusals}}}
	m, p, x := bench(t, b, 1, time.Millisecond, "TestA", "TestB")
	x.Faults[0].Killers = []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if got := digested(x); !strings.Contains(got, "1. `a.go:1:0:negate` in `f`, shared by 1: only where the fence refused, by `TestA`\n") || !strings.Contains(got, "- Look at first: 1\n") {
		t.Fatalf("digest:\n%s", got)
	}
}

func TestChooseKeepsATestReachingWhatNoOtherDoes(t *testing.T) {
	// Arrange: neither catches anything; only B reaches fault 2.
	b := &binary{}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
	p.Tests[0].Reached = redundancy.NewIndexSet(2)
	p.Tests[0].Reached.Add(0)

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if x.kept() != "TestB" {
		t.Fatalf("keeps %q", x.kept())
	}
}

func TestChooseKeepsATestTheFaultNeverLetRun(t *testing.T) {
	// Arrange
	b := &binary{}
	m, p, x := bench(t, b, 1, time.Millisecond, "TestA", "TestB")
	x.Faults[0].Unrun = []int{0, 1}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if x.kept() != "TestA TestB" {
		t.Fatalf("keeps %q", x.kept())
	}
}

func TestAnotherPackagesFaultIsHeldOnlyWhileUncaught(t *testing.T) {
	// Arrange
	m, p, _ := bench(t, &binary{}, 2, time.Millisecond, "TestA")
	m.Faults[0].Pkg, m.Faults[1].Pkg = "q", "q"

	// Act
	x := NewMatrix(p, m.Faults, func(f redundancy.Fault) bool { return f.ID == 2 })

	// Assert
	if len(x.Faults) != 1 || x.Faults[0].ID != 2 {
		t.Fatalf("faults %+v", x.Faults)
	}
}

func TestAHoldOutCountsWhatTheChoiceMissesOfItsKind(t *testing.T) {
	// Arrange: only A catches the one query fault, B the rest.
	_, p, x := bench(t, &binary{}, 2, time.Millisecond, "TestA", "TestB")
	x.Faults[0].Kind, x.Faults[0].Killers = "queries", []int{0}
	x.Faults[1].Kind, x.Faults[1].Killers = "statements", []int{1}
	p.Checks = []Check{{Name: "the adapter's own", Held: func(f redundancy.Fault) bool { return f.ID == 2 }}}
	x.Faults[0].Func, x.Faults[1].Func = "f", "f"

	// Act
	got := x.holdOuts(p)

	// Assert
	want := []HoldOut{{"queries", 1, 1}, {"statements", 1, 1}, {"the adapter's own", 1, 1}}
	// One caught only by several has no killer to look for.
	x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1}}
	if h := x.holdOuts(p)[0]; h.Caught != 0 {
		t.Errorf("of a fault no test catches alone it says %+v", h)
	}
	if len(got) != 4 || !slices.Equal(got[:3], want) || got[3].Caught != 2 {
		t.Fatalf("checks %+v, want %+v and one of whole functions", got, want)
	}
}

func TestWriteAndRead(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	_, p, x := bench(t, &binary{}, 1, time.Millisecond, "TestA", "TestB")
	x.Inputs, x.Tests[1].Keep, x.Faults[0].Status, x.Faults[0].Grouped = "same", false, Killed, true

	// Act
	if err := x.Write(dir); err != nil {
		t.Fatal(err)
	}
	same, err := ReadMatrix(dir, p, "same")
	other, otherErr := ReadMatrix(dir, p, "other")
	none, noneErr := ReadMatrix(t.TempDir(), p, "same")
	p.Tags = "slow"
	tagged, taggedErr := ReadMatrix(dir, p, "same")
	p.Tags = ""

	// Assert
	if err != nil || same == nil || same.kept() != "TestA" {
		t.Errorf("read %+v (%v)", same, err)
	}
	if other != nil || otherErr != nil || none != nil || noneErr != nil {
		t.Errorf("other inputs read %v (%v), an empty directory %v (%v)", other, otherErr, none, noneErr)
	}
	if tagged != nil || taggedErr != nil {
		t.Errorf("a pass under other tags reads %v (%v)", tagged, taggedErr)
	}
	report, err := os.ReadFile(filepath.Join(dir, "p", "report.md"))
	if b, err := os.ReadFile(filepath.Join(dir, "p", "digest.md")); err != nil || !strings.Contains(string(b), "### `TestB` (a_test.go:0, 10 lines)") {
		t.Errorf("digest.md (%v): %s", err, b)
	}
	if err != nil || !strings.Contains(string(report), "| `TestB` | a_test.go:0 | 10 |") || !strings.Contains(string(report), "- Tests: 2, removable: 1,") || !strings.Contains(string(report), "may have hidden them: 1\n") {
		t.Errorf("report (%v):\n%s", err, report)
	}
	if err := os.WriteFile(filepath.Join(dir, "p", "matrix.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMatrix(dir, p, "same"); err == nil || !strings.Contains(err.Error(), "read the measurement of p") {
		t.Errorf("a cut-short file reads as %v", err)
	}
}

// WHERE NO ONE CAN SAY WHAT A TEST READS, nothing earlier is taken up.
func TestAMeasurementOfUnlistedInputsIsNeverRead(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	_, p, x := bench(t, &binary{}, 1, time.Millisecond, "TestA")
	if err := x.Write(dir); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := ReadMatrix(dir, p, x.Inputs)

	// Assert
	if got != nil || err != nil {
		t.Fatalf("read %+v (%v)", got, err)
	}
}

func TestResidueIsWhatNoUnitTestCatches(t *testing.T) {
	// Arrange
	m, p, _ := bench(t, &binary{}, 3, time.Millisecond, "TestA")
	p.Programs = true
	x := NewMatrix(p, m.Faults, nil)

	// Act
	x.AddResidue(p, m.Faults, map[int]string{2: "q"})

	// Assert
	r := x.Residue[0]
	if r.Changed != 3 || strings.Join(r.Faults, ",") != "a.go:1:0:negate,a.go:3:0:negate" {
		t.Fatalf("residue %+v", r)
	}
}
