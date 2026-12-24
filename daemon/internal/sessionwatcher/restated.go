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
//   - A TERMINAL goes through the page's own rules, so it ends only the turn it
//     names and never a later one.
//   - A CUT is an edge only when it sits later than all the watch had been
//     brought to (routeRestatedCutLocked).
//   - A PROMPT opens no turn, adopted or not. It still ends a joining turn it
//     says was folded: that is one named turn's end, which nothing states again.
//   - A UNIT OF WORK reaches the views that draw what the turn is DOING only
//     while the turn its entry names is open. A unit of a turn that is over
//     would draw that turn's work under the next one, or under none. Detached
//     work is addressed by its handle, so it is settled whatever its turn. Even
//     then it answers no standing retry, which it may be older than.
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
		w.routeRestatedPromptLocked(a, entry.GetUserPrompt(), at)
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
func (w *watcher) routeRestatedPromptLocked(a *agentWatch, prompt *conversationv1.AgentPrompt, at *conversationv1.HistoryEntryAt) {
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
	w.sinks.Feed.OnEntryRestated(w.ws, prompt.GetAgent(), at)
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

	w.sinks.Feed.OnEntryRestated(w.ws, agent, at)
	w.watchSpawnedSubagentsOnPageLocked(&conversationv1.HistoryPage{Entries: []*conversationv1.HistoryEntryAt{at}})

	switch {
	case isTerminalFrame(frame):
		w.routePageTerminalLocked(a, frame, at, pageWatchOpened)
	case update.GetContextCut() != nil:
		w.routeRestatedCutLocked(a, frame, at)
	case update.GetActivity() != nil:
		w.routeRestatedActivityLocked(agent, update.GetActivity(), at)
	}
}

// routeRestatedCutLocked judges a restated cut by where it sits in the
// conversation.
//
//   - LATER THAN WHERE THE CONVERSATION STOOD WHEN THIS WATCHER BEGAN
//     (watcher.beganAt), it was made in this watcher's time. Every such cut is
//     served live or missed, and closingReplayedLocked knows the ones served:
//     what is left is an edge the views missed, routed as a page's cut is. That
//     a reader's page has drawn it since changes nothing, since such a page
//     routes no cut.
//   - NO LATER, OR WITH NOTHING TO COMPARE, it is an old cut re-written. A
//     watcher before this one routed it, and left this one no record, so not
//     having seen it proves nothing. Routed as an edge it would end a compaction
//     running now and drop the summary the workspace has since set. Only the
//     identity the cut may be first to state goes on
//     (FooterSink.OnContextCutRestated).
func (w *watcher) routeRestatedCutLocked(a *agentWatch, frame *conversationv1.AgentFrame, at *conversationv1.HistoryEntryAt) {
	if a.beganAt != nil && placeAfter(PlaceOf(at), a.beganAt) {
		w.routePageCutLocked(a, frame, at.GetAt(), PlaceOf(at), pageWatchOpened)
		return
	}
	w.cutOfThePastLocked(a, frame, at.GetAt(), PlaceOf(at))
}

// cutOfThePastLocked takes a cut not known to be of this watcher's time: the
// feed draws it, and it ends nothing the views are drawing now.
func (w *watcher) cutOfThePastLocked(a *agentWatch, frame *conversationv1.AgentFrame, at *conversationv1.HistoryPointer, place *conversationv1.ConversationPlace) {
	if w.closingReplayedLocked(a, frame, at) {
		return
	}
	w.log.Info("daemon.sessionwatcher.context_cut_restated", "a cut not known to have been made since this watcher began came again; it is drawn, and ends nothing the views are drawing now", dlog.Context{
		"agent_id": frame.GetAgentId().GetValue(), "pointer": at.GetValue(),
		"at_ms": place.GetAtMs(), "began_at_ms": a.beganAt.GetAtMs(), "began_known": a.beganAt != nil,
	})
	w.sinks.Footer.OnContextCutRestated(w.ws, frame.GetUpdate().GetContextCut())
}

// routeRestatedActivityLocked takes a restated unit of work to the views past
// the feed, which has drawn it.
func (w *watcher) routeRestatedActivityLocked(agent *conversationv1.AgentId, act *conversationv1.AgentActivity, at *conversationv1.HistoryEntryAt) {
	w.recordActivityLocked(act)
	turn := ids.TurnID(at.GetTurn().GetValue())
	if turn != "" && w.turnOpenLocked(turn) {
		// TOLD APART FROM A LIVE ONE: the unit may be older than a call being
		// retried, so it is no answer to a standing retry.
		w.sinks.Footer.OnActivityRestated(w.ws, agent, act)
		w.mu.later(func() { w.sinks.Sidebar.OnActivityRestated(w.ws, agent, act) })
		w.mu.later(func() { w.sinks.Topbar.OnActivity(w.ws, agent, act) })
	}
	w.reapEndedMonitorLocked(act)
	w.routeDetachedSubagentLocked(agent, act)
}
