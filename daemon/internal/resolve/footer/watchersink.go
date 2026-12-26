package footer

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/shimapi"
	conversationv1 "zettel/proto/conversation/v1"
)

// WatcherSink is what the session watcher tells the footer of one workspace's
// session, spelled out here so this package links no watcher. What each method
// means, and when it is called, is said once at sessionwatcher.FooterSink, which
// cmd/zettel holds the resolver to where it hands it to the watcher.
type WatcherSink interface {
	OnTurnRunningAtAttach(ws ids.WorkspaceID, turn ids.TurnID, startedAt *time.Time, open []*conversationv1.SessionOpenActivity)
	OnTurnOpened(ws ids.WorkspaceID, turn ids.TurnID)
	OnMainAgent(ws ids.WorkspaceID, agent *conversationv1.AgentId)
	OnActivity(ws ids.WorkspaceID, agent *conversationv1.AgentId, act *conversationv1.AgentActivity)
	OnActivityRestated(ws ids.WorkspaceID, agent *conversationv1.AgentId, act *conversationv1.AgentActivity)
	OnQuestion(ws ids.WorkspaceID, agent *conversationv1.AgentId, q *conversationv1.AgentQuestion)
	OnPermission(ws ids.WorkspaceID, agent *conversationv1.AgentId, p *conversationv1.AgentPermission)
	OnApiError(ws ids.WorkspaceID, agent *conversationv1.AgentId, failed *conversationv1.ApiRequestFailed)
	OnContextCut(ws ids.WorkspaceID, agent *conversationv1.AgentId, cut *conversationv1.ContextCut)
	OnContextCutRestated(ws ids.WorkspaceID, cut *conversationv1.ContextCut)
	OnAgentTerminal(ws ids.WorkspaceID, agent *conversationv1.AgentId, turn *ids.TurnID, success *conversationv1.AgentSuccess, failure *conversationv1.AgentFailure)
	OnDetachedWork(ws ids.WorkspaceID, agent *conversationv1.AgentId, work *conversationv1.AgentDetachedWork)
	OnBash(ws ids.WorkspaceID, work *conversationv1.DetachedWorkId, bash *conversationv1.AgentBash)
	OnSubagent(ws ids.WorkspaceID, work *conversationv1.DetachedWorkId, sub *conversationv1.AgentSubagent)
	OnSessionUpdate(ws ids.WorkspaceID, update *conversationv1.SessionUpdate)
	OnSessionStarted(ws ids.WorkspaceID, started *conversationv1.SessionStarted)
	OnHistoryPage(ws ids.WorkspaceID, agent *conversationv1.AgentId, page *conversationv1.HistoryPage)
	OnLink(ws ids.WorkspaceID, link shimapi.LinkState)
	OnLiveWorkChanged(ws ids.WorkspaceID, live sessionapi.LiveWorkSet)
}
