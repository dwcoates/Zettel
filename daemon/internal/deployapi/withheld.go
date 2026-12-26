package deployapi

import (
	"fmt"
)

// A WORKSPACE THE USER WITHHELD RUNS NOTHING (owner principle 1,
// docs/design/protobuf-design/open-tabs.md). Collapsing a repository's section, and a
// backlogged workspace's cache lapsing (cachelapse.Keeper), stands its session down
// exactly as the idle sweep does — the same gate, the same hibernate directive, graceful
// KillSession, parked terminal and cleared pids (park) — with its own reason
// on the records and the terminal's detail.
//
// REMOTE CONTROL SPARES IT TOO (owner ruling, 2026-10-31): claude.ai reaches
// the session only through its shim, so a workspace whose mode is on, read
// at the act (park), keeps it whichever trigger asked (2026-11-21 09:45:14:
// a fold's delay stood test-build-cpu-investigation down 56 seconds after
// its new shim was put in remote control).
//
// A FOLD SPARES WHAT THE RECORD SPARES (owner ruling, 2026-10-25): a one-shot,
// or a workspace with a merge pending (workspacestate.Workspace.FoldSpare), is never
// stood down for a collapse, whichever attempt reads it.
//
// IT NEVER INTERRUPTS A TURN. A workspace the gate holds back (a turn in
// flight, live detached work, a start or a revival under way, the shim's own
// turn_in_flight refusal) stays PENDING, and is asked again on the daemon's
// own edges, never by a poll or a timer: the free edge a turn's end raises
// (the session watcher's OnFree) and a session coming up (SessionUp). Every
// attempt first re-reads the workspace's visibility, so one the user showed
// again in the meantime is dropped, not stood down.

// WithheldTrigger is what asked for a withheld workspace's stand-down. Every
// record of the attempt names it, so the log says which trigger stood a
// session down (2026-11-21 09:45:14: a record naming only the workspace left
// a stood-down remote-control session's cause to be pieced together).
type WithheldTrigger int

const (
	// WithheldCollapse: a fold's delay ended (StandDownFolded): a collapsed
	// repository section or subsection, or a parent's folded children. The
	// attempt's record names the fold it read (sidebarapi.Fold).
	WithheldCollapse WithheldTrigger = iota + 1
	// WithheldCacheLapse: a backlogged or closed workspace's cache lapsed
	// (cachelapse.Keeper.lapse).
	WithheldCacheLapse
)

// String names the trigger for a record.
func (t WithheldTrigger) String() string {
	switch t {
	case WithheldCollapse:
		return "collapse"
	case WithheldCacheLapse:
		return "cache_lapse"
	default:
		return fmt.Sprintf("WithheldTrigger(%d)", int(t))
	}
}
