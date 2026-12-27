package builtconfig

import "testing"

// The build that carries a config is tools/build/build-frontend.sh's, so
// tools/build/test-build-frontend.sh holds that half with the real go command
// (t_the_built_daemon_carries_the_lifecycle_config and those after it).
func TestABinaryBuiltWithoutTheScriptCarriesNoConfig(t *testing.T) {
	// Act
	config, carried := Lifecycle()

	// Assert
	if carried || config != nil {
		t.Fatalf("Lifecycle() = %q, %v; want none carried", config, carried)
	}
}
