package daemonrules

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestEveryFakeStoreCompletesItsLeadsThroughTheOneFixture pins every fixture that
// completes a fake store's space leads to workspacestatetest.SpaceLeads, so no package
// hand-rolls a divergent lead of its own: the store always holds every
// space's lead (wsm's spaces.go), and the fixtures hold it the one way.
func TestEveryFakeStoreCompletesItsLeadsThroughTheOneFixture(t *testing.T) {
	repositoryLead := regexp.MustCompile(`Leads: ` + storeName("SpaceRepository, ChildrenFolded").String())
	root := sourcescan.DaemonRoot(t)
	for _, file := range []string{"internal/workspace/fakes_test.go", "cmd/zettel/serverdeps_test.go", "internal/resolve/sidebar/helpers_test.go", "internal/bringup/visible_test.go"} {
		t.Run(filepath.Dir(file), func(t *testing.T) {
			// Arrange
			src, err := repofiles.ReadFile(filepath.Join(root, file))
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}

			// Act / Assert
			if !strings.Contains(string(src), "workspacestatetest.SpaceLeads(") {
				t.Fatalf("%s completes no lead through workspacestatetest.SpaceLeads", file)
			}
			if repositoryLead.Match(src) {
				t.Fatalf("%s builds a repository lead of its own", file)
			}
		})
	}
}
