package reposcans

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// refusedWaits are the standard library's waits, by package: everything
// clock.System does in their place.
var refusedWaits = map[string][]string{
	"time":    {"Sleep", "After", "NewTimer", "NewTicker", "AfterFunc", "Tick"},
	"context": {"WithTimeout", "WithTimeoutCause", "WithDeadline", "WithDeadlineCause"},
}

// ownWaits are the files, or with a trailing slash the directories, that take
// their waits from the standard library, each with why.
var ownWaits = map[string]string{
	"agent-shim/logging/go/clock/":              "the one home of every wait",
	"daemon/integration/":                       "the daemon's integration harness, which keeps its bounds on grantedclock",
	"daemon/internal/heldlistenertest/":         "helpers of tests",
	"daemon/internal/sessionwatcher/watchtest/": "helpers of tests",
	"daemon/internal/turnpath/turnpathtest/":    "helpers of tests",
	"e2e/":                                      "the end-to-end harness and the realtests",
	"lisp/testsupport/":                         "the fake daemon of the elisp tests",
	"bin/logs-reader.go":                        "built as one file outside every module, so it can import nothing of the repository",
}

// waitsOnTime answers each reference to a refused wait in SRC, a call or not,
// as "line: package.Name", whatever name the file imports the package under. A
// dot import of either package is refused itself, since it hides the rest.
func waitsOnTime(file string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	// Objects are resolved, so a local variable named as a package is told
	// from the package.
	parsed, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	var found []string
	at := func(p token.Pos, what string) {
		found = append(found, fmt.Sprintf("%d: %s", fset.Position(p).Line, what))
	}
	names := map[string]string{}
	for _, spec := range parsed.Imports {
		pkg, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("read an import of %s: %w", file, err)
		}
		if refusedWaits[pkg] == nil {
			continue
		}
		name := pkg
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name == "." {
			at(spec.Pos(), "a dot import of "+pkg)
			continue
		}
		names[name] = pkg
	}
	ast.Inspect(parsed, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return true
		}
		if pkg := names[id.Name]; slices.Contains(refusedWaits[pkg], sel.Sel.Name) {
			at(sel.Pos(), pkg+"."+sel.Sel.Name)
		}
		return true
	})
	return found, nil
}

// ownsItsWaits is the entry of ownWaits FILE falls under, or "" for a file the
// rule holds.
func ownsItsWaits(file string) string { return excusedBy(ownWaits, file) }

// excusedBy is the entry of EXCUSED that FILE (a path from the repository's
// root) falls under, or "" for a file none names. An entry is a file or, with a
// trailing slash, a directory.
func excusedBy(excused map[string]string, file string) string {
	for entry := range excused {
		if file == entry || (strings.HasSuffix(entry, "/") && strings.HasPrefix(file, entry)) {
			return entry
		}
	}
	return ""
}

// strayClocks is what FIND answers for every Go file of the repository that
// EXCUSED does not name, each led by its file, and the entries of EXCUSED that
// excuse nothing any more. WANTED says which files are read, and FIND is asked
// only of one that imports time or context.
func strayClocks(t *testing.T, excused map[string]string, wanted func(file string) bool, find func(file string, src []byte) ([]string, error)) (strays, stale []string) {
	t.Helper()
	root := sourcescan.RepoRoot(t)
	used := map[string]bool{}
	read := 0
	err := repofiles.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") || !wanted(file) {
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		src, err := repofiles.ReadFile(file)
		if err != nil {
			return err
		}
		read++
		if !bytes.Contains(src, []byte(`"time"`)) && !bytes.Contains(src, []byte(`"context"`)) {
			return nil
		}
		found, err := find(rel, src)
		if err != nil {
			return err
		}
		if entry := excusedBy(excused, rel); entry != "" {
			used[entry] = used[entry] || len(found) > 0
			return nil
		}
		for _, what := range found {
			strays = append(strays, rel+":"+what)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the repository: %v", err)
	}
	if read == 0 {
		t.Fatal("the walk read no Go file; the rule held nothing")
	}
	for entry := range excused {
		if !used[entry] {
			stale = append(stale, entry)
		}
	}
	return strays, stale
}

