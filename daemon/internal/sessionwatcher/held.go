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

// takePointerLocked makes PTR the pointer held of KEY's watch.
func (w *watcher) takePointerLocked(key string, ptr *conversationv1.HistoryPointer) {
	held := w.known[key]
	held.Pointer = ptr
	w.known[key] = held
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
