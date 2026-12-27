package reposcans

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
	"zettel/shared/layout"
)

// harnessForwarders are the links left at the places a version already running
// names after the metaprompts and the briefs moved into harness/, by the layout
// entry each forwards to: a Watcher and a news digest hold --prompts-dir until
// a deploy applies their definitions, and an Emacs from before the move holds
// the metaprompt's path until it restarts. A later landing removes them.
var harnessForwarders = map[string]layout.Source{
	"prompts":       layout.Prompts,
	"metaprompt.md": "metaprompt",
}

func TestEachHarnessForwarderLinksToWhereTheLayoutPutsItsTarget(t *testing.T) {
	for old, entry := range harnessForwarders {
		t.Run(old, func(t *testing.T) {
			// Arrange
			root := sourcescan.RepoRoot(t)
			want, err := layout.SourcePath(root, entry)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			target, err := os.Readlink(filepath.Join(root, old))

			// Assert: relative, so it holds in every checkout.
			if err != nil {
				t.Fatalf("%s is not a link: %v", old, err)
			}
			if filepath.IsAbs(target) || filepath.Join(root, target) != want {
				t.Fatalf("%s links to %s, want the layout's %s as a relative link", old, target, want)
			}
			if _, err := os.Stat(want); err != nil {
				t.Fatalf("%s forwards to nothing: %v", old, err)
			}
		})
	}
}
