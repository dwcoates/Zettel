package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// moveCase is a small module of its own, laid out under one directory, and
// what a move or a repointing of it must come to.
type moveCase struct {
	name  string
	files map[string]string
	moves []string
	// old and in are what to repoint instead.
	old string
	in  []string
	// refused is what the refusal says, "" for a move that is made.
	refused string
	// verified marks a refusal only the built tree brings out.
	verified bool
	// holds is text the planned files hold, and gone the files it removes.
	holds map[string]string
	gone  []string
	notes string
}

var moveCases = []moveCase{
	// What a move must carry through.
	{
		name: "blank lines in a raw string stay",
		files: map[string]string{
			"a/a.go": "package a\n\nconst Text = `a\n\n\n\nb`\n\nconst Gone = 1\n\n// Kept is next.\nconst Kept = 2\n",
		},
		moves: []string{"a Gone b"},
		holds: map[string]string{"a/a.go": "const Text = `a\n\n\n\nb`\n\n// Kept is next.\nconst Kept = 2\n"},
	},
	{
		name: "a file that all leaves and more arrives in",
		files: map[string]string{
			"a/x.go": "package a\n\nconst FromA = 1\n",
			"b/x.go": "package b\n\nconst FromB = 2\n",
		},
		moves: []string{"a FromA d", "b FromB a"},
		holds: map[string]string{"a/x.go": "package a\n\nconst FromB = 2\n", "d/x.go": "const FromA = 1"},
		gone:  []string{"b/x.go"},
	},
	{
		name: "the aliases of an earlier split moved on",
		files: map[string]string{
			"held/h.go":  "package held\n\ntype T string\n",
			"a/moved.go": "package a\n\nimport \"zettel/cases/BASE/held\"\n\ntype T = held.T\n",
			"use/u.go":   "package use\n\nimport \"zettel/cases/BASE/a\"\n\nvar U a.T\n",
		},
		moves: []string{"a T b"},
		holds: map[string]string{"a/moved.go": "T = b.T", "b/moved.go": "type T = held.T"},
	},
	{
		name:  "an import made for its effect stays with its package",
		files: map[string]string{"a/a.go": "package a\n\nimport _ \"embed\"\n\nconst X = 1\n"},
		moves: []string{"a X b"},
		holds: map[string]string{"a/a.go": "import _ \"embed\""},
	},
	{
		name: "a comment goes with what stands below it, and one behind a line with the line",
		files: map[string]string{
			"a/a.go": "package a\n\n// THE RULE of the rows.\n\n// X is one.\nconst X = 1 // the first\n\nconst Y = 2 // the second\n",
		},
		moves: []string{"a X b"},
		holds: map[string]string{
			"b/a.go": "// THE RULE of the rows.\n\n// X is one.\nconst X = 1 // the first\n",
			"a/a.go": "package a\n\nconst Y = 2 // the second\n",
		},
	},
	{
		name:  "a comment below everything goes with the last",
		files: map[string]string{"a/a.go": "package a\n\nconst X = 1\n\n// The end.\n"},
		moves: []string{"a X b"},
		holds: map[string]string{"b/a.go": "const X = 1\n\n// The end.\n"},
		gone:  []string{"a/a.go"},
	},
	{
		name:  "the package's own documentation stays with it",
		files: map[string]string{"a/a.go": "// Package a says so.\npackage a\n\nconst X = 1\n"},
		moves: []string{"a X b"},
		holds: map[string]string{"a/a.go": "// Package a says so.\npackage a\n"},
	},
	{
		name:  "a group whose members all go different ways",
		files: map[string]string{"a/a.go": "package a\n\nvar ()\n\nconst (\n\tX = 1 // one\n\t// Y is two.\n\tY = 2\n)\n\nvar Z = 3\n"},
		moves: []string{"a X b", "a Y c"},
		holds: map[string]string{"a/a.go": "package a\n\nvar ()\n\nvar Z = 3\n", "b/a.go": "\tX = 1 // one\n", "c/a.go": "\t// Y is two.\n\tY = 2\n"},
	},
	{
		name:  "a new name the comments take too",
		files: map[string]string{"a/a.go": "package a\n\n// limit bounds.\nconst limit = 1\n\nvar L = limit\n"},
		moves: []string{"a limit b Limit"},
		holds: map[string]string{"b/a.go": "// Limit bounds.\nconst Limit = 1\n"},
	},
	{
		name:  "a renamed field is noted",
		files: map[string]string{"a/a.go": "package a\n\ntype T struct{ note string }\n\nfunc F(t T) string { return t.note }\n"},
		moves: []string{"a T b", "a T.note - Note"},
		holds: map[string]string{"a/a.go": "t.Note", "b/a.go": "Note string"},
		notes: "the field a.T.note becomes Note",
	},
	{
		name:  "a test that reads its package's files is noted",
		files: map[string]string{"a/a.go": "package a\n", "a/a_test.go": "package a\n\nconst Path = \"testdata/x\"\n"},
		moves: []string{"a Path b"},
		gone:  []string{"a/a_test.go"},
		holds: map[string]string{"b/a_test.go": "const Path = \"testdata/x\""},
		notes: "a/a_test.go:3: what moves to b names \"testdata/x\", which stays",
	},
	{
		name: "a test that reads a file beside it is noted",
		files: map[string]string{
			"a/a.go":      "package a\n",
			"a/words.txt": "x",
			"a/a_test.go": "package a\n\nconst Path = \"words.txt\"\n\nconst Other = \"no such.txt\"\n",
		},
		moves: []string{"a Path b", "a Other b"},
		gone:  []string{"a/a_test.go"},
		notes: "a/a_test.go:3: what moves to b names \"words.txt\", which stays",
	},
	{
		name: "a test that leaves its package's TestMain is noted",
		files: map[string]string{
			"a/a.go":         "package a\n",
			"a/main_test.go": "package a\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { m.Run() }\n",
			"a/a_test.go":    "package a\n\nimport \"testing\"\n\nfunc TestIt(t *testing.T) {}\n",
		},
		moves: []string{"a TestIt b"},
		gone:  []string{"a/a_test.go"},
		notes: "a/main_test.go:5: the tests that move to b run without this TestMain",
	},
	{
		name:  "what is written to and moves with all that uses it",
		files: map[string]string{"a/a.go": "package a\n\nimport \"sync\"\n\nvar (\n\tguard sync.Mutex\n\tat    int\n)\n\nfunc Next() int { guard.Lock(); defer guard.Unlock(); at++; return at }\n"},
		moves: []string{"a guard b", "a at b", "a Next b"},
		holds: map[string]string{"b/a.go": "at++", "a/moved.go": "Next = b.Next"},
		gone:  []string{"a/a.go"},
	},
	{
		name:  "a map keeps being one under both names",
		files: map[string]string{"a/a.go": "package a\n\nvar Names = map[string]int{}\n\nfunc Put(s string) { Names[s]++ }\n"},
		moves: []string{"a Names b"},
		holds: map[string]string{"a/moved.go": "Names = b.Names"},
	},
	{
		name:  "a value that only could be written to",
		files: map[string]string{"a/a.go": "package a\n\nimport \"sync\"\n\nvar None = struct {\n\tGuard sync.Mutex\n\tList  []int\n}{}\n\nfunc F() []int { return None.List[1:] }\n"},
		moves: []string{"a None b"},
		holds: map[string]string{"b/a.go": "var None = struct"},
	},
	{
		name: "a method called on a value that holds what could be written to",
		files: map[string]string{
			"a/a.go":   "package a\n\nimport \"time\"\n\ntype Park struct{ Next time.Time }\n\nfunc (p Park) Stands() bool { return !p.Next.IsZero() }\n\nvar None = Park{}\n",
			"use/u.go": "package use\n\nimport \"zettel/cases/BASE/a\"\n\nvar Stands = a.None.Stands()\n",
		},
		moves: []string{"a None b", "a Park b"},
		holds: map[string]string{"a/moved.go": "None = b.None"},
		gone:  []string{"a/a.go"},
	},
	{
		name:  "a method of the name an interface asks for and other types",
		files: map[string]string{"a/a.go": "package a\n\ntype Name string\n\ntype checker interface{ check(string) error }\n\nvar C checker\n\ntype Row struct{}\n\nfunc (Row) check(Name) error { return nil }\n"},
		moves: []string{"a Row b", "a Name b"},
		holds: map[string]string{"b/a.go": "func (Row) check(Name) error"},
	},
	{
		name: "an embedded type whose alias has the original's name",
		files: map[string]string{
			"held/h.go":    "package held\n\ntype Ref string\n",
			"old/moved.go": "package old\n\nimport \"zettel/cases/BASE/held\"\n\ntype Ref = held.Ref\n",
			"use/u.go":     "package use\n\nimport \"zettel/cases/BASE/old\"\n\ntype U struct{ old.Ref }\n",
		},
		old: "old", in: []string{"use"},
		holds: map[string]string{"use/u.go": "struct{ held.Ref }"},
	},
	{
		name: "what a package imports for its effect is noted",
		files: map[string]string{
			"held/h.go":    "package held\n\nconst X = 1\n",
			"old/moved.go": "package old\n\nimport \"zettel/cases/BASE/held\"\n\nconst X = held.X\n",
			"old/old.go":   "package old\n\nimport _ \"expvar\"\n",
			"use/u.go":     "package use\n\nimport \"zettel/cases/BASE/old\"\n\nvar V = old.X\n",
		},
		old: "old", in: []string{"use"},
		holds: map[string]string{"use/u.go": "held.X"},
		notes: "old imports \"expvar\" for its effect",
	},
	{
		name: "what an example prints is not a comment on it",
		files: map[string]string{
			"held/h.go":     "package held\n\nconst X = 1\n",
			"old/moved.go":  "package old\n\nimport \"zettel/cases/BASE/held\"\n\nconst X = held.X\n",
			"use/u.go":      "package use\n",
			"use/u_test.go": "package use\n\nimport (\n\t\"fmt\"\n\n\t\"zettel/cases/BASE/old\"\n)\n\n// Example prints old.X.\nfunc Example() {\n\tfmt.Println(\"old.X\", old.X)\n\t// Output: old.X 1\n}\n",
		},
		old: "old", in: []string{"use"},
		holds: map[string]string{"use/u_test.go": "// Example prints held.X.\nfunc Example() {\n\tfmt.Println(\"old.X\", held.X)\n\t// Output: old.X 1\n}"},
	},

	// What would build, and behave differently.
	{
		name:    "a variable its own package writes to",
		files:   map[string]string{"a/a.go": "package a\n\nvar Limit = 3\n\nfunc Raise() { Limit = 9 }\n"},
		moves:   []string{"a Limit b"},
		refused: "a/a.go:5: Limit is written to here",
	},
	{
		name: "a variable another package counts in",
		files: map[string]string{
			"a/a.go":   "package a\n\nvar Limit = 3\n",
			"use/u.go": "package use\n\nimport renamed \"zettel/cases/BASE/a\"\n\nfunc F() { renamed.Limit++ }\n",
		},
		moves:   []string{"a Limit b"},
		refused: "use/u.go:5: Limit is written to here",
	},
	{
		name:    "a variable whose address is taken",
		files:   map[string]string{"a/a.go": "package a\n\nvar Limit = struct{ N int }{3}\n\nvar P = &Limit.N\n"},
		moves:   []string{"a Limit b"},
		refused: "a/a.go:5: Limit is written to here",
	},
	{
		name:    "a variable a loop writes to",
		files:   map[string]string{"a/a.go": "package a\n\nvar At int\n\nfunc F(s []int) {\n\tfor At = range s {\n\t}\n}\n"},
		moves:   []string{"a At b"},
		refused: "a/a.go:6: At is written to here",
	},
	{
		name:  "a local of a moving variable's name may be written to",
		files: map[string]string{"a/a.go": "package a\n\nvar Limit = 3\n\nfunc F(Limit int) int { Limit = 9; return Limit }\n"},
		moves: []string{"a Limit b"},
		holds: map[string]string{"b/a.go": "var Limit = 3"},
	},
	{
		name:    "a lock",
		files:   map[string]string{"a/a.go": "package a\n\nimport \"sync\"\n\nvar Guard sync.Mutex\n"},
		moves:   []string{"a Guard b"},
		refused: "has methods that write to it",
	},
	{
		name:    "a lock inside a variable",
		files:   map[string]string{"a/a.go": "package a\n\nimport \"sync\"\n\nvar State = struct{ Guard sync.Mutex }{}\n\nfunc F() { State.Guard.Lock() }\n"},
		moves:   []string{"a State b"},
		refused: "a/a.go:7: State is written to here",
	},
	{
		name:    "an array written to through a slice of it",
		files:   map[string]string{"a/a.go": "package a\n\nvar Buf [3]byte\n\nfunc Fill() { copy(Buf[:], \"abc\") }\n"},
		moves:   []string{"a Buf b"},
		refused: "a/a.go:5: Buf is written to here",
	},
	{
		name:    "a map put in the place of another",
		files:   map[string]string{"a/a.go": "package a\n\nvar Names = map[string]int{}\n\nfunc Clear() { Names = nil }\n"},
		moves:   []string{"a Names b"},
		refused: "a/a.go:5: Names is written to here",
	},
	{
		name: "a variable written to through a dot import",
		files: map[string]string{
			"a/a.go":   "package a\n\nvar Limit = 3\n",
			"use/u.go": "package use\n\nimport . \"zettel/cases/BASE/a\"\n\nfunc F() { Limit = 9 }\n",
		},
		moves:   []string{"a Limit b"},
		refused: "use/u.go:5: Limit is written to here",
	},
	{
		name: "a variable whose original is written to",
		files: map[string]string{
			"held/h.go":    "package held\n\nvar Limit = 3\n\nfunc Raise() { Limit = 9 }\n",
			"old/moved.go": "package old\n\nimport \"zettel/cases/BASE/held\"\n\nvar Limit = held.Limit\n",
			"use/u.go":     "package use\n\nimport \"zettel/cases/BASE/old\"\n\nvar V = old.Limit\n",
		},
		old: "old", in: []string{"use"},
		refused: "held/h.go:5: Limit is written to here",
	},
	{
		name:    "a file built into the program",
		files:   map[string]string{"a/a.go": "package a\n\nimport _ \"embed\"\n\n//go:embed t.txt\nvar Text string\n", "a/t.txt": "x"},
		moves:   []string{"a Text b"},
		refused: "a/a.go:5: what moves embeds a file",
	},
	{
		name:    "a name a file for another system uses",
		files:   map[string]string{"a/a.go": "package a\n\nfunc helper() int { return 1 }\n", "a/a_plan9.go": "package a\n\nvar L = helper()\n"},
		moves:   []string{"a helper b Helper"},
		refused: "a/a_plan9.go:3: helper may no longer be there",
	},
	{
		name:    "a method in a file for another system",
		files:   map[string]string{"a/a.go": "package a\n\ntype Row struct{}\n", "a/a_plan9.go": "package a\n\nfunc (Row) Own() {}\n"},
		moves:   []string{"a Row b"},
		refused: "a/a_plan9.go:3: this method would be parted from its type",
	},
	{
		name:    "a struct type without a name that a value is asserted to be of",
		files:   map[string]string{"a/a.go": "package a\n\nvar V any = struct{ n int }{1}\n\nfunc Is() bool { _, ok := V.(struct{ n int }); return ok }\n"},
		moves:   []string{"a V b"},
		refused: "a/a.go:5: a value made in another package is never of this type",
	},
	{
		name:    "a struct type without a name that a value is switched on",
		files:   map[string]string{"a/a.go": "package a\n\nvar V any\n\nfunc Is() bool {\n\tswitch V.(type) {\n\tcase *struct{ n int }:\n\t\treturn true\n\t}\n\treturn false\n}\n"},
		moves:   []string{"a V b"},
		refused: "a/a.go:7: a value made in another package is never of this type",
	},
	{
		name: "a method that comes to meet the new package's interface",
		files: map[string]string{
			"a/a.go": "package a\n\ntype Row struct{}\n\nfunc (Row) check() {}\n",
			"b/b.go": "package b\n\ntype checker interface{ check() }\n\nvar C checker\n",
		},
		moves:   []string{"a Row b"},
		refused: "b/b.go:3: this interface asks for check, which Row would come to have",
	},
	{
		name: "a method whose new name an interface elsewhere asks for",
		files: map[string]string{
			"a/a.go":   "package a\n\ntype Row struct{}\n\nfunc (Row) validate() error { return nil }\n",
			"use/u.go": "package use\n\nfunc Is(v any) bool { _, ok := v.(interface{ Validate() error }); return ok }\n",
		},
		moves:   []string{"a Row b", "a Row.validate - Validate"},
		refused: "use/u.go:3: this interface asks for Validate, which Row would come to have",
	},
	{
		name:    "a method whose new name an embedded type has",
		files:   map[string]string{"a/a.go": "package a\n\ntype Base struct{}\n\nfunc (Base) Check() {}\n\ntype Row struct{ Base }\n\nfunc (Row) check() {}\n"},
		moves:   []string{"a Row b", "a Base b", "a Row.check - Check"},
		refused: "a.Row.check would become Check, which the type has already",
	},
	{
		name:    "a file with a build constraint",
		files:   map[string]string{"a/a.go": "//go:build !never\n\npackage a\n\nconst X = 1\n"},
		moves:   []string{"a X b"},
		refused: "built only under some conditions",
	},
	{
		name:    "a file for one system",
		files:   map[string]string{"a/a_darwin.go": "package a\n\nconst X = 1\n", "a/a_linux.go": "package a\n\nconst X = 1\n", "a/a.go": "package a\n"},
		moves:   []string{"a X b"},
		refused: "built only under some conditions",
	},
	{
		name:    "a generated file",
		files:   map[string]string{"a/a.go": "// Code generated by hand. DO NOT EDIT.\n\npackage a\n\nconst X = 1\n"},
		moves:   []string{"a X b"},
		refused: "a/a.go:3 is generated",
	},
	{
		name:    "an interface that asks for a method that leaves",
		files:   map[string]string{"a/a.go": "package a\n\ntype Row struct{}\n\nfunc (Row) check() {}\n\nfunc Is(v any) bool { _, ok := v.(interface{ check() }); return ok }\n"},
		moves:   []string{"a Row b"},
		refused: "a/a.go:7: this interface asks for check, and will be parted from Row's",
	},
	{
		name:    "an interface that asks for a method by the name it had",
		files:   map[string]string{"a/a.go": "package a\n\ntype Row struct{}\n\nfunc (Row) check() {}\n\ntype checker interface{ check() }\n\nfunc Is(v any) bool { _, ok := v.(checker); return ok }\n"},
		moves:   []string{"a Row b", "a checker b", "a Is b", "a Row.check - Check"},
		refused: "a/a.go:7: this interface asks for check",
	},
	{
		name:  "an interface that goes along with its method",
		files: map[string]string{"a/a.go": "package a\n\ntype Row struct{}\n\nfunc (Row) check() {}\n\ntype Checker interface{ check() }\n"},
		moves: []string{"a Row b", "a Checker b"},
		holds: map[string]string{"b/a.go": "interface{ check() }"},
		gone:  []string{"a/a.go"},
	},
	{
		name:    "a method that would print the type",
		files:   map[string]string{"a/a.go": "package a\n\ntype Row struct{}\n\nfunc (Row) string() string { return \"\" }\n"},
		moves:   []string{"a Row b", "a Row.string - String"},
		refused: "a.Row.string would become String",
	},
	{
		name:    "an embedded type under a new name",
		files:   map[string]string{"a/a.go": "package a\n\ntype id struct{ N int }\n\ntype Row struct{ id }\n"},
		moves:   []string{"a id b ID", "a Row b"},
		refused: "a/a.go:5: renaming id renames this embedded field",
	},
	{
		name: "a package that starts something",
		files: map[string]string{
			"held/h.go":    "package held\n\nconst X = 1\n",
			"old/moved.go": "package old\n\nimport \"zettel/cases/BASE/held\"\n\nconst X = held.X\n\nfunc init() {}\n",
			"use/u.go":     "package use\n\nimport \"zettel/cases/BASE/old\"\n\nvar V = old.X\n",
		},
		old: "old", in: []string{"use"},
		refused: "old/moved.go:7: BASE/old starts something",
	},
	{
		name: "a package that starts something without an init",
		files: map[string]string{
			"held/h.go":    "package held\n\nconst X = 1\n",
			"old/moved.go": "package old\n\nimport \"zettel/cases/BASE/held\"\n\nconst X = held.X\n\nvar _ = any(X)\n\nvar _ = func() int { return 1 }()\n",
			"use/u.go":     "package use\n\nimport \"zettel/cases/BASE/old\"\n\nvar V = old.X\n",
		},
		old: "old", in: []string{"use"},
		refused: "old/moved.go:9: BASE/old starts something",
	},
	{
		name:    "the comment on a group nothing is left of",
		files:   map[string]string{"a/a.go": "package a\n\n// The numbers.\nconst (\n\tX = 1\n\tY = 2\n)\n"},
		moves:   []string{"a X b", "a Y c"},
		refused: "a/a.go:4: the comment on this group would be lost",
	},

	// What only the built tree shows.
	{
		name:  "a local that would capture a new name",
		files: map[string]string{"a/a.go": "package a\n\nconst limit = 3\n\nfunc Over(max int) bool { return max > limit }\n"},
		moves: []string{"a limit b max", "a Over b"}, verified: true,
		refused: "a/a.go:5: would not mean the same",
	},
	{
		name:  "a declaration that would capture a builtin",
		files: map[string]string{"a/a.go": "package a\n\nfunc Least(x, y int) int { return min(x, y) }\n", "b/b.go": "package b\n\nfunc min(x, y int) int { return 0 }\n\nvar Zero = min(1, 2)\n"},
		moves: []string{"a Least b"}, verified: true,
		refused: "a/a.go:3: would not mean the same",
	},
	{
		name:  "a name the new package has",
		files: map[string]string{"a/a.go": "package a\n\nconst X = 1\n", "b/b.go": "package b\n\nconst X = 2\n"},
		moves: []string{"a X b"}, verified: true,
		refused: "the planned BASE/b/a.go:3:7: other declaration of X",
	},
	{
		name:    "a method the type has",
		files:   map[string]string{"a/a.go": "package a\n\ntype T struct{}\n\nfunc (T) check() {}\nfunc (T) Check() {}\n"},
		moves:   []string{"a T b", "a T.check - Check"},
		refused: "which the type has already",
	},
	{
		name:    "a member that has its new name already",
		files:   map[string]string{"a/a.go": "package a\n\ntype T struct{}\n\nfunc (T) Check() {}\n"},
		moves:   []string{"a T b", "a T.check - Check"},
		refused: "a.T.check is not declared",
	},
	{
		name: "an embedded type whose alias goes by another name",
		files: map[string]string{
			"held/h.go": "package held\n\ntype Ref string\n",
			"a/x.go":    "package a\n\nimport \"zettel/cases/BASE/held\"\n\ntype HeldRef = held.Ref\n",
			"a/a.go":    "package a\n\ntype U struct{ HeldRef }\n",
		},
		moves: []string{"a U b"}, verified: true,
		refused: "a/a.go:3: would not mean the same",
	},
	{
		name: "a comment on an import nothing needs any more",
		files: map[string]string{
			"held/h.go": "package held\n\nconst X = 1\n",
			"a/a.go":    "package a\n\nimport (\n\t\"strings\"\n\n\t\"zettel/cases/BASE/held\" // the last\n)\n\nconst K = held.X\n\nvar Up = strings.ToUpper\n",
		},
		moves: []string{"a K b"}, verified: true,
		refused: "a/a.go:6: this comment would be lost",
	},
	{
		name:  "two new packages of one name",
		files: map[string]string{"a/a.go": "package a\n\nconst X = 1\n\nconst Y = 2\n"},
		moves: []string{"a X x/same", "a Y y/same"}, verified: true,
		refused: "same redeclared",
	},
	{
		name:  "an unexported field set by its place",
		files: map[string]string{"a/a.go": "package a\n\ntype Row struct{ name string }\n\nvar R = Row{\"x\"}\n"},
		moves: []string{"a Row b"}, verified: true,
		refused: "unexported field",
	},
	{
		name: "what only the tests export",
		files: map[string]string{
			"a/a.go":           "package a\n\nconst K = 1\n",
			"a/export_test.go": "package a\n\nconst Seen = 1\n",
			"a/a_test.go":      "package a_test\n\nimport \"zettel/cases/BASE/a\"\n\nvar _ = a.Seen\n",
		},
		moves: []string{"a Seen b"}, verified: true,
		refused: "undefined: a.Seen",
	},
	{
		name:  "a function with type parameters",
		files: map[string]string{"a/a.go": "package a\n\nfunc Same[T any](v T) T { return v }\n"},
		moves: []string{"a Same b"}, verified: true,
		refused: "without instantiation",
	},
	{
		name: "a cycle over what the new package imports already",
		files: map[string]string{
			"a/a.go": "package a\n\nconst X = 1\n\nconst Y = 2\n",
			"b/b.go": "package b\n\nimport \"zettel/cases/BASE/a\"\n\nvar Z = a.Y\n",
		},
		moves: []string{"a X b"}, verified: true,
		refused: "import cycle not allowed",
	},
	{
		name:  "a program as the new package",
		files: map[string]string{"a/a.go": "package a\n\nconst X = 1\n", "cmd/main.go": "package main\n\nfunc main() {}\n"},
		moves: []string{"a X cmd"}, verified: true,
		refused: "found packages cmd",
	},
}

