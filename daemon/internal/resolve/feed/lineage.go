package feed

import (
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

// NoteLineage tells the resolver where WS's inherited past is read from,
// nearest generation first; nil for a workspace that is no fork. The fleet
// states it at every bring-up, before a reader can page past the workspace's
// own book.
func (r *resolver) NoteLineage(ws ids.WorkspaceID, segments []LineageSegment) {
	r.prime(ws)
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.factState(ws)
	if !ok {
		return
	}
	s.lineage = segments
	s.inheritedAgents = make(map[string]bool, len(segments))
	books := make([]string, 0, len(segments))
	for _, segment := range segments {
		s.inheritedAgents[segment.Book.GetValue()] = true
		books = append(books, segment.Book.GetValue())
	}
	r.logger(ws).Info("daemon.feed.lineage",
		"the workspace's inherited past is read from these books below its own",
		dlog.Context{"generations": len(segments), "books": books})
}

// rootFeedAgent reports whether ID's rows are the root feed's: the session's
// main agent, or the book of a generation the workspace inherited from.
func (s *wsState) rootFeedAgent(id string) bool {
	return id != "" && (id == s.mainAgent || s.inheritedAgents[id])
}

// agentFeed is the feed an agent's rows go on: the root for the main agent and
// for every book the workspace inherited from, the agent's own sub-feed
// otherwise (feedid.AgentFeed).
func (s *wsState) agentFeed(id string) (feedid.Feed, error) {
	if id != "" && s.inheritedAgents[id] {
		return feedid.Feed{Root: true}, nil
	}
	return feedid.AgentFeed(id, s.mainAgent)
}

// entryTurn is the turn an entry belongs to: a prompt's own, or the entry's
// stamp ("" when it carries none).
func entryTurn(at *conversationv1.HistoryEntryAt) ids.TurnID {
	if prompt := at.GetEntry().GetUserPrompt(); prompt != nil {
		return ids.TurnID(prompt.GetId().GetValue())
	}
	return ids.TurnID(at.GetTurn().GetValue())
}

// inheritedEntries answers PAGE without the entries, and the turn heads, of
// turns the fork did not inherit, and how many entries and heads it left out.
// The page's boundary (`more`, `floor`) is kept as the store served it, so the
// walk continues from the store's own pointer whatever was left out.
func inheritedEntries(page *conversationv1.HistoryPage, uninherited map[ids.TurnID]bool) (*conversationv1.HistoryPage, int) {
	if len(uninherited) == 0 {
		return page, 0
	}
	kept := make([]*conversationv1.HistoryEntryAt, 0, len(page.GetEntries()))
	for _, at := range page.GetEntries() {
		if !uninherited[entryTurn(at)] {
			kept = append(kept, at)
		}
	}
	heads := make([]*conversationv1.HistoryTurnHead, 0, len(page.GetHeads()))
	for _, head := range page.GetHeads() {
		if !uninherited[entryTurn(head.GetEntry())] {
			heads = append(heads, head)
		}
	}
	dropped := len(page.GetEntries()) - len(kept) + len(page.GetHeads()) - len(heads)
	if dropped == 0 {
		return page, 0
	}
	return &conversationv1.HistoryPage{Entries: kept, Heads: heads, Boundary: page.GetBoundary()}, dropped
}

// entryTurns names every turn a page's entries belong to, for the durable
// records read before the page is drawn.
func entryTurns(page *conversationv1.HistoryPage) []ids.TurnID {
	var out []ids.TurnID
	for _, at := range page.GetEntries() {
		if turn := at.GetTurn().GetValue(); turn != "" {
			out = append(out, ids.TurnID(turn))
		}
		if turn := at.GetEntry().GetUserPrompt().GetId().GetValue(); turn != "" {
			out = append(out, ids.TurnID(turn))
		}
	}
	return out
}
