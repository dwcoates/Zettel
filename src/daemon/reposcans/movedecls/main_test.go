package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The moved module is type-checked again, tests and all, so what the plan
// writes is shown to compile.
func TestRunMovesWritesThemAndRecordsTheMoves(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir)
	specFile, moves := filepath.Join(dir, "spec.tsv"), filepath.Join(dir, "moves.tsv")
	if err := os.WriteFile(specFile, []byte("store\tRow\trows\nstore\tErrNoName\trows\nstore\tlimit\trows\tLimit\nstore\tRow.check\t-\tCheck\nstore\tRemark\tnotes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moves, []byte("a\tB\tc\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runMoves(dir, specFile, moves)

	if err != nil {
		t.Fatal(err)
	}
	if _, err := load(dir, everyPackage, nil, ""); err != nil {
		t.Errorf("the moved module does not compile: %v", err)
	}
	recorded, err := os.ReadFile(moves)
	if err != nil {
		t.Fatal(err)
	}
	if want := "a\tB\tc\nstore\tErrNoName\trows\nstore\tRemark\tnotes\nstore\tRow\trows\nstore\tlimit\trows\n"; string(recorded) != want {
		t.Errorf("the moves file is %q, want %q", recorded, want)
	}
}

func TestRunLeavesARefusedMoveUndone(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir)
	specFile, moves := filepath.Join(dir, "spec.tsv"), filepath.Join(dir, "moves.tsv")
	if err := os.WriteFile(specFile, []byte("store\tRow\trows\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runMoves(dir, specFile, moves)

	if err == nil {
		t.Fatal("a move that leaves what it needs behind was made")
	}
	for _, name := range []string{"rows", "moves.tsv"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s was written: %v", name, err)
		}
	}
	for name, want := range fixture {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s changed (%v)", name, err)
		}
	}
}

func TestRunRepointWritesPackagesThatCompile(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir)

	err := runRepoint(dir, "old", []string{"reader", "shadow"})

	if err != nil {
		t.Fatal(err)
	}
	m, err := load(dir, everyPackage, nil, "")
	if err != nil {
		t.Fatalf("the repointed module does not compile: %v", err)
	}
	for _, c := range m.pkgs {
		if c.path == "shadow" && strings.Contains(string(c.files[0].body), "fixture/old") {
			t.Errorf("shadow still imports old:\n%s", c.files[0].body)
		}
	}
}

func TestRunRepointRefusesAPackageThatIsNotThere(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir)

	err := runRepoint(dir, "old", []string{"reader", "absent"})

	if err == nil || err.Error() != `the module has no package "absent"` {
		t.Errorf("the refusal is %v", err)
	}
}

func TestRunRefusesAModuleThatDoesNotBuild(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "store/broken.go"), []byte("package store\n\nvar x = absent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	specFile := filepath.Join(dir, "spec.tsv")
	if err := os.WriteFile(specFile, []byte("store\tRemark\tnotes\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runMoves(dir, specFile, "")

	if err == nil || !strings.Contains(err.Error(), "must build before anything moves") || !strings.Contains(err.Error(), "undefined: absent") {
		t.Errorf("the refusal does not name the build's fault: %v", err)
	}
}

func TestParseSpec(t *testing.T) {
	wanted, err := parseSpec("# rows\n\na\tB\tc\na\tD\tc\tE\na\tB.f\t-\tF\n")

	if err != nil {
		t.Fatal(err)
	}
	if len(wanted.moves) != 2 || wanted.moves[declaration{"a", "B"}] != "c" || wanted.moves[declaration{"a", "D"}] != "c" {
		t.Errorf("the moves are %v", wanted.moves)
	}
	if len(wanted.names) != 2 || wanted.names[declaration{"a", "D"}] != "E" || wanted.names[declaration{"a", "B.f"}] != "F" {
		t.Errorf("the names are %v", wanted.names)
	}
}

func TestParseSpecRefuses(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"too few fields", "a\tB", "line 1 is not"},
		{"too many fields", "a\tB\tc\tD\te", "line 1 is not"},
		{"an empty field", "a\t\tc", "line 1 is not"},
		{"a move named twice", "a\tB\tc\na\tB\td", "line 2 names a.B a second time"},
		{"a member renamed twice", "a\tB.f\t-\tF\na\tB.f\t-\tG", "line 2 names a.B.f a second time"},
		{"a member moved by itself", "a\tB.f\tc\tF", "moves with its type"},
		{"an exported member", "a\tB.F\t-\tG", "which is exported"},
		{"a rename in place", "a\tB\t-\tC", "without moving it"},
		{"a move to where it is", "a\tB\ta", "to the package it is in"},
		{"an init function", "a\tinit\tc", "names a.init, which a package cannot give another"},
		{"a blank name", "a\t_\tc", "names a._, which a package cannot give another"},
		{"a package with a slash behind it", "a\tB\tc/", "something other than its path"},
		{"a package outside the module", "a\tB\t../c", "something other than its path"},
		{"nothing", "# nothing\n", "names nothing to move"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseSpec(tt.body); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("the refusal is %v, want one saying %q", err, tt.want)
			}
		})
	}
}
