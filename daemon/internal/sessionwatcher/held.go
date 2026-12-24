package sessionwatcher

import (
	conversationv1 "zettel/proto/conversation/v1"
)

// Held is how far one agent's watches have brought the daemon: what an open of
// that agent's watch states, so the watch goes on from there.
//
// THE POINTER AND THE MARK ARE ONE FACT IN TWO PARTS, and this type is the one
// place that holds them, so no caller can carry the first and leave the second
// behind. The pointer says which entries were served (what is FIRST WRITTEN
// after it comes on the next opening page). The mark says which WRITES were
// (an entry at or below the pointer that was updated or retired after it comes
// as `restated` or `retired`). Without the mark such an update reaches nobody:
// it is on no catch-up page and before every tail, and a tool call that
// finished while no watch stood read as running for good.
type Held struct {
	// Pointer is the newest entry first served, or the newest entry of a newest
	// page a reader's request loaded. Nil when nothing was.
	Pointer *conversationv1.HistoryPointer
	// Mark is the last mark a frame stated. Nil when none did: the watches so
	// far were served by a shim or a store older than marks.
	//
	// A MARK IS KEPT UNTIL A LATER ONE REPLACES IT, however many unmarked
	// frames came between (a shim put back to a build without marks). An old
	// mark brings more than was missed, each entry as it now stands, and never
	// less.
	Mark *conversationv1.HistoryWriteMark
}

// empty reports whether nothing at all is held of the watch.
func (h Held) empty() bool { return h.Pointer == nil && h.Mark == nil }

// resumes reports whether an open can state what is held: a mark means nothing
// to the shim without the pointer it stands beside.
func (h Held) resumes() bool { return h.Pointer != nil }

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
