package sourcescan

import (
	"go/ast"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
)

func TestAFileOfTheCheckoutIsParsedOnce(t *testing.T) {
	// Arrange
	path := filepath.Join(DaemonRoot(t), "reposcans", "internal", "sourcescan", "parse.go")
	first, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	second, err := ParseFile(path)

	// Assert
	if err != nil || first != second {
		t.Fatalf("the second parse answered another tree (%v), want the first's", err)
	}
	if got := Files().Position(second.Pos()).Filename; got != path {
		t.Fatalf("its nodes are positioned in %q, want %q", got, path)
	}
}

func TestAFileKeepsTheNameItsCallerSpelled(t *testing.T) {
	// Arrange
	InPackage(t, "reposcans/internal/sourcescan")

	// Act
	file, err := ParseFile("parse.go")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := Files().Position(file.Pos()).Filename; got != "parse.go" {
		t.Fatalf("its nodes are positioned in %q, want the name it was asked by", got)
	}
}

func TestAFileOutsideTheCheckoutIsParsedAfresh(t *testing.T) {
	// Arrange
	dir := fixturePackage(t, map[string]string{"a.go": "package first"})
	path := filepath.Join(dir, "a.go")
	if _, err := ParseFile(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package second"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	file, err := ParseFile(path)

	// Assert
	if err != nil || file.Name.Name != "second" {
		t.Fatalf("ParseFile = %v, %v; want the rewritten file's tree", file, err)
	}
}

func TestParseFileFailures(t *testing.T) {
	dir := fixturePackage(t, map[string]string{"bad.go": "package p\nfunc {"})
	for _, name := range []string{"bad.go", "absent.go"} {
		t.Run(name, func(t *testing.T) {
			// Act
			_, err := ParseFile(filepath.Join(dir, name))

			// Assert
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("err = %v, want one naming %s", err, name)
			}
		})
	}
}

func TestAProductionFileParsesUnderItsOwnName(t *testing.T) {
	// Arrange
	dir := fixturePackage(t, map[string]string{"a.go": "package p\nfunc F() {}"})

	// Act
	file, err := Production(t, dir)[0].Parse()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := Files().Position(file.Decls[0].Pos()).String(); got != "a.go:2:1" {
		t.Fatalf("F is at %s, want a.go:2:1", got)
	}
}

// ownReads answers the calls of file that read or parse a file of the checkout
// without the shared readings: os.ReadFile, os.Open, and a parse handed no
// source.
func ownReads(file *ast.File) []string {
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch {
		case IsSelector(call.Fun, "os", "ReadFile"):
			out = append(out, "os.ReadFile")
		case IsSelector(call.Fun, "os", "Open"):
			out = append(out, "os.Open")
		case IsSelector(call.Fun, "parser", "ParseDir"):
			out = append(out, "parser.ParseDir")
		case IsSelector(call.Fun, "parser", "ParseFile") && len(call.Args) == 4:
			src, isName := call.Args[2].(*ast.Ident)
			// The imports alone are no whole tree, and cost next to nothing.
			if isName && src.Name == "nil" && !IsSelector(call.Args[3], "parser", "ImportsOnly") {
				out = append(out, "parser.ParseFile")
			}
		}
		return true
	})
	return out
}

func TestAFileWrittenByHandParsesItsOwnSource(t *testing.T) {
	// Arrange
	byHand := File{Name: "x.go", Source: []byte("package p\nfunc F() {}\n")}

	// Act
	file, err := byHand.Parse()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := Files().Position(file.Decls[0].Pos()).String(); got != "x.go:2:1" {
		t.Errorf("its function lies at %s, want x.go:2:1", got)
	}
}

// TestAReplacedFileParsesTheTextItHolds drives a file read from a path whose
// text was then changed: its tree's positions index the changed text.
func TestAReplacedFileParsesTheTextItHolds(t *testing.T) {
	// Arrange
	dir := fixturePackage(t, map[string]string{"a.go": "package p\n\nvar long = 1\n\nfunc F() {}\n"})
	source, err := os.ReadFile(filepath.Join(dir, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	read := File{Name: "a.go", Source: source, path: filepath.Join(dir, "a.go")}

	// Act
	replaced := read.Replaced("long", "l")
	file, err := replaced.Parse()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	f := file.Decls[1]
	start, end := Files().Position(f.Pos()).Offset, Files().Position(f.End()).Offset
	if got := string(replaced.Source[start:end]); got != "func F() {}" {
		t.Errorf("F's positions hold %q in the changed text, want %q", got, "func F() {}")
	}
	if string(read.Source) != string(source) {
		t.Errorf("the file replaced from now holds %q, want it unchanged", read.Source)
	}
}

func TestOwnReads(t *testing.T) {
	tests := []struct {
		name, call string
		want       []string
	}{
		{name: "a read of its own", call: `os.ReadFile("a.go")`, want: []string{"os.ReadFile"}},
		{name: "a file opened by itself", call: `os.Open("a.go")`, want: []string{"os.Open"}},
		{name: "a parse of its own", call: `parser.ParseFile(fset, "a.go", nil, 0)`, want: []string{"parser.ParseFile"}},
		{name: "a directory's parse", call: `parser.ParseDir(fset, ".", nil, 0)`, want: []string{"parser.ParseDir"}},
		{name: "a parse of the test's own source", call: `parser.ParseFile(fset, "p.go", src, 0)`},
		{name: "a parse of the imports alone", call: `parser.ParseFile(fset, "p.go", nil, parser.ImportsOnly)`},
		{name: "a shared read", call: `repofiles.ReadFile("a.go")`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := fixturePackage(t, map[string]string{"a.go": "package p\nvar _, _ = " + tt.call + "\n"})
			file, err := ParseFile(filepath.Join(dir, "a.go"))
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got := ownReads(file)

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("ownReads = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestEveryRuleReadsTheDaemonThroughTheSharedReadings holds the daemon's rules
// to one read and one parse of each file a process: a rule that read or parsed
// the daemon itself would cost the run another whole parse of it.
func TestEveryRuleReadsTheDaemonThroughTheSharedReadings(t *testing.T) {
	// Arrange
	rules := filepath.Join(DaemonRoot(t), "reposcans", "daemonrules")
	names, err := repofiles.Glob(filepath.Join(rules, "*_test.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("list the rules: %d files, %v", len(names), err)
	}

	for _, name := range names {
		// Act
		file, err := ParseFile(name)
		if err != nil {
			t.Fatal(err)
		}

		// Assert
		if own := ownReads(file); len(own) > 0 {
			t.Errorf("%s calls %v; read through repofiles.ReadFile and parse through sourcescan.ParseFile or File.Parse", filepath.Base(name), own)
		}
	}
}
