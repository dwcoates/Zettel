package daemonrules

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// userProgramPackages are the daemon's packages that run a program the user
// installed, found by name on PATH, each with that program.
var userProgramPackages = map[string]string{
	"zettel/daemon/internal/ghclient":  "gh",
	"zettel/daemon/internal/gnsclient": "gns",
	"zettel/daemon/internal/headless":  "claude",
	"zettel/daemon/internal/loginpty":  "claude",
}

// serviceEntry is what this rule reads of a requirements.json `service`.
type serviceEntry struct {
	Kind           string   `json:"kind"`
	Binary         string   `json:"binary"`
	EnvPassthrough []string `json:"env_passthrough"`
}

// servicePathViolations answers every service command under root/cmd that runs
// a user's program while its entry in ENTRIES does not pass PATH through, as
// "<command> runs <program>". A command with no entry is one too: nothing
// says what it would run with.
func servicePathViolations(root string, entries []serviceEntry, list closureLister) ([]string, error) {
	cmds, err := serviceCommands(root)
	if err != nil {
		return nil, err
	}
	var violations []string
	runs := 0
	for _, cmd := range cmds {
		deps, err := list("./cmd/" + cmd)
		if err != nil {
			return nil, fmt.Errorf("list the closure of %s: %w", cmd, err)
		}
		passes := slices.ContainsFunc(entries, func(e serviceEntry) bool {
			return e.Kind == "service" && e.Binary == cmd && slices.Contains(e.EnvPassthrough, "PATH")
		})
		for _, dep := range deps {
			program, ok := userProgramPackages[dep]
			if !ok {
				continue
			}
			runs++
			if !passes {
				violations = append(violations, fmt.Sprintf("%s runs %s", cmd, program))
			}
		}
	}
	if runs == 0 {
		return nil, fmt.Errorf("no service command under %s/cmd runs a user's program: the gate would pass vacuously", root)
	}
	return violations, nil
}

// TestEveryServiceThatRunsAUsersProgramIsGivenThePath is the gate. A service
// manager starts a service on a bare PATH that holds none of the user's own
// programs. The Watcher ran on one and never found gh, and the news digest
// never found claude (2026-12-23).
func TestEveryServiceThatRunsAUsersProgramIsGivenThePath(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)
	raw, err := repofiles.ReadFile(filepath.Join(root, "requirements.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Requirements []serviceEntry `json:"requirements"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode daemon/requirements.json: %v", err)
	}

	// Act
	violations, err := servicePathViolations(root, manifest.Requirements, goListDeps(root))

	// Assert
	if err != nil {
		t.Fatalf("scan the service commands: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("a service runs a program of the user's on the service manager's bare PATH; name PATH in its env_passthrough (daemon/requirements.json):\n%s", strings.Join(violations, "\n"))
	}
}

// TestServicePathGateWatchedToFailAndPass drives the gate over fixture
// commands, closures and entries.
func TestServicePathGateWatchedToFailAndPass(t *testing.T) {
	const gh = "zettel/daemon/internal/ghclient"
	tests := []struct {
		name    string
		entries []serviceEntry
		deps    []string
		want    []string
		wantErr bool
	}{
		{name: "a service given the PATH passes", deps: []string{gh},
			entries: []serviceEntry{{Kind: "service", Binary: "svc", EnvPassthrough: []string{"OTHER", "PATH"}}}},
		{name: "a service on the bare PATH fails", deps: []string{gh},
			entries: []serviceEntry{{Kind: "service", Binary: "svc", EnvPassthrough: []string{"OTHER"}}}, want: []string{"svc runs gh"}},
		{name: "another service's PATH is not its own", deps: []string{gh},
			entries: []serviceEntry{{Kind: "service", Binary: "other", EnvPassthrough: []string{"PATH"}}}, want: []string{"svc runs gh"}},
		{name: "no service running a user's program is an error, never a pass", deps: []string{"net/http"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "cmd", "svc"), 0o755); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := servicePathViolations(root, tt.entries, func(string) ([]string, error) { return tt.deps, nil })

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("violations = %v, want %v", got, tt.want)
			}
		})
	}
}
