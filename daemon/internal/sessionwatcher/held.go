package sessionwatcher

import (
	conversationv1 "zettel/proto/conversation/v1"
)

// takePointerLocked makes AT the newest entry held of KEY's watch.
func (w *watcher) takePointerLocked(key string, at *conversationv1.HistoryEntryAt) {
	held := w.known[key]
	held.Pointer = at.GetAt()
	w.known[key] = held
}

// noteNewestPageLocked records where KEY's conversation stood when this watcher
// first knew it: the latest place of ENTRIES, a reader's newest page of the
// book, or the very start for a book that holds none (watcher.beganAt). Only the
// first such page says it, and only one no missed row can be on: with a pointer
// held and no stream standing, the page may hold what the next catch-up owes.
func (w *watcher) noteNewestPageLocked(key string, entries []*conversationv1.HistoryEntryAt) {
	if _, known := w.beganAt[key]; known {
		return
	}
	if w.known[key].Pointer != nil && !w.streamStandsLocked(key) {
		return
	}
	if len(entries) == 0 {
		w.beganAt[key] = &conversationv1.ConversationPlace{}
		return
	}
	var newest *conversationv1.ConversationPlace
	for _, at := range entries {
		if place := PlaceOf(at); placeAfter(place, newest) {
			newest = place
		}
	}
	if newest != nil {
		w.beganAt[key] = newest
	}
}

// streamStandsLocked reports whether the watch of KEY has a stream, so a row
// written now is served rather than owed by the next open. A STREAM THAT ENDED
// STAYS ON ITS WATCH until the fleet is opened again, so a fleet known to be
// down, or a session on its way out, has none standing.
func (w *watcher) streamStandsLocked(key string) bool {
	watch := w.agents[key]
	if key == mainWatchKey {
		watch = w.main
	}
	return watch != nil && watch.stream != nil && !w.degraded && !w.endingLocked()
}

// placeAfter reports whether A sits later in the conversation than B. No place
// at all is later than nothing, and nothing but another place is later than it.
func placeAfter(a, b *conversationv1.ConversationPlace) bool {
	switch {
	case a == nil:
		return false
	case b == nil:
		return true
	case a.GetAtMs() != b.GetAtMs():
		return a.GetAtMs() > b.GetAtMs()
	default:
		return a.GetOrdinal() > b.GetOrdinal()
	}
}

// takeMarkLocked makes MARK the mark held of KEY's watch. A frame that states
// none leaves the one held standing.
func (w *watcher) takeMarkLocked(key string, mark *conversationv1.HistoryWriteMark) {
	if mark.GetValue() == "" {
		return
	}
	held := w.known[key]
	held.Mark = mark
	w.known[key] = held
}
