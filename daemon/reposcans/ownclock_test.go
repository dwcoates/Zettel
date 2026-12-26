package reposcans

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// ownClocks are the files, or with a trailing slash the directories, that may
// write a clock of their own, each with why.
var ownClocks = map[string]string{
	"agent-shim/logging/go/clock/":     "the one home of every clock, the fake included",
	"daemon/integration/grantedclock/": "the clock of the CPU a harness was granted, which no other clock can tell",
}

// sourceWaits are the methods of clock.Source whose answers only a clock makes,
// each with the parameter that says how long, and that parameter's type of
// package time.
var sourceWaits = map[string]struct {
	at   int
	kind string
}{
	"NewTimer":          {0, "Duration"},
	"NewTicker":         {0, "Duration"},
	"WithTimeout":       {1, "Duration"},
	"WithTimeoutCause":  {1, "Duration"},
	"WithDeadline":      {1, "Time"},
	"WithDeadlineCause": {1, "Time"},
}

// ownClock answers each piece of a hand-written clock in SRC, as "line: what":
// a method that says what time it is, one of clock.Source's other methods, a
// function whose one answer is a channel of instants, and a function that
// schedules another, whether it is declared, asked for by an interface, or taken
// as a field, a parameter or a literal. A function that only says what time it is
// (a Now field) is none: any clock's Now goes there. Nor is one that answers a
// clock's channel beside something else.
//
// IT CANNOT SEE a wait taken as a function that blocks (a sleep field), or one
// that answers a timer or a bounded context (a withTimeout field): each reads as
// any other helper that takes a duration.
func ownClock(file string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	names := map[string]bool{}
	for _, spec := range parsed.Imports {
		pkg, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("read an import of %s: %w", file, err)
		}
		if pkg == "time" {
			name := "time"
			if spec.Name != nil {
				name = spec.Name.Name
			}
			names[name] = true
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	isTime := func(e ast.Expr, what string) bool {
		if id, ok := e.(*ast.Ident); ok {
			return names["."] && id.Name == what
		}
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != what {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && names[id.Name]
	}
	var found []string
	at := func(p token.Pos, what string) {
		found = append(found, fmt.Sprintf("%d: %s", fset.Position(p).Line, what))
	}
	// saysNow is the method "Now() time.Time", under either spelling.
	saysNow := func(method string, f *ast.FuncType) bool {
		results := fieldTypes(f.Results)
		return strings.EqualFold(method, "now") && len(fieldTypes(f.Params)) == 0 && len(results) == 1 && isTime(results[0], "Time")
	}
	// isSourceWait is a method of clock.Source's own name and length.
	isSourceWait := func(method string, f *ast.FuncType) bool {
		wait, ok := sourceWaits[method]
		params := fieldTypes(f.Params)
		return ok && len(params) > wait.at && isTime(params[wait.at], wait.kind)
	}
	ast.Inspect(parsed, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Recv != nil && saysNow(n.Name.Name, n.Type) {
				at(n.Pos(), "a method that says what time it is")
			}
			if n.Recv != nil && isSourceWait(n.Name.Name, n.Type) {
				at(n.Pos(), "a clock's method "+n.Name.Name)
			}
		case *ast.InterfaceType:
			for _, m := range n.Methods.List {
				f, ok := m.Type.(*ast.FuncType)
				if !ok || len(m.Names) != 1 {
					continue
				}
				if saysNow(m.Names[0].Name, f) {
					at(m.Pos(), "an interface that says what time it is")
				}
				if isSourceWait(m.Names[0].Name, f) {
					at(m.Pos(), "a clock's method "+m.Names[0].Name)
				}
			}
		case *ast.FuncType:
			if results := fieldTypes(n.Results); len(results) == 1 {
				if ch, ok := results[0].(*ast.ChanType); ok && isTime(ch.Value, "Time") {
					at(n.Pos(), "a function that answers a channel of instants")
				}
			}
			params := fieldTypes(n.Params)
			if len(params) != 2 || !isTime(params[0], "Duration") {
				return true
			}
			if f, ok := params[1].(*ast.FuncType); ok && len(fieldTypes(f.Params)) == 0 && len(fieldTypes(f.Results)) == 0 {
				at(n.Pos(), "a function that schedules another")
			}
		}
		return true
	})
	return found, nil
}

