package main

import "zettel/daemon/internal/ids"

// releaseInOrder answers the one call that lets go of a workspace handed over
// for good (rollout.Deps.ReleaseWorkspace), telling each holder in the order
// given. THE ORDER IS PART OF THE GUARANTEE:
//
//   - the fleet first: it closes the workspace's watcher, so no shim frame
//     reaches a view after the view let go of its state;
//   - the server next: its mark refuses every later stream, so a stream it
//     accepts subscribed to a view that still stands;
//   - the views last.
func releaseInOrder(releases ...func(ids.WorkspaceID)) func(ids.WorkspaceID) {
	return func(ws ids.WorkspaceID) {
		for _, release := range releases {
			release(ws)
		}
	}
}
