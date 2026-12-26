package sidebar

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/shimapi"
	conversationv1 "zettel/proto/conversation/v1"
)

// WatcherSink is what the session watcher tells the roster of one workspace's
// session, spelled out here so this package links no watcher. What each method
// means, and when it is called, is said once at sessionwatcher.SidebarSink, which
// cmd/zettel holds the resolver to where it hands it to the watcher.
type WatcherSink interface {
	OnTurnRunningAtAttach(ws ids.WorkspaceID, turn ids.TurnID, startedAt *time.Time)
	OnSessionStarted(ws ids.WorkspaceID, started *conversationv1.SessionStarted)
	OnAgentTerminal(ws ids.WorkspaceID, agent *conversationv1.AgentId, turn *ids.TurnID, success *conversationv1.AgentSuccess, failure *conversationv1.AgentFailure)
	OnActivity(ws ids.WorkspaceID, agent *conversationv1.AgentId, act *conversationv1.AgentActivity)
	OnActivityRestated(ws ids.WorkspaceID, agent *conversationv1.AgentId, act *conversationv1.AgentActivity)
	OnDetachedWork(ws ids.WorkspaceID, agent *conversationv1.AgentId, work *conversationv1.AgentDetachedWork)
	OnPermission(ws ids.WorkspaceID, agent *conversationv1.AgentId, p *conversationv1.AgentPermission)
	OnApiError(ws ids.WorkspaceID, agent *conversationv1.AgentId, failed *conversationv1.ApiRequestFailed)
	OnSessionUpdate(ws ids.WorkspaceID, update *conversationv1.SessionUpdate)
	OnLink(ws ids.WorkspaceID, link shimapi.LinkState)
	OnLiveWorkChanged(ws ids.WorkspaceID, live sessionapi.LiveWorkSet)
}
