package suites

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/roster"
)

// The npm deps are linked while the suite is planned: a unit is confined to its
// inputs, and one that linked them was refused in a fresh worktree.
func TestTheE2ESuitesNpmDepsAreMadeReadyWhilePlanning(t *testing.T) {
	tests := []struct {
		name    string
		exit    string
		wantErr string
	}{
		{name: "every package it declares is ensured, and no unit does it", exit: "exit 0"},
		{name: "an install that fails fails the suite", exit: "echo registry down >&2; exit 3", wantErr: "registry down"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			// `go list` names the module by its real path, so the fixture does.
			repo, err := filepath.EvalSymlinks(moduleFixture(t, map[string]string{".": "func TestRoot(t *testing.T) {}\n"}))
			if err != nil {
				t.Fatal(err)
			}
			asked := filepath.Join(repo, "asked")
			write(t, filepath.Join(repo, "tools", "build", "ensure-deps.sh"), "#!/bin/sh\necho \"$1\" >> '"+asked+"'\n"+tt.exit+"\n", 0o755)
			s := roster.Suite{Name: "e2e", Kind: roster.E2E, Path: ".",
				Reuse: &roster.Reuse{Generated: []string{"shim/node_modules/", "src/webapp/node_modules/", "src/webapp/.vite-cache/"}}}

			// Act
			u, err := e2eUnits(Layout{Repo: repo, Work: t.TempDir(), Self: "/testrun"}, s)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("e2eUnits() = %v, want it to say %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := filepath.Join(repo, "shim") + "\n" + filepath.Join(repo, "src", "webapp") + "\n"
			if got, readErr := os.ReadFile(asked); readErr != nil || string(got) != want {
				t.Errorf("ensured %q (%v), want %q", got, readErr, want)
			}
			for _, unit := range u.Atomic {
				if strings.Contains(strings.Join(unit.Argv, " "), "ensure-") {
					t.Errorf("unit %s ensures deps itself: %q", unit.ID, unit.Argv)
				}
			}
		})
	}
}

func TestReadyCoversTheNpmPackagesTheE2ESuiteRuns(t *testing.T) {
	// Arrange: the roster's e2e suite, selected alone.
	s, ok := roster.Lookup("e2e")
	if !ok {
		t.Fatal("the roster has no e2e suite")
	}

	// Act
	got := npmPackages("/r", []roster.Suite{s})

	// Assert
	if want := []string{"/r/src/shim/claude", "/r/src/webapp"}; !slices.Equal(got, want) {
		t.Fatalf("npmPackages() = %v, want %v", got, want)
	}
}
