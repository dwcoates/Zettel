package daemonrules

import (
	"go/ast"
	"go/token"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestEveryNotifierDeliversThroughTheSharedLoop pins that each notifier of an
// agent delivers through noticeloop.Loop rather than a loop of its own, so the
// ordering and drain-on-exit guarantees cannot drift between them. It reads the
// notifiers' sources, so noticeloop's own tests link none of them.
func TestEveryNotifierDeliversThroughTheSharedLoop(t *testing.T) {
	for _, notifier := range []struct{ dir, name string }{
		{dir: "internal/mergenotice", name: "Service"},
		{dir: "internal/workspacenotice", name: "Service"},
		{dir: "internal/workspacesubs", name: "Service"},
		{dir: "internal/workspace", name: "TurnEdgeRunner"},
	} {
		t.Run(notifier.dir+"."+notifier.name, func(t *testing.T) {
			// Arrange.
			sourcescan.InPackage(t, notifier.dir)

			// Act.
			declared, loops := 0, 0
			sourcescan.EachSourceIn(t, ".", false, func(_ *token.FileSet, file *ast.File) {
				ast.Inspect(file, func(n ast.Node) bool {
					spec, ok := n.(*ast.TypeSpec)
					if !ok || spec.Name.Name != notifier.name {
						return true
					}
					declared++
					loops += sharedLoops(spec.Type)
					return false
				})
			})

			// Assert.
			if declared != 1 || loops != 1 {
				t.Errorf("%s declares %s %d times, holding %d noticeloop.Loop fields; want one declaration with exactly 1", notifier.dir, notifier.name, declared, loops)
			}
		})
	}
}

// sharedLoops counts the names the struct TYP declares for a
// *noticeloop.Loop[...].
func sharedLoops(typ ast.Expr) int {
	structure, ok := typ.(*ast.StructType)
	if !ok {
		return 0
	}
	n := 0
	for _, field := range structure.Fields.List {
		pointer, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		generic, ok := pointer.X.(*ast.IndexExpr)
		if ok && sourcescan.IsSelector(generic.X, "noticeloop", "Loop") {
			n += max(len(field.Names), 1)
		}
	}
	return n
}