// fieldTypes is the type of each of LIST's parameters or results, one for each
// name of a shared type.
func fieldTypes(list *ast.FieldList) []ast.Expr {
	if list == nil {
		return nil
	}
	var out []ast.Expr
	for _, f := range list.List {
		for range max(len(f.Names), 1) {
			out = append(out, f.Type)
		}
	}
	return out
}

// TestNoOtherPackageWritesItsOwnClock holds every Go file, tests included, to
// the one shared clock: code takes the narrowest interface of
// zettel/logging/clock it needs, and its test drives a clocktest.Fake. Every
// fake of time written by hand kept its own rules for what a wait does once its
// test stopped looking at it. An entry of ownClocks that excuses nothing any
// more fails too.
func TestNoOtherPackageWritesItsOwnClock(t *testing.T) {
	// Act.
	strays, stale := strayClocks(t, ownClocks, func(string) bool { return true }, ownClock)

	// Assert.
	if len(strays) > 0 {
		t.Errorf("these are clocks written by hand; take clock.Clock, clock.Scheduler or clock.Source (zettel/logging/clock) and drive a clocktest.Fake:\n%s", strings.Join(strays, "\n"))
	}
	for _, entry := range stale {
		t.Errorf("ownClocks names %s, which holds no clock of its own any more", entry)
	}
}

