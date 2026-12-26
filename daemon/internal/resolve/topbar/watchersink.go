package topbar

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/shimapi"
	conversationv1 "zettel/proto/conversation/v1"
)

// WatcherSink is what the session watcher tells the topbar of one workspace's
// session, spelled out here so this package links no watcher. What each method
// means, and when it is called, is said once at sessionwatcher.TopbarSink, which
// cmd/zettel holds the resolver to where it hands it to the watcher.
type WatcherSink interface {
	OnSessionStarted(ws ids.WorkspaceID, started *conversationv1.SessionStarted)
	OnSessionUpdate(ws ids.WorkspaceID, update *conversationv1.SessionUpdate)
	OnContextCut(ws ids.WorkspaceID, agent *conversationv1.AgentId, cut *conversationv1.ContextCut)
	OnActivity(ws ids.WorkspaceID, agent *conversationv1.AgentId, act *conversationv1.AgentActivity)
	OnLink(ws ids.WorkspaceID, link shimapi.LinkState)
}
