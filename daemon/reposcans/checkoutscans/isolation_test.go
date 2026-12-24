package checkoutscans

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// isolationBound is three times the isolation check's worst wall time over the
// daemon and the webapp, 1s at a load average of about 100 (2026-12-23).
const isolationBound = 3 * time.Second

// Invariant I7: store.v1 is the half of a stored record that never crosses the
// shim's wire, so no daemon or webapp source imports it. The check itself, and
// the invariant's reasons, are proto/scripts/check-conversation-isolation.sh's,
// whose self-test shows it refusing each spelling of the import; every
// generation route runs it, and the proto suite reads the contract alone, so
// this is where a merge gate holds the daemon and the webapp to it.
func TestNoDaemonOrWebappSourceImportsTheStoresOwnHalf(t *testing.T) {
	// Arrange
	root, files := realSources(t)
	for _, tree := range []string{"daemon/", "webapp/"} {
		if !slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, tree) }) {
			t.Fatalf("the checkout lists no source under %s, so the check would pass over nothing there", tree)
		}
	}

	// Act
	out, err := runCheck(t, root, files, isolationBound, "bash", "proto/scripts/check-conversation-isolation.sh", "--sources-from")

	// Assert
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A generation run by hand checks both invariants: the proto suite alone asks
// for less, on its own command line, so the Makefile's default stays empty.
func TestEveryGenerationRouteStillChecksI7(t *testing.T) {
	// Arrange
	root, _ := realSources(t)

	// Act
	makefile, err := read(root, "proto/Makefile")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(makefile, "\n"), "ISOLATION_FLAGS ?=") {
		t.Fatal("proto/Makefile gives ISOLATION_FLAGS a default, so `make go` no longer checks every invariant")
	}
}
