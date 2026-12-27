// Package followserving follows a workspace from daemon to daemon while it
// moves.
//
// SEVERAL DAEMONS RUN AT ONCE while a handover is open
// (docs/investigations/2026-11-16-several-daemons-plan.md), and a workspace may
// move between being found at one and being asked for there. A daemon answering
// that it does not serve the workspace did nothing, so where the workspace went
// is read again and that daemon is asked. Each daemon is asked at most once.
package followserving

// Trail is the daemons one piece of work has asked for its workspace, by
// address, empty for this daemon. The zero Trail has asked none.
type Trail struct {
	asked map[string]bool
	moved error
}

// Ask notes that the daemon at ADDRESS is asked now, and answers
// true. For one asked before it answers false and the last Moved cause: no daemon left
// to ask serves the workspace.
func (t *Trail) Ask(address string) (first bool, moved error) {
	if t.asked[address] {
		return false, t.moved
	}
	if t.asked == nil {
		t.asked = map[string]bool{}
	}
	t.asked[address] = true
	return true, nil
}

// Moved notes CAUSE, the last daemon asked answering that it does not serve the
// workspace.
func (t *Trail) Moved(cause error) { t.moved = cause }
