package main

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/shimapi"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/workspace"
)

// startWatchers is the fleet's watcher starter: sessionwatcher.Start with the
// daemon's own SINKS, the fleet's edges told beside the lifecycle sink's.
func startWatchers(sinks sessionwatcher.Sinks) workspace.WatcherStarter {
	return func(ctx context.Context, ws ids.WorkspaceID, client shimclient.Client, session sessionapi.WatchStart, edges workspace.WatchEdges, log dlog.Logger) (workspace.Watcher, error) {
		// One watcher's own copy, so each names its own edges.
		sinks := sinks
		sinks.Lifecycle = fleetLifecycle{LifecycleSink: sinks.Lifecycle, edges: edges}
		watcher, err := sessionwatcher.Start(ctx, ws, client, session, sinks, log)
		if err != nil {
			return nil, err
		}
		return watcher, nil
	}
}

// fleetLifecycle is the daemon's lifecycle sink, with the edges the fleet is
// told of one watcher's shim.
type fleetLifecycle struct {
	sessionwatcher.LifecycleSink
	edges workspace.WatchEdges
}

// OnDeparted hands the departure on, then tells the fleet.
func (s fleetLifecycle) OnDeparted(ws ids.WorkspaceID, departed sessionwatcher.Watcher, departure sessionapi.Departure) {
	s.LifecycleSink.OnDeparted(ws, departed, departure)
	s.edges.Departed(ws, departure)
}

// OnVendorSessionID tells the fleet a session runs, then hands the id on.
func (s fleetLifecycle) OnVendorSessionID(ws ids.WorkspaceID, vendorSessionID string) {
	s.edges.SessionStated(ws)
	s.LifecycleSink.OnVendorSessionID(ws, vendorSessionID)
}

// stateLinks tells the footer, the topbar and the roster a workspace's link,
// for the fleet, which states it where no watcher is open to.
func stateLinks(sinks sessionwatcher.Sinks) func(ws ids.WorkspaceID, link shimapi.LinkState) {
	return func(ws ids.WorkspaceID, link shimapi.LinkState) {
		sinks.Footer.OnLink(ws, link)
		sinks.Topbar.OnLink(ws, link)
		sinks.Sidebar.OnLink(ws, link)
	}
}

// queueWatcher is one of the fleet's watchers as the prompt queue asks it.
// Every watcher the fleet holds is one startWatchers started, which answers
// both.
func queueWatcher(watcher workspace.Watcher) promptqueue.Watcher {
	return watcher.(sessionwatcher.Watcher)
}
