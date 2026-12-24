package gofault

import (
	"slices"
	"strings"
	"testing"
)

// WHAT EACH SHAPE OF CODE CAN HAVE WRONG WITH IT. Every row's source must
// type-check rewritten, so a row also holds the rewrite to valid Go.
func TestTheFaultsOfEachShape(t *testing.T) {
	cases := []struct {
		name, src string
		want      []string
	}{
		{"a plain condition is negated", `func f(ok bool) int { if ok { return 1 }; return 2 }`,
			[]string{"negate", "literal -> 0", "literal + 1", "literal -> 0", "literal + 1"}},
		{"a returned value is zeroed", `func f(a []int) []int { return a }`, []string{"value -> zero"}},
		{"a passed value is zeroed", `func g(string) {}; func f(s string) { g(s) }`, []string{"remove call", "value -> zero"}},
		{"a literal's fields are zeroed", `type r struct{ a, b string }; func f(s string) r { return r{a: s, b: "x"} }`,
			[]string{"value -> zero", `string -> ""`}},
		{"a map literal's keys are too", `func f(s string) map[string]int { return map[string]int{s: 0} }`, []string{"value -> zero", "0 -> 1"}},
		{"an assignment to a field is removed", `type r struct{ a string }; func f(x *r, s string) { x.a = s }`, []string{"remove ="}},
		{"a compound assignment is removed", `func f(n int) int { n += 2; return n }`, []string{"remove +=", "+= -> =", "value -> zero"}},
		{"a shift by another type is only removed", `func f(n int, by uint8) int { n <<= by; return n }`, []string{"remove <<=", "value -> zero"}},
		{"a loop over a map ends early", `func f(m map[string]int) { for range m { } }`, []string{"value -> zero", "range: only the first"}},
		{"a loop on a condition ends early", `func f(more func() bool) { for more() { } }`, []string{"negate", "loop: only once"}},
		{"a counting loop is broken by its condition", `func f(n int) { for i := 0; i < n; i++ { } }`, []string{"0 -> 1", "< -> <=", "negate <"}},
		{"an endless loop keeps its shape", `func f(c chan int) int { for { <-c } }`, nil},
		{"a send is removed", `func f(c chan int, n int) { c <- n }`, []string{"remove send", "value -> zero"}},
		{"a goroutine is removed", `func g() {}; func f() { go g() }`, []string{"remove go"}},
		{"a deferred call is removed", `func g() {}; func f() { defer g() }`, []string{"remove defer"}},
		{"a loop's exits are removed", `func f(a []int) { for range a { break }; for range a { continue } }`,
			[]string{"value -> zero", "range: only the first", "remove break", "value -> zero", "range: only the first", "remove continue"}},
		{"a switch's cases are broken", `func f(s, u string) bool { switch s { case u: return true }; return false }`,
			[]string{"value -> zero", "flip constant", "flip constant"}},
		{"a select keeps its shape", `func f(a chan int, b chan string) { select { case n := <-a: _ = n; case b <- "x": default: } }`, []string{`string -> ""`}},
		{"the last result's nil error is broken", `func f() (int, error) { return 0, nil }`, []string{"0 -> 1", "nil -> error"}},
		{"a lock is left alone", `type l struct{}; func (l) Lock() {}; func (l) Unlock() {}; func f(m l) { m.Lock(); defer m.Unlock() }`, nil},
		{"a panic is left alone", `func f(s string) { panic(s) }`, nil},
		{"a declared constant is left alone", `const a = 1; func f() [a + 1]int { var x [a + 1]int; return x }`, []string{"value -> zero"}},
		{"a package variable is broken", `var a = "x"`, []string{`string -> ""`}},
		{"a closure is walked under its own results", `func f() func() error { return func() error { return nil } }`, []string{"nil -> error"}},
		{"a named type's constant keeps it", `type k string; const a k = "x"; func g(k) {}; func f() { g(a) }`, []string{"remove call", `string -> ""`}},
		{"a whole number standing for a fraction is broken", `func f() float64 { return 2 }`, []string{"literal -> 0", "literal + 1"}},
		{"a constant of an imported type is broken", `import "time"; func f() time.Duration { return 0 }`, []string{"0 -> 1"}},
		{"a call answers the receiver it was given", `type r struct{}; func (r) up() r { return r{} }; func f(x r) r { return x.up() }`,
			[]string{"value -> zero", "call -> its argument"}},
		{"a call run for its effect keeps its shape", `func g(n int) int { return n }; func f(n int) { g(n); defer g(n); go g(n) }`,
			[]string{"value -> zero", "remove call", "value -> zero", "remove defer", "value -> zero", "remove go", "value -> zero"}},
		{"a call of another type has no argument to answer", `func g(n int) string { return "x" }; func f(n int) string { return g(n) }`,
			[]string{`string -> ""`, "value -> zero", "value -> zero"}},
		{"a comparison made a named bool is left alone", `type b bool; func h(b) {}; func f(n int, x b) { h(n < 1); h(n == 1); h(x && n > 1); h(!x) }`,
			[]string{"remove call", "remove call", "remove call", "remove call", "negate"}},
		{"an operand that recovers stays in its function", `func f(ok bool) { defer func() { if ok && recover() != nil { return } }() }`,
			[]string{"remove defer", "negate !=", "negate", "remove return"}},
		{"an empty string is filled", `func f() string { return "" }`, []string{`"" -> "mutant"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			s, out := rewriteOf(t, "package p\n"+tc.src+"\n")

			// Assert
			got, want := ops(s), slices.Clone(tc.want)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) || s.Skipped != 0 {
				t.Fatalf("faults %q and %d that do not type-check, want %q\n%s", got, s.Skipped, want, out)
			}
		})
	}
}

func TestAGeneratedFileIsLeftAlone(t *testing.T) {
	// Act
	s, _ := rewriteOf(t, "// Code generated by x. DO NOT EDIT.\n\npackage p\n\nfunc f() int { return 1 }\n")

	// Assert
	if len(s.Faults) != 0 {
		t.Fatalf("faults %q", ops(s))
	}
}

func TestAFaultNamesItsFunction(t *testing.T) {
	// Act
	s, _ := rewriteOf(t, "package p\ntype r struct{}\nfunc (x *r) m() int { return 1 }\n")

	// Assert
	f := s.Faults[0]
	if f.Func != "r.m" || f.Line != 3 || f.Pkg != "fixture/p" || f.File != "p.go" {
		t.Fatalf("the fault is %+v", f)
	}
}

// A FAULT NAMES THE TEXT IT REPLACES, so one inside another is known to be.
func TestAFaultNamesItsText(t *testing.T) {
	// Arrange
	const src = "package p\n\nfunc f(n int) int {\n\tif n > 1 {\n\t\tn = n - 2\n\t}\n\treturn n\n}\n"

	// Act
	s, _ := rewriteOf(t, src)

	// Assert
	texts := map[string]string{}
	for _, f := range s.Faults {
		if f.Start < 0 || f.End <= f.Start || f.End > len(src) {
			t.Fatalf("%s is at %d to %d of %d bytes", f.Key(), f.Start, f.End, len(src))
		}
		texts[f.Op] = src[f.Start:f.End]
	}
	if texts["> -> >="] != "n > 1" || texts["- -> +"] != "n - 2" {
		t.Errorf("the faults' texts: %q", texts)
	}
}

func TestTheLoggersLevelNeedsAReceiverSafeToWriteTwice(t *testing.T) {
	// Act
	s, _ := rewriteOf(t, `package p
type l struct{}
func (l) Error(string) {}
func (l) Warn(string) {}
func get() l { return l{} }
func f(s string) { get().Error(s) }
`)

	// Assert
	for _, op := range ops(s) {
		if strings.HasPrefix(op, "level") {
			t.Fatalf("faults %q", ops(s))
		}
	}
}
