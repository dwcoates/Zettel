package daemonrules

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalGitclientDir is the package these rules hold, under the daemon module's root.
const internalGitclientDir = "../src/shared/gitclient"

// TestNoDaemonSourceHandRollsStoppedBy pins the stopped-step classification to
// StoppedBy: a production `ctx.Err() != nil || gitclient.IsCancelled(err)`
// beside it is a copy that can drift from it, and fails here.
func TestNoDaemonSourceHandRollsStoppedBy(t *testing.T) {
	sourcescan.InPackage(t, internalGitclientDir)
	// Arrange.
	var sites []string

	// Act.
	sourcescan.EachDaemonSource(t, sourcescan.DaemonRoot(t), []string{"../src/shared/gitclient"}, func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			or, ok := n.(*ast.BinaryExpr)
			if !ok || or.Op != token.LOR {
				return true
			}
			if (isCtxErrCheck(or.X) && isIsCancelledCall(or.Y)) || (isIsCancelledCall(or.X) && isCtxErrCheck(or.Y)) {
				sites = append(sites, fset.Position(or.Pos()).String())
			}
			return true
		})
	})

	// Assert.
	if len(sites) != 0 {
		t.Fatalf("a hand-rolled ctx.Err()-or-IsCancelled classification is at %v; call gitclient.StoppedBy", sites)
	}
}

// isCtxErrCheck reports whether EXPR is `<x>.Err() != nil`.
func isCtxErrCheck(expr ast.Expr) bool {
	cmp, ok := expr.(*ast.BinaryExpr)
	if !ok || cmp.Op != token.NEQ {
		return false
	}
	call, ok := cmp.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Err" && len(call.Args) == 0
}

// isIsCancelledCall reports whether EXPR is a call to gitclient.IsCancelled.
func isIsCancelledCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "IsCancelled" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "gitclient"
}

// TestEveryFormattedOutputIsSplitByFormattedRecords holds the call sites to
// the one parser: no other code in the package splits a line by fieldSep.
func TestEveryFormattedOutputIsSplitByFormattedRecords(t *testing.T) {
	sourcescan.InPackage(t, internalGitclientDir)
	// Arrange, Act.
	n := sourcescan.Count(t, internalGitclientDir, "strings.Split(line, fieldSep)")

	// Assert.
	if n != 1 {
		t.Fatalf("lines split by fieldSep %d times in the package, want exactly one: formattedRecords's own", n)
	}
}

// TestEveryGitOperationIsAFixedName holds the label git processes are counted
// by (zettel_git_process_seconds) to the names written in the source: an
// operation built from a value would make a series of every branch, directory
// or commit it ever named. Every argument passed as a parameter called
// `operation` is a literal, or a name called `operation` itself, which is
// declared only as a constant or as such a parameter.
func TestEveryGitOperationIsAFixedName(t *testing.T) {
	sourcescan.InPackage(t, internalGitclientDir)
	// Arrange: where each function of the package takes its operation.
	dir := filepath.Join(sourcescan.DaemonRoot(t), internalGitclientDir)
	takes := map[string]int{}
	sourcescan.EachSourceIn(t, dir, false, func(_ *token.FileSet, file *ast.File) {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if at := operationParameter(fn.Type); at >= 0 {
					takes[fn.Name.Name] = at
				}
			}
		}
	})
	if _, found := takes["invokeVia"]; !found {
		t.Fatalf("invokeVia, which starts every git process, takes no operation among %v", takes)
	}
	var sites []string

	// Act.
	sourcescan.EachSourceIn(t, dir, false, func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if isOperationName(lhs) {
						sites = append(sites, fset.Position(n.Pos()).String())
					}
				}
			case *ast.GenDecl:
				if n.Tok == token.VAR && declaresOperation(n) {
					sites = append(sites, fset.Position(n.Pos()).String())
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					break
				}
				at, known := takes[sel.Sel.Name]
				if !known || at >= len(n.Args) {
					break
				}
				if literal, ok := n.Args[at].(*ast.BasicLit); !isOperationName(n.Args[at]) && (!ok || literal.Kind != token.STRING) {
					sites = append(sites, fset.Position(n.Args[at].Pos()).String())
				}
			}
			return true
		})
	})

	// Assert.
	if len(sites) != 0 {
		t.Fatalf("a git operation is not a fixed name at %v; pass a literal or a constant", sites)
	}
}

// operationParameter is the place of FN's parameter called `operation`, -1 when
// it has none.
func operationParameter(fn *ast.FuncType) int {
	at := 0
	for _, field := range fn.Params.List {
		for _, name := range field.Names {
			if name.Name == "operation" {
				return at
			}
			at++
		}
	}
	return -1
}

// isOperationName reports whether EXPR is the bare name `operation`.
func isOperationName(expr ast.Expr) bool {
	name, ok := expr.(*ast.Ident)
	return ok && name.Name == "operation"
}

// declaresOperation reports whether DECL declares a name `operation`.
func declaresOperation(decl *ast.GenDecl) bool {
	for _, spec := range decl.Specs {
		if value, ok := spec.(*ast.ValueSpec); ok && slices.ContainsFunc(value.Names, func(name *ast.Ident) bool { return name.Name == "operation" }) {
			return true
		}
	}
	return false
}
