package shimclient

import (
	"testing"
)

// TestTheStandBoundStrictlyContainsAGracefulKill pins the nesting the graceful
// stand-down depends on. The sweep's KillSession is a shim teardown followed by
// a process stop, and the stand bound must leave room for BOTH plus the margin
// — never be equal to one of them, which is what made the daemon give up at the
// exact instant the SIGKILL fired and report a shim it was still stopping as
// leaked.
func TestTheStandBoundStrictlyContainsAGracefulKill(t *testing.T) {
	// Arrange.
	contained := shimTeardownWorstCase + GracefulKillBound

	// Act.
	headroom := DefaultStandBound - contained

	// Assert.
	if headroom != standBoundMargin {
		t.Fatalf("DefaultStandBound (%v) leaves %v over the %v it must contain, want exactly the %v margin",
			DefaultStandBound, headroom, contained, standBoundMargin)
	}
}

// TestTheStandBoundIsNeverTheKillGrace pins the house rule the defect broke:
// two bounds that promise different things must not be equal by accident. They
// were both 5s, set independently, and an outer bound equal to the inner one
// can never observe what the inner one does.
func TestTheStandBoundIsNeverTheKillGrace(t *testing.T) {
	// Arrange / Act.
	grace := DefaultKillGrace

	// Assert.
	if DefaultStandBound <= grace {
		t.Fatalf("DefaultStandBound = %v, kill grace = %v; the stand bound must strictly exceed the grace it contains",
			DefaultStandBound, grace)
	}
}
