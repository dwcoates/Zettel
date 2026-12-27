package db

import (
	"context"
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A bound no wait in these tests may reach: the event each waits for is
// already certain to come.
const testNeverBound = time.Minute

func mustLease(t *testing.T, p *readPool) (*sql.DB, func()) {
	t.Helper()
	pool, release, err := p.lease(ctx())
	if err != nil {
		t.Fatalf("lease: %v", err)
	}
	return pool, release
}

func TestAStoppedReadPoolMakesAReadWaitAndServesItOnTheNewPool(t *testing.T) {
	// Arrange
	before, after := &sql.DB{}, &sql.DB{}
	p := newReadPool(before)
	if err := p.stop(ctx(), testNeverBound); err != nil {
		t.Fatalf("stop: %v", err)
	}
	got := make(chan *sql.DB, 1)
	go func() {
		pool, release, err := p.lease(ctx())
		if err == nil {
			release()
		}
		got <- pool
	}()

	// Act
	p.serve(after)

	// Assert
	if pool := <-got; pool != after {
		t.Fatalf("the waiting read was served on %p, want the new pool %p", pool, after)
	}
}

func TestStopWaitsForTheLeasesThatAreOut(t *testing.T) {
	// Arrange
	p := newReadPool(&sql.DB{})
	_, release := mustLease(t, p)
	stopped := make(chan error, 1)

	// Act: the release is what lets the stop return, whichever comes first.
	go func() { stopped <- p.stop(ctx(), testNeverBound) }()
	release()

	// Assert
	if err := <-stopped; err != nil {
		t.Fatalf("stop = %v, want nil once the lease was given back", err)
	}
	if out := p.leases(); out != 0 {
		t.Fatalf("leases out after a stop = %d, want 0", out)
	}
}

func TestStopFailsWhenItsBoundRunsOutAndReadsGoOn(t *testing.T) {
	// Arrange
	p := newReadPool(&sql.DB{})
	_, release := mustLease(t, p)
	defer release()

	// Act
	err := p.stop(ctx(), time.Millisecond)

	// Assert
	if !errors.Is(err, errReadsStillRunning) {
		t.Fatalf("stop = %v, want errReadsStillRunning", err)
	}
	_, second := mustLease(t, p)
	second()
}

func TestStopAnswersItsCallersCancellation(t *testing.T) {
	// Arrange
	p := newReadPool(&sql.DB{})
	_, release := mustLease(t, p)
	defer release()
	canceled, cancel := context.WithCancel(ctx())
	cancel()

	// Act
	err := p.stop(canceled, testNeverBound)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stop = %v, want the caller's cancellation", err)
	}
}

func TestAReadWaitingOnAStoppedPoolAnswersItsCallersCancellation(t *testing.T) {
	// Arrange
	p := newReadPool(&sql.DB{})
	if err := p.stop(ctx(), testNeverBound); err != nil {
		t.Fatalf("stop: %v", err)
	}
	defer p.serve(nil)
	canceled, cancel := context.WithCancel(ctx())
	cancel()

	// Act
	_, _, err := p.lease(canceled)

	// Assert
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrReadsStopped) {
		t.Fatalf("lease = %v, want the caller's cancellation and what it waited for", err)
	}
}

func TestALeaseGivenBackTwiceCountsOnce(t *testing.T) {
	// Arrange
	p := newReadPool(&sql.DB{})
	_, first := mustLease(t, p)
	_, second := mustLease(t, p)
	defer second()

	// Act
	first()
	first()

	// Assert
	if out := p.leases(); out != 1 {
		t.Fatalf("leases out = %d, want the one still held", out)
	}
}

func TestWaitIdleReturnsWhenTheLastLeaseIsGivenBack(t *testing.T) {
	// Arrange
	p := newReadPool(&sql.DB{})
	_, first := mustLease(t, p)
	_, second := mustLease(t, p)
	idle := make(chan error, 1)
	go func() { idle <- p.waitIdle(ctx(), testNeverBound) }()

	// Act
	first()
	second()

	// Assert
	if err := <-idle; err != nil {
		t.Fatalf("waitIdle = %v, want nil", err)
	}
}

func TestAReadThatFailsGivesItsLeaseBack(t *testing.T) {
	d, _ := newStore(t)
	var into int
	for _, tt := range []struct {
		name string
		read func() error
	}{
		{"a query", func() error { _, err := d.read.QueryContext(ctx(), `SELECT nothing FROM no_such_table`); return err }},
		{"a one-row query", func() error { return d.read.queryRow(ctx(), []any{&into}, `SELECT nothing FROM no_such_table`) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := tt.read()

			// Assert
			if err == nil {
				t.Fatal("the read of a missing table succeeded")
			}
			if out := d.read.leases(); out != 0 {
				t.Fatalf("leases out after a failed read = %d, want 0", out)
			}
		})
	}
}

// packageFuncs parses the package's production source into its functions by
// name. Methods of one name are one entry, so a call by name reaches them all.
func packageFuncs(t *testing.T, skip string) map[string][]*ast.FuncDecl {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	funcs := map[string][]*ast.FuncDecl{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == skip {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatalf("ParseFile %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs[fn.Name.Name] = append(funcs[fn.Name.Name], fn)
			}
		}
	}
	return funcs
}

