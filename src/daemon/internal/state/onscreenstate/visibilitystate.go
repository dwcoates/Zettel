package onscreenstate

import (
	"fmt"
)

// A workspace's VISIBILITY is whether it gets a number in the sidebar's Open
// section: an open workspace that no fold has rendered invisible as inactive
// (src/webapp/src/sidebar/AGENTS.md, "Visibility"). The selection holds its
// allocations without being visible, so Selected is the third value. It is THE ONE
// FACT every per-workspace allocation is gated on (owner-settled,
// 2026-11-21): the editor holds a perspective, a composer, a host stream and
// a page for exactly the workspaces that are not NotVisible, the daemon
// serves their web streams, reloads their pages in a deploy, and starts their
// sessions at boot (Runs). It is persisted here and kept current on every
// change of what it is derived from, by the one derivation (Visibilities),
// so no other layer works it out, and a boot or a deploy reads it before it
// allocates anything.
//
// It is NOT a keep-alive input: collapsing never touches a cache
// (KeptWarm, LetsCacheLapse).

// Visibility is a workspace's visibility.
type Visibility int

const (
	// NotVisible is a workspace the user cannot see: nothing is allocated
	// for it.
	NotVisible Visibility = iota
	// UnselectedVisible is a workspace the user can see and is not looking at.
	UnselectedVisible
	// Selected is the workspace the user is looking at, whatever the rules
	// would say of it otherwise.
	Selected
)

// String names the visibility as the store keeps it.
func (v Visibility) String() string {
	switch v {
	case NotVisible:
		return "not_visible"
	case UnselectedVisible:
		return "unselected_visible"
	case Selected:
		return "selected"
	default:
		return fmt.Sprintf("visibility(%d)", int(v))
	}
}

// Visible reports whether the user can see the workspace, selected or not.
func (v Visibility) Visible() bool { return v != NotVisible }