// base names the directory of case I.
func base(i int) string { return "case" + string(rune('a'+i/26)) + string(rune('a'+i%26)) }

var loadCases = sync.OnceValues(func() (*module, error) {
	dir, err := os.MkdirTemp("", "movecases")
	if err != nil {
		return nil, err
	}
	caseDir = dir
	write := func(name, body string) error {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(body), 0o644)
	}
	if err := write("go.mod", "module zettel/cases\n\ngo 1.24.0\n"); err != nil {
		return nil, err
	}
	for i, c := range moveCases {
		for name, body := range c.files {
			if err := write(filepath.Join(base(i), name), strings.ReplaceAll(body, "BASE", base(i))); err != nil {
				return nil, err
			}
		}
	}
	return load(dir, everyPackage, nil, "")
})

// caseDir is where the cases' module is, for TestMain to remove.
var caseDir string

// TestMoveCases plans each case and builds the tree it plans: one that is made
// is shown to build and to mean what it did, and one that is refused to be
// refused, by the plan or only by the built tree as the case says.
func TestMoveCases(t *testing.T) {
	for i, tt := range moveCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			all, err := loadCases()
			if err != nil {
				t.Fatal(err)
			}
			m := caseModule(all, base(i))
			var p *planner
			if tt.old != "" {
				if p, err = newRepointer(m, base(i)+"/"+tt.old); err != nil {
					t.Fatal(err)
				}
			} else {
				var lines []string
				for _, line := range tt.moves {
					fields := strings.Fields(line)
					fields[0] = base(i) + "/" + fields[0]
					if fields[2] != "-" {
						fields[2] = base(i) + "/" + fields[2]
					}
					lines = append(lines, strings.Join(fields, " "))
				}
				p = newPlanner(m, asked(t, lines...))
			}

			// Act
			var result changes
			if tt.old != "" {
				var in []string
				for _, name := range tt.in {
					in = append(in, base(i)+"/"+name)
				}
				result, err = p.repoint(in)
			} else {
				result, err = p.plan()
			}
			planned := err == nil
			if planned {
				err = p.verify(result)
			}

			// Assert
			if tt.refused != "" {
				want := strings.ReplaceAll(tt.refused, "BASE", base(i))
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("the refusal is %v, want one saying %q", err, want)
				}
				if planned != tt.verified {
					t.Errorf("the plan was made: %t, want %t", planned, tt.verified)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			files, removed := inModule(t, m, result)
			for name, text := range tt.holds {
				if got := files[base(i)+"/"+name]; !strings.Contains(got, text) {
					t.Errorf("%s lacks\n%s\nand is\n%s", name, text, got)
				}
			}
			var gone []string
			for _, name := range tt.gone {
				gone = append(gone, base(i)+"/"+name)
			}
			if strings.Join(gone, " ") != strings.Join(removed, " ") {
				t.Errorf("removed %q, want %q", removed, gone)
			}
			if notes := strings.ReplaceAll(strings.Join(result.notes, "\n"), base(i)+"/", ""); tt.notes != "" && !strings.Contains(notes, tt.notes) || tt.notes == "" && notes != "" {
				t.Errorf("the notes are %q, want %q", notes, tt.notes)
			}
		})
	}
}