// TestOnlyTheClockWaitsOnTime holds every Go program's production code to
// clock.System (or the clock it was handed) for its waits, so a test can take
// control of each and the timer census sees each. An entry of ownWaits that
// excuses nothing any more fails too.
func TestOnlyTheClockWaitsOnTime(t *testing.T) {
	// Act.
	strays, stale := strayClocks(t, ownWaits, func(file string) bool { return !strings.HasSuffix(file, "_test.go") }, waitsOnTime)

	// Assert.
	if len(strays) > 0 {
		t.Errorf("these wait on the standard library's time; take the clock the code was handed, or clock.System{} (zettel/logging/clock):\n%s", strings.Join(strays, "\n"))
	}
	for _, entry := range stale {
		t.Errorf("ownWaits names %s, which waits on nothing any more", entry)
	}
}

func TestWaitsOnTimeRefusesEveryWaitOfTheStandardLibrary(t *testing.T) {
	type testCase struct{ name, src, want string }
	var cases []testCase
	for pkg, names := range refusedWaits {
		for _, name := range names {
			cases = append(cases, testCase{
				name: pkg + "." + name,
				src:  "package p\n\nimport \"" + pkg + "\"\n\nfunc f() { " + pkg + "." + name + "() }\n",
				want: "5: " + pkg + "." + name,
			})
		}
	}
	cases = append(cases,
		testCase{"a wait handed over as a value", "package p\n\nimport \"time\"\n\nvar after = time.After\n", "5: time.After"},
		testCase{"a wait under another import name", "package p\n\nimport clk \"time\"\n\nfunc f() { clk.Sleep(1) }\n", "5: time.Sleep"},
		testCase{"a dot import", "package p\n\nimport . \"time\"\n\nfunc f() { Sleep(1) }\n", "3: a dot import of time"},
		testCase{"the shared clock's waits", "package p\n\nimport \"zettel/logging/clock\"\n\nfunc f() { clock.System{}.NewTimer(1) }\n", ""},
		testCase{"what else the packages hold", "package p\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nvar now, bg = time.Now(), context.Background\n", ""},
		testCase{"a variable named as the package", "package p\n\nimport \"context\"\n\nvar bg = context.Background\n\nfunc f(time interface{ After(int) }) { time.After(1) }\n", ""},
		testCase{"a wait in a comment and in a string", "package p\n\nimport \"time\"\n\n// time.Sleep(1)\nvar s, d = \"time.Sleep(1)\", time.Second\n", ""},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			found, err := waitsOnTime("p.go", []byte(tc.src))

			// Assert.
			if err != nil || strings.Join(found, "|") != tc.want {
				t.Fatalf("waitsOnTime = %q, %v; want %q", found, err, tc.want)
			}
		})
	}
}

func TestWaitsOnTimeSaysWhatItCannotParse(t *testing.T) {
	// Act.
	_, err := waitsOnTime("broken.go", []byte("package"))

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "broken.go") {
		t.Fatalf("err = %v, want one naming the file", err)
	}
}

func TestOwnsItsWaits(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{"agent-shim/logging/go/clock/system.go", "agent-shim/logging/go/clock/"},
		{"agent-shim/logging/go/clockwork/x.go", ""},
		{"daemon/internal/merge/transfer.go", ""},
		{"bin/logs-reader.go", "bin/logs-reader.go"},
		{"daemon/bin/logs-reader.go", ""},
	} {
		t.Run(tc.file, func(t *testing.T) {
			// Act.
			got := ownsItsWaits(tc.file)

			// Assert.
			if got != tc.want {
				t.Fatalf("ownsItsWaits = %q, want %q", got, tc.want)
			}
		})
	}
}
