package reposcans

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// refusedNames are names of packages a rule refuses, by package.
type refusedNames map[string][]string

// refusedWaits are the standard library's waits: everything clock.System does
// in their place.
var refusedWaits = refusedNames{
	"time":    {"Sleep", "After", "NewTimer", "NewTicker", "AfterFunc", "Tick"},
	"context": {"WithTimeout", "WithTimeoutCause", "WithDeadline", "WithDeadlineCause"},
}

// refusedPolls are what a poll or a sleep in a test is made of. A
// time.After or a context's timeout stays allowed there: it is the bound a wait
// fails at. The shared clock's ticker is the same poll as time's when it is
// taken from the system's own clock; a test's fake clock is moved by the test.
var refusedPolls = refusedNames{
	"time":                 {"Sleep", "Tick", "NewTicker"},
	"runtime":              {"Gosched"},
	"zettel/logging/clock": {systemClock + "NewTicker"},
}

// systemClock opens a refused name that is a method of the system's clock,
// taken from its literal: clock.System{}.NewTicker.
const systemClock = "System{}."

// excuse is why a rule lets a file, or a directory's files, be.
type excuse struct {
	// names are the refused names it lets be, each as references says it. With
	// none, it lets every one be.
	names []string
	why   string
}

// covers reports whether the excuse lets NAME be.
func (e excuse) covers(name string) bool {
	return len(e.names) == 0 || slices.Contains(e.names, name)
}

// ownWaits are the files, or with a trailing slash the directories, that take
// their waits from the standard library, each with why.
var ownWaits = map[string]excuse{
	"agent-shim/logging/go/clock/":              {why: "the one home of every wait"},
	"daemon/integration/":                       {why: "the daemon's integration harness, which keeps its bounds on grantedclock"},
	"daemon/internal/heldlistenertest/":         {why: "helpers of tests"},
	"daemon/internal/sessionwatcher/watchtest/": {why: "helpers of tests"},
	"daemon/internal/turnpath/turnpathtest/":    {why: "helpers of tests"},
	"e2e/":                                      {why: "the end-to-end harness and the realtests"},
	"lisp/testsupport/":                         {why: "the fake daemon of the elisp tests"},
	"bin/logs-reader.go":                        {why: "built as one file outside every module, so it can import nothing of the repository"},
}

// ownPolls are the test files, or with a trailing slash the directories, that
// still poll, each with the names it polls by and why no event ends its wait.
var ownPolls = map[string]excuse{
	"agent-shim/claude/shim-sidecar/integration/":       {names: []string{"time.NewTicker"}, why: "its polls go with the tests the tier moves delete (docs/optimization/tier-moves/STAY.tsv)"},
	"agent-shim/logging/go/clock/system_test.go":        {names: []string{"time.NewTicker"}, why: "holds the shared clock's ticker to time.NewTicker itself"},
	"agent-shim/shim-store/integration/helpers_test.go": {names: []string{"time.NewTicker"}, why: "reads a live store's CPU against its failure bound, and the kernel raises no event for CPU spent"},
	"daemon/integration/grantedclock/beat.go":           {names: []string{"time.NewTicker"}, why: "the granted clock itself, a reading of the kernel's CPU accounting, which raises no event as it grows"},
	"daemon/integration/harness/daemon.go":              {names: []string{"runtime.Gosched"}, why: "an exited process leaves the kernel's listing with no event"},
	"daemon/integration/harness/procstate.go":           {names: []string{"time.NewTicker"}, why: "a stop taking hold of every thread raises no event"},
	"daemon/integration/harness/proctable_darwin.go":    {names: []string{"time.NewTicker"}, why: "a process stopped before its exec ends raises no event, and its argv is unreadable until then"},
}

// testSupport are the directories of code only tests run, beside every _test.go
// file and every package named as a test's (a directory ending in "test").
var testSupport = []string{"daemon/integration/", "e2e/", "lisp/testsupport/"}

