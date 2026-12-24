package sessionwatcher

import (
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// WHAT CHANGED WHILE NO WATCH STOOD COMES AS `restated` FRAMES (shim.v1
// WatchAgentResponse): entries written or updated after the mark the open
// stated, that the opening page does not carry.
//
// A RESTATED ENTRY IS HISTORY, LIKE A PAGE'S, AND NEVER NEWS OF AN ACT. It is
// the entry as it now stands, and what it tells of may be long over, so it is
// judged as a page's entry is and never as a live one:
//
//   - It is DRAWN, whatever it is: that is what the frame is for.
//   - It MOVES NO POINTER: it names an older entry than the watch's newest.
//   - A TERMINAL or a CUT goes through the page's own rules, so it ends only
//     the turn it names and never a later one.
//   - A PROMPT opens no turn, adopted or not. It still ends a joining turn it
//     says was folded: that is one named turn's end, which nothing states again.
//   - A UNIT OF WORK reaches the views that draw what the turn is DOING only
//     while the turn its entry names is open. A unit of a turn that is over
//     would draw that turn's work under the next one, or under none. Detached
//     work is addressed by its handle, so it is settled whatever its turn.
//   - An ask reaches the views that wait on it only once SETTLED. One still
//     open is the session's to state (SessionStarted's open asks), and
//     announcing it here would notify the user of it a second time.

// routeRestatedLocked routes one entry served as restated.
func (w *watcher) routeRestatedLocked(a *agentWatch, at *conversationv1.HistoryEntryAt) {
	key := watchKey(a.id)
	first := w.noteServedLocked(key, at.GetAt())
	entry := at.GetEntry()
	w.log.Debug("daemon.sessionwatcher.entry_restated", "an entry that changed while no watch stood was served as it now stands", dlog.Context{
		"agent_id": a.id.GetValue(), "main": a.id == nil, "pointer": at.GetAt().GetValue(),
		"turn": at.GetTurn().GetValue(), "arm": entryArm(entry), "first_served_here": first,
	})
	switch {
	case entry.GetUserPrompt() != nil:
		w.routeRestatedPromptLocked(a, entry.GetUserPrompt(), PlaceOf(at))
	case entry.GetPeerMessage() != nil:
		w.routePeerMessageLocked(a, entry.GetPeerMessage(), at.GetTurn(), PlaceOf(at))
	case entry.GetAgentFrame() != nil:
		w.routeRestatedFrameLocked(a, entry.GetAgentFrame(), at)
	default:
		w.log.Warn("daemon.sessionwatcher.entry_unrouted", "a restated history entry carried no arm", dlog.Context{
			"agent_id": a.id.GetValue(), "pointer": at.GetAt().GetValue(),
		})
	}
}

// routeRestatedPromptLocked draws a restated prompt. It is recorded as a turn
// this watcher knows, as a page's prompts are (knowPagePromptsLocked).
func (w *watcher) routeRestatedPromptLocked(a *agentWatch, prompt *conversationv1.AgentPrompt, place *conversationv1.ConversationPlace) {
	if a.id == nil {
		w.adoptMainAgentLocked(prompt.GetAgent(), "restated_prompt")
		w.releaseHeldTerminalLocked()
		if joined := prompt.GetFoldedInto().GetValue(); joined != "" {
			w.foldJoinLocked(ids.TurnID(prompt.GetId().GetValue()), ids.TurnID(joined))
		}
	}
	if turn := prompt.GetId().GetValue(); turn != "" {
		w.knownTurns[ids.TurnID(turn)] = struct{}{}
	}
	w.sinks.Feed.OnPrompt(w.ws, prompt.GetAgent(), prompt, place)
}

// routeRestatedFrameLocked routes a restated agent frame by its arm.
func (w *watcher) routeRestatedFrameLocked(a *agentWatch, frame *conversationv1.AgentFrame, at *conversationv1.HistoryEntryAt) {
	agent, update := frame.GetAgentId(), frame.GetUpdate()
	if a.id == nil {
		w.nameMainForViewsLocked(agent, "main_watch_restated", false)
	}
	switch {
	case update.GetQuestion() != nil && update.GetQuestion().GetStart() == nil:
		w.routeQuestionLocked(agent, update.GetQuestion(), at.GetTurn(), PlaceOf(at))
		return
	case update.GetPermission() != nil && update.GetPermission().GetStart() == nil:
		w.routePermissionLocked(agent, update.GetPermission(), at.GetTurn(), PlaceOf(at))
		return
	}

	// THE FEED DRAWS IT AS A PAGE OF ONE ENTRY, which is what it is: a page's
	// terminal, cut or mid-turn failure is drawn where it stands and is never
	// taken for one happening now.
	page := &conversationv1.HistoryPage{Entries: []*conversationv1.HistoryEntryAt{at}}
	w.sinks.Feed.OnHistoryPage(w.ws, agent, page)
	w.watchSpawnedSubagentsOnPageLocked(page)

	switch {
	case isTerminalFrame(frame):
		w.routePageTerminalLocked(a, frame, at, pageWatchOpened)
	case update.GetContextCut() != nil:
		w.routeRestatedCutLocked(a, frame, at)
	case update.GetActivity() != nil:
		w.routeRestatedActivityLocked(agent, update.GetActivity(), at)
	}
}

// routeRestatedCutLocked judges a restated cut by the page's rule: one the
// views never took is an edge they missed, and one they took is a replay.
//
// ONLY A WATCHER THAT WAS SERVED THE WHOLE CONVERSATION SO FAR CAN TELL THEM
// APART. One that resumed from another watcher's pointer does not know which
// cuts that watcher was served, so a cut it has not seen may be an old one that
// was re-written, and routed as an edge it would end a compaction running now
// and drop the summary the workspace has since set. There, only the identity
// the cut may be first to state goes on (FooterSink.OnContextCutRestated).
func (w *watcher) routeRestatedCutLocked(a *agentWatch, frame *conversationv1.AgentFrame, at *conversationv1.HistoryEntryAt) {
	_, inherited := w.inherited[watchKey(a.id)]
	if !inherited {
		w.routePageCutLocked(a, frame, at.GetAt(), PlaceOf(at), pageWatchOpened)
		return
	}
	if w.closingReplayedLocked(a, frame, at.GetAt()) {
		return
	}
	w.log.Info("daemon.sessionwatcher.context_cut_restated", "a cut changed while no watch stood, on a watch that resumed from an earlier watcher's; it is drawn, and ends nothing the views are drawing now", dlog.Context{
		"agent_id": frame.GetAgentId().GetValue(), "pointer": at.GetAt().GetValue(),
	})
	w.sinks.Footer.OnContextCutRestated(w.ws, frame.GetUpdate().GetContextCut())
}

// routeRestatedActivityLocked takes a restated unit of work to the views past
// the feed, which has drawn it.
func (w *watcher) routeRestatedActivityLocked(agent *conversationv1.AgentId, act *conversationv1.AgentActivity, at *conversationv1.HistoryEntryAt) {
	w.recordActivityLocked(act)
	turn := ids.TurnID(at.GetTurn().GetValue())
	if turn != "" && w.turnOpenLocked(turn) {
		w.activityToViewsLocked(agent, act)
	}
	w.reapEndedMonitorLocked(act)
	w.routeDetachedSubagentLocked(agent, act)
}