// calledName is the name a call is made by, and whether it is made on a
// field or variable named `read`, the store's read pool.
func calledName(call *ast.CallExpr) (name string, onReadPool bool) {
	fun := call.Fun
	if indexed, ok := fun.(*ast.IndexExpr); ok {
		fun = indexed.X
	}
	switch fun := fun.(type) {
	case *ast.Ident:
		return fun.Name, false
	case *ast.SelectorExpr:
		on, ok := fun.X.(*ast.SelectorExpr)
		return fun.Sel.Name, ok && on.Sel.Name == "read"
	}
	return "", false
}

// leaseWaits finds, in a package's functions, every call a function makes that
// may wait for the write slot, the checkpoint's lock or another lease while it
// already holds a lease on the read pool.
//
// IT JUDGES BY NAME AND BY POSITION: a function that takes a lease holds it
// from that call to its own end, and a call by a name reaches every function of
// that name. Both err on the side of a finding.
func leaseWaits(funcs map[string][]*ast.FuncDecl) []string {
	// A lease outlives the call that took it only for these.
	keepsLease := func(call *ast.CallExpr) bool {
		name, onReadPool := calledName(call)
		return name == "beginRead" || (onReadPool && (name == "QueryContext" || name == "begin"))
	}
	waits := map[string]bool{"acquireSlot": true, "lockCheckpoints": true}
	waitsIn := func(call *ast.CallExpr) bool {
		name, onReadPool := calledName(call)
		return waits[name] || (onReadPool && (name == "QueryContext" || name == "queryRow" || name == "begin" || name == "stop"))
	}
	// A method of the read pool that is handed on as a value counts as called: who
	// it is handed to calls it by a name that says nothing.
	callsOf := func(node ast.Node, visit func(*ast.CallExpr)) {
		called := map[ast.Expr]bool{}
		ast.Inspect(node, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				called[n.Fun] = true
				visit(n)
			case *ast.SelectorExpr:
				if handed := (&ast.CallExpr{Fun: n}); !called[n] {
					if _, onReadPool := calledName(handed); onReadPool {
						visit(handed)
					}
				}
			}
			return true
		})
	}
	for grew := true; grew; {
		grew = false
		for name, decls := range funcs {
			for _, fn := range decls {
				callsOf(fn.Body, func(call *ast.CallExpr) {
					if waitsIn(call) && !waits[name] {
						waits[name], grew = true, true
					}
				})
			}
		}
	}
	var found []string
	for name, decls := range funcs {
		for _, fn := range decls {
			taken := token.NoPos
			callsOf(fn.Body, func(call *ast.CallExpr) {
				if keepsLease(call) && (taken == token.NoPos || call.Pos() < taken) {
					taken = call.Pos()
				}
				// A literal handed to a function that waits may run under its
				// lease, so it must not wait either.
				if waitsIn(call) {
					for _, arg := range call.Args {
						if literal, ok := arg.(*ast.FuncLit); ok {
							callsOf(literal.Body, func(inner *ast.CallExpr) {
								if waitsIn(inner) {
									innerName, _ := calledName(inner)
									found = append(found, name+" hands a function that calls "+innerName)
								}
							})
						}
					}
				}
			})
			if taken == token.NoPos {
				continue
			}
			callsOf(fn.Body, func(call *ast.CallExpr) {
				if call.Pos() > taken && waitsIn(call) {
					called, _ := calledName(call)
					found = append(found, name+" calls "+called)
				}
			})
		}
	}
	return found
}

func TestAReadLeaseIsNeverHeldAcrossAWait(t *testing.T) {
	// Arrange
	funcs := packageFuncs(t, "readpool.go")

	// Act
	found := leaseWaits(funcs)

	// Assert
	if len(found) != 0 {
		t.Fatalf("these wait for the writer, the checkpoint's lock or another lease while holding a read lease:\n%s", strings.Join(found, "\n"))
	}
}

// The check above is only worth its name if it finds the fault it is for.
func TestTheLeaseCheckFindsEachWait(t *testing.T) {
	const slot = `func (d *DB) beginWrite() { d.acquireSlot() }
func (d *DB) acquireSlot() {}
`
	for _, tt := range []struct{ name, source, want string }{
		{"the write slot, through a helper", slot + `func (d *DB) bad() { d.beginRead(); d.helper() }
func (d *DB) helper() { d.beginWrite() }`, "bad calls helper"},
		{"a second lease", `func (d *DB) bad() { d.read.QueryContext(); d.read.queryRow() }`, "bad calls queryRow"},
		{"a second lease, taken by whoever is handed the read", `func (d *DB) bad() { d.beginRead(); d.mark() }
func (d *DB) mark() { witness(d.read.queryRow) }`, "bad calls mark"},
		{"a function run under a lease", `func (d *DB) bad() { each(func() { d.read.queryRow() }) }
func each(f func()) { d.read.QueryContext() }`, "bad hands a function that calls queryRow"},
		{"nothing, when the wait comes first", slot + `func (d *DB) good() { d.beginWrite(); d.beginRead() }`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			parsed, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+tt.source, 0)
			if err != nil {
				t.Fatalf("ParseFile: %v", err)
			}
			funcs := map[string][]*ast.FuncDecl{}
			for _, decl := range parsed.Decls {
				fn := decl.(*ast.FuncDecl)
				funcs[fn.Name.Name] = append(funcs[fn.Name.Name], fn)
			}

			// Act
			found := strings.Join(leaseWaits(funcs), "\n")

			// Assert
			if found != tt.want {
				t.Fatalf("found %q, want %q", found, tt.want)
			}
		})
	}
}