// isTestCode reports whether FILE, a path from the repository's root, is a test
// or code only tests run.
func isTestCode(file string) bool {
	return strings.HasSuffix(file, "_test.go") || strings.HasSuffix(path.Dir(file), "test") ||
		slices.ContainsFunc(testSupport, func(dir string) bool { return strings.HasPrefix(file, dir) })
}

// sourceRule refuses something to the Go files it holds.
type sourceRule struct {
	// holds is whether the rule is about a file.
	holds func(file string) bool
	// mayFind reports whether SRC can hold anything the rule refuses at all, so
	// that only a file that can is parsed.
	mayFind func(src []byte) bool
	// find answers each thing the rule refuses in SRC.
	find func(file string, src []byte) ([]reference, error)
	// excused are the files, or with a trailing slash the directories, the rule
	// lets be.
	excused map[string]excuse
}

var (
	productionWaits = sourceRule{mayFind: refusedWaits.mayRefer, find: refusedWaits.references, excused: ownWaits, holds: func(file string) bool { return !strings.HasSuffix(file, "_test.go") }}
	testPolls       = sourceRule{mayFind: refusedPolls.mayRefer, find: refusedPolls.references, excused: ownPolls, holds: isTestCode}
)

// mayRefer reports whether SRC can hold a refused name at all, so that only a
// file that can is parsed.
func (r refusedNames) mayRefer(src []byte) bool {
	for pkg, names := range r {
		if !bytes.Contains(src, []byte(strconv.Quote(pkg))) {
			continue
		}
		if bytes.Contains(src, []byte(". "+strconv.Quote(pkg))) ||
			slices.ContainsFunc(names, func(name string) bool { return bytes.Contains(src, []byte(strings.TrimPrefix(name, systemClock))) }) {
			return true
		}
	}
	return false
}

// reference is one thing a rule refuses, where a file holds it.
type reference struct {
	line int
	// name is "package.Name", or what else the rule refuses.
	name string
}

func (r reference) String() string { return fmt.Sprintf("%d: %s", r.line, r.name) }

// references answers each reference to a refused name in SRC, a call or not,
// whatever name the file imports the package under. A dot import of such a
// package is refused itself, since it hides the rest.
func (r refusedNames) references(file string, src []byte) ([]reference, error) {
	fset := token.NewFileSet()
	// Objects are resolved, so a local variable named as a package is told
	// from the package.
	parsed, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	var found []reference
	at := func(p token.Pos, what string) {
		found = append(found, reference{line: fset.Position(p).Line, name: what})
	}
	names := map[string]string{}
	for _, spec := range parsed.Imports {
		pkg, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("read an import of %s: %w", file, err)
		}
		if r[pkg] == nil {
			continue
		}
		name := path.Base(pkg)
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
		of, name := sel.X, sel.Sel.Name
		if literal, ok := systemClockLiteral(of); ok {
			of, name = literal, systemClock+name
		}
		id, ok := of.(*ast.Ident)
		if !ok || id.Obj != nil {
			return true
		}
		if pkg := names[id.Name]; slices.Contains(r[pkg], name) {
			at(sel.Pos(), path.Base(pkg)+"."+name)
		}
		return true
	})
	return found, nil
}

