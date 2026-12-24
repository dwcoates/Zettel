package storeprocess

import "testing"

// TestStoreEnvSetsAPrivateLockDir is the hermeticity regression: a real store
// spawned by this harness must never resolve its boot build-report
// (zettel/logging/buildreport) into the owner's real
// $ZETTEL_HOME/run, which ZETTEL_LOCK_DIR redirects.
func TestStoreEnvSetsAPrivateLockDir(t *testing.T) {
	// Arrange.
	t.Setenv("ZETTEL_LOCK_DIR", "/should-never-survive")

	// Act.
	env := Env("/tmp/store.sock", "/private/tmp/this-test-lock-dir")

	// Assert.
	var found int
	for _, kv := range env {
		if kv == "ZETTEL_LOCK_DIR=/private/tmp/this-test-lock-dir" {
			found++
		}
		if kv == "ZETTEL_LOCK_DIR=/should-never-survive" {
			t.Fatalf("env carried the ambient ZETTEL_LOCK_DIR instead of the harness's private one: %v", env)
		}
	}
	if found != 1 {
		t.Fatalf("env = %v, want exactly one ZETTEL_LOCK_DIR entry naming the harness's private dir", env)
	}
}
