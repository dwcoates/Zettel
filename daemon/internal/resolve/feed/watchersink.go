package feed

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionapi"
	conversationv1 "zettel/proto/conversation/v1"
)

// WatcherSink is what the session watcher tells the feed of one workspace's
// session, spelled out here so this package links no watcher. What each method
// means, and when it is called, is said once at sessionwatcher.FeedSink, which
// cmd/zettel holds the resolver to where it hands it to the watcher.
type WatcherSink interface {
	OnTurnOpened(ws ids.WorkspaceID, turn ids.TurnID)
	OnPrompt(ws ids.WorkspaceID, agent *conversationv1.AgentId, prompt *conversationv1.AgentPrompt, place *conversationv1.ConversationPlace)
	OnPeerMessage(ws ids.WorkspaceID, peer *conversationv1.PeerMessage, turn *conversationv1.TurnId, place *conversationv1.ConversationPlace)
	OnEntryRestated(ws ids.WorkspaceID, agent *conversationv1.AgentId, at *conversationv1.HistoryEntryAt)
	OnPromptRetired(ws ids.WorkspaceID, prompt *conversationv1.AgentPrompt)
	OnPeerMessageRetired(ws ids.WorkspaceID, peer *conversationv1.PeerMessage)
	OnApiErrorRetired(ws ids.WorkspaceID, agent *conversationv1.AgentId, failed *conversationv1.ApiRequestFailed, turn *conversationv1.TurnId)
	OnActivity(ws ids.WorkspaceID, agent *conversationv1.AgentId, act *conversationv1.AgentActivity, turn *conversationv1.TurnId, place *conversationv1.ConversationPlace)
	OnQuestion(ws ids.WorkspaceID, agent *conversationv1.AgentId, q *conversationv1.AgentQuestion, turn *conversationv1.TurnId, place *conversationv1.ConversationPlace)
	AsksStanding(ws ids.WorkspaceID) []*conversationv1.SessionOpenAsk
	OnPermission(ws ids.WorkspaceID, agent *conversationv1.AgentId, p *conversationv1.AgentPermission, turn *conversationv1.TurnId, place *conversationv1.ConversationPlace)
	OnContextCut(ws ids.WorkspaceID, agent *conversationv1.AgentId, cut *conversationv1.ContextCut, at *conversationv1.HistoryPointer, turn *conversationv1.TurnId, place *conversationv1.ConversationPlace)
	OnApiError(ws ids.WorkspaceID, agent *conversationv1.AgentId, failed *conversationv1.ApiRequestFailed, turn *conversationv1.TurnId, place *conversationv1.ConversationPlace)
	OnResponseRevision(ws ids.WorkspaceID, agent *conversationv1.AgentId, revision *conversationv1.AgentResponseRevision)
	OnAgentTerminal(ws ids.WorkspaceID, agent *conversationv1.AgentId, turn *ids.TurnID, success *conversationv1.AgentSuccess, failure *conversationv1.AgentFailure, place *conversationv1.ConversationPlace)
	OnMainAgent(ws ids.WorkspaceID, agent *conversationv1.AgentId)
	OnDetachedWork(ws ids.WorkspaceID, agent *conversationv1.AgentId, work *conversationv1.AgentDetachedWork, turn *conversationv1.TurnId, place *conversationv1.ConversationPlace)
	OnStandingWork(ws ids.WorkspaceID, work *conversationv1.AgentDetachedWork)
	OnBash(ws ids.WorkspaceID, work *conversationv1.DetachedWorkId, bash *conversationv1.AgentBash)
	OnLiveWorkChanged(ws ids.WorkspaceID, live sessionapi.LiveWorkSet)
	OnSessionUpdate(ws ids.WorkspaceID, update *conversationv1.SessionUpdate)
	OnHistoryPage(ws ids.WorkspaceID, agent *conversationv1.AgentId, page *conversationv1.HistoryPage)
	OnSessionStarted(ws ids.WorkspaceID, started *conversationv1.SessionStarted)
}