// systemClockLiteral answers the package X names the system's clock through,
// when X is that clock's literal: clock.System{}, in parentheses or not.
func systemClockLiteral(x ast.Expr) (ast.Expr, bool) {
	literal, ok := ast.Unparen(x).(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	system, ok := literal.Type.(*ast.SelectorExpr)
	if !ok || system.Sel.Name != "System" {
		return nil, false
	}
	return system.X, true
}

// excuse is the entry of the rule's excused FILE (a path from the repository's
// root) falls under, or "" for one no entry excuses.
func (r sourceRule) excuse(file string) string {
	for entry := range r.excused {
		if file == entry || (strings.HasSuffix(entry, "/") && strings.HasPrefix(file, entry)) {
			return entry
		}
	}
	return ""
}

// judgment is a rule over the files it has seen.
type judgment struct {
	rule sourceRule
	// seen counts the files the rule holds.
	seen int
	// strays are the references no entry excuses, each "file:line: name".
	strays []string
	// used are the names each entry has excused.
	used map[string]map[string]bool
}

// see judges one Go file of the repository.
func (j *judgment) see(file string, src []byte) error {
	if !j.rule.holds(file) {
		return nil
	}
	j.seen++
	if !j.rule.mayFind(src) {
		return nil
	}
	found, err := j.rule.find(file, src)
	if err != nil || len(found) == 0 {
		return err
	}
	entry := j.rule.excuse(file)
	for _, ref := range found {
		if entry == "" || !j.rule.excused[entry].covers(ref.name) {
			j.strays = append(j.strays, file+":"+ref.String())
			continue
		}
		if j.used == nil {
			j.used = map[string]map[string]bool{}
		}
		if j.used[entry] == nil {
			j.used[entry] = map[string]bool{}
		}
		j.used[entry][ref.name] = true
	}
	return nil
}

// stale are the entries that excuse nothing any more, and "entry: name" for
// each name an entry lists and no longer meets.
func (j *judgment) stale() []string {
	var out []string
	for entry, e := range j.rule.excused {
		used := j.used[entry]
		if len(used) == 0 {
			out = append(out, entry)
			continue
		}
		for _, name := range e.names {
			if !used[name] {
				out = append(out, entry+": "+name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// judgeRepository is RULE over every Go file of the repository.
func judgeRepository(t *testing.T, rule sourceRule) *judgment {
	t.Helper()
	root := sourcescan.RepoRoot(t)
	j := &judgment{rule: rule}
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
		if !strings.HasSuffix(file, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); !rule.holds(rel) {
			return nil
		}
		src, err := repofiles.ReadFile(file)
		if err != nil {
			return err
		}
		return j.see(rel, src)
	})
	if err != nil {
		t.Fatalf("walk the repository: %v", err)
	}
	if j.seen == 0 {
		t.Fatal("the walk read no Go file; the rule held nothing")
	}
	return j
}

// TestOnlyTheClockWaitsOnTime holds every Go program's production code to
// clock.System (or the clock it was handed) for its waits, so a test can take
// control of each and the timer census sees each. An entry of ownWaits that
// excuses nothing any more fails too.
func TestOnlyTheClockWaitsOnTime(t *testing.T) {
	// Act.
	j := judgeRepository(t, productionWaits)

	// Assert.
	if len(j.strays) > 0 {
		t.Errorf("these wait on the standard library's time; take the clock the code was handed, or clock.System{} (zettel/logging/clock):\n%s", strings.Join(j.strays, "\n"))
	}
	for _, entry := range j.stale() {
		t.Errorf("ownWaits names %s, which waits on nothing any more", entry)
	}
}

// TestNoTestPolls holds every Go test, and the code only tests run, to waits
// that end on an event: a channel, a process's exit, a change to a file another
// process writes (zettel/logging/kernelevent/awaittest), or a clock the test
// moves (clocktest.Fake). An entry of ownPolls that excuses nothing any more
// fails too.
func TestNoTestPolls(t *testing.T) {
	// Act.
	j := judgeRepository(t, testPolls)

	// Assert.
	if len(j.strays) > 0 {
		t.Errorf("these poll or sleep; wait on the event (awaittest.Change for a file or a service's log, clocktest.Fake for time), or name the file and what it polls by in ownPolls with why the kernel raises none:\n%s", strings.Join(j.strays, "\n"))
	}
	for _, entry := range j.stale() {
		t.Errorf("ownPolls names %s, which is not there any more", entry)
	}
}

func TestARuleJudgesTheFilesItHolds(t *testing.T) {
	const (
		polls = "package p\n\nimport \"time\"\n\nfunc f() { time.Sleep(1) }\n"
		waits = "package p\n\nimport \"time\"\n\nfunc f() { <-time.After(1) }\n"
		ticks = "package p\n\nimport \"time\"\n\nfunc f() { time.NewTicker(1) }\n"
	)
	excused := map[string]excuse{
		"a/own_test.go": {names: []string{"time.Sleep"}, why: "one file, by one name"},
		"b/":            {why: "a directory, by any name"},
		"d/":            {names: []string{"time.Sleep", "time.NewTicker"}, why: "a directory, by two names"},
	}
	own := map[string]string{"a/own_test.go": polls, "b/x_test.go": polls, "d/x_test.go": polls, "d/y_test.go": ticks}
	for _, tc := range []struct {
		name   string
		files  map[string]string
		strays []string
		stale  []string
	}{
		{name: "nothing beyond what is excused", files: own},
		{name: "a poll no entry excuses", files: with(own, "c/x_test.go", polls), strays: []string{"c/x_test.go:5: time.Sleep"}},
		{name: "a poll beside an excused file", files: with(own, "a/other_test.go", polls), strays: []string{"a/other_test.go:5: time.Sleep"}},
		{name: "an excused file that polls by a name not excused", files: with(own, "a/own_test.go", polls+"\nfunc g() { time.NewTicker(1) }\n"), strays: []string{"a/own_test.go:7: time.NewTicker"}},
		{name: "a directory excused by any name", files: with(own, "b/y_test.go", ticks)},
		{name: "a failure bound", files: with(own, "c/x_test.go", waits)},
		{name: "a poll in a file the rule is not about", files: with(own, "c/x.go", polls)},
		{name: "an excused file that polls no more", files: with(own, "a/own_test.go", waits), stale: []string{"a/own_test.go"}},
		{name: "one of an entry's names no longer met", files: with(own, "d/y_test.go", waits), stale: []string{"d/: time.NewTicker"}},
		{name: "an excused directory that is gone", files: map[string]string{"a/own_test.go": polls}, stale: []string{"b/", "d/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			j := &judgment{rule: sourceRule{mayFind: refusedPolls.mayRefer, find: refusedPolls.references, holds: isTestCode, excused: excused}}

			// Act.
			for file, src := range tc.files {
				if err := j.see(file, []byte(src)); err != nil {
					t.Fatalf("see %s: %v", file, err)
				}
			}

			// Assert.
			if !slices.Equal(j.strays, tc.strays) || !slices.Equal(j.stale(), tc.stale) {
				t.Fatalf("strays = %q, stale = %q; want %q and %q", j.strays, j.stale(), tc.strays, tc.stale)
			}
		})
	}
}

// with is FILES with FILE holding SRC.
func with(files map[string]string, file, src string) map[string]string {
	out := maps.Clone(files)
	out[file] = src
	return out
}

func TestIsTestCode(t *testing.T) {
	for _, tc := range []struct {
		file string
		want bool
	}{
		{"daemon/internal/merge/transfer_test.go", true},
		{"daemon/internal/merge/transfer.go", false},
		{"daemon/integration/grantedclock/beat.go", true},
		{"daemon/internal/sessionwatcher/watchtest/watchtest.go", true},
		{"agent-shim/logging/go/kernelevent/awaittest/awaittest.go", true},
		{"agent-shim/logging/go/kernelevent/follower.go", false},
		{"e2e/kit/stack/world.go", true},
		{"testrun/main.go", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			// Act.
			got := isTestCode(tc.file)

			// Assert.
			if got != tc.want {
				t.Fatalf("isTestCode = %v, want %v", got, tc.want)
			}
		})
	}
}

// said is FOUND, each as a rule states it.
func said(found []reference) string {
	var out []string
	for _, ref := range found {
		out = append(out, ref.String())
	}
	return strings.Join(out, "|")
}

func TestReferencesFindsEveryRefusedName(t *testing.T) {
	type testCase struct{ name, src, want string }
	run := func(t *testing.T, names refusedNames, tc testCase) {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			found, err := names.references("p.go", []byte(tc.src))

			// Assert.
			if err != nil || said(found) != tc.want {
				t.Fatalf("references = %q, %v; want %q", said(found), err, tc.want)
			}
			if tc.want != "" && !names.mayRefer([]byte(tc.src)) {
				t.Fatal("mayRefer = false, so the rule would never have parsed the file")
			}
		})
	}
	for who, refused := range map[string]refusedNames{"production": refusedWaits, "a test": refusedPolls} {
		for pkg, names := range refused {
			for _, name := range names {
				called := path.Base(pkg) + "." + name
				run(t, refused, testCase{
					name: who + "'s " + called,
					src:  "package p\n\nimport \"" + pkg + "\"\n\nfunc f() { " + called + "() }\n",
					want: "5: " + called,
				})
			}
		}
	}
	for _, tc := range []testCase{
		{"a wait handed over as a value", "package p\n\nimport \"time\"\n\nvar after = time.After\n", "5: time.After"},
		{"a wait under another import name", "package p\n\nimport clk \"time\"\n\nfunc f() { clk.Sleep(1) }\n", "5: time.Sleep"},
		{"a dot import", "package p\n\nimport . \"time\"\n\nfunc f() { Sleep(1) }\n", "3: a dot import of time"},
		{"the shared clock's waits", "package p\n\nimport \"zettel/logging/clock\"\n\nfunc f() { clock.System{}.NewTimer(1) }\n", ""},
		{"what else the packages hold", "package p\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nvar now, bg = time.Now(), context.Background\n", ""},
		{"a variable named as the package", "package p\n\nimport \"context\"\n\nvar bg = context.Background\n\nfunc f(time interface{ After(int) }) { time.After(1) }\n", ""},
		{"a wait in a comment and in a string", "package p\n\nimport \"time\"\n\n// time.Sleep(1)\nvar s, d = \"time.Sleep(1)\", time.Second\n", ""},
	} {
		run(t, refusedWaits, tc)
	}
	for _, tc := range []testCase{
		{"the system clock's ticker in parentheses", "package p\n\nimport \"zettel/logging/clock\"\n\nfunc f() { (clock.System{}).NewTicker(1) }\n", "5: clock.System{}.NewTicker"},
		{"the system clock's ticker under another import name", "package p\n\nimport c \"zettel/logging/clock\"\n\nvar tick = c.System{}.NewTicker\n", "5: clock.System{}.NewTicker"},
		{"the system clock's bound", "package p\n\nimport \"zettel/logging/clock\"\n\nfunc f() { clock.System{}.After(1) }\n", ""},
		{"another clock's ticker", "package p\n\nimport \"zettel/logging/clock\"\n\nfunc f(c clock.Clock) { c.NewTicker(1) }\n", ""},
	} {
		run(t, refusedPolls, tc)
	}
}

func TestReferencesSaysWhatItCannotParse(t *testing.T) {
	// Act.
	_, err := refusedWaits.references("broken.go", []byte("package"))

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "broken.go") {
		t.Fatalf("err = %v, want one naming the file", err)
	}
}

func TestExcuseNamesTheEntryAFileFallsUnder(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{"agent-shim/logging/go/clock/system.go", "agent-shim/logging/go/clock/"},
		{"agent-shim/logging/go/clockwork/x.go", ""},
		{"daemon/internal/merge/transfer.go", ""},
		{"bin/logs-reader.go", "bin/logs-reader.go"},
		{"daemon/bin/logs-reader.go", ""},
	} {
		t.Run(tc.file, func(t *testing.T) {
			// Act.
			got := productionWaits.excuse(tc.file)

			// Assert.
			if got != tc.want {
				t.Fatalf("excuse = %q, want %q", got, tc.want)
			}
		})
	}
}
