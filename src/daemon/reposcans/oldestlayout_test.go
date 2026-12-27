package reposcans

import (
	"os"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
	"zettel/shared/layout"
)

// The layout entries version 0.739.2 asks for by name. It is the oldest
// version whose checkout carries the layout file, and so the oldest install
// that can pull the current tree and run `zettel deploy`
// (docs/user/USER-GUIDE.md). Its daemon runs the NEWER checkout's scripts, so
// an entry dropped or renamed, or one naming nothing, fails that deploy.
var (
	oldestDeployableSources = []layout.Source{
		"vocab", "prompts", "metaprompt", "metaprompt_lead", "metaprompt_merge_queue",
		"metaprompt_queue_bypass", "elisp", "emacs_init", "doom", "images", "tldr_grammar",
		"commit_hook", "build_script", "requirements_script", "requirements_manifest",
		"wifi_helper_build", "land_direct_script", "logs_script", "push_release_script",
		"byte_compile_script", "readiness_script", "contract_check_script", "bounce_script",
		"shim_doctor_script",
	}
	oldestDeployableArtifacts = []layout.Artifact{layout.Daemon, layout.Shim, layout.Webapp}
)

func TestTheLayoutStillNamesEverySourceTheOldestDeployableVersionReads(t *testing.T) {
	for _, source := range oldestDeployableSources {
		t.Run(string(source), func(t *testing.T) {
			// Arrange
			root := sourcescan.RepoRoot(t)

			// Act
			at, err := layout.SourcePath(root, source)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(at); err != nil {
				t.Fatalf("the layout's %s names nothing: %v", source, err)
			}
		})
	}
}

func TestTheLayoutStillNamesEveryArtifactTheOldestDeployableVersionInstalls(t *testing.T) {
	for _, artifact := range oldestDeployableArtifacts {
		t.Run(string(artifact), func(t *testing.T) {
			// Arrange
			root := sourcescan.RepoRoot(t)

			// Act
			_, err := layout.ArtifactEntry(root, artifact)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
