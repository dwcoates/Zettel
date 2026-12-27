package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// rowMoves takes the row and all it needs out of the store.
var rowMoves = []string{
	"store Row rows",
	"store ErrNoName rows",
	"store Row.check - Check",
}

func TestPlanMovesATypeWithItsMethodsAndComments(t *testing.T) {
	files, _ := planned(t, slices.Clone(rowMoves)...)

	want := `package rows

import (
	"errors"
	"strings"
)

// Row is one row.
type Row struct {
	Name string
	// note is the row's remark.
	note string
}

// Title is the row's name in capitals.
func (r Row) Title() string { return strings.ToUpper(r.Name) }

// Check refuses a row without a name.
func (r *Row) Check() error {
	if r.Name == "" {
		return ErrNoName
	}
	return nil
}

// ErrNoName refuses a nameless row.
var ErrNoName = errors.New("no name")
`
	if got := files["rows/rows.go"]; got != want {
		t.Errorf("rows/rows.go is\n%s\nwant\n%s", got, want)
	}
}

func TestPlanLeavesAnAliasForEachNameOthersMayUse(t *testing.T) {
	files, _ := planned(t, append(slices.Clone(rowMoves), "store limit rows Limit", "store Red rows", "store Blue rows")...)

	want := `package store

import (
	"zettel/fixture/rows"
)

type (
	Row = rows.Row
)

const (
	Blue  = rows.Blue
	Red   = rows.Red
	limit = rows.Limit
)

var (
	ErrNoName = rows.ErrNoName
)
`
	if got := files["store/moved.go"]; got != want {
		t.Errorf("store/moved.go is\n%s\nwant\n%s", got, want)
	}
}

func TestPlanLeavesNoAliasNobodyCanUse(t *testing.T) {
	files, _ := planned(t, "store unused rows")

	if got, left := files["store/moved.go"]; left {
		t.Errorf("an unexported name nothing uses left an alias:\n%s", got)
	}
}

func TestPlanLeavesNoAliasForATest(t *testing.T) {
	files, _ := planned(t, append(slices.Clone(rowMoves), "store Store rows", "store limit rows", "store TestAdd rows")...)

	if got := files["rows/store_test.go"]; !strings.Contains(got, "func TestAdd(") {
		t.Errorf("rows/store_test.go does not hold the test:\n%s", got)
	}
	if got, left := files["store/moved_test.go"]; left {
		t.Errorf("the test left an alias:\n%s", got)
	}
}

func TestPlanChangesOnlyWhatLosesADeclaration(t *testing.T) {
	files, removed := planned(t, slices.Clone(rowMoves)...)

	got := slices.Sorted(maps.Keys(files))
	if want := []string{"rows/rows.go", "store/moved.go", "store/rows.go", "store/store.go"}; !slices.Equal(got, want) || removed != nil {
		t.Errorf("the plan writes %q and removes %q, want %q written alone", got, removed, want)
	}
	if text := files["store/store.go"]; !strings.Contains(text, "r.Check()") || !strings.Contains(text, "rows []Row") {
		t.Errorf("store/store.go does not take the member's new name and keep the alias:\n%s", text)
	}
	if text := files["store/rows.go"]; strings.Contains(text, `"errors"`) || strings.Contains(text, "type Row") {
		t.Errorf("store/rows.go keeps something of what left:\n%s", text)
	}
}

func TestPlanNamesTheOriginalOfAnAliasTheMovedTextUses(t *testing.T) {
	files, _ := planned(t, "store Remark notes")

	want := `package notes

import (
	"zettel/fixture/held"
)

// Remark is what a row is remarked with.
type Remark struct{ About held.HeldID }
`
	if got := files["notes/remark.go"]; got != want {
		t.Errorf("notes/remark.go is\n%s\nwant\n%s", got, want)
	}
}

func TestPlanMovesOneConstantOutOfItsGroup(t *testing.T) {
	files, _ := planned(t, "store Blue colors")

	if got, want := files["colors/rows.go"], "package colors\n\nconst (\n\tBlue = \"blue\" // the second\n)\n"; got != want {
		t.Errorf("colors/rows.go is %q, want %q", got, want)
	}
	if got := files["store/rows.go"]; strings.Contains(got, "Blue") || !strings.Contains(got, "\t// Red is the first.\n\tRed = \"red\"\n") {
		t.Errorf("store/rows.go did not lose Blue alone:\n%s", got)
	}
}

func TestPlanMovesAnIotaGroupWhole(t *testing.T) {
	files, _ := planned(t, "store Low ranks", "store High ranks")

	if got, want := files["ranks/rows.go"], "package ranks\n\n// The ranks, in order.\nconst (\n\tLow = iota\n\tHigh\n)\n"; got != want {
		t.Errorf("ranks/rows.go is %q, want %q", got, want)
	}
}

