package feed

import (
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// Publication is one entry of a feed's publication log: what a tail delivers,
// in the order the feed published it. EXACTLY ONE of Row and Held is set.
//
// A ROW AND A HELD-SECTION CHANGE SHARE ONE LOG because a held item settling
// into a row is ONE change of the root feed (feed_held.proto): carried on one
// log under one watch-token pin, a reader can never apply the row without the
// section it left, or the section without the row it became.
type Publication struct {
	// Row is a row upsert or a row removal.
	Row *frontendv1.FeedRow
	// Held is a change of the root feed's held section, with the rows that
	// moved between the section and the feed in the same change. Only the
	// root feed publishes one.
	Held *zettelv1.WatchFeedHeldChange
	// FirstTextReceivedAtMs is set beside a Row that first draws a prompt's
	// first response text, as it is handed to the tails open at that moment:
	// when the shim received the text, in Unix milliseconds. Zero on every
	// other publication, and on every one a tail is handed late (firsttext.go).
	FirstTextReceivedAtMs int64
}

// untimed answers PUB as whatever keeps it for a later tail takes it.
func (pub Publication) untimed() Publication {
	pub.FirstTextReceivedAtMs = 0
	return pub
}

// loggedPublication is one publication's place in the log: the sequence it took
// and what it said.
type loggedPublication struct {
	seq uint64
	// run is set for a row's upsert, whose row is the run's newest, and nil for
	// a removal and for a held-section change, which pub states.
	run *rowRun
	pub Publication
}

// rowRun is every upsert of one row between two publications that end it (a
// removal of the row, or a held-section change that carries it), holding only
// the NEWEST of them.
//
// A ROW'S PUBLICATION CARRIES THE ROW WHOLE, so an older version says nothing
// the newest does not, and a streaming response once left the log holding
// every length it had passed through. The upserts keep their places in the log
// and share this one row, which is the very object the feed draws.
type rowRun struct {
	newest *frontendv1.FeedRow
}

// appendLog files one publication in the feed's retained log under the next
// sequence, trimming the log to its retention. It is the ONE place a sequence
// is taken, so a watch token pinned to a sequence names exactly the
// publications that followed it.
//
// EVERY PUBLICATION KEEPS ITS PLACE, superseded upserts included, so the
// oldest place retained says which pins the log can still answer, and a
// replay can hand a reader each row where it first appeared (replayAfter).
func appendLog(f *feedState, pub Publication) {
	f.seq++
	f.log = append(f.log, f.logged(pub))
	if over := len(f.log) - f.retention; over > 0 {
		// The places let go are cleared: the slice's storage still holds them
		// until it next grows.
		clear(f.log[:over])
		f.log = f.log[over:]
	}
}

// logged makes the log's entry for one publication, taking an upsert into its
// row's run and ending the run of every row the publication removes or a
// held-section change carries.
func (f *feedState) logged(pub Publication) *loggedPublication {
	entry := &loggedPublication{seq: f.seq, pub: pub}
	for _, moved := range pub.Held.GetRows() {
		delete(f.runs, moved.GetId().GetValue())
	}
	if pub.Row == nil {
		return entry
	}
	id := pub.Row.GetId().GetValue()
	if pub.Row.GetRemoved() != nil {
		delete(f.runs, id)
		return entry
	}
	run, ok := f.runs[id]
	if !ok {
		run = &rowRun{}
		f.runs[id] = run
	}
	run.newest = pub.Row
	return &loggedPublication{seq: f.seq, run: run}
}

// replayAfter is every publication a reader pinned after SEQ still needs, in
// order, and how many superseded upserts it leaves out.
//
// EACH RUN OF A ROW IS HANDED OVER ONCE, at its newest, in the place of the
// first of its upserts the reader has not seen. That place matters: a page
// decides whether a row it never held is drawn from the rows it holds when the
// row arrives, so a row handed over at its last place could be judged against
// a page the rows since have changed.
func (f *feedState) replayAfter(seq uint64) (replay []Publication, superseded int) {
	handed := map[*rowRun]bool{}
	for _, entry := range f.log {
		switch {
		case entry.seq <= seq:
		case entry.run == nil:
			replay = append(replay, entry.pub)
		case handed[entry.run]:
			superseded++
		default:
			handed[entry.run] = true
			replay = append(replay, Publication{Row: entry.run.newest})
		}
	}
	return replay, superseded
}

// emit files one publication in the feed's log and hands it to the feed's
// tails (publish). Every publication of every feed leaves by here or by
// emptyFeed's bulk removal.
func (r *resolver) emit(s *wsState, f *feedState, pub Publication) {
	appendLog(f, pub.untimed())
	r.publish(s, f, pub)
}
