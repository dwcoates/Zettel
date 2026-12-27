package reposcans

import (
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestTheDaemonReadsTheTestScriptsOwnStatuses pins the exit statuses
// tools/test/test-all.sh gives a run whose runner never started to the constants the
// daemon reads them by, since neither language can import the other's.
func TestTheDaemonReadsTheTestScriptsOwnStatuses(t *testing.T) {
	cases := []struct {
		name       string
		script     string
		daemonFile string
		daemon     string
	}{
		{name: "the runner unavailable", script: "\nRUNNER_UNAVAILABLE=75\n", daemonFile: "src/daemon/internal/merge/gate.go", daemon: "\nconst gateRunnerUnavailable = 75\n"},
		{name: "the runner does not compile", script: "\nRUNNER_DOES_NOT_COMPILE=65\n", daemonFile: "src/daemon/internal/mergeapi/gate.go", daemon: "\nconst TestRunnerDoesNotCompile = 65\n"},
	}
	root := sourcescan.RepoRoot(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for file, want := range map[string]string{"tools/test/test-all.sh": tc.script, tc.daemonFile: tc.daemon} {
				// Arrange.
				source, err := repofiles.ReadFile(filepath.Join(root, file))
				if err != nil {
					t.Fatalf("read %s: %v", file, err)
				}

				// Act / Assert.
				if !strings.Contains(string(source), want) {
					t.Errorf("%s no longer states %q; the script and the daemon change together", file, strings.TrimSpace(want))
				}
			}
		})
	}
}
