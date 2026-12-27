package reposcans

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
	"zettel/logging/clock/census"
)

// armingCalls are the calls that arm a one-shot wait of the shared clock, which
// the census lays to the function that makes them.
var armingCalls = []string{
	"NewTimer", "Reset", "AfterFunc", "WithTimeout", "WithTimeoutCause", "WithDeadline", "WithDeadlineCause",
	"Await", "Pause", "Repeat",
}

// functionName is FN's name as the census writes it after its package:
// "f", "T.m" or "(*T).m".
func functionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return fn.Name.Name
	}
	of, pointer := fn.Recv.List[0].Type, false
	if star, ok := of.(*ast.StarExpr); ok {
		of, pointer = star.X, true
	}
	switch generic := of.(type) {
	case *ast.IndexExpr:
		of = generic.X
	case *ast.IndexListExpr:
		of = generic.X
	}
	name := of.(*ast.Ident).Name
	if pointer {
		name = "(*" + name + ")"
	}
	return name + "." + fn.Name.Name
}

// siteFunction is what a site of the census says after its package. A generic
// function's type arguments are left out, as functionName leaves them.
func siteFunction(site string) string {
	_, function, _ := strings.Cut(site[strings.LastIndex(site, "/")+1:], ".")
	return strings.ReplaceAll(function, "[...]", "")
}

// armsAWait reports whether SRC declares the function SITE names, or the one its
// closure lies in, and that function arms a one-shot wait.
func armsAWait(site string, src []byte) (bool, error) {
	parsed, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	if err != nil {
		return false, err
	}
	want, arms := siteFunction(site), false
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if name := functionName(fn); want != name && !strings.HasPrefix(want, name+".") {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				sel, ok := call.Fun.(*ast.SelectorExpr)
				arms = arms || ok && slices.Contains(armingCalls, sel.Sel.Name)
			}
			return true
		})
	}
	return arms, nil
}

// staleExcuses says what is wrong with each entry of EXCUSED, reading each
// entry's file with READ.
func staleExcuses(excused map[string]census.Excuse, read func(file string) ([]byte, error)) []string {
	var out []string
	for _, site := range slices.Sorted(maps.Keys(excused)) {
		e := excused[site]
		if e.Why == "" {
			out = append(out, site+": it says no reason")
		}
		src, err := read(e.File)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: read its file: %v", site, err))
			continue
		}
		arms, err := armsAWait(site, src)
		switch {
		case err != nil:
			out = append(out, fmt.Sprintf("%s: parse %s: %v", site, e.File, err))
		case !arms:
			out = append(out, fmt.Sprintf("%s: %s has no such function that arms a wait", site, e.File))
		}
	}
	return out
}

// TestEveryExcusedWaitIsArmed holds the list of the long waits unit tests may
// sit through (census.Excused) to the waits there are.
func TestEveryExcusedWaitIsArmed(t *testing.T) {
	// Arrange.
	root := sourcescan.RepoRoot(t)

	// Act.
	stale := staleExcuses(census.Excused, func(file string) ([]byte, error) { return repofiles.ReadFile(filepath.Join(root, file)) })

	// Assert.
	if len(stale) > 0 {
		t.Errorf("census.Excused excuses waits that are not there any more, or says no reason:\n%s", strings.Join(stale, "\n"))
	}
}

func TestStaleExcuses(t *testing.T) {
	const src = `package p

func f() { clk.NewTimer(1) }
func (t *T) wait() { go func() { t.clock.WithTimeout(ctx, 1) }() }
func (t T) stop() { timer.Reset(1) }
func (g *G[K]) hold() { clock.Pause(ctx, 1) }
func idle() { clk.Now(); f() }
func waiter() { clk.NewTicker(1) }
`
	tests := []struct {
		name, site, file, why string
		// want is what the one entry's fault says, "" for none.
		want string
	}{
		{name: "a function", site: "zettel/x/p.f", why: "w"},
		{name: "a closure of a method", site: "zettel/x/p.(*T).wait.func1", why: "w"},
		{name: "a method of a value", site: "zettel/x/p.T.stop", why: "w"},
		{name: "a method of a generic type", site: "zettel/x/p.(*G[...]).hold", why: "w"},
		{name: "a function that is gone", site: "zettel/x/p.gone", why: "w", want: "no such function that arms a wait"},
		{name: "a function that arms no wait any more", site: "zettel/x/p.idle", why: "w", want: "no such function that arms a wait"},
		{name: "a function that only ticks", site: "zettel/x/p.waiter", why: "w", want: "no such function that arms a wait"},
		{name: "a value's method is no pointer's", site: "zettel/x/p.(*T).stop", why: "w", want: "no such function that arms a wait"},
		{name: "no reason", site: "zettel/x/p.f", want: "it says no reason"},
		{name: "a file that is gone", site: "zettel/x/p.f", file: "gone.go", why: "w", want: "read its file"},
		{name: "a file that is no Go", site: "zettel/x/p.f", file: "text.go", why: "w", want: "parse text.go"},
	}
	files := map[string]string{"p.go": src, "text.go": "hello"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			file := tt.file
			if file == "" {
				file = "p.go"
			}
			excused := map[string]census.Excuse{tt.site: {File: file, Why: tt.why}}

			// Act.
			got := staleExcuses(excused, func(file string) ([]byte, error) {
				text, ok := files[file]
				if !ok {
					return nil, fmt.Errorf("%s is not there", file)
				}
				return []byte(text), nil
			})

			// Assert.
			if tt.want == "" && len(got) > 0 || tt.want != "" && (len(got) != 1 || !strings.Contains(got[0], tt.want) || !strings.HasPrefix(got[0], tt.site)) {
				t.Fatalf("staleExcuses = %q, want %q", got, tt.want)
			}
		})
	}
}