func TestOwnClockFindsEachPieceOfAClock(t *testing.T) {
	const (
		says      = "a method that says what time it is"
		asksNow   = "an interface that says what time it is"
		answers   = "a function that answers a channel of instants"
		schedules = "a function that schedules another"
	)
	for _, tc := range []struct{ name, src, want string }{
		{"a Now method", `func (c *fake) Now() time.Time { return c.at }`, "5: " + says},
		{"a now method", `func (c fake) now() time.Time { return c.at }`, "5: " + says},
		{"an After method", `func (c *fake) After(d time.Duration) <-chan time.Time { return nil }`, "5: " + answers},
		{"a timer's channel", `func (f *fakeTimer) C() <-chan time.Time { return f.c }`, "5: " + answers},
		{"an After function", `func neverFires(time.Duration) <-chan time.Time { return nil }`, "5: " + answers},
		{"an AfterFunc method", `func (c *fake) AfterFunc(d time.Duration, f func()) stopper { return nil }`, "5: " + schedules},
		{"an interface's Now", "type Clock interface {\n\tNow() time.Time\n}", "6: " + asksNow},
		{"an interface's After", "type Clock interface {\n\tAfter(d time.Duration) <-chan time.Time\n}", "6: " + answers},
		{"a field that waits", "type Deps struct {\n\tAfter func(time.Duration) <-chan time.Time\n}", "6: " + answers},
		{"a field that waits a length of its own", "type Deps struct {\n\tRecheck func() <-chan time.Time\n}", "6: " + answers},
		{"a field that waits for an instant", "type Deps struct {\n\tAt func(time.Time) <-chan time.Time\n}", "6: " + answers},
		{"a field that schedules", "type Deps struct {\n\tAfterFunc func(time.Duration, func()) Timer\n}", "6: " + schedules},
		{"a parameter that waits", `func wait(after func(time.Duration) <-chan time.Time) {}`, "5: " + answers},
		{"a literal that waits", `var after = func(time.Duration) <-chan time.Time { return nil }`, "5: " + answers},
		{"a channel both ways", `func ticks() chan time.Time { return nil }`, "5: " + answers},
		{"a NewTimer method", `func (c *fake) NewTimer(d time.Duration) timer { return timer{} }`, "5: a clock's method NewTimer"},
		{"an interface's NewTicker", "type Clock interface {\n\tNewTicker(d time.Duration) ticker\n}", "6: a clock's method NewTicker"},
		{"a WithTimeout method", `func (c *fake) WithTimeout(ctx context, d time.Duration) (context, func()) { return ctx, nil }`, "5: a clock's method WithTimeout"},
		{"a WithTimeoutCause method", `func (c *fake) WithTimeoutCause(ctx context, d time.Duration, why error) (context, func()) { return ctx, nil }`, "5: a clock's method WithTimeoutCause"},
		{"a WithDeadline method", `func (c *fake) WithDeadline(ctx context, at time.Time) (context, func()) { return ctx, nil }`, "5: a clock's method WithDeadline"},
		{"a WithDeadlineCause method", `func (c *fake) WithDeadlineCause(ctx context, at time.Time, why error) (context, func()) { return ctx, nil }`, "5: a clock's method WithDeadlineCause"},
		{"a builder's WithTimeout", `func (b *b) WithTimeout(d time.Duration) *b { return b }`, ""},
		{"a function named NewTimer", `func NewTimer(d time.Duration) *timer { return nil }`, ""},
		{"an embedded interface", "type Clock interface {\n\tfmt.Stringer\n\tEvery() time.Duration\n}", ""},
		{"a Now field", "type Deps struct {\n\tNow func() time.Time\n}", ""},
		{"a function named now", `func now() time.Time { return time.Now() }`, ""},
		{"a method that says another instant", `func (r row) LastTurn() time.Time { return r.at }`, ""},
		{"a Now that says no instant", `func (r row) Now() time.Duration { return 0 }`, ""},
		{"a Now of something", `func (r row) Now(zone string) time.Time { return r.at }`, ""},
		{"a clock's channel beside another", `func (w *w) arm() (<-chan time.Time, <-chan struct{}) { return nil, nil }`, ""},
		{"a channel of something else", `func (w *w) Changed(time.Duration) <-chan struct{} { return nil }`, ""},
		{"a bound beside a callback that answers", `func within(d time.Duration, f func() error) {}`, ""},
		{"a bound, a callback and more", `func within(d time.Duration, f func(), what string) {}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			src := "package p\n\nimport \"time\"\n\n" + tc.src + "\n"

			// Act.
			found, err := ownClock("p.go", []byte(src))

			// Assert.
			if err != nil || strings.Join(found, "|") != tc.want {
				t.Fatalf("ownClock = %q, %v; want %q", found, err, tc.want)
			}
		})
	}
}

func TestOwnClockReadsTheTimePackageUnderAnyName(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"another import name", "import clk \"time\"\n\nfunc (c *fake) Now() clk.Time { return c.at }", "5: a method that says what time it is"},
		{"a dot import", "import . \"time\"\n\nfunc (c *fake) Now() Time { return c.at }", "5: a method that says what time it is"},
		{"two import names", "import \"time\"\nimport clk \"time\"\n\nfunc (c *fake) Now() time.Time { return c.at }", "6: a method that says what time it is"},
		{"another package named time", "import \"example.com/time\"\n\nfunc (c *fake) Now() time.Time { return c.at }", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			found, err := ownClock("p.go", []byte("package p\n\n"+tc.src+"\n"))

			// Assert.
			if err != nil || strings.Join(found, "|") != tc.want {
				t.Fatalf("ownClock = %q, %v; want %q", found, err, tc.want)
			}
		})
	}
}

func TestOwnClockSaysWhatItCannotParse(t *testing.T) {
	// Act.
	_, err := ownClock("broken.go", []byte("package"))

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "broken.go") {
		t.Fatalf("err = %v, want one naming the file", err)
	}
}

func TestStrayClocksAnswersWhatNothingExcusesAndWhatExcusesNothing(t *testing.T) {
	// Arrange: two files that hold a clock, one of them excused, and an entry
	// that names no file.
	excused := map[string]string{"daemon/reposcans/clockwaits_test.go": "excused", "no/such/": "stale"}
	wanted := func(file string) bool {
		return strings.HasSuffix(file, "daemon/reposcans/clockwaits_test.go") || strings.HasSuffix(file, "daemon/reposcans/ownclock_test.go")
	}

	// Act.
	strays, stale := strayClocks(t, excused, wanted, func(string, []byte) ([]string, error) { return []string{"1: a clock"}, nil })

	// Assert.
	if got := strings.Join(strays, "|"); got != "daemon/reposcans/ownclock_test.go:1: a clock" {
		t.Errorf("strays = %q, want the file nothing excuses", got)
	}
	if got := strings.Join(stale, "|"); got != "no/such/" {
		t.Errorf("stale = %q, want the entry that excuses nothing", got)
	}
}