// caseModule is the part of ALL one case reads, as load reads only the packages
// asked for.
func caseModule(all *module, base string) *module {
	m := *all
	m.pkgs = nil
	for _, pkg := range all.pkgs {
		if strings.HasPrefix(pkg.path, base+"/") {
			m.pkgs = append(m.pkgs, pkg)
		}
	}
	return &m
}

// TestVerifyFindsAFaultInThePlan damages a good plan in each way verify answers
// for, so a check that finds nothing is seen to find something.
func TestVerifyFindsAFaultInThePlan(t *testing.T) {
	const rows, store = "rows/rows.go", "store/store.go"
	tests := []struct {
		name, file, from, to, want string
	}{
		{"a changed literal", rows, `errors.New("no name")`, `errors.New("no Name")`, "store/rows.go:28: would not mean the same"},
		{"a changed operator", rows, `r.Name == ""`, `r.Name != ""`, "store/rows.go:20: would not mean the same"},
		{"a lost declaration nothing uses", rows, "// unused is for nobody.\nconst unused = 0\n", "// unused is for nobody.\nvar _ = 0\n", "store/rows.go:53: would not mean the same, or be lost"},
		{"an added declaration", store, "type Store", "// Extra.\n\nconst Extra = 1\n\ntype Store", "in the planned tree is no declaration of this one"},
		{"a lost comment", rows, "// Row is one row.\n", "", "store/rows.go:9: this comment would be lost, or stands on what would be: // Row is one row."},
		{"another variable of the same type", store, "s.rows = append(s.rows, r)", "s.rows = append(s.rows, s.rows...)", "store/store.go:9: would not mean the same"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			p := newPlanner(loadedFixture(t), asked(t, "store Row rows", "store ErrNoName rows", "store unused rows", "store Row.check - Check"))
			result, err := p.plan()
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(p.root, tt.file)
			body := string(result.files[name])
			if !strings.Contains(body, tt.from) {
				t.Fatalf("%s lacks %q:\n%s", tt.file, tt.from, body)
			}
			result.files[name] = []byte(strings.Replace(body, tt.from, tt.to, 1))

			// Act
			err = p.verify(result)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("the refusal is %v, want one saying %q", err, tt.want)
			}
		})
	}
}
