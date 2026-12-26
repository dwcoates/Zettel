package daemonrules

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalResolveViewbindDir is the package the footer's and the topbar's
// resolvers resolve an unbound workspace's log sink through.
const internalResolveViewbindDir = "internal/resolve/viewbind"

// TestARemovedDirectoryIsRoutedThroughWorkspaceUnlessGoneAlone holds each
// resolver that resolves a workspace's log sink to the shared helper for a
// removed directory, with no hand-rolled branch on it beside the helper.
func TestARemovedDirectoryIsRoutedThroughWorkspaceUnlessGoneAlone(t *testing.T) {
	cases := []struct{ dir, file string }{
		// THE FEED'S SINK IS RESOLVED AS THE WORKSPACE IS PRIMED (prime.go).
		{internalResolveFeedDir, "prime.go"},
		// THE FOOTER'S AND THE TOPBAR'S UNBOUND WORKSPACES ARE RESOLVED BY viewbind.
		{internalResolveViewbindDir, "viewbind.go"},
	}
	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			// Arrange
			b, err := repofiles.ReadFile(filepath.Join(sourcescan.DaemonRoot(t), tc.dir, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			src := string(b)

			// Act, Assert: the shared helper is taken, and no hand-rolled branch on
			// the removed directory stands beside it.
			if !strings.Contains(src, "dlog.WorkspaceUnlessGone(") || strings.Contains(src, "dlog.ErrWorkspaceDirGone") {
				t.Fatalf("%s does not route a removed directory through dlog.WorkspaceUnlessGone alone", tc.file)
			}
		})
	}
}

// TestEveryViewResolverSharesTheUnboundShape pins that each per-workspace view
// resolver settles an unbound workspace and records its violation through
// internal/resolve/viewbind's Binder, and that no source of its package
// resolves one by itself, in a copy that could drift from it.
func TestEveryViewResolverSharesTheUnboundShape(t *testing.T) {
	for _, dir := range []string{internalResolveFooterDir, internalResolveTopbarDir} {
		t.Run(dir, func(t *testing.T) {
			// Arrange
			root := filepath.Join(sourcescan.DaemonRoot(t), dir)
			b, err := repofiles.ReadFile(filepath.Join(root, "binding.go"))
			if err != nil {
				t.Fatal(err)
			}
			binding := string(b)

			// Act
			binds := strings.Contains(binding, "viewbind.Binder{") && strings.Contains(binding, "r.binder.Settle(")
			records := strings.Contains(binding, "viewbind.Violation{")
			var handRolled []string
			err = repofiles.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
					return err
				}
				src, err := repofiles.ReadFile(file)
				if err != nil {
					return err
				}
				for _, own := range []string{`"call SetWorkspaceDir at registration"`, "dlog.WorkspaceUnlessGone(", "viewbind.Resolve("} {
					if strings.Contains(string(src), own) {
						handRolled = append(handRolled, filepath.Base(file)+": "+own)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			// Assert
			if !binds || !records || len(handRolled) != 0 {
				t.Fatalf("%s resolver: settled through viewbind.Binder=%v viewbind.Violation=%v hand-rolled=%v; want both through viewbind and none hand-rolled", dir, binds, records, handRolled)
			}
		})
	}
}