func TestPlanRemovesAFileLeftEmpty(t *testing.T) {
	files, removed := planned(t, "user Keep other", "user First other")

	if !slices.Equal(removed, []string{"user/user.go"}) {
		t.Errorf("removed %q, want user/user.go", removed)
	}
	if files["other/user.go"] == "" {
		t.Error("other/user.go was not written")
	}
}

func TestPlanAddsToAFileThatIsThere(t *testing.T) {
	files, _ := planned(t, "store ErrNoName held", "store Row held", "store Row.check - Check")

	got := files["held/rows.go"]
	for _, text := range []string{"const Size = 1", "type Row struct", `"errors"`, `"strings"`} {
		if !strings.Contains(got, text) {
			t.Errorf("held/rows.go lacks %q:\n%s", text, got)
		}
	}
}

func TestPlanDropsTheQualifierOfThePackageTheTextArrivesIn(t *testing.T) {
	files, _ := planned(t, "user Keep store")

	if got := files["store/user.go"]; !strings.Contains(got, "func Keep(s *Store) error { return s.Add(Row{Name: Blue}) }") {
		t.Errorf("store/user.go still names its own package:\n%s", got)
	}
}

func TestPlanRefuses(t *testing.T) {
	tests := []struct {
		name  string
		moves []string
		want  []string
	}{
		{"a declaration that is not there", []string{"store Nothing rows"}, []string{"store.Nothing is not declared"}},
		{"a member that is not there", []string{"store Blue colors", "store Row.absent - Absent"}, []string{"store.Row.absent is not declared"}},
		{"what needs something left behind", []string{"store Row rows", "store Row.check - Check"},
			[]string{"store/rows.go:22: what moves to rows needs store.ErrNoName, which stays"}},
		{"an unexported member used from the other side", []string{"store Row rows", "store ErrNoName rows"},
			[]string{"store/store.go:10: store.Row.check is unexported and will be in rows, so store cannot reach it"}},
		{"an unexported declaration still used where it was", []string{"store limit rows"},
			[]string{"store/store.go:13: store.limit moves to rows and is unexported, so store cannot use it"}},
		{"a type with type parameters, for which no alias is written", []string{"store Pair pairs", "store Row pairs", "store ErrNoName pairs", "store Row.check - Check"},
			[]string{"store.Pair takes type parameters"}},
		{"packages that would import each other", []string{"store Row a", "store ErrNoName b", "store Row.check - Check", "store Store b", "store limit b"},
			[]string{"a and b would import each other: a needs b for ErrNoName at store/rows.go:22", "a and b would import each other: b needs a for Row at store/store.go:6"}},
		{"a package that would import one that already imports it", []string{"reader Read held"},
			[]string{"held and old would import each other: held needs old for Size at reader/reader.go:6"}},
		{"part of an iota group", []string{"store High ranks"},
			[]string{"store/rows.go:38: the constants of one iota group must move together"}},
		{"every reason at once", []string{"store High ranks", "store limit rows"},
			[]string{"must move together", "store.limit moves to rows"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := newPlanner(loadedFixture(t), asked(t, slices.Clone(tt.moves)...)).plan()
			if err == nil {
				t.Fatal("the plan was made")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal lacks %q:\n%v", want, err)
				}
			}
			if len(result.files)+len(result.removed) != 0 {
				t.Errorf("a refused plan still changes files: %v", result)
			}
		})
	}
}

func TestRepoint(t *testing.T) {
	m := loadedFixture(t)

	result, err := repointed(m, "old", "reader")

	if err != nil {
		t.Fatal(err)
	}
	files, _ := inModule(t, m, result)
	want := map[string]string{
		"reader/reader.go": `package reader

import (
	"zettel/fixture/held"
)

// Read takes an held.HeldID.
func Read(id held.HeldID) int {
	held.Print()
	return held.Size + len(id)
}
`,
		"reader/reader_test.go": `package reader

import (
	"testing"

	"zettel/fixture/held"
	"zettel/fixture/old"
)

func TestRead(t *testing.T) {
	if got := Read(held.HeldID("")); got != old.Own {
		t.Fatal(got)
	}
}
`,
	}
	if !maps.Equal(files, want) {
		t.Errorf("repointing writes\n%v\nwant\n%v", files, want)
	}
}

func TestRepointImportsUnderANameNothingInTheFileHides(t *testing.T) {
	m := loadedFixture(t)

	result, err := repointed(m, "old", "shadow")

	if err != nil {
		t.Fatal(err)
	}
	files, _ := inModule(t, m, result)
	got := files["shadow/shadow.go"]
	for _, text := range []string{`heldpkg "zettel/fixture/held"`, "func Shadow(held int) int { return held + heldpkg.Size }"} {
		if !strings.Contains(got, text) {
			t.Errorf("shadow/shadow.go lacks %q:\n%s", text, got)
		}
	}
}

func TestRepointRefusesAPackageWithoutAliases(t *testing.T) {
	if _, err := repointed(loadedFixture(t), "user", "reader"); err == nil || err.Error() != "user holds no alias" {
		t.Errorf("the refusal is %v", err)
	}
}
