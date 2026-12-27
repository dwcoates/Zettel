package daemonrules

import (
	"encoding/json"
	"fmt"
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
	"zettel/services/watcher/internal/ghclient": "gh",
	"zettel/shared/gnsclient":                   "gns",
	"zettel/shared/headless":                    "claude",
	"zettel/services/login/internal/loginpty":   "claude",
}

// serviceEntry is what this rule reads of a requirements.json `service`.
type serviceEntry struct {
	Kind           string   `json:"kind"`
	Binary         string   `json:"binary"`
	EnvPassthrough []string `json:"env_passthrough"`
}

// servicePathViolations answers every service that runs a user's program while
// its entry in ENTRIES does not pass PATH through, as "<binary> runs
// <program>". A service with no entry is one too: nothing says what it would
// run with.
func servicePathViolations(root string, entries []serviceEntry, list closureLister) ([]string, error) {
	names, err := serviceNames(root)
	if err != nil {
		return nil, err
	}
	var violations []string
	runs := 0
	for _, name := range names {
		deps, err := list(serviceDir(name))
		if err != nil {
			return nil, fmt.Errorf("list the closure of %s: %w", name, err)
		}
		binary := serviceBinary(name)
		passes := slices.ContainsFunc(entries, func(e serviceEntry) bool {
			return e.Kind == "service" && e.Binary == binary && slices.Contains(e.EnvPassthrough, "PATH")
		})
		for _, dep := range deps {
			program, ok := userProgramPackages[dep]
			if !ok {
				continue
			}
			runs++
			if !passes {
				violations = append(violations, fmt.Sprintf("%s runs %s", binary, program))
			}
		}
	}
	if runs == 0 {
		return nil, fmt.Errorf("no service of %s runs a user's program: the gate would pass vacuously", root)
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
		t.Fatalf("decode src/daemon/requirements.json: %v", err)
	}

	// Act
	violations, err := servicePathViolations(root, manifest.Requirements, goListDeps(root))

	// Assert
	if err != nil {
		t.Fatalf("scan the service commands: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("a service runs a program of the user's on the service manager's bare PATH; name PATH in its env_passthrough (src/daemon/requirements.json):\n%s", strings.Join(violations, "\n"))
	}
}

// TestServicePathGateWatchedToFailAndPass drives the gate over fixture
// commands, closures and entries.
func TestServicePathGateWatchedToFailAndPass(t *testing.T) {
	const gh = "zettel/services/watcher/internal/ghclient"
	tests := []struct {
		name    string
		entries []serviceEntry
		deps    []string
		want    []string
		wantErr bool
	}{
		{name: "a service given the PATH passes", deps: []string{gh},
			entries: []serviceEntry{{Kind: "service", Binary: "zettel-svc", EnvPassthrough: []string{"OTHER", "PATH"}}}},
		{name: "a service on the bare PATH fails", deps: []string{gh},
			entries: []serviceEntry{{Kind: "service", Binary: "zettel-svc", EnvPassthrough: []string{"OTHER"}}}, want: []string{"zettel-svc runs gh"}},
		{name: "another service's PATH is not its own", deps: []string{gh},
			entries: []serviceEntry{{Kind: "service", Binary: "zettel-other", EnvPassthrough: []string{"PATH"}}}, want: []string{"zettel-svc runs gh"}},
		{name: "no service running a user's program is an error, never a pass", deps: []string{"net/http"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := fixtureServices(t, "svc")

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
