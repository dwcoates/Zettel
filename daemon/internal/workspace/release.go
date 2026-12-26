package workspace

import (
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// ReleaseWorkspace drops what the fleet holds for WS beyond a few marks and
// counts, now that another daemon serves it for good
// (rollout.Deps.ReleaseWorkspace). It is called once per workspace.
//
// THE LAST WATCHER IS THE LARGE PART. The fleet keeps it after it closes, for
// its successor here to resume from (opening.go), and it holds every row, book
// and frame it accumulated. No successor is started here again, so nothing
// reads its pointers.
//
// NO FRAME FOLLOWS A RELEASE. The handover closed the watcher before it
// detached the shim, and a stop closes it too; the close here is what makes
// that hold for a stand-down that failed part way. A close joins the watcher's
// streams and its dispatch into the views, so it is made before the views let
// go of theirs.
//
// The workspace stays marked handed over, so a start still under way leaves
// its shim to the successor (hold), as it does before the release.
func (f *Fleet) ReleaseWorkspace(ws ids.WorkspaceID) {
	const op = "daemon.workspace.release_workspace"
	f.mu.Lock()
	if !f.released.Mark(f.deps.Log.Global(), op, ws) {
		f.mu.Unlock()
		return
	}
	f.handedOver[ws] = true
	watcher := f.watched[ws]
	delete(f.watched, ws)
	delete(f.watching, ws)
	delete(f.selected, ws)
	delete(f.carried, ws)
	delete(f.lastCold, ws)
	delete(f.coldGates, ws)
	f.mu.Unlock()
	if watcher != nil {
		if err := watcher.Close(); err != nil {
			f.deps.Log.Global().Error(op, "the released workspace's watcher did not close cleanly; it is dropped",
				dlog.Context{dlog.KeyWorkspaceID: string(ws), "cause": err.Error()})
		}
	}
	f.deps.Log.Global().Info(op, "released a workspace another daemon serves for good",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "watched": watcher != nil})
}
