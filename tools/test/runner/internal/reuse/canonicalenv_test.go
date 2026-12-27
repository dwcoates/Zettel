package reuse

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/gobuild"
)

// TestARunFromAnAgentsShellKeysAsTheTestsServicesDoes pins that the runner's
// own flags, inherited, are no input of a key, and that any other flag is one.
func TestARunFromAnAgentsShellKeysAsTheTestsServicesDoes(t *testing.T) {
	tests := []struct {
		name, inherited string
		same            bool
	}{
		{"the session's flags", "-trimpath " + gobuild.NoDWARF, true},
		{"an empty value", "", true},
		{"a flag of the caller's own", "-race", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			module := t.TempDir()
			manifestAt(t, module, emacsManifest)
			keyOf := func() (map[string]string, string) {
				t.Helper()
				if err := UseCanonicalEnv(module); err != nil {
					t.Fatal(err)
				}
				env := confine.KeyedEnv(os.Environ())
				k, err := ComputeKey(module, confine.NewInputSet(), Facts{Suite: "s", Env: env})
				if err != nil {
					t.Fatal(err)
				}
				return env, k.Digest
			}
			t.Setenv("GOFLAGS", "")
			if err := os.Unsetenv("GOFLAGS"); err != nil {
				t.Fatal(err)
			}
			serviceEnv, serviceKey := keyOf()
			t.Setenv("GOFLAGS", tt.inherited)

			// Act
			env, key := keyOf()

			// Assert
			if maps.Equal(env, serviceEnv) != tt.same || (key == serviceKey) != tt.same {
				t.Fatalf("GOFLAGS=%q keys as %v, a run with none as %v; want the same: %v", tt.inherited, env, serviceEnv, tt.same)
			}
		})
	}
}

func TestUseCanonicalEnvLeavesGoFlagsAloneWithoutAPath(t *testing.T) {
	// Arrange: a module with no manifest gives the runner no PATH.
	const inherited = "-trimpath -race"
	t.Setenv("GOFLAGS", inherited)
	missing := filepath.Join(t.TempDir(), "absent")

	// Act
	err := UseCanonicalEnv(missing)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "requirements manifest") {
		t.Fatalf("err = %v, want the manifest that could not be read", err)
	}
	if got := os.Getenv("GOFLAGS"); got != inherited {
		t.Fatalf("GOFLAGS = %q, want %q untouched by a refused run", got, inherited)
	}
}
